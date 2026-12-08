package keys

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGenerateAndParse(t *testing.T) {
	k, err := Generate(Ed25519, "笔记本", "me@laptop", "")
	if err != nil {
		t.Fatal(err)
	}
	if k.Type != ssh.KeyAlgoED25519 || k.Label() != "ED25519" || !strings.HasSuffix(k.PublicKey, " me@laptop") ||
		!strings.HasPrefix(k.Fingerprint, "SHA256:") || k.IsPostQuantum() || k.FormatLabel() != "OpenSSH PEM" {
		t.Fatalf("k=%+v", k)
	}
	again, err := Parse("x", []byte(k.PrivateKey), "")
	if err != nil || again.Fingerprint != k.Fingerprint {
		t.Fatalf("重新解析应得到同一把钥匙: %v %v", again.Fingerprint, err)
	}
	if again.PublicKey != k.PublicKey {
		t.Fatalf("导入时应保留公钥注释: got=%q want=%q", again.PublicKey, k.PublicKey)
	}
}

func TestParsePreservesComment(t *testing.T) {
	// 带口令的 Ed25519 私钥
	enc, err := Generate(Ed25519, "工作", "alice@work", "kp")
	if err != nil {
		t.Fatal(err)
	}
	gotEnc, err := Parse("工作", []byte(enc.PrivateKey), "kp")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(gotEnc.PublicKey, " alice@work") {
		t.Fatalf("加密私钥导入后未保留注释: %q", gotEnc.PublicKey)
	}

	// ECDSA 带注释，以及无注释时不附加多余空格
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	withComment, _ := ssh.MarshalPrivateKey(priv, "ec@host")
	gotEC, err := Parse("ec", pem.EncodeToMemory(withComment), "")
	if err != nil || !strings.HasSuffix(gotEC.PublicKey, " ec@host") {
		t.Fatalf("ECDSA 注释未保留: got=%q err=%v", gotEC.PublicKey, err)
	}

	withoutComment, _ := ssh.MarshalPrivateKey(priv, "")
	gotNoComment, err := Parse("ec-plain", pem.EncodeToMemory(withoutComment), "")
	if err != nil || strings.Contains(gotNoComment.PublicKey, "\n") || strings.HasSuffix(gotNoComment.PublicKey, " ") {
		t.Fatalf("无注释公钥格式异常: got=%q err=%v", gotNoComment.PublicKey, err)
	}

	// 注释里的换行/控制字符应被清理，保持 authorized_keys 单行格式
	dirty, _ := ssh.MarshalPrivateKey(priv, "user@host\ninjected")
	gotDirty, err := Parse("dirty", pem.EncodeToMemory(dirty), "")
	if err != nil || strings.ContainsAny(gotDirty.PublicKey, "\r\n") || !strings.HasSuffix(gotDirty.PublicKey, " user@hostinjected") {
		t.Fatalf("控制字符未清理: got=%q err=%v", gotDirty.PublicKey, err)
	}
}

func TestEncryptedKeyNeedsPassphrase(t *testing.T) {
	k, err := Generate(Ed25519, "加密", "", "kp")
	if err != nil {
		t.Fatal(err)
	}
	if !Encrypted([]byte(k.PrivateKey)) {
		t.Fatal("生成时给了口令，私钥应是加密的")
	}
	if _, err := Parse("x", []byte(k.PrivateKey), ""); !errors.Is(err, ErrPassphraseNeeded) {
		t.Fatalf("err=%v", err)
	}
	if _, err := Parse("x", []byte(k.PrivateKey), "wrong"); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("err=%v", err)
	}
	got, err := Parse("x", []byte(k.PrivateKey), "kp")
	if err != nil || got.Fingerprint != k.Fingerprint || got.Passphrase != "kp" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestParseRejectsPublicKeyAndGarbage(t *testing.T) {
	k, _ := Generate(Ed25519, "", "", "")
	if _, err := Parse("x", []byte(k.PublicKey), ""); !errors.Is(err, ErrNotPrivateKey) {
		t.Fatalf("粘贴公钥应提示选错了文件: %v", err)
	}
	if _, err := Parse("x", []byte("hello"), ""); !errors.Is(err, ErrNotPrivateKey) {
		t.Fatalf("err=%v", err)
	}
	if _, err := Parse("x", []byte("  "), ""); err == nil {
		t.Fatal("空内容应报错")
	}
}

func TestRSAAndECDSALabels(t *testing.T) {
	if testing.Short() {
		t.Skip("生成 RSA 4096 较慢")
	}
	k, err := Generate(RSA4096, "", "rsa@host", "")
	if err != nil || k.Label() != "RSA 4096" {
		t.Fatalf("label=%q err=%v", k.Label(), err)
	}
	parsedRSA, err := Parse("rsa", []byte(k.PrivateKey), "")
	if err != nil || !strings.HasSuffix(parsedRSA.PublicKey, " rsa@host") {
		t.Fatalf("RSA 注释未保留: got=%q err=%v", parsedRSA.PublicKey, err)
	}
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	e, err := Parse("e", pem.EncodeToMemory(block), "")
	if err != nil || e.Label() != "ECDSA 256" {
		t.Fatalf("label=%q err=%v", e.Label(), err)
	}
}

