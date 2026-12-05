package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionLogStripAndFlush(t *testing.T) {
	var strip SessionStripper
	out := strip.Apply([]byte("\x1b[32mhello\x1b[0m world\rhi   \n"))
	if out != "hi    world\n" {
		t.Fatalf("unexpected stripped line: %q", out)
	}

	dir := t.TempDir()
	name := SessionLogFileName("web:prod", 2, time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC))
	var log SessionLog
	if err := log.Open(dir, name); err != nil {
		t.Fatal(err)
	}
	if err := log.Write([]byte("line1\npartial")); err != nil {
		t.Fatal(err)
	}
	log.Close()

	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "line1\npartial" {
		t.Fatalf("unexpected log contents: %q", string(raw))
	}
}
