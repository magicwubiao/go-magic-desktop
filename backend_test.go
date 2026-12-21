package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain 支持"辅助进程模式"：当环境变量 GOMAGIC_TEST_HELPER 被设置时，
// 当前测试二进制会伪装成 go-magic 后端——按 `server --port N --host H` 参数
// 起一个只响应 /api/health 的 HTTP 服务，并在 stdin 读到 EOF 时退出（与真实
// 后端行为一致，用于验证优雅停止/父进程退出路径）。
//
// 模式取值：
//   - "1"        ：普通假后端；
//   - "unhealthy"：/api/health 持续返回 503；
//   - "stubborn" ：忽略 SIGTERM，用于验证 stopCmd 的宽限期/强杀时序。
func TestMain(m *testing.M) {
	if mode := os.Getenv("GOMAGIC_TEST_HELPER"); mode != "" {
		runHelperBackend(mode)
		return
	}
	os.Exit(m.Run())
}

// helperPort 从 `server --port N` 参数里取端口（与真实后端一致，不依赖环境变量）。
func helperPort(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--port" && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(args[i], "--port="); ok {
			return v
		}
	}
	return ""
}

func runHelperBackend(mode string) {
	port := helperPort(os.Args[1:])
	if port == "" {
		os.Exit(2)
	}
	if mode == "stubborn" {
		// 忽略 SIGTERM：只有 SIGKILL/taskkill 才能结束，用于测宽限期。
		ignoreTermSignal()
	}
	// 记录启动参数与关键环境变量，供测试断言 Start 的调用方式。
	if argsFile := os.Getenv("GOMAGIC_TEST_ARGSFILE"); argsFile != "" {
		content := strings.Join(os.Args[1:], " ") + "\n" +
			os.Getenv("GOMAGIC_EXIT_ON_STDIN_EOF") + "\n" +
			os.Getenv("GO_MAGIC_DESKTOP_SHELL") + "\n"
		if err := os.WriteFile(argsFile, []byte(content), 0o644); err != nil {
			os.Exit(4)
		}
	}
	// 记录 PID，供测试断言"没有双后端/孤儿进程"。
	if pidFile := os.Getenv("GOMAGIC_TEST_PIDFILE"); pidFile != "" {
		if f, err := os.OpenFile(pidFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			_, _ = fmt.Fprintln(f, os.Getpid())
			_ = f.Close()
		}
	}
	// 模拟真实后端：stdin EOF（外壳关闭管道或外壳崩溃）时退出。
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	mux := http.NewServeMux()
	status := http.StatusOK
	body := `{"status":"healthy"}`
	if mode == "unhealthy" {
		status = http.StatusServiceUnavailable
		body = `{"status":"starting"}`
	}
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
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
		{"/local/page", 5000, true},
		{"mygo://localhost/index.html", 5000, true},
		{"http://127.0.0.1:5000/", 5000, true},
		{"http://localhost:5000/chat", 5000, true},
		{"http://[::1]:5000/", 5000, true},
		{"http://127.0.0.1:8080/", 5000, false}, // 非后端端口的本机服务不得在窗口内加载
		{"http://localhost:8080/", 5000, false},
		{"http://127.0.0.1:5000/", 0, false}, // 后端未就绪（端口 0）时不内部放行
		{"http://127.0.0.1/", 5000, false},   // 缺省端口不是后端端口
		{"https://example.com/", 5000, false},
		{"http://192.168.1.5:5000/", 5000, false}, // 非回环地址，即使端口相同也走外部浏览器
		{"http://192.168.1.5:8080/", 5000, false},
		{"http://evil.example.com:5000/", 5000, false}, // 构造同端口域名不得在 WebView 内加载
		{"//evil.example.com/path", 5000, false},       // 协议相对 URL 属于外部地址
		{"file:///etc/passwd", 5000, false},
		{"ms-msdt:/id", 5000, false},
		{"javascript:alert(1)", 5000, false},
		{"not a url %%", 0, false},
	}
	for _, tt := range tests {
		got := isInternalURL(tt.url, tt.port)
		if got != tt.want {
			t.Errorf("isInternalURL(%q, %d) = %v, want %v", tt.url, tt.port, got, tt.want)
		}
	}
}

