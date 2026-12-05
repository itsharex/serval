//go:build windows

package main

import (
	"context"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	modKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x00002000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInfo struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func newLocalShellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd.exe", "/C", command)
}

// runLocalShellCommand 启动子进程并将其绑定到带 KILL_ON_JOB_CLOSE 标志的 Windows Job Object，
// 确保超时或取消时连同孙进程树一起彻底清理。
func runLocalShellCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}

	var job syscall.Handle
	if h, _, _ := procCreateJobObjectW.Call(0, 0); h != 0 {
		job = syscall.Handle(h)
		var info jobObjectExtendedLimitInfo
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		_, _, _ = procSetInformationJobObject.Call(
			uintptr(job),
			jobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			unsafe.Sizeof(info),
		)
		if cmd.Process != nil {
			if pHandle, pErr := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid)); pErr == nil {
				_, _, _ = procAssignProcessToJobObject.Call(uintptr(job), uintptr(pHandle))
				_ = syscall.CloseHandle(pHandle)
			}
		}
		defer syscall.CloseHandle(job)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if job != 0 {
			_ = syscall.CloseHandle(job)
			job = 0
		}
		<-done
		return ctx.Err()
	}
}
