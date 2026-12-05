package sshconn

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"serval/internal/devsshd"
)

func setupSFTPBench(b *testing.B) (*Files, string) {
	b.Helper()
	dir := b.TempDir()
	payload := bytes.Repeat([]byte("serval-sftp-bench-"), (4<<20)/len("serval-sftp-bench-")+1)[:4<<20]
	if err := os.WriteFile(filepath.Join(dir, "payload.bin"), payload, 0o644); err != nil {
		b.Fatal(err)
	}
	server, err := devsshd.Start(devsshd.Options{Password: "pw", Dir: dir})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = server.Close() })

	client, err := Dial(context.Background(), Config{
		Host:     "127.0.0.1",
		Port:     server.Addr().Port,
		User:     "tester",
		Password: "pw",
		HostKeys: &HostKeyPolicy{
			TrustStore: filepath.Join(b.TempDir(), "known_hosts"),
			Confirm:    func(HostKeyInfo) bool { return true },
		},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = client.Close() })

	files, err := client.OpenFiles()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { files.Close() })
	return files, dir
}

func BenchmarkSFTPDownload4MB(b *testing.B) {
	files, _ := setupSFTPBench(b)
	dst := filepath.Join(b.TempDir(), "down.bin")
	ctx := context.Background()
	b.SetBytes(4 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := files.Download(ctx, "payload.bin", dst, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSFTPUpload4MB(b *testing.B) {
	files, dir := setupSFTPBench(b)
	src := filepath.Join(dir, "payload.bin")
	ctx := context.Background()
	b.SetBytes(4 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := files.Upload(ctx, src, "upload.bin", nil); err != nil {
			b.Fatal(err)
		}
	}
}