func TestIsInternalURLForPorts(t *testing.T) {
	owned := map[int]bool{5000: true}
	owns := func(p int) bool { return owned[p] }
	cases := []struct {
		url  string
		port int
		want bool
	}{
		// 重启窗口期 Port() 已变化或为 0，但旧端口仍属于本应用：留在窗口内。
		{"http://127.0.0.1:5000/chat", 0, true},
		{"http://127.0.0.1:5000/chat", 5001, true},
		{"http://localhost:5000/", 5001, true},
		// 非本应用端口仍然走外部浏览器。
		{"http://127.0.0.1:8080/", 5001, false},
		{"http://192.168.1.5:5000/", 5000, false},
	}
	for _, tc := range cases {
		got := isInternalURLForPorts(tc.url, tc.port, owns)
		if got != tc.want {
			t.Errorf("isInternalURLForPorts(%q, %d) = %v, want %v", tc.url, tc.port, got, tc.want)
		}
		if !tc.want && isInternalURL(tc.url, tc.port) {
			t.Errorf("isInternalURL(%q, %d) should stay false", tc.url, tc.port)
		}
	}
	// 不传 owns 时保持单端口语义：后端未就绪（端口 0）不放行。
	if isInternalURLForPorts("http://127.0.0.1:5000/", 0, nil) {
		t.Error("without owns callback, port 5000 must not be internal when backend port is 0")
	}
}

func TestIsSafeExternalURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://magictech.cc/docs.html", true},
		{"http://127.0.0.1:8080/", true},
		{"mailto:support@magictech.cc", true},
		{"file:///etc/passwd", false},
		{"ms-msdt:/id", false},
		{"javascript:alert(1)", false},
		{"smb://server/share", false},
		{"//evil.example.com/", false},
		{"not a url %%", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isSafeExternalURL(tt.url); got != tt.want {
			t.Errorf("isSafeExternalURL(%q) = %v, want %v", tt.url, got, tt.want)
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

	if !isPortAvailable("127.0.0.1", port) {
		t.Errorf("port %d (just closed) should be available on loopback", port)
	}
	if !isPortAvailable("0.0.0.0", port) {
		t.Errorf("port %d (just closed) should be available on wildcard", port)
	}

	// 占用后应变为不可用
	ln2, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	if isPortAvailable("127.0.0.1", port) {
		t.Errorf("port %d (held) should NOT be available on loopback", port)
	}
	if isPortAvailable("0.0.0.0", port) {
		t.Errorf("port %d (held) should NOT be available on wildcard", port)
	}
}

// startFakeHealthServer 起一个最小 HTTP 服务，按给定状态行与响应体回应所有请求。
func startFakeHealthServer(t *testing.T, statusLine, body string) int {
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
				resp := statusLine + "\r\nContent-Type: application/json\r\nContent-Length: " +
					strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n" + body
				_, _ = c.Write([]byte(resp))
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestCheckBackendHealth(t *testing.T) {
	cases := []struct {
		status string
		body   string
		want   bool
	}{
		{"HTTP/1.1 200 OK", `{"status":"healthy"}`, true},
		{"HTTP/1.1 200 OK", `{"status":"starting"}`, false},
		{"HTTP/1.1 200 OK", `not json`, false},
		{"HTTP/1.1 204 No Content", ``, false},
		{"HTTP/1.1 503 Service Unavailable", `{"status":"healthy"}`, false},
		{"HTTP/1.1 404 Not Found", `{"status":"healthy"}`, false},
	}
	for _, tc := range cases {
		port := startFakeHealthServer(t, tc.status, tc.body)
		if got := checkBackendHealth(port); got != tc.want {
			t.Errorf("checkBackendHealth with %q %q = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}

	// 无监听端口应快速返回 false。
	if checkBackendHealth(1) {
		t.Error("checkBackendHealth on closed port should be false")
	}
}

func TestFindBackendPath(t *testing.T) {
	name := backendBinaryName()

	// 显式路径优先。
	explicit := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(explicit, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := findBackendPath(explicit, "")
	if err != nil {
		t.Fatalf("explicit path not found: %v", err)
	}
	if want, _ := filepath.Abs(explicit); got != want {
		t.Errorf("explicit path = %q, want %q", got, want)
	}

	// 打包后的关键布局：<resourceDir>/backend/<name>（后端放子目录，避免与主程序混淆）。
	resDir := t.TempDir()
	backendDir := filepath.Join(resDir, "backend")
	if err := os.MkdirAll(backendDir, 0o755); err != nil {
		t.Fatal(err)
	}
	resBin := filepath.Join(backendDir, name)
	if err := os.WriteFile(resBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = findBackendPath("", resDir)
	if err != nil {
		t.Fatalf("resource dir backend path not found: %v", err)
	}
	if want, _ := filepath.Abs(resBin); got != want {
		t.Errorf("resource dir backend path = %q, want %q", got, want)
	}

	// 开发期兼容布局：<resourceDir>/<name>（resources 根目录，不随安装包分发）。
	devResDir := t.TempDir()
	devBin := filepath.Join(devResDir, name)
	if err := os.WriteFile(devBin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = findBackendPath("", devResDir)
	if err != nil {
		t.Fatalf("resource dir dev path not found: %v", err)
	}
	if want, _ := filepath.Abs(devBin); got != want {
		t.Errorf("resource dir dev path = %q, want %q", got, want)
	}

	// backend/ 布局优先于根目录同名文件（防止旧版本残留误导）。
	if err := os.WriteFile(filepath.Join(resDir, name), []byte("stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = findBackendPath("", resDir)
	if err != nil {
		t.Fatalf("resource dir backend path not found: %v", err)
	}
	if want, _ := filepath.Abs(resBin); got != want {
		t.Errorf("resource dir backend path = %q, want %q (should prefer backend/)", got, want)
	}

	// 缺失时应报错，而不是回退 PATH 里的任意 go-magic。
	if _, err := findBackendPath("", t.TempDir()); !errors.Is(err, errBackendNotFound) {
		t.Errorf("missing backend error = %v, want errBackendNotFound", err)
	}
}

func TestSanitizeInternalPath(t *testing.T) {
	cases := map[string]string{
		"":                    "/",
		"/":                   "/",
		"/chat/abc?x=1#y":     "/chat/abc?x=1#y",
		"//evil.example.com/": "/",
		"http://evil.com/":    "/",
		"chat":                "/",
		"/a\r\nb":             "/",
		"/a\x00b":             "/",
	}
	for in, want := range cases {
		if got := sanitizeInternalPath(in); got != want {
			t.Errorf("sanitizeInternalPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBackendDataDir(t *testing.T) {
	t.Setenv("GO_MAGIC_HOME", filepath.Join("tmp", "custom-magic"))
	if got := backendDataDir(); got != filepath.Join("tmp", "custom-magic") {
		t.Errorf("backendDataDir with GO_MAGIC_HOME = %q", got)
	}
	t.Setenv("GO_MAGIC_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, want := backendDataDir(), filepath.Join(home, ".magic"); got != want {
		t.Errorf("backendDataDir with HOME = %q, want %q", got, want)
	}
}

func TestResolveBindHost(t *testing.T) {
	// 默认必须监听所有网卡：只绑回环会让「手机扫码访问」拿不到局域网地址。
	if defaultBindHost != "0.0.0.0" {
		t.Fatalf("defaultBindHost = %q, want 0.0.0.0 (LAN scan access depends on it)", defaultBindHost)
	}
	t.Setenv("GO_MAGIC_BIND_HOST", "")
	t.Setenv("GOMAGIC_BIND_HOST", "")
	if got := resolveBindHost(); got != defaultBindHost {
		t.Errorf("default bind host = %q, want %q", got, defaultBindHost)
	}
	// 兼容旧环境变量名。
	t.Setenv("GOMAGIC_BIND_HOST", "0.0.0.0")
	if got := resolveBindHost(); got != "0.0.0.0" {
		t.Errorf("legacy override bind host = %q, want 0.0.0.0", got)
	}
	// 新变量名优先。
	t.Setenv("GO_MAGIC_BIND_HOST", "127.0.0.1")
	if got := resolveBindHost(); got != "127.0.0.1" {
		t.Errorf("new override bind host = %q, want 127.0.0.1", got)
	}
	// localhost 归一化为 127.0.0.1：窗口导航与健康检查固定走 127.0.0.1，
	// 不能让 --host localhost 解析到 ::1 后永远无法就绪。
	t.Setenv("GO_MAGIC_BIND_HOST", "localhost")
	if got := resolveBindHost(); got != "127.0.0.1" {
		t.Errorf("localhost bind host = %q, want 127.0.0.1", got)
	}
	// 具体局域网 IP 不被支持（窗口/健康检查固定走回环），应回退默认值。
	t.Setenv("GO_MAGIC_BIND_HOST", "192.168.1.5")
	if got := resolveBindHost(); got != defaultBindHost {
		t.Errorf("unsupported bind host = %q, want fallback %q", got, defaultBindHost)
	}
}

// TestStartArgsAndEnv 断言外壳按约定启动后端：--port/--host 参数、stdin EOF 退出开关。
func TestStartArgsAndEnv(t *testing.T) {
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv("GOMAGIC_TEST_HELPER", "1")
	t.Setenv("GOMAGIC_TEST_ARGSFILE", argsFile)
	t.Setenv("GO_MAGIC_BIND_HOST", "")
	t.Setenv("GOMAGIC_BIND_HOST", "")

	mgr := NewBackendManager(testBin, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port, _, err := mgr.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer mgr.Stop()

	var data []byte
	deadline := time.Now().Add(5 * time.Second)
	for {
		if d, err := os.ReadFile(argsFile); err == nil && len(d) > 0 {
			data = d
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper did not record its args in time")
		}
		time.Sleep(50 * time.Millisecond)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 3 {
		t.Fatalf("unexpected args file content: %q", string(data))
	}
	wantArgs := fmt.Sprintf("server --port %d --host %s", port, defaultBindHost)
	if lines[0] != wantArgs {
		t.Errorf("backend args = %q, want %q", lines[0], wantArgs)
	}
	if lines[1] != "1" {
		t.Errorf("GOMAGIC_EXIT_ON_STDIN_EOF = %q, want 1", lines[1])
	}
	if lines[2] != "1" {
		t.Errorf("GO_MAGIC_DESKTOP_SHELL = %q, want 1", lines[2])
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

// TestUnhealthyBackendIsRestarted 回归：后端进程存活但 /health 持续非 2xx 时，
// 监督循环必须在健康超时后主动停止并重启，而不是永久阻塞等待进程自己退出。
func TestUnhealthyBackendIsRestarted(t *testing.T) {
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "pids.txt")
	t.Setenv("GOMAGIC_TEST_HELPER", "unhealthy")
	t.Setenv("GOMAGIC_TEST_PIDFILE", pidFile)

	oldTimeout := healthTimeout
	healthTimeout = 600 * time.Millisecond
	defer func() { healthTimeout = oldTimeout }()

	mgr := NewBackendManager(testBin, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready := make(chan int, 1)
	done := make(chan struct{})
	go func() {
		mgr.RunSupervised(ctx, func(port int) { ready <- port })
		close(done)
	}()

	countPIDs := func() int {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return 0
		}
		n := 0
		for _, line := range splitLines(string(data)) {
			if line != "" {
				n++
			}
		}
		return n
	}

	deadline := time.Now().Add(15 * time.Second)
	for countPIDs() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("unhealthy backend was not restarted: only %d process started", countPIDs())
		}
		time.Sleep(100 * time.Millisecond)
	}
	select {
	case p := <-ready:
		t.Fatalf("unhealthy backend must not be reported ready (port %d)", p)
	default:
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not stop after context cancellation")
	}
}

// TestRestartWaitsForReady 验证 Restart 只在新后端就绪后才返回成功。
func TestRestartWaitsForReady(t *testing.T) {
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOMAGIC_TEST_HELPER", "1")

	mgr := NewBackendManager(testBin, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready := make(chan int, 8)
	done := make(chan struct{})
	go func() {
		mgr.RunSupervised(ctx, func(port int) { ready <- port })
		close(done)
	}()
	select {
	case <-ready:
	case <-time.After(20 * time.Second):
		t.Fatal("backend did not become ready")
	}

	port, _, err := mgr.Restart(ctx)
	if err != nil {
		t.Fatalf("Restart failed: %v", err)
	}
	// Restart 返回时后端必须已经可就绪探测（或已触发 onReady）。
	if !checkBackendHealth(port) {
		t.Errorf("backend on port %d is not healthy right after Restart returned", port)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Error("onReady was not called before Restart returned")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not stop")
	}
}

// TestRestartWithoutSupervisor 验证监督循环未运行时 Restart 直接报错，
// 不再走未受监督的 Stop+Start 路径（避免与监督循环并发启动双后端）。
func TestRestartWithoutSupervisor(t *testing.T) {
	mgr := NewBackendManager("", "")
	if _, _, err := mgr.Restart(context.Background()); !errors.Is(err, errSupervisorNotRunning) {
		t.Fatalf("Restart without supervisor error = %v, want errSupervisorNotRunning", err)
	}
}

// TestOwnsPort 验证端口归属记录：启动过的端口在停止/重启后仍被认可，
// 未使用过的端口不被认可（导航白名单据此判断站内/站外）。
func TestOwnsPort(t *testing.T) {
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOMAGIC_TEST_HELPER", "1")

	mgr := NewBackendManager(testBin, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if mgr.OwnsPort(0) || mgr.OwnsPort(8080) {
		t.Fatal("unused ports must not be owned")
	}
	port, _, err := mgr.Start(ctx)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer mgr.Stop()
	if !mgr.OwnsPort(port) {
		t.Errorf("OwnsPort(%d) = false after Start", port)
	}
	mgr.Stop()
	if !mgr.OwnsPort(port) {
		t.Errorf("OwnsPort(%d) = false after Stop; old port must stay internal", port)
	}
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
