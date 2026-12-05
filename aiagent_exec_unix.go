//go:build !windows

package main

import (
	"context"
	"os/exec"
	"syscall"
)

func newLocalShellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}

func runLocalShellCommand(_ context.Context, cmd *exec.Cmd) error {
	return cmd.Run()
}
