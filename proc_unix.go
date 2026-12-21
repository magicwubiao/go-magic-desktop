//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"os/signal"
	"syscall"
)

// isAddrInUse 报告 err 是否为“地址已被占用”类错误。
func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}

// windowsSysProcAttr 在 Unix 构建中无需实现。backend.go 的两个平台分支
// 都会被编译（runtime.GOOS 不是编译期常量），因此这里必须提供同签名符号，
// 否则交叉编译到非 Windows 平台会报 undefined。
func windowsSysProcAttr() *syscall.SysProcAttr { return nil }

// setUnixProcessGroup 让后端成为独立进程组 leader，便于整树发信号。
func setUnixProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// attachJobObject 在 Unix 上无需实现（进程组信号已覆盖进程树清理）。
func attachJobObject(pid int) {}

// signalGraceful 向进程组发 SIGTERM。
func signalGraceful(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}

// killProcessTree 向整个进程组发 SIGKILL。
func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// ignoreTermSignal 让进程忽略 SIGTERM（仅测试辅助进程使用）。
func ignoreTermSignal() {
	signal.Ignore(syscall.SIGTERM)
}
