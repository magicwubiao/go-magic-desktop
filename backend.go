package main

import (
	"bufio"
	"context"
	"encoding/json"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// backend.go — 托管 go-magic 后端子进程。
//
// 设计对齐原 Tauri 外壳的核心语义，但用纯 Go 实现：
//   - 端口探测：优先 5000/5001/5002，否则 49152+ 随机高位端口
//   - 启动命令：<backend> server --port <port> --host <host>（默认 0.0.0.0，支持手机扫码接入）
//   - 健康检查：GET /api/health，2xx 且 status=="healthy" 视为就绪
//   - 持续读取 stdout/stderr，避免管道写满导致后端阻塞
//   - 优雅停止：关闭 stdin 管道通知后端退出（后端监视 stdin EOF），
//     超时再发信号/强杀整个进程树；外壳崩溃时管道随之关闭，后端自行退出
//   - Windows：CREATE_NO_WINDOW 隐藏控制台；Unix：独立进程组便于整树终止
//   - supervised 重启：后端意外退出时按指数退避自动拉起
//
// 生命周期所有权：只有 RunSupervised 所在的 goroutine 调用 Start。
// 手动重启（快捷键）通过 restartReq 通道把请求交给监督循环串行处理，
// 从源头杜绝"外部 Stop+Start"与"监督循环自动重启"并发导致的双后端竞态。

const (
	// 启动期高频轮询健康检查（后端通常 1s 内就绪），尽快把窗口导向后端；
	// 超过 healthPollFastWindow 仍未就绪则退回低频，避免长时间高频发请求。
	healthPollFastInterval = 50 * time.Millisecond
	healthPollSlowInterval = 250 * time.Millisecond
	healthPollFastWindow   = 2 * time.Second
	probeTimeout           = 150 * time.Millisecond
	portReleaseBudget      = 1500 * time.Millisecond
	ephemeralMin           = 49152
	ephemeralTries         = 16
	stopGracePeriod        = 3 * time.Second
	pipeDrainGrace         = 500 * time.Millisecond
	// readyConfirmDelay 是首次健康检查通过后的二次确认间隔：保持极短，
	// 既防范端口被其他服务抢占的短暂窗口，又不明显拖慢首次导航。
	readyConfirmDelay = 25 * time.Millisecond
	maxRestartTries   = 5
	maxBackendLine    = 64 * 1024

	// defaultBindHost 默认监听所有 IPv4 网卡：桌面端「手机扫码访问」依赖后端
	// 返回局域网地址（只绑回环时后端会返回空，面板显示“未找到可访问地址”）。
	// 首次初始化接口的风险由 GO_MAGIC_DESKTOP_SHELL 标记兜底：桌面托管时后端
	// 只允许回环地址调用 /api/auth/setup；只想本机访问可设
	// GO_MAGIC_BIND_HOST=127.0.0.1（兼容旧名 GOMAGIC_BIND_HOST）。
	defaultBindHost = "0.0.0.0"
	// exitOnStdinEOFEnv 告诉后端：stdin 读到 EOF 时优雅退出（由外壳关闭管道触发）。
	exitOnStdinEOFEnv = "GOMAGIC_EXIT_ON_STDIN_EOF"
	// desktopShellEnv 告诉后端：由桌面外壳托管（用于收紧首次初始化接口）。
	desktopShellEnv = "GO_MAGIC_DESKTOP_SHELL"
)

// healthTimeout 是单次启动等待就绪的上限；声明为 var 便于测试缩短。
var healthTimeout = 60 * time.Second

var (
	errBackendNotFound      = errors.New("go-magic backend binary not found")
	errNoPort               = errors.New("no available port for backend")
	errSupervisorNotRunning = errors.New("backend supervisor is not running")
	// errRestartSuperseded 表示手动重启请求被更晚的重启请求取代：
	// 属于正常交错而非失败，调用方不应向用户弹“重启失败”。
	errRestartSuperseded = errors.New("backend restart superseded")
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
	exitCh     chan struct{} // 当前 cmd 的退出通道，由 cmd.Wait 关闭；随进程替换
	port       int
	lastPort   int // 最近一次启动使用的端口；stopCurrent 后仍保留，用于端口复用等待
	generation atomic.Uint64
	stderrTail []string
	tailMu     sync.Mutex
	// knownPorts 记录本管理器曾启动过后端的端口：随机端口每次启动可能不同，
	// 重启窗口期内页面仍指向旧端口，导航白名单需要认可这些历史端口。
	knownPorts map[int]struct{}

	// backendPath 可在构造时指定；为空时自动查找。
	backendPath string
	// resourceDir 用于定位后端。
	resourceDir string
	// workDir 是后端子进程的工作目录（可写的用户数据目录）；为空则继承当前进程。
	workDir string
	// bindHost 是传给后端的监听地址。
	bindHost string
	// stdin 是后端子进程标准输入的写端：关闭即通知后端优雅退出；
	// 外壳异常退出时 OS 也会关闭它，后端据此自行退出。
	stdin io.WriteCloser

	// restartReq 由外部（快捷键）发送重启请求，仅由监督循环消费。
	restartReq chan restartRequest
	// supervised 标记监督循环是否在运行；未运行时 Restart 退化为串行 Stop+Start。
	supervised atomic.Bool
	// done 在监督循环退出后关闭，退出流程据此等待后端清理完成。
	done     chan struct{}
	doneOnce sync.Once
	// onFailure 在连续启动失败达到阈值时回调一次（由监督循环串行调用）。
	onFailure func(error)
}

// NewBackendManager 创建一个后端管理器。
func NewBackendManager(backendPath, resourceDir string) *BackendManager {
	return &BackendManager{
		backendPath: backendPath,
		resourceDir: resourceDir,
		bindHost:    resolveBindHost(),
		restartReq:  make(chan restartRequest),
		done:        make(chan struct{}),
	}
}

// envFirst 返回第一个非空环境变量的值。新变量统一使用 GO_MAGIC_ 前缀，
// 旧 GOMAGIC_ 名称作为兼容别名保留。
func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// resolveBindHost 返回后端监听地址：GO_MAGIC_BIND_HOST（兼容 GOMAGIC_BIND_HOST）
// 覆盖，默认监听所有网卡以支持局域网扫码接入。
// 仅接受回环/通配地址：窗口导航与健康检查固定使用 127.0.0.1，指定某个具体
// 局域网 IP 会让后端只监听该 IP 而导致健康检查永远失败，因此拒绝并回退默认值。
func resolveBindHost() string {
	h := envFirst("GO_MAGIC_BIND_HOST", "GOMAGIC_BIND_HOST")
	if h == "" {
		return defaultBindHost
	}
	switch strings.ToLower(h) {
	case "127.0.0.1", "0.0.0.0":
		return strings.ToLower(h)
	case "localhost":
		// 归一化为 127.0.0.1：窗口导航与健康检查固定走 127.0.0.1，
		// 而 localhost 可能被解析到 ::1，后端只绑该地址时健康检查永远失败。
		return "127.0.0.1"
	}
	log.Printf("[backend] ignoring unsupported bind host %q; using %s", h, defaultBindHost)
	return defaultBindHost
}

// SetWorkDir 设置后端子进程的工作目录。
func (m *BackendManager) SetWorkDir(dir string) {
	m.mu.Lock()
	m.workDir = dir
	m.mu.Unlock()
}

// Done 返回监督循环退出时关闭的通道。
func (m *BackendManager) Done() <-chan struct{} { return m.done }

// Supervised 报告监督循环当前是否在运行。
func (m *BackendManager) Supervised() bool { return m.supervised.Load() }

// SetFailureNotifier 设置连续启动失败达到上限时的通知回调。
func (m *BackendManager) SetFailureNotifier(fn func(error)) {
	m.mu.Lock()
	m.onFailure = fn
	m.mu.Unlock()
}

func (m *BackendManager) notifyFailure(err error) {
	m.mu.Lock()
	fn := m.onFailure
	m.mu.Unlock()
	if fn != nil && err != nil {
		fn(err)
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
// 显式路径 -> mygo 资源目录下的 backend/（打包后）-> mygo 资源目录根（开发期）
// -> 可执行文件同目录的 backend/ -> 同目录 -> 同目录/resources。
// 不再回退 PATH，也不检查可执行文件的上级目录：打包安装目录的上级目录
// （如 %LOCALAPPDATA%\Programs）通常用户可写，缺失内置后端时不应执行
// 那里被放置的二进制。
//
// resourceDir 来自 mygo.App.Path(mygo.PathResources)：
//   - 打包后 macOS 为 <App>.app/Contents/Resources，Windows/Linux 为安装目录，
//     后端位于其下 backend/go-magic(.exe)；
//   - go run / go test 下为项目 resources/ 目录，当前平台后端直接放在其根目录
//     （脚本生成的开发期产物，不随安装包分发）。
//
// 必须优先于 exe 相对路径，否则 macOS app bundle 中找不到后端。
func findBackendPath(explicit, resourceDir string) (string, error) {
	name := backendBinaryName()

	candidates := []string{}
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	if resourceDir != "" {
		candidates = append(candidates,
			filepath.Join(resourceDir, "backend", name),
			filepath.Join(resourceDir, name),
			filepath.Join(resourceDir, "resources", name),
		)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "backend", name),
			filepath.Join(dir, name),
			filepath.Join(dir, "resources", name),
		)
	}

	var notExecutable string
	for _, c := range candidates {
		info, err := os.Stat(c)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			notExecutable = c
			continue
		}
		abs, _ := filepath.Abs(c)
		return abs, nil
	}
	if notExecutable != "" {
		return "", fmt.Errorf("%w: %s is not executable", errBackendNotFound, notExecutable)
	}
	return "", errBackendNotFound
}

