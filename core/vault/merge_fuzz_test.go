package vault

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func snapshotRecords(t *testing.T, v *Vault) map[string]string {
	t.Helper()
	recs, err := v.List("host")
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(recs))
	for _, r := range recs {
		out[r.ID] = string(r.Data)
	}
	return out
}

func cloneVault(t *testing.T, srcBytes []byte, name string) *Vault {
	t.Helper()
	v, err := Open(filepath.Join(t.TempDir(), name+".json"), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Adopt(srcBytes); err != nil {
		t.Fatal(err)
	}
	if err := v.Unlock("test-pass-1"); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVaultMergeCRDTProperties(t *testing.T) {
	base, err := Open(filepath.Join(t.TempDir(), "base.json"), "dev-0")
	if err != nil {
		t.Fatal(err)
	}
	if err := base.Protect("test-pass-1"); err != nil {
		t.Fatal(err)
	}
	if err := base.Put("host", "seed", []byte(`{"name":"seed"}`)); err != nil {
		t.Fatal(err)
	}
	seedBytes, err := base.Bytes()
	if err != nil {
		t.Fatal(err)
	}

	rng := rand.New(rand.NewSource(42))
	for trial := range 5 {
		va := cloneVault(t, seedBytes, fmt.Sprintf("a-%d", trial))
		vb := cloneVault(t, seedBytes, fmt.Sprintf("b-%d", trial))
		vc := cloneVault(t, seedBytes, fmt.Sprintf("c-%d", trial))
		peers := []*Vault{va, vb, vc}

		for step := range 20 {
			v := peers[rng.Intn(len(peers))]
			id := fmt.Sprintf("id-%d", rng.Intn(6))
			if rng.Intn(4) == 0 {
				_ = v.Delete(id)
			} else {
				payload := fmt.Sprintf(`{"name":"n-%d-%d"}`, trial, step)
				if err := v.Put("host", id, []byte(payload)); err != nil {
					t.Fatal(err)
				}
			}
			// 推进一点逻辑时间差异
			baseNow := time.Now().Add(time.Duration(rng.Intn(50)) * time.Millisecond)
			_ = baseNow
		}

		bA, _ := va.Bytes()
		bB, _ := vb.Bytes()
		bC, _ := vc.Bytes()

		// 幂等性：Merge(A, A) 不产生变化
		changed, err := cloneVault(t, bA, "idem").Merge(bA)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Fatal("Merge(A, A) should be idempotent")
		}

		// 交换律：Merge(A, B) 与 Merge(B, A) 结果一致
		ab := cloneVault(t, bA, "ab")
		if _, err := ab.Merge(bB); err != nil {
			t.Fatal(err)
		}
		ba := cloneVault(t, bB, "ba")
		if _, err := ba.Merge(bA); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(snapshotRecords(t, ab), snapshotRecords(t, ba)) {
			t.Fatalf("trial %d: Merge not commutative", trial)
		}

		// 结合律与三方全序收敛：((A⊕B)⊕C) == (A⊕(B⊕C)) == (C⊕(B⊕A))
		abc1 := cloneVault(t, bA, "abc1")
		if _, err := abc1.Merge(bB); err != nil {
			t.Fatal(err)
		}
		if _, err := abc1.Merge(bC); err != nil {
			t.Fatal(err)
		}

		bc := cloneVault(t, bB, "bc")
		if _, err := bc.Merge(bC); err != nil {
			t.Fatal(err)
		}
		bcBytes, _ := bc.Bytes()
		abc2 := cloneVault(t, bA, "abc2")
		if _, err := abc2.Merge(bcBytes); err != nil {
			t.Fatal(err)
		}

		cba := cloneVault(t, bC, "cba")
		if _, err := cba.Merge(bB); err != nil {
			t.Fatal(err)
		}
		if _, err := cba.Merge(bA); err != nil {
			t.Fatal(err)
		}

		s1 := snapshotRecords(t, abc1)
		s2 := snapshotRecords(t, abc2)
		s3 := snapshotRecords(t, cba)
		if !reflect.DeepEqual(s1, s2) || !reflect.DeepEqual(s1, s3) {
			t.Fatalf("trial %d: 3-way convergence failed:\ns1=%v\ns2=%v\ns3=%v", trial, s1, s2, s3)
		}
	}
}

func FuzzVaultMerge(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"format":1,"vaultId":"other"}`))
	f.Add([]byte(`not json`))

	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := Open(filepath.Join(t.TempDir(), "v.json"), "dev-fuzz")
		if err != nil {
			t.Fatal(err)
		}
		_ = v.Put("host", "h1", []byte(`{"name":"stay"}`))
		_, _ = v.Merge(data)
		recs, err := v.List("host")
		if err != nil || len(recs) == 0 {
			t.Fatalf("local record lost after FuzzVaultMerge: err=%v len=%d", err, len(recs))
		}
	})
}
