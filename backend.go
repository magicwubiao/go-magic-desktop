package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// backend.go — 托管 go-magic 后端子进程。
//
// 设计对齐原 Tauri 外壳的核心语义，但用纯 Go 实现：
//   - 端口探测：优先 5000/5001/5002，否则 49152+ 随机高位端口
//   - 启动命令：<backend> server --port <port>，并设 GOMAGIC_PORT 环境变量
//   - 健康检查：GET /health，2xx 视为就绪
//   - 持续读取 stdout/stderr，避免管道写满导致后端阻塞
//   - 优雅停止：先发信号，超时再强杀整个进程树
//   - Windows：CREATE_NO_WINDOW 隐藏控制台；Unix：独立进程组便于整树终止
//   - supervised 重启：后端意外退出时按指数退避自动拉起
//
// 生命周期所有权：只有 RunSupervised 所在的 goroutine 调用 Start。
// 手动重启（快捷键）通过 restartReq 通道把请求交给监督循环串行处理，
// 从源头杜绝"外部 Stop+Start"与"监督循环自动重启"并发导致的双后端竞态。

const (
	healthTimeout      = 60 * time.Second
	healthPollInterval = 300 * time.Millisecond
	probeTimeout       = 400 * time.Millisecond
	portReleaseBudget  = 1500 * time.Millisecond
	ephemeralMin       = 49152
	ephemeralTries     = 64
	stopGracePeriod    = 3 * time.Second
	maxRestartTries    = 5
)

var preferredPorts = []int{5000, 5001, 5002}

var (
	errBackendNotFound = errors.New("go-magic backend binary not found")
	errNoPort          = errors.New("no available port for backend")
)

// healthHTTPClient 复用连接做健康检查；禁用 keep-alive 避免复用到旧后端的连接。
var healthHTTPClient = &http.Client{
	Timeout: 2 * time.Second,
	Transport: &http.Transport{
		DialContext:       (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		DisableKeepAlives: true,
	},
}

// restartRequest / restartResult 承载外部重启请求及其结果回传。
type restartRequest struct {
	result chan restartResult
}

type restartResult struct {
	port int
	gen  uint64
	err  error
}

// BackendManager 管理后端子进程的生命周期。
type BackendManager struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	port       int
	generation atomic.Uint64
	stderrTail []string
	tailMu     sync.Mutex

	// backendPath 可在构造时指定；为空时自动查找。
	backendPath string
	// resourceDir 用于定位后端与设置工作目录。
	resourceDir string

	// restartReq 由外部（快捷键）发送重启请求，仅由监督循环消费。
	restartReq chan restartRequest
	// supervised 标记监督循环是否在运行；未运行时 Restart 退化为串行 Stop+Start。
	supervised atomic.Bool
}

// NewBackendManager 创建一个后端管理器。
func NewBackendManager(backendPath, resourceDir string) *BackendManager {
	return &BackendManager{
		backendPath: backendPath,
		resourceDir: resourceDir,
		restartReq:  make(chan restartRequest),
	}
}

// backendBinaryName 返回当前平台的后端可执行文件名。
func backendBinaryName() string {
	if runtime.GOOS == "windows" {
		return "go-magic.exe"
	}
	return "go-magic"
}

// findBackendPath 按优先级查找后端可执行文件：
// 显式路径 -> mygo 资源目录（打包后）-> 可执行文件同目录 -> 同目录/resources
// -> 上级目录 -> PATH。
//
// resourceDir 来自 mygo.App.Path(mygo.PathResources)：
//   - 打包后 macOS 为 <App>.app/Contents/Resources，Windows/Linux 为安装目录；
//   - go run / go test 下为项目 resources/ 目录。
// 必须优先于 exe 相对路径，否则 macOS app bundle 中找不到后端。
func findBackendPath(explicit, resourceDir string) (string, error) {
	name := backendBinaryName()

	candidates := []string{}
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	if resourceDir != "" {
		candidates = append(candidates,
			filepath.Join(resourceDir, name),
			filepath.Join(resourceDir, "resources", name),
		)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, name),
			filepath.Join(dir, "resources", name),
			filepath.Join(dir, "..", name),
			filepath.Join(dir, "..", "resources", name),
		)
	}
	// 开发期从 PATH 查找（例如直接 go run 或已装到 PATH 的二进制）。
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs, nil
		}
	}
	return "", errBackendNotFound
}