// isPortAvailable 判断 bindHost 上的端口是否可绑定且无监听者。
func isPortAvailable(bindHost string, port int) bool {
	if bindHost == "" {
		bindHost = defaultBindHost
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(bindHost, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()

	// Windows 上重复绑定欺骗可能让 AF_INET6 监听者漏过 AF_INET 探测，补一次。
	// 只有端口确实被占用才判为不可用：禁用 IPv6 的机器上 bind [::] 必然失败，
	// 若把这类错误当成占用，所有端口都会被判不可用、后端永远起不来。
	if runtime.GOOS == "windows" && bindHost == "0.0.0.0" {
		ln6, err := net.Listen("tcp", fmt.Sprintf("[::]:%d", port))
		if err == nil {
			_ = ln6.Close()
		} else if isAddrInUse(err) {
			return false
		}
	}

	// Windows 允许在通配地址已监听时再绑定具体地址（反之亦然），绑定成功
	// 不代表没有监听者，再用一次回环连接确认。超时/拒绝视为无监听（空闲端口
	// 在防火墙下也可能超时，不能把超时当占用）。
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), probeTimeout)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return true
}

// pickAvailablePort 在随机高位端口里找一个可用端口；ctx 取消时尽快返回。
// 不再优先固定端口（5000 等）：固定端口容易与其他服务（如 macOS AirPlay）
// 冲突，也让本机其他进程更容易猜到后端端口。
func pickAvailablePort(ctx context.Context, bindHost string) (int, error) {
	r := rand.New(rand.NewSource(time.Now().UnixNano() ^ int64(os.Getpid())))
	span := 65535 - ephemeralMin + 1
	for i := 0; i < ephemeralTries; i++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		p := ephemeralMin + r.Intn(span)
		if isPortAvailable(bindHost, p) {
			return p, nil
		}
	}
	return 0, errNoPort
}

