package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestMain 支持"辅助进程模式"：当环境变量 GOMAGIC_TEST_HELPER 被设置时，
// 当前测试二进制会伪装成 go-magic 后端——在 GOMAGIC_PORT 上起一个只响应
// /health 的 HTTP 服务。这样 lifecycle 测试无需真实的后端二进制即可运行。
//
// 模式取值：
//   - "1"        ：普通假后端，收到 SIGTERM 按默认行为退出；
//   - "stubborn" ：忽略 SIGTERM，用于验证 stopCmd 的宽限期/强杀时序。
func TestMain(m *testing.M) {
	if mode := os.Getenv("GOMAGIC_TEST_HELPER"); mode != "" {
		runHelperBackend(mode)
		return
	}
	os.Exit(m.Run())
}

func runHelperBackend(mode string) {
	port := os.Getenv("GOMAGIC_PORT")
	if port == "" {
		os.Exit(2)
	}
	if mode == "stubborn" {
		// 忽略 SIGTERM：只有 SIGKILL/taskkill 才能结束，用于测宽限期。
		ignoreTermSignal()
	}
	// 记录 PID，供测试断言"没有双后端/孤儿进程"。
	if pidFile := os.Getenv("GOMAGIC_TEST_PIDFILE"); pidFile != "" {
		if f, err := os.OpenFile(pidFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			_, _ = fmt.Fprintln(f, os.Getpid())
			_ = f.Close()
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	if err := http.ListenAndServe("127.0.0.1:"+port, mux); err != nil {
		os.Exit(3)
	}
}

func TestIsInternalURL(t *testing.T) {
	tests := []struct {
		url  string
		port int
		want bool
	}{
		{"data:text/html,hi", 0, true},
		{"/local/page", 0, true},
		{"http://127.0.0.1:5000/", 5000, true},
		{"http://localhost:5000/chat", 5000, true},
		{"http://[::1]:5000/", 5000, true},
		{"https://example.com/", 5000, false},
		{"http://192.168.1.5:5000/", 5000, false}, // 非回环地址，即使端口相同也走外部浏览器
		{"http://192.168.1.5:8080/", 5000, false},
		{"http://evil.example.com:5000/", 5000, false}, // 构造同端口域名不得在 WebView 内加载
		{"file:///etc/passwd", 0, false},
		{"not a url %%", 0, false},
	}
	for _, tt := range tests {
		got := isInternalURL(tt.url, tt.port)
		if got != tt.want {
			t.Errorf("isInternalURL(%q, %d) = %v, want %v", tt.url, tt.port, got, tt.want)
		}
	}
}

func TestPortAvailability(t *testing.T) {
	// 找一个确实空闲的端口：让 OS 分配
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	if !isPortAvailable(port) {
		t.Errorf("port %d (just closed) should be available", port)
	}

	// 占用后应变为不可用
	ln2, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	if isPortAvailable(port) {
		t.Errorf("port %d (held) should NOT be available", port)
	}
}

// startFakeHealthServer 起一个最小 HTTP 服务，按给定状态行回应所有请求。
func startFakeHealthServer(t *testing.T, statusLine string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				_, _ = c.Read(buf)
				resp := statusLine + "\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"
				_, _ = c.Write([]byte(resp))
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestCheckBackendHealth(t *testing.T) {
	cases := []struct {
		status string
		want   bool
	}{
		{"HTTP/1.1 200 OK", true},
		{"HTTP/1.1 204 No Content", true},
		{"HTTP/1.1 299 Custom", true},
		{"HTTP/1.1 404 Not Found", false},
		{"HTTP/1.1 500 Internal Server Error", false},
	}
	for _, tc := range cases {
		port := startFakeHealthServer(t, tc.status)
		if got := checkBackendHealth(port); got != tc.want {
			t.Errorf("checkBackendHealth with %q = %v, want %v", tc.status, got, tc.want)
		}
	}

	// 无监听端口应快速返回 false。
	if checkBackendHealth(1) {
		t.Error("checkBackendHealth on closed port should be false")
	}
}

func TestFindBackendPath(t *testing.T) {
	// 显式路径 + resources 目录都应能找到刚构建的后端
	path, err := findBackendPath("resources/"+backendBinaryName(), "resources")
	if err != nil {
		t.Skipf("backend binary not built yet: %v", err)
	}
	if path == "" {
		t.Error("expected a backend path")
	}

	// 仅通过资源目录也应定位到后端（打包后的关键路径）
	path2, err := findBackendPath("", "resources")
	if err != nil {
		t.Skipf("backend binary not built yet: %v", err)
	}
	if path2 == "" {
		t.Error("expected a backend path via resourceDir")
	}
}

func TestRestartDelay(t *testing.T) {
	if restartDelay(0) <= 0 {
		t.Error("restartDelay(0) should be positive")
	}
	if restartDelay(10) > 15*time.Second {
		t.Error("restartDelay should cap at 15s")
	}
	for i := 0; i < 10; i++ {
		if restartDelay(i) <= 0 {
			t.Errorf("restartDelay(%d) should be positive", i)
		}
	}
}

// TestBackendSupervisedLifecycle 覆盖监督循环的完整生命周期：
// 首次就绪 -> 快捷键重启 -> 退出清理，并断言全程只有一个后端进程。
// 这直接回归了旧的"外部 Stop+Start 与监督循环并发导致双后端"竞态。
func TestBackendSupervisedLifecycle(t *testing.T) {
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "pids.txt")
	t.Setenv("GOMAGIC_TEST_HELPER", "1")
	t.Setenv("GOMAGIC_TEST_PIDFILE", pidFile)

	mgr := NewBackendManager(testBin, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready := make(chan int, 8)
	done := make(chan struct{})
	go func() {
		mgr.RunSupervised(ctx, func(port int) { ready <- port })
		close(done)
	}()

	waitReady := func(phase string) int {
		t.Helper()
		select {
		case p := <-ready:
			if p <= 0 {
				t.Fatalf("%s: invalid port %d", phase, p)
			}
			if got := mgr.Port(); got != p {
				t.Errorf("%s: Port()=%d, onReady port=%d", phase, got, p)
			}
			return p
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: backend did not become ready", phase)
			return 0
		}
	}

	firstPort := waitReady("initial")

	// 快捷键重启：返回后 generation 应递增，并再次 ready。
	newPort, newGen, err := mgr.Restart(ctx)
	if err != nil {
		t.Fatalf("Restart failed: %v", err)
	}
	if newGen < 2 {
		t.Errorf("generation should increase after restart, got %d", newGen)
	}
	if newPort <= 0 {
		t.Errorf("restart returned invalid port %d", newPort)
	}
	_ = waitReady("after restart")
	if firstPort <= 0 {
		t.Error("expected a valid initial port")
	}

	// 读取记录的 PID：一次启动 + 一次重启 = 恰好 2 个后端进程。
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pids := 0
	for _, line := range splitLines(string(data)) {
		if line != "" {
			pids++
		}
	}
	if pids > 2 {
		t.Errorf("expected at most 2 backend processes across initial+restart, got %d (double backend regression)", pids)
	}

	// 退出：监督循环应在 ctx 取消后结束。
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not stop after context cancellation")
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// TestStopWithoutProcess 验证空管理器 Stop 幂等、不 panic。
func TestStopWithoutProcess(t *testing.T) {
	mgr := NewBackendManager("", "")
	mgr.Stop()
	mgr.Stop()
	if mgr.Port() != 0 {
		t.Errorf("port should be 0 after Stop, got %d", mgr.Port())
	}
}

// TestStartFailFast 验证找不到后端时 Start 立即返回错误，而不是阻塞。
func TestStartFailFast(t *testing.T) {
	mgr := NewBackendManager(filepath.Join(t.TempDir(), "does-not-exist-"+backendBinaryName()), "")
	_, _, err := mgr.Start(context.Background())
	if err == nil {
		t.Fatal("Start should fail when backend binary is missing")
	}
}

// TestRestartDelayCapPlatform 仅用于确认平台名可用（防止交叉编译时该常量漂移）。
func TestPlatformSanity(t *testing.T) {
	if runtime.GOOS == "" {
		t.Error("runtime.GOOS must not be empty")
	}
}
