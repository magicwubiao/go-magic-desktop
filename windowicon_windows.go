//go:build windows

package main

import (
	"log"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32DLL           = windows.NewLazySystemDLL("user32.dll")
	kernel32DLL         = windows.NewLazySystemDLL("kernel32.dll")
	shell32DLL          = windows.NewLazySystemDLL("shell32.dll")
	procSendMessageW    = user32DLL.NewProc("SendMessageW")
	procSetClassLongPtr = user32DLL.NewProc("SetClassLongPtrW")
	procGetModuleFile   = kernel32DLL.NewProc("GetModuleFileNameW")
	procExtractIconExW  = shell32DLL.NewProc("ExtractIconExW")
)

const (
	wmSetIcon   = 0x0080
	iconSmall   = 0
	iconBig     = 1
	gclpHicon   = ^uintptr(13) // -14
	gclpHiconSm = ^uintptr(33) // -34
)

// applyWindowIcons 用正确尺寸的大/小图标重新设置窗口与窗口类。
//
// mygo v0.11.1 注册窗口类时把同一个 32x32 大图标同时填进 IconSm（本应是
// 16x16 小图标），任务管理器的进程列表取到 32px 的"小图标"后会按行高
// 非等比拉伸，显示为竖长变形的图标。这里从可执行文件自身的图标资源
// 分别取出 16x16 小图标与 32x32 大图标，写回窗口和窗口类。
func applyWindowIcons(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	small, big := loadExeIcons()
	if small != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, small)
		procSetClassLongPtr.Call(hwnd, gclpHiconSm, small)
	}
	if big != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconBig, big)
		procSetClassLongPtr.Call(hwnd, gclpHicon, big)
	}
	log.Printf("[ui] window icons applied (small=%#x big=%#x)", small, big)
}

// loadExeIcons 从当前可执行文件的图标资源（ID 1）取出系统小图标与大图标。
func loadExeIcons() (small, big uintptr) {
	buf := make([]uint16, 1024)
	n, _, _ := procGetModuleFile.Call(0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || int(n) >= len(buf) {
		return 0, 0
	}
	path, err := syscall.UTF16PtrFromString(syscall.UTF16ToString(buf[:n]))
	if err != nil {
		return 0, 0
	}
	var large, sm uintptr
	r, _, _ := procExtractIconExW.Call(uintptr(unsafe.Pointer(path)), 0,
		uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&sm)), 1)
	if r == 0 {
		return 0, 0
	}
	return sm, large
}
