//go:build !windows

package main

// applyWindowIcons 仅在 Windows 上需要修正窗口小图标。
func applyWindowIcons(uintptr) {}
