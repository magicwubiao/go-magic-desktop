package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// logging.go — 日志同时写入文件与 stderr。
//
// 文件位置：mygo.App.Path(mygo.PathLogs)/go-magic-desktop.log
// （macOS: ~/Library/Logs/Go Magic；Linux: ~/.config/Go Magic/logs；
// Windows: %AppData%\Go Magic\logs），可用 GO_MAGIC_LOG_DIR 覆盖
// （兼容旧名 GOMAGIC_LOG_DIR）。
// 单文件超过 logMaxBytes 后轮转为 .old，避免长期运行无限增长。

const (
	logFileName = "go-magic-desktop.log"
	logMaxBytes = 5 << 20 // 5 MiB
	// rotateRetryInterval 轮转失败后（如 Windows 上日志文件被其他进程占用）
	// 的退避时间，避免每次写入都重试失败的 rename。
	rotateRetryInterval = time.Minute
)

// rotatingFile 是带大小轮转的追加文件写入器。
type rotatingFile struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	file       *os.File
	size       int64
	closed     bool
	nextRotate time.Time
}

func newRotatingFile(path string, maxBytes int64) (*rotatingFile, error) {
	w := &rotatingFile{path: path, maxBytes: maxBytes}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.openLocked(); err != nil {
		return nil, err
	}
	return w, nil
}

// openLocked 打开日志文件；若文件已达上限先轮转到 .old。调用方需持有锁。
func (w *rotatingFile) openLocked() error {
	if info, err := os.Stat(w.path); err == nil && info.Size() >= w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			w.nextRotate = time.Now().Add(rotateRetryInterval)
		}
		if w.file != nil {
			return nil
		}
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = os.Chmod(w.path, 0o600)
	info, _ := f.Stat()
	w.file = f
	w.size = 0
	if info != nil {
		w.size = info.Size()
	}
	return nil
}

// rotateLocked 关闭当前文件、重命名为 .old 并重新打开新文件。调用方需持有锁。
// 轮转失败（例如 Windows 上文件被其他进程打开）时重新打开原文件继续追加，
// 保留真实大小并返回错误，由调用方决定退避重试。
func (w *rotatingFile) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	_ = os.Remove(w.path + ".old")
	renameErr := os.Rename(w.path, w.path+".old")
	if renameErr != nil && !os.IsNotExist(renameErr) {
		// 旧文件未能移走：重新打开原文件继续追加。
		f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		w.file = f
		if info, err := f.Stat(); err == nil {
			w.size = info.Size()
		} else {
			w.size = 0
		}
		return renameErr
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = os.Chmod(w.path, 0o600)
	w.file = f
	w.size = 0
	return nil
}

func (w *rotatingFile) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.file == nil {
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes && time.Now().After(w.nextRotate) {
		if err := w.rotateLocked(); err != nil {
			w.nextRotate = time.Now().Add(rotateRetryInterval)
		}
		if w.file == nil {
			return 0, os.ErrClosed
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFile) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

var logOut *rotatingFile

// initLogging 配置 log 输出：文件优先，其次 stderr。
// 文件放前面：Windows GUI 子系统下 stderr 可能是无效句柄，写失败会让
// io.MultiWriter 提前返回，若 stderr 在前会导致文件日志全部丢失。
func initLogging() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	path := logFilePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("[log] cannot create log dir %s: %v", filepath.Dir(path), err)
		return
	}
	w, err := newRotatingFile(path, logMaxBytes)
	if err != nil {
		log.Printf("[log] cannot open log file %s: %v", path, err)
		return
	}
	logOut = w
	log.SetOutput(io.MultiWriter(w, os.Stderr))
	log.Printf("=== go-magic-desktop (mygo) starting, version=%s ===", appVersion)
}

func closeLogging() {
	// 先切断 logger 输出，避免关闭后仍向已关闭文件写入。
	log.SetOutput(io.Discard)
	if logOut != nil {
		_ = logOut.Close()
		logOut = nil
	}
}

// logDir 返回日志目录：环境变量覆盖 > mygo.PathLogs > 临时目录兜底。
func logDir() string {
	if d := envFirst("GO_MAGIC_LOG_DIR", "GOMAGIC_LOG_DIR"); d != "" {
		return d
	}
	if d, err := mygo.App.Path(mygo.PathLogs); err == nil && d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "go-magic-desktop-logs")
}

// logFilePath 返回当前日志文件的完整路径。
func logFilePath() string {
	return filepath.Join(logDir(), logFileName)
}
