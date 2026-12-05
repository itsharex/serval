package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"serval/core/hosts"
	"serval/core/vault"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// KindKnownHost 是保险库中主机信任记录的类型。
const KindKnownHost = "knownhost"

// KnownHost 表示一台服务器的已信任公钥记录。
type KnownHost struct {
	Host  string    `json:"host"`
	Keys  []string  `json:"keys"`
	Added time.Time `json:"added"`
}

// KnownHostID 由规范化地址算出确定性记录 ID，保证多端合并成同一条记录。
func KnownHostID(host string) string {
	sum := sha256.Sum256([]byte(host))
	return "kh-" + hex.EncodeToString(sum[:16])
}

// TrustedAddress 返回主机在信任记录中使用的规范化地址。
func TrustedAddress(h hosts.Host) string {
	port := h.Port
	if port == 0 {
		port = 22
	}
	return knownhosts.Normalize(net.JoinHostPort(h.Address, strconv.Itoa(port)))
}

// HostKeyFingerprint 返回公钥的类型与 SHA-256 指纹摘要。
func HostKeyFingerprint(pub ssh.PublicKey) string {
	return pub.Type() + "  " + ssh.FingerprintSHA256(pub)
}

// KeySummaries 返回 KnownHost 中所有合法公钥的指纹摘要列表。
func (k KnownHost) KeySummaries() []string {
	var out []string
	for _, line := range k.Keys {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			continue
		}
		out = append(out, HostKeyFingerprint(pub))
	}
	return out
}

// VaultTrust 用保险库实现 sshconn.TrustedKeys，可在连接 goroutine 中并发安全地调用。
type VaultTrust struct {
	Vault *vault.Vault
}

func (t VaultTrust) load(host string) (KnownHost, bool, error) {
	r, ok, err := t.Vault.Get(KnownHostID(host))
	if err != nil || !ok {
		return KnownHost{}, false, err
	}
	var k KnownHost
	if err := json.Unmarshal(r.Data, &k); err != nil {
		return KnownHost{}, false, err
	}
	return k, true, nil
}

func (t VaultTrust) Lookup(host string) ([]ssh.PublicKey, error) {
	k, ok, err := t.load(host)
	if err != nil || !ok {
		return nil, err
	}
	var keys []ssh.PublicKey
	for _, line := range k.Keys {
		if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
			keys = append(keys, pub)
		}
	}
	return keys, nil
}

func (t VaultTrust) Trust(host string, key ssh.PublicKey) error {
	k, ok, err := t.load(host)
	if err != nil {
		return err
	}
	if !ok {
		k = KnownHost{Host: host, Added: time.Now()}
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if !slices.Contains(k.Keys, line) {
		k.Keys = append(k.Keys, line)
	}
	ch, err := vault.JSONChange(KindKnownHost, KnownHostID(host), k)
	if err != nil {
		return err
	}
	return t.Vault.Apply([]vault.Change{ch})
}
