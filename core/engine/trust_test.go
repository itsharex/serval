package engine

import (
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"testing"

	"serval/core/hosts"
	"serval/core/vault"

	"golang.org/x/crypto/ssh"
)

func TestVaultTrustLookupAndTrust(t *testing.T) {
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.json"), "dev-test")
	if err != nil {
		t.Fatal(err)
	}
	pubRaw, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(pubRaw)
	if err != nil {
		t.Fatal(err)
	}

	addr := TrustedAddress(hosts.Host{Address: "example.com", Port: 2222})
	if addr != "[example.com]:2222" {
		t.Fatalf("unexpected trusted address: %q", addr)
	}
	vt := VaultTrust{Vault: v}
	if err := vt.Trust(addr, pub); err != nil {
		t.Fatal(err)
	}
	got, err := vt.Lookup(addr)
	if err != nil || len(got) != 1 {
		t.Fatalf("Lookup failed: err=%v len=%d", err, len(got))
	}
	if HostKeyFingerprint(got[0]) != HostKeyFingerprint(pub) {
		t.Fatal("fingerprint mismatch")
	}
}
