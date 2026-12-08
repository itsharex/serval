package sshconn

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"serval/core/keys"
	"serval/internal/devsshd"

	"golang.org/x/crypto/ssh"
)

func testPubKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if comment != "" {
		line += " " + comment
	}
	return line
}

func TestDeployPublicKey(t *testing.T) {
	requireDevShell(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	srv := startServer(t, devsshd.Options{})
	client := mustDial(t, dialConfig(srv, acceptAll(t)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. 无效公钥应拒绝
	if _, err := DeployPublicKey(ctx, client, "not-a-valid-key\nrm -rf /"); !errors.Is(err, ErrInvalidPublicKey) {
		t.Fatalf("expected ErrInvalidPublicKey, got %v", err)
	}

	// 2. 首次部署：应创建 ~/.ssh(0700) 和 authorized_keys(0600)
	key1 := testPubKey(t, "alice@workstation")
	res, err := DeployPublicKey(ctx, client, key1)
	if err != nil {
		t.Fatalf("first deploy failed: %v", err)
	}
	if res.AlreadyPresent {
		t.Fatal("first deploy should not report AlreadyPresent")
	}

	sshDir := filepath.Join(home, ".ssh")
	authPath := filepath.Join(sshDir, "authorized_keys")
	dirInfo, err := os.Stat(sshDir)
	if err != nil {
		t.Fatalf("stat .ssh: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf(".ssh perm = %o, want 0700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(authPath)
	if err != nil {
		t.Fatalf("stat authorized_keys: %v", err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("authorized_keys perm = %o, want 0600", fileInfo.Mode().Perm())
	}

	// 3. 重复部署同一把公钥：幂等，不重复追加
	res2, err := DeployPublicKey(ctx, client, key1)
	if err != nil {
		t.Fatalf("second deploy failed: %v", err)
	}
	if !res2.AlreadyPresent {
		t.Fatal("second deploy should report AlreadyPresent=true")
	}
	data, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || lines[0] != key1 {
		t.Fatalf("unexpected authorized_keys content: %q", string(data))
	}

	// 4. 追加第二把带特殊单引号注释的公钥，且原文件末尾不带换行符
	if err := os.WriteFile(authPath, []byte(key1), 0o600); err != nil {
		t.Fatal(err)
	}
	key2 := testPubKey(t, "bob's-laptop")
	res3, err := DeployPublicKey(ctx, client, key2)
	if err != nil {
		t.Fatalf("third deploy failed: %v", err)
	}
	if res3.AlreadyPresent {
		t.Fatal("new key should not report AlreadyPresent")
	}
	data, err = os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || lines[0] != key1 || lines[1] != key2 {
		t.Fatalf("unexpected authorized_keys lines: %q", lines)
	}

	// 5. 注释中含反斜杠+单引号+分号的公钥不应触发任何命令注入，且相同公钥体换注释应幂等跳过。
	pwnFlag := filepath.Join(home, "pwned")
	parts := strings.Fields(key1)
	evilKey := parts[0] + " " + parts[1] + ` a\';touch ` + pwnFlag + `;#`
	res4, err := DeployPublicKey(ctx, client, evilKey)
	if err != nil {
		t.Fatalf("deploy with backslash-quote comment failed: %v", err)
	}
	if !res4.AlreadyPresent {
		t.Fatal("same key body with different comment should be treated as already present")
	}
	if _, statErr := os.Stat(pwnFlag); statErr == nil {
		t.Fatal("detected command injection during DeployPublicKey")
	}
}

func TestDeployPostQuantumPublicKeys(t *testing.T) {
	requireDevShell(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	srv := startServer(t, devsshd.Options{})
	client := mustDial(t, dialConfig(srv, acceptAll(t)))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	comp, err := keys.Generate(keys.MLDSA44Ed25519, "comp", "alice@pq", "")
	if err != nil {
		t.Fatal(err)
	}
	pure87, err := keys.Generate(keys.MLDSA87, "pq87", "bob@pq87", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, k := range []keys.Key{comp, pure87} {
		res1, err := DeployPublicKey(ctx, client, k.PublicKey)
		if err != nil || res1.AlreadyPresent {
			t.Fatalf("首次部署 %s 失败: res=%+v err=%v", k.Label(), res1, err)
		}
		res2, err := DeployPublicKey(ctx, client, k.PublicKey)
		if err != nil || !res2.AlreadyPresent {
			t.Fatalf("二次部署 %s 应幂等跳过: res=%+v err=%v", k.Label(), res2, err)
		}
	}

	authPath := filepath.Join(home, ".ssh", "authorized_keys")
	raw, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, comp.PublicKey) || !strings.Contains(content, pure87.PublicKey) {
		t.Fatalf("authorized_keys 未完整写入抗量子公钥: %q", content)
	}
}