// waitForPortRelease 等待端口在 budget 内重新可绑定。
func waitForPortRelease(bindHost string, port int, budget time.Duration) {
	if port == 0 {
		return
	}
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if isPortAvailable(bindHost, port) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("[backend] port %d still busy after %s; spawning anyway", port, budget)
}

// checkBackendHealth 探测 GET /api/health：2xx 且 JSON 中 status=="healthy" 才算就绪。
// 不用 /health：后端没有该路由，会落到 SPA 回退返回 index.html 200，既测不出真实健康状态，
// 也容易与本机其他服务的 200 响应混淆。
func checkBackendHealth(port int) bool {
	url := fmt.Sprintf("http://127.0.0.1:%d/api/health", port)
	resp, err := healthHTTPClient.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload); err != nil {
		return false
	}
	return payload.Status == "healthy"
}

// waitForBackendReady 阻塞等待后端就绪。generation 用于识别等待期间后端是否被替换。
// 返回 (true, nil) 表示就绪；若等待期间收到手动重启请求，返回 (false, &req)，
// 由监督循环停止当前启动中的进程并优先处理该请求。
func (m *BackendManager) waitForBackendReady(ctx context.Context, port int, gen uint64, restartReq <-chan restartRequest) (bool, *restartRequest) {
	start := time.Now()
	lastLog := start
	pollInterval := func(elapsed time.Duration) time.Duration {
		if elapsed < healthPollFastWindow {
			return healthPollFastInterval
		}
		return healthPollSlowInterval
	}
	timer := time.NewTimer(pollInterval(0))
	defer timer.Stop()

	for {
		if ctx.Err() != nil {
			return false, nil
		}
		// 等待期间后端被替换 -> 交给新的等待流程处理。
		if gen != 0 && m.generation.Load() != gen {
			return false, nil
		}
		if m.processExited() {
			return false, nil
		}
		if checkBackendHealth(port) {
			if m.processExited() {
				return false, nil
			}
			// 端口探测与子进程绑定之间存在窗口，另一个服务可能先占端口并
			// 响应健康检查；短暂等待后再确认子进程仍存活且健康。
			select {
			case <-ctx.Done():
				return false, nil
			case <-time.After(readyConfirmDelay):
			}
			if m.processExited() || !checkBackendHealth(port) {
				return false, nil
			}
			log.Printf("[backend] ready on port %d after %s", port, time.Since(start).Round(time.Millisecond))
			return true, nil
		}
		if time.Since(start) >= healthTimeout {
			log.Printf("[backend] port %d did not become healthy within %s", port, healthTimeout)
			return false, nil
		}
		if time.Since(lastLog) >= 5*time.Second {
			lastLog = time.Now()
			log.Printf("[backend] still starting on port %d (%ds elapsed)", port, int(time.Since(start).Seconds()))
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-timer.C:
			timer.Reset(pollInterval(time.Since(start)))
		case req := <-restartReq:
			return false, &req
		}
	}
}