func TestPostQuantumKeysGenerateAndParse(t *testing.T) {
	// 1. 混合抗量子复合签名 ML-DSA-44 + Ed25519（无口令）
	comp, err := Generate(MLDSA44Ed25519, "pq-hybrid", "alice@pq", "")
	if err != nil {
		t.Fatal(err)
	}
	if comp.Type != ssh.KeyAlgoMLDSA44Ed25519 || comp.Label() != "ML-DSA-44 + Ed25519" ||
		!comp.IsPostQuantum() || comp.FormatLabel() != "OpenSSH PEM" ||
		!strings.HasPrefix(comp.PublicKey, "ssh-mldsa44-ed25519 ") ||
		!strings.HasSuffix(comp.PublicKey, " alice@pq") ||
		!strings.HasPrefix(comp.Fingerprint, "SHA256:") {
		t.Fatalf("复合抗量子密钥属性异常: %+v", comp)
	}
	parsedComp, err := Parse("pq-hybrid", []byte(comp.PrivateKey), "")
	if err != nil || parsedComp.Fingerprint != comp.Fingerprint || parsedComp.PublicKey != comp.PublicKey {
		t.Fatalf("复合抗量子密钥重新解析失败: got=%+v err=%v", parsedComp, err)
	}

	// 2. 带口令的复合抗量子密钥：口令校验、错口令报错、正确口令保留注释
	compEnc, err := Generate(MLDSA44Ed25519, "pq-enc", "bob@pq", "pq-pass")
	if err != nil {
		t.Fatal(err)
	}
	if !Encrypted([]byte(compEnc.PrivateKey)) {
		t.Fatal("带口令生成的复合密钥应标记为已加密")
	}
	if _, err := Parse("x", []byte(compEnc.PrivateKey), ""); !errors.Is(err, ErrPassphraseNeeded) {
		t.Fatalf("缺口令应返回 ErrPassphraseNeeded，得到 %v", err)
	}
	if _, err := Parse("x", []byte(compEnc.PrivateKey), "wrong"); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("错口令应返回 ErrBadPassphrase，得到 %v", err)
	}
	parsedEnc, err := Parse("pq-enc", []byte(compEnc.PrivateKey), "pq-pass")
	if err != nil || parsedEnc.Fingerprint != compEnc.Fingerprint || parsedEnc.PublicKey != compEnc.PublicKey || parsedEnc.Passphrase != "pq-pass" {
		t.Fatalf("带口令复合密钥解析结果异常: got=%+v err=%v", parsedEnc, err)
	}
	if _, err := Parse("pub", []byte(comp.PublicKey), ""); !errors.Is(err, ErrNotPrivateKey) {
		t.Fatalf("粘贴复合公钥应被拒绝，得到 %v", err)
	}

	// 3. 纯 ML-DSA-87（FIPS 204 Level 5，PKCS#8 PEM）：若传入独立口令应明确报错而非静默丢弃
	if SupportsPassphrase(MLDSA87) || !SupportsPassphrase(MLDSA44Ed25519) {
		t.Fatal("SupportsPassphrase 返回值不符合预期")
	}
	if _, err := Generate(MLDSA87, "pq87-bad", "", "pass"); err == nil {
		t.Fatal("纯 ML-DSA-87 不支持独立口令时必须明确报错")
	}
	pure87, err := Generate(MLDSA87, "pq87", "sec@pq", "")
	if err != nil {
		t.Fatal(err)
	}
	if pure87.Type != ssh.KeyAlgoMLDSA87 || pure87.Label() != "ML-DSA-87" ||
		!pure87.IsPostQuantum() || pure87.FormatLabel() != "PKCS#8 PEM" ||
		!strings.HasPrefix(pure87.PublicKey, "ssh-mldsa-87 ") ||
		!strings.HasSuffix(pure87.PublicKey, " sec@pq") {
		t.Fatalf("纯 ML-DSA-87 属性异常: %+v", pure87)
	}
	parsed87, err := Parse("pq87", []byte(pure87.PrivateKey), "")
	if err != nil || parsed87.Fingerprint != pure87.Fingerprint || parsed87.Label() != "ML-DSA-87" {
		t.Fatalf("纯 ML-DSA-87 解析失败: got=%+v err=%v", parsed87, err)
	}
	if _, err := Parse("pub87", []byte(pure87.PublicKey), ""); !errors.Is(err, ErrNotPrivateKey) {
		t.Fatalf("粘贴 ML-DSA-87 公钥应被拒绝，得到 %v", err)
	}

	// 4. 导入外部纯 ML-DSA-44 / ML-DSA-65 PKCS#8 私钥
	for _, tc := range []struct {
		params mldsa.Parameters
		algo   string
		label  string
	}{
		{mldsa.MLDSA44(), ssh.KeyAlgoMLDSA44, "ML-DSA-44"},
		{mldsa.MLDSA65(), ssh.KeyAlgoMLDSA65, "ML-DSA-65"},
	} {
		priv, err := mldsa.GenerateKey(tc.params)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		pemData := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		parsed, err := Parse(tc.label, pemData, "")
		if err != nil || parsed.Type != tc.algo || parsed.Label() != tc.label || !parsed.IsPostQuantum() || parsed.FormatLabel() != "PKCS#8 PEM" {
			t.Fatalf("导入 %s 失败: got=%+v err=%v", tc.label, parsed, err)
		}
	}
}
