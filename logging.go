package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// logging.go — 结构化日志：同时写 stdout 与文件。
// 文件位置：<exe 目录>/logs/go-magic-desktop.log（开发期即当前目录）。

var (
	logFile   *os.File
	logMu     sync.Mutex
	logWriter io.Writer
)

// initLogging 配置 log 输出，同时写 stderr 与日志文件。
func initLogging() {
	dir := logDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[log] cannot create log dir %s: %v", dir, err)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "go-magic-desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("[log] cannot open log file: %v", err)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
		return
	}
	logFile = f
	logWriter = io.MultiWriter(os.Stderr, f)
	log.SetOutput(logWriter)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("=== go-magic-desktop (mygo) starting, version=%s ===", appVersion)
}

func closeLogging() {
	logMu.Lock()
	defer logMu.Unlock()
	if logFile != nil {
		_ = logFile.Close()
		logFile = nil
	}
}

// logDir 返回日志文件目录。优先用环境变量，其次 exe 同级的 logs 目录。
func logDir() string {
	if d := os.Getenv("GOMAGIC_LOG_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return filepath.Join(".", "logs")
	}
	return filepath.Join(filepath.Dir(exe), "logs")
}

// logPath 返回当前日志文件路径（供“打开日志目录”等功能使用）。
func logPath() string {
	return filepath.Join(logDir(), "go-magic-desktop.log")
}