// processExited 报告当前子进程是否已退出。
func (m *BackendManager) processExited() bool {
	m.mu.Lock()
	cmd, ch := m.cmd, m.exitCh
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil || ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// exitChanForGeneration 返回当前进程（若仍是 gen 代）的退出通道。
func (m *BackendManager) exitChanForGeneration(gen uint64) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd == nil || m.exitCh == nil || m.generation.Load() != gen {
		return nil
	}
	return m.exitCh
}

// Start 启动后端（不等待就绪）。返回端口与 generation。
// 仅应由监督循环调用；ctx 取消时在探测/启动前返回 ctx.Err()，避免退出过程中再拉起新进程。
func (m *BackendManager) Start(ctx context.Context) (int, uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	// 防御性检查：同一时刻只允许存在一个由本管理器托管的进程，避免旧进程失管。
	m.mu.Lock()
	alreadyRunning := m.cmd != nil
	m.mu.Unlock()
	if alreadyRunning {
		return 0, 0, errors.New("backend is already running")
	}
	path, err := findBackendPath(m.backendPath, m.resourceDir)
	if err != nil {
		return 0, 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}

	port, err := pickAvailablePort(ctx, m.bindHost)
	if err != nil {
		return 0, 0, err
	}

	// 新端口恰好复用上一次的端口时，先等旧进程完全释放再启动替身。
	// 使用 lastPort 而非 port：stopCurrent 会把 port 清零，但旧进程刚用过的端口不变。
	m.mu.Lock()
	prevPort := m.lastPort
	m.mu.Unlock()
	if prevPort != 0 && prevPort == port {
		waitForPortRelease(m.bindHost, port, portReleaseBudget)
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}

	cmd := exec.Command(path, "server", "--port", fmt.Sprintf("%d", port), "--host", m.bindHost)
	cmd.Env = append(os.Environ(), exitOnStdinEOFEnv+"=1", desktopShellEnv+"=1")
	m.mu.Lock()
	workDir := m.workDir
	m.mu.Unlock()
	if workDir != "" {
		cmd.Dir = workDir
	}
	if runtime.GOOS == "windows" {
		// CREATE_NO_WINDOW：不闪控制台窗口。
		cmd.SysProcAttr = windowsSysProcAttr()
	} else {
		// 独立进程组，便于整树终止。
		setUnixProcessGroup(cmd)
	}

	// 自建管道而不是 StdoutPipe/StderrPipe：后者要求读取完成前不能调用
	// cmd.Wait，而 Wait 又需要与读取并行（后端派生的孙进程可能继承管道，
	// 阻塞读取直到孙进程退出）。自建管道由本侧关闭写端，Wait 只等待子进程。
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return 0, 0, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return 0, 0, err
	}
	// 保持 stdin 写端打开：关闭它即通知后端优雅退出；外壳崩溃时 OS 也会关闭，
	// 后端读到 EOF 后自行退出，避免 Unix 上留下孤儿后端。
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return 0, 0, err
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	closeAll := func() {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		_ = stdin.Close()
	}

	m.clearStderrTail()

	if err := ctx.Err(); err != nil {
		closeAll()
		return 0, 0, err
	}
	if err := cmd.Start(); err != nil {
		closeAll()
		return 0, 0, fmt.Errorf("spawn backend %s: %w", path, err)
	}
	// 父进程只保留读端，关闭写端副本，子进程退出后读取才能收到 EOF。
	_ = stdoutW.Close()
	_ = stderrW.Close()

	exitCh := make(chan struct{})
	gen := m.generation.Add(1)
	m.mu.Lock()
	m.cmd = cmd
	m.exitCh = exitCh
	m.stdin = stdin
	m.port = port
	m.lastPort = port
	if m.knownPorts == nil {
		m.knownPorts = make(map[int]struct{})
	}
	m.knownPorts[port] = struct{}{}
	m.mu.Unlock()

	log.Printf("[backend] spawned PID %d on port %d (%s, host=%s)", cmd.Process.Pid, port, path, m.bindHost)

	// 加入 kill-on-close Job（Windows）：即使外壳被强杀也不会留下孤儿后端。
	attachJobObject(cmd.Process.Pid)

	// 持续读取管道，避免管道缓冲写满阻塞后端；同时把日志落到文件并保留 tail。
	drained := make(chan struct{})
	go func() {
		m.drainPipes(stdoutR, stderrR)
		close(drained)
	}()

	// 监视进程退出：仅负责关闭退出通道，重启决策统一由监督循环负责。
	go func(c *exec.Cmd, g uint64, ch chan struct{}) {
		err := c.Wait()
		close(ch)
		if err != nil {
			log.Printf("[backend] process generation %d (pid %d) exited: %v", g, c.Process.Pid, err)
		} else {
			log.Printf("[backend] process generation %d (pid %d) exited", g, c.Process.Pid)
		}
		// 给读取端一点时间排空退出前的最后输出；若孙进程继承了管道导致
		// 读取不结束，关闭读端强制解除阻塞（close 会让读取返回 ErrClosed）。
		select {
		case <-drained:
		case <-time.After(pipeDrainGrace):
			_ = stdoutR.Close()
			_ = stderrR.Close()
			<-drained
		}
		_ = stdoutR.Close()
		_ = stderrR.Close()
	}(cmd, gen, exitCh)

	return port, gen, nil
}

