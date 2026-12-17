//go:build windows

package main

import (
	"log"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsSysProcAttr 创建后端进程时不弹控制台窗口。
func windowsSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

// setUnixProcessGroup 在 Windows 上无需设置进程组（留空以统一调用点）。
func setUnixProcessGroup(cmd *exec.Cmd) {}

// ignoreTermSignal 在 Windows 上无需实现（无 SIGTERM 语义）。
func ignoreTermSignal() {}

// backendJob 是全局唯一的 Job Object：所有代次的后端进程都加入同一个 Job。
//
// 这样每次重启只需把新 PID assign 进来，而不是像旧实现那样每 Start 一次就
// CreateJobObject 新建一个且永不关闭——那会随自动重启不断泄漏内核句柄。
// Job 句柄刻意不关闭：外壳进程退出时 OS 关闭它，触发 KILL_ON_JOB_CLOSE，
// 一次性回收 Job 内所有后端进程（含子进程），避免孤儿占端口。
var (
	backendJobOnce sync.Once
	backendJob     windows.Handle
	backendJobErr  error
)

// attachJobObject 把后端进程放进全局 kill-on-close Job Object。
func attachJobObject(pid int) {
	backendJobOnce.Do(func() {
		backendJob, backendJobErr = createBackendJob()
	})
	if backendJobErr != nil {
		log.Printf("[backend] could not create job object: %v", backendJobErr)
		return
	}

	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		log.Printf("[backend] could not open process %d: %v", pid, err)
		return
	}
	defer windows.CloseHandle(procHandle)

	if err := windows.AssignProcessToJobObject(backendJob, procHandle); err != nil {
		log.Printf("[backend] could not attach PID %d to job object: %v", pid, err)
		return
	}
	log.Printf("[backend] attached PID %d to kill-on-close job object", pid)
}

func createBackendJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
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
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// signalGraceful 在 Windows 上直接终止后端进程。
//
// Windows 无 SIGTERM，向一个无控制台的子进程投递 Ctrl+Break 并不可靠
// （需要额外的控制台分配），因此这里用 Kill。进程树中的子进程由随后
// killProcessTree（taskkill /T /F）以及 Job Object 的 KILL_ON_JOB_CLOSE
// 双重保证清理。注意：Windows 上不存在 Unix 那种"发信号后等待优雅退出"
// 的阶段，宽限期只对响应信号的平台有意义。
func signalGraceful(cmd *exec.Cmd) {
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
	tk := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
	// taskkill 是控制台程序；GUI 外壳（无控制台）直接启动它时，Windows 会临时
	// 新建一个 conhost 窗口，表现为关闭时闪一下黑窗。CREATE_NO_WINDOW 抑制它。
	tk.SysProcAttr = windowsSysProcAttr()
	_ = tk.Run()
}