// isPortAvailable 判断端口是否可绑定且无监听者。
func isPortAvailable(port int) bool {
	addr := fmt.Sprintf("0.0.0.0:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()

	// Windows 上重复绑定欺骗可能让 AF_INET6 监听者漏过 AF_INET 探测，补一次。
	if runtime.GOOS == "windows" {
		ln6, err := net.Listen("tcp", fmt.Sprintf("[::]:%d", port))
		if err != nil {
			return false
		}
		_ = ln6.Close()
	}

	// 有已建立连接才证明真有监听者；超时/拒绝一律视为无监听。
	// （空闲端口在防火墙下也可能超时，不能把超时当占用。）
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), probeTimeout)
		if err == nil {
			_ = conn.Close()
			return false
		}
	}
	return true
}

// pickAvailablePort 先试首选端口，再随机试高位端口。
func pickAvailablePort() (int, error) {
	for _, p := range preferredPorts {
		if isPortAvailable(p) {
			return p, nil
		}
	}
	r := rand.New(rand.NewSource(time.Now().UnixNano() ^ int64(os.Getpid())))
	span := 65535 - ephemeralMin + 1
	for i := 0; i < ephemeralTries; i++ {
		p := ephemeralMin + r.Intn(span)
		if isPortAvailable(p) {
			return p, nil
		}
	}
	return 0, errNoPort
}

// waitForPortRelease 等待端口在 budget 内重新可绑定。
func waitForPortRelease(port int, budget time.Duration) {
	if port == 0 {
		return
	}
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if isPortAvailable(port) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("[backend] port %d still busy after %s; spawning anyway", port, budget)
}

