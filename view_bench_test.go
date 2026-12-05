package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"serval/core/hosts"
	"serval/core/vault"
	"serval/design"

	"github.com/egoist/mygo/ui"
)

func BenchmarkUIFrameRender(b *testing.B) {
	design.RegisterFonts()
	dir := b.TempDir()
	a := newApp()
	a.localDir = dir
	a.devicePath = filepath.Join(dir, "device.json")
	a.device = &memDevice{m: map[string][]byte{}}
	a.localUser = "bench"
	v, err := vault.Open(filepath.Join(dir, "vault.json"), "bench")
	if err != nil {
		b.Fatal(err)
	}
	a.vault = v
	changes := make([]vault.Change, 0, 50)
	for i := range 50 {
		changes = append(changes, hostChange(hosts.Host{
			ID:      fmt.Sprintf("bench-h-%d", i),
			Name:    fmt.Sprintf("srv-%02d", i),
			Address: fmt.Sprintf("10.0.%d.%d", i/10, i%10+1),
			Port:    22,
			User:    "root",
			Group:   fmt.Sprintf("group-%d", i%6),
			Tags:    []string{fmt.Sprintf("tag-%d", i%4)},
		}))
	}
	if err := a.apply(changes...); err != nil {
		b.Fatal(err)
	}
	a.loadLocal()
	tt := ui.NewTester(a.view, 1180, 720)
	tt.Frame()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}
