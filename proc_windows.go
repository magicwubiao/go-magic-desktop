//go:build windows

package main

import (
	"log"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsSysProcAttr 创建后端进程时不弹控制台窗口，并放入独立的 Job Object
// 以便 shell 意外退出时系统自动回收后端进程树。
func windowsSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

// setUnixProcessGroup 在 Windows 上无需设置进程组（留空以统一调用点）。
func setUnixProcessGroup(cmd *exec.Cmd) {}

// attachJobObject 把后端进程放进一个 KILL_ON_JOB_CLOSE 的 Job Object。
//
// 这样即便外壳被强制结束（崩溃、任务管理器结束进程、更新器重启），
// 操作系统在关闭外壳句柄时也会自动终止 Job 内所有进程（后端及其子进程），
// 避免后端变孤儿占着端口、导致下次启动换端口、登录态丢失。
//
// job 句柄刻意不关闭：由 OS 在外壳进程退出时关闭，作为触发条件。
func attachJobObject(pid int) {
	if err := attachJobObjectInner(pid); err != nil {
		// 失败不阻断启动，仅记录；优雅退出路径仍会调用 stop_backend。
		log.Printf("[backend] could not attach job object: %v", err)
	}
}

func attachJobObjectInner(pid int) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		return err
	}

	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(procHandle)

	if err := windows.AssignProcessToJobObject(job, procHandle); err != nil {
		return err
	}
	log.Printf("[backend] attached PID %d to kill-on-close job object", pid)
	return nil
}

// signalGraceful 先尝试用 Ctrl+Break 信号通知进程组优雅退出（Windows 上多数
// Go 程序会响应）；若不支持则退化为 Kill。
func signalGraceful(cmd *exec.Cmd) {
	// Windows 没有 SIGTERM；SendCtrlBreak 需要额外的控制台分配，简单可靠起见
	// 直接 Kill，随后 killProcessTree 负责清理子进程。
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// killProcessTree 终止后端及其所有子进程（taskkill /T /F）。
func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	// /T 连同子进程，/F 强制。忽略错误：进程可能已经退出。
	tk := exec.Command("taskkill", "/PID", itoa(cmd.Process.Pid), "/T", "/F")
	// taskkill 是控制台程序；GUI 外壳（无控制台）直接启动它时，Windows 会临时
	// 新建一个 conhost 窗口，表现为关闭时闪一下黑窗。CREATE_NO_WINDOW 抑制它。
	tk.SysProcAttr = windowsSysProcAttr()
	_ = tk.Run()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