// checkBackendHealth 用标准 net/http 探测 GET /health 是否返回 2xx。
func checkBackendHealth(port int) bool {
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	resp, err := healthHTTPClient.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	// 排空有限长度的响应体，便于连接正确关闭。
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// waitForBackendReady 阻塞等待后端就绪，generation 用于识别等待期间后端是否被替换。
func (m *BackendManager) waitForBackendReady(ctx context.Context, port int, gen uint64) bool {
	ticker := time.NewTicker(healthPollInterval)
	defer ticker.Stop()
	start := time.Now()
	lastLog := start

	for {
		// 等待期间后端被替换 -> 交给新的等待流程处理。
		if gen != 0 && m.generation.Load() != gen {
			return false
		}
		if m.processExited() {
			return false
		}
		if checkBackendHealth(port) {
			if m.processExited() {
				return false
			}
			log.Printf("[backend] ready on port %d after %s", port, time.Since(start).Round(time.Millisecond))
			return true
		}
		if time.Since(start) >= healthTimeout {
			return false
		}
		if time.Since(lastLog) >= 5*time.Second {
			lastLog = time.Now()
			log.Printf("[backend] still starting on port %d (%ds elapsed)", port, int(time.Since(start).Seconds()))
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// processExited 报告当前子进程是否已退出。
func (m *BackendManager) processExited() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd == nil || m.cmd.Process == nil {
		return true
	}
	select {
	case <-backendExitChan(m.cmd):
		return true
	default:
		return false
	}
}

// cmd -> exit channel 的全局映射。条目由 start 时注册，进程退出时仅关闭通道、
// 不删除条目：删除会让随后对 backendExitChan 的调用新建一个永不关闭的通道，
// 导致监督循环永久阻塞。进程数量有限，保留条目的开销可忽略。
var (
	exitChansMu sync.Mutex
	exitChans   = map[*exec.Cmd]chan struct{}{}
)

func backendExitChan(cmd *exec.Cmd) chan struct{} {
	if cmd == nil {
		return nil
	}
	exitChansMu.Lock()
	defer exitChansMu.Unlock()
	ch, ok := exitChans[cmd]
	if !ok {
		ch = make(chan struct{})
		exitChans[cmd] = ch
	}
	return ch
}

// Start 启动后端（不等待就绪）。返回端口与 generation。
func (m *BackendManager) Start(ctx context.Context) (int, uint64, error) {
	path, err := findBackendPath(m.backendPath, m.resourceDir)
	if err != nil {
		return 0, 0, err
	}

	port, err := pickAvailablePort()
	if err != nil {
		return 0, 0, err
	}

	// 新端口恰好复用旧端口时，先等旧进程完全释放再启动替身。
	m.mu.Lock()
	oldPort := m.port
	m.mu.Unlock()
	if oldPort != 0 && oldPort == port {
		waitForPortRelease(port, portReleaseBudget)
	}

	cmd := exec.Command(path, "server", "--port", fmt.Sprintf("%d", port))
	cmd.Env = append(os.Environ(), fmt.Sprintf("GOMAGIC_PORT=%d", port))
	if m.resourceDir != "" && runtime.GOOS != "windows" {
		cmd.Dir = m.resourceDir
	}
	if runtime.GOOS == "windows" {
		// CREATE_NO_WINDOW：不闪控制台窗口。
		cmd.SysProcAttr = windowsSysProcAttr()
	} else {
		// 独立进程组，便于整树终止。
		setUnixProcessGroup(cmd)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, 0, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return 0, 0, err
	}

	m.mu.Lock()
	m.clearStderrTail()
	m.mu.Unlock()

	if err := cmd.Start(); err != nil {
		return 0, 0, fmt.Errorf("spawn backend %s: %w", path, err)
	}

	m.mu.Lock()
	m.cmd = cmd
	m.port = port
	m.mu.Unlock()
	gen := m.generation.Add(1)

	log.Printf("[backend] spawned PID %d on port %d (%s)", cmd.Process.Pid, port, path)

	// 加入 kill-on-close Job（Windows）：即使外壳被强杀也不会留下孤儿后端。
	attachJobObject(cmd.Process.Pid)

	// 持续读取管道，避免管道缓冲写满阻塞后端；同时把日志落到文件并保留 tail。
	go m.drainPipes(stdout, stderr)

	// 监视进程退出：仅负责关闭退出通道，重启决策统一由监督循环负责。
	exitCh := backendExitChan(cmd)
	go func(c *exec.Cmd, g uint64, ch chan struct{}) {
		_ = c.Wait()
		close(ch)
		log.Printf("[backend] process generation %d (pid %d) exited", g, c.Process.Pid)
	}(cmd, gen, exitCh)

	return port, gen, nil
}

// drainPipes 持续读取两个管道直到 EOF。
func (m *BackendManager) drainPipes(stdout, stderr io.Reader) {
	var wg sync.WaitGroup
	consume := func(r io.Reader, prefix string) {
		defer wg.Done()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			log.Printf("[backend:%s] %s", prefix, line)
			if prefix == "stderr" {
				m.rememberStderrLine(line)
			}
		}
	}
	wg.Add(2)
	go consume(stdout, "stdout")
	go consume(stderr, "stderr")
	wg.Wait()
}

func (m *BackendManager) rememberStderrLine(line string) {
	m.tailMu.Lock()
	defer m.tailMu.Unlock()
	m.stderrTail = append(m.stderrTail, line)
	if len(m.stderrTail) > 50 {
		m.stderrTail = m.stderrTail[len(m.stderrTail)-50:]
	}
}

func (m *BackendManager) clearStderrTail() {
	m.tailMu.Lock()
	m.stderrTail = nil
	m.tailMu.Unlock()
}

func (m *BackendManager) StderrTail() []string {
	m.tailMu.Lock()
	defer m.tailMu.Unlock()
	out := make([]string, len(m.stderrTail))
	copy(out, m.stderrTail)
	return out
}

// Port 返回当前后端端口。
func (m *BackendManager) Port() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.port
}

// Stop 停止当前后端（应用退出路径调用）。幂等。
func (m *BackendManager) Stop() {
	m.stopCurrent()
}

// stopCurrent 停止当前进程并清空端口；不触及 restartReq，仅停止。
func (m *BackendManager) stopCurrent() {
	m.mu.Lock()
	cmd := m.cmd
	m.cmd = nil
	m.port = 0
	m.mu.Unlock()
	m.stopCmd(cmd)
}

// stopCmd 优雅停止给定进程：先发信号，阻塞等待 stopGracePeriod，
// 超时再强杀整个进程树。这里必须是阻塞等待（带 timeout），
// 原先的 select+default 会立即走强杀分支，使宽限期形同虚设。
func (m *BackendManager) stopCmd(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	log.Printf("[backend] stopping PID %d", pid)

	ch := backendExitChan(cmd)
	signalGraceful(cmd)

	select {
	case <-ch:
		log.Printf("[backend] PID %d stopped gracefully", pid)
	case <-time.After(stopGracePeriod):
		log.Printf("[backend] PID %d did not exit within %s, force killing process tree", pid, stopGracePeriod)
		killProcessTree(cmd)
	}
}

// Restart 请求监督循环重启后端并返回新端口与 generation。
// 监督循环未运行时退化为串行 Stop + 等待端口释放 + Start。
func (m *BackendManager) Restart(ctx context.Context) (int, uint64, error) {
	if !m.supervised.Load() {
		m.mu.Lock()
		oldPort := m.port
		m.mu.Unlock()
		m.Stop()
		waitForPortRelease(oldPort, portReleaseBudget)
		return m.Start(ctx)
	}

	req := restartRequest{result: make(chan restartResult, 1)}
	select {
	case m.restartReq <- req:
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	}
	select {
	case res := <-req.result:
		return res.port, res.gen, res.err
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	}
}

// RunSupervised 在 ctx 生命周期内监督后端：启动、等待就绪、意外退出时指数退避重启。
// onReady 在每次后端就绪时被调用（参数是端口），用于把窗口指向后端。
//
// 所有 Start 都发生在本 goroutine；外部重启请求通过 restartReq 汇入此处串行处理。
func (m *BackendManager) RunSupervised(ctx context.Context, onReady func(port int)) {
	m.supervised.Store(true)
	defer m.supervised.Store(false)

	attempt := 0
	var pendingRestart *restartRequest
	for {
		if ctx.Err() != nil {
			if pendingRestart != nil && pendingRestart.result != nil {
				pendingRestart.result <- restartResult{err: ctx.Err()}
				pendingRestart = nil
			}
			return
		}

		port, gen, err := m.Start(ctx)
		if pendingRestart != nil {
			if pendingRestart.result != nil {
				pendingRestart.result <- restartResult{port: port, gen: gen, err: err}
			}
			pendingRestart = nil
		}
		if err != nil {
			log.Printf("[backend] start failed: %v; retrying in %s", err, restartDelay(attempt))
			if !sleepCtx(ctx, restartDelay(attempt)) {
				return
			}
			if attempt < maxRestartTries {
				attempt++
			}
			continue
		}

		if m.waitForBackendReady(ctx, port, gen) {
			attempt = 0
			log.Printf("[backend] backend ready, notifying UI on port %d", port)
			if onReady != nil {
				onReady(port)
			}
		} else if ctx.Err() == nil {
			log.Printf("[backend] backend did not become ready on port %d", port)
		}

		ch := backendExitChanFromGeneration(m, gen)
		if ch == nil {
			// 当前进程已被替换；正常路径下只有本循环的重启分支会造成，
			// 而该分支直接 continue，不会走到这里。防御性等待后重试。
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}

		select {
		case <-ctx.Done():
			m.Stop()
			return
		case req := <-m.restartReq:
			// 手动重启：在同一 goroutine 内串行停止，下一轮循环顶部统一 Start，
			// 杜绝与监督循环并发 Start 造成的双后端。
			m.stopCurrent()
			pendingRestart = &req
			continue
		case <-ch:
			// 进程意外退出，下面走退避重启。
		}

		if ctx.Err() != nil {
			return
		}
		d := restartDelay(attempt)
		log.Printf("[backend] backend exited; restarting in %s", d)
		if !sleepCtx(ctx, d) {
			return
		}
		if attempt < maxRestartTries {
			attempt++
		}
	}
}

// backendExitChanFromGeneration 根据 generation 找到当前 cmd 的退出通道。
func backendExitChanFromGeneration(m *BackendManager, gen uint64) <-chan struct{} {
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd == nil || m.generation.Load() != gen {
		return nil
	}
	return backendExitChan(cmd)
}

func restartDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 500 * time.Millisecond
	}
	d := time.Duration(1<<uint(min(attempt, 5))) * 500 * time.Millisecond
	if d > 15*time.Second {
		d = 15 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