// drainPipes 持续读取两个管道直到 EOF。
func (m *BackendManager) drainPipes(stdout, stderr io.Reader) {
	var wg sync.WaitGroup
	consume := func(r io.Reader, prefix string) {
		defer wg.Done()
		m.consumePipe(r, prefix)
	}
	wg.Add(2)
	go consume(stdout, "stdout")
	go consume(stderr, "stderr")
	wg.Wait()
}

// consumePipe 逐行读取管道并记录日志。
// 使用 bufio.Reader.ReadSlice 而不是 bufio.Scanner：超长行不会中断读取
// （Scanner 遇 ErrTooLong 会永久停止，导致管道写满、后端阻塞），
// 超过 maxBackendLine 的行只保留前缀并标记截断，其余内容继续丢弃排水。
func (m *BackendManager) consumePipe(r io.Reader, prefix string) {
	br := bufio.NewReaderSize(r, 32*1024)
	buf := make([]byte, 0, 4096)
	truncated := false

	flush := func() {
		line := strings.TrimRight(string(buf), "\r\n")
		if truncated {
			line += " …(truncated)"
		}
		log.Printf("[backend:%s] %s", prefix, line)
		if prefix == "stderr" {
			m.rememberStderrLine(line)
		}
		buf = buf[:0]
		truncated = false
	}

	for {
		frag, err := br.ReadSlice('\n')
		if len(frag) > 0 {
			if remaining := maxBackendLine - len(buf); remaining > 0 {
				if len(frag) > remaining {
					buf = append(buf, frag[:remaining]...)
					truncated = true
				} else {
					buf = append(buf, frag...)
				}
			} else {
				truncated = true
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if len(buf) > 0 || truncated {
			flush()
		}
		if err != nil {
			if err != io.EOF && !errors.Is(err, os.ErrClosed) {
				log.Printf("[backend:%s] pipe read error: %v", prefix, err)
			}
			return
		}
	}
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

// OwnsPort 报告 port 是否为本管理器启动过后端的端口。
// 用于导航白名单：后端停止/重启期间 Port() 为 0 或已变更，但页面仍可能
// 指向本次运行中用过的旧端口，这些地址仍应留在窗口内而不是交给系统浏览器。
func (m *BackendManager) OwnsPort(port int) bool {
	if port <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.knownPorts[port]
	return ok
}

// Stop 停止当前后端（应用退出路径调用）。幂等。
func (m *BackendManager) Stop() {
	m.stopCurrent()
}

// stopCurrent 停止当前进程并清空端口；不触及 restartReq，仅停止。
func (m *BackendManager) stopCurrent() {
	m.mu.Lock()
	cmd := m.cmd
	ch := m.exitCh
	stdin := m.stdin
	m.cmd = nil
	m.exitCh = nil
	m.stdin = nil
	m.port = 0
	m.mu.Unlock()
	m.stopCmd(cmd, ch, stdin)
}

// stopCmd 停止给定进程：先关闭 stdin 通知后端优雅退出并等待退出通道；
// 超时再发信号/强杀整个进程树，并短暂等待其被回收。
func (m *BackendManager) stopCmd(cmd *exec.Cmd, exited <-chan struct{}, stdin io.Closer) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	if exited == nil {
		exited = make(chan struct{})
	}
	pid := cmd.Process.Pid
	log.Printf("[backend] stopping PID %d", pid)

	select {
	case <-exited:
		log.Printf("[backend] PID %d stopped gracefully", pid)
		return
	case <-time.After(stopGracePeriod):
	}
	log.Printf("[backend] PID %d did not exit within %s after stdin close, terminating", pid, stopGracePeriod)
	signalGraceful(cmd)

	select {
	case <-exited:
		log.Printf("[backend] PID %d stopped", pid)
	case <-time.After(time.Second):
		log.Printf("[backend] PID %d still alive, force killing process tree", pid)
		killProcessTree(cmd)
		select {
		case <-exited:
		case <-time.After(time.Second):
			log.Printf("[backend] PID %d still not reaped after force kill", pid)
		}
	}
}

// Restart 请求监督循环重启后端并返回新端口与 generation（就绪后返回）。
// 必须由监督循环处理：未运行时直接报错，不再退化为 Stop+Start，
// 否则会与监督循环启动时的 Start 并发，导致两个后端进程同时存在。
func (m *BackendManager) Restart(ctx context.Context) (int, uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if !m.supervised.Load() {
		return 0, 0, errSupervisorNotRunning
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

// StartSupervised 同步标记监督循环已启动，再异步运行它。
// 调用方应在注册任何会触发 Restart 的入口（快捷键等）之前调用，
// 保证 Restart 不会观察到 supervised=false。
func (m *BackendManager) StartSupervised(ctx context.Context, onReady func(port int)) bool {
	if !m.supervised.CompareAndSwap(false, true) {
		log.Printf("[backend] supervisor already running")
		return false
	}
	go m.runSupervised(ctx, onReady)
	return true
}

// RunSupervised 在 ctx 生命周期内监督后端：启动、等待就绪、意外退出时指数退避重启。
// onReady 在每次后端就绪时被调用（参数是端口），用于把窗口指向后端。
//
// 所有 Start 都发生在本 goroutine；外部重启请求通过 restartReq 汇入此处串行处理。
func (m *BackendManager) RunSupervised(ctx context.Context, onReady func(port int)) {
	if !m.supervised.CompareAndSwap(false, true) {
		log.Printf("[backend] RunSupervised already running")
		return
	}
	m.runSupervised(ctx, onReady)
}

func (m *BackendManager) runSupervised(ctx context.Context, onReady func(port int)) {
	defer func() {
		m.supervised.Store(false)
		m.doneOnce.Do(func() { close(m.done) })
	}()

	failStreak := 0   // 当前连续失败次数（就绪后清零），决定退避时长
	notified := false // 本轮连续失败是否已通知用户
	var pending *restartRequest

	reply := func(pr *restartRequest, res restartResult) {
		if pr != nil && pr.result != nil {
			select {
			case pr.result <- res:
			default:
			}
		}
	}

	// backoff 记录一次失败、达阈值时通知一次，并等待退避时间。
	// 返回 false 表示 ctx 已取消，调用方应清理后退出；
	// 若等待期间收到手动重启请求，则立即结束等待并通过 req 返回，
	// 由调用方继续下一轮 Start 并回复该请求（避免快捷键在退避期静默等待）。
	backoff := func(phase string, cause error) (ok bool, req *restartRequest) {
		delay := restartDelay(failStreak)
		if failStreak < maxRestartTries {
			failStreak++
		}
		if cause != nil {
			log.Printf("[backend] %s: %v; retrying in %s", phase, cause, delay)
		} else {
			log.Printf("[backend] %s; retrying in %s", phase, delay)
		}
		if failStreak >= maxRestartTries && !notified {
			notified = true
			m.notifyFailure(cause)
		}
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false, nil
		case <-t.C:
			return true, nil
		case r := <-m.restartReq:
			log.Printf("[backend] manual restart requested during %s backoff", phase)
			return true, &r
		}
	}

	stopAndExit := func(pr *restartRequest, cause error) {
		m.Stop()
		reply(pr, restartResult{err: cause})
	}

	for {
		if err := ctx.Err(); err != nil {
			stopAndExit(pending, err)
			pending = nil
			return
		}

		port, gen, err := m.Start(ctx)
		if err != nil {
			reply(pending, restartResult{err: err})
			pending = nil
			// 内置后端缺失/不可执行是永久性错误：立即提示用户，不等待连续
			// 失败达到阈值（仍会继续后台重试，便于用户修复安装后自动恢复）。
			if errors.Is(err, errBackendNotFound) && !notified {
				notified = true
				m.notifyFailure(err)
			}
			ok, req := backoff("start failed", err)
			if !ok {
				stopAndExit(nil, ctx.Err())
				return
			}
			if req != nil {
				pending = req
			}
			continue
		}

		ready, reqDuringStart := m.waitForBackendReady(ctx, port, gen, m.restartReq)
		if reqDuringStart != nil {
			// 启动尚未就绪时收到手动重启：放弃本次启动，改由新请求驱动。
			reply(pending, restartResult{err: errRestartSuperseded})
			m.stopCurrent()
			pending = reqDuringStart
			continue
		}

		if !ready {
			cause := fmt.Errorf("backend did not become ready on port %d within %s", port, healthTimeout)
			if m.processExited() {
				cause = fmt.Errorf("backend exited before becoming ready on port %d", port)
			}
			// 关键：进程可能还活着但 /health 一直失败，必须主动停止，不能等它自己退出。
			m.stopCurrent()
			reply(pending, restartResult{err: cause})
			pending = nil
			if err := ctx.Err(); err != nil {
				stopAndExit(nil, err)
				return
			}
			ok, req := backoff("backend not ready", cause)
			if !ok {
				stopAndExit(nil, ctx.Err())
				return
			}
			if req != nil {
				pending = req
			}
			continue
		}

		failStreak = 0
		notified = false
		log.Printf("[backend] backend ready, notifying UI on port %d", port)
		if onReady != nil {
			onReady(port)
		}
		reply(pending, restartResult{port: port, gen: gen})
		pending = nil

		ch := m.exitChanForGeneration(gen)
		if ch == nil {
			// 当前进程已被替换（正常路径不会发生）；防御性重试。
			if !sleepCtx(ctx, time.Second) {
				stopAndExit(nil, ctx.Err())
				return
			}
			continue
		}

		select {
		case <-ctx.Done():
			stopAndExit(pending, ctx.Err())
			return
		case req := <-m.restartReq:
			// 手动重启：在同一 goroutine 内串行停止，下一轮循环顶部统一 Start，
			// 杜绝与监督循环并发 Start 造成的双后端。
			m.stopCurrent()
			pending = &req
			continue
		case <-ch:
			// 进程意外退出，下面走退避重启。
		}

		if ctx.Err() != nil {
			stopAndExit(nil, ctx.Err())
			return
		}
		ok, req := backoff("backend exited", errors.New("backend exited unexpectedly"))
		if !ok {
			stopAndExit(nil, ctx.Err())
			return
		}
		if req != nil {
			pending = req
		}
	}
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
