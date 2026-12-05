//go:build windows

package main

import (
	"context"
	"os/exec"
)

func newLocalShellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd.exe", "/C", command)
}
