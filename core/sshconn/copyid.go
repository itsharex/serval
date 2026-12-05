package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// ErrInvalidPublicKey 表示待部署的公钥内容不是合法的 OpenSSH 单行公钥。
var ErrInvalidPublicKey = errors.New("sshconn: 无效的 OpenSSH 公钥")

// DeployPublicKeyResult 描述一次公钥部署的结果。
type DeployPublicKeyResult struct {
	// AlreadyPresent 为 true 表示远端 authorized_keys 里已经包含该公钥，未重复写入。
	AlreadyPresent bool
}

// DeployPublicKey 把 OpenSSH 公钥幂等地追加到远端 ~/.ssh/authorized_keys，
// 自动创建 ~/.ssh（0700）与 authorized_keys（0600），已存在相同公钥时跳过。
// 公钥通过 Stdin 喂给 POSIX sh，避免非 POSIX 登录 Shell（如 fish/tcsh）下的单引号转义注入。
func DeployPublicKey(ctx context.Context, client *Client, pubKey string) (DeployPublicKeyResult, error) {
	if client == nil || client.conn == nil {
		return DeployPublicKeyResult{}, errors.New("sshconn: 客户端未连接")
	}
	if err := ctx.Err(); err != nil {
		return DeployPublicKeyResult{}, err
	}
	trimmed := strings.TrimSpace(pubKey)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return DeployPublicKeyResult{}, ErrInvalidPublicKey
	}
	parsed, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed))
	if err != nil {
		return DeployPublicKeyResult{}, fmt.Errorf("%w: %v", ErrInvalidPublicKey, err)
	}
	keyCore := strings.TrimSpace(string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(parsed))))
	canonical := keyCore
	if comment != "" {
		canonical += " " + comment
	}

	// 只从 stdin 读取整行公钥并用 awk/grep 按前两列（算法+公钥体）去重，完全不拼接进远端命令行。
	const remoteScript = `sh -c 'umask 077 && dir="$HOME/.ssh" && auth="$dir/authorized_keys" && IFS= read -r key && [ -n "$key" ] || exit 1
core=$(printf "%s\n" "$key" | awk "{print \$1 \" \" \$2}")
mkdir -p "$dir" && chmod 700 "$dir" && touch "$auth" && chmod 600 "$auth"
if grep -qF -- "$core" "$auth"; then
  printf "SERVAL_KEY_ALREADY\n"
else
  if [ -s "$auth" ] && [ -n "$(tail -c 1 "$auth")" ]; then printf "\n" >> "$auth"; fi
  printf "%s\n" "$key" >> "$auth" && printf "SERVAL_KEY_ADDED\n"
fi'`

	sess, err := client.conn.NewSession()
	if err != nil {
		return DeployPublicKeyResult{}, fmt.Errorf("部署公钥失败: %w", err)
	}
	defer sess.Close()

	var stdout, stderr limitedWriter
	stdout.limit = 8 << 10
	stderr.limit = 8 << 10
	sess.Stdin = strings.NewReader(canonical + "\n")
	sess.Stdout = &stdout
	sess.Stderr = &stderr

	if err := sess.Start(remoteScript); err != nil {
		return DeployPublicKeyResult{}, fmt.Errorf("部署公钥失败: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		_ = sess.Close()
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
		}
		return DeployPublicKeyResult{}, fmt.Errorf("部署公钥失败: %w", ctx.Err())
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = waitErr.Error()
		}
		return DeployPublicKeyResult{}, fmt.Errorf("部署公钥失败: %s", msg)
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.TrimSpace(line) == "SERVAL_KEY_ALREADY" {
			return DeployPublicKeyResult{AlreadyPresent: true}, nil
		}
	}
	return DeployPublicKeyResult{AlreadyPresent: false}, nil
}
