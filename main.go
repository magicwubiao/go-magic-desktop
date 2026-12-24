package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

// Go Magic Desktop —— 用 mygo 实现的桌面外壳。
//
// 它把 go-magic 后端作为子进程托管，用一个系统 WebView 窗口渲染其 Web 界面：
//   - 启动即显示窗口（内嵌 splash），后端在后台启动并做健康检查
//   - 后端就绪后窗口导航到 http://127.0.0.1:<port>
//   - 外部链接交给系统浏览器，本地链接留在窗口内
//   - 窗口位置/大小/最大化状态由 mygo 内置的 StateKey 持久化
//   - 单实例：再次启动时激活已有窗口；关闭窗口隐藏到托盘，后端继续运行
//   - 全局快捷键：置顶、刷新、重启后端、关于、日志/数据目录、文档、退出
//   - 后端意外退出时指数退避自动重启

const (
	docsURL     = "https://magictech.cc/docs.html"
	releasesURL = "https://github.com/magicwubiao/go-magic-desktop/releases"
)

var (
	appVersion    = "dev" // 由构建脚本 -ldflags 注入
	gitCommit     = "unknown"
	buildTime     = "unknown"
	backendCommit = "unknown" // go-magic 后端源码提交，构建脚本注入

	// 托盘专用图标：透明底 + 黑色图形，32x32（mygo 建议尺寸；直接嵌入 512px
	// 应用图标会被系统缩放得模糊/变形）。配合 IconIsTemplate 在深色任务栏自动反白。
	//go:embed resources/tray.png
	trayIconPNG []byte

	shortcutFailMu sync.Mutex
	shortcutFailed []string
)

func main() {
	// 应用元数据：先设置名称，保证 mygo.PathLogs 等路径基于最终应用名。
	mygo.App.SetName("Go Magic")
	mygo.App.SetVersion(appVersion)
	// 声明应用支持的语言：英文优先兜底，其次简体/繁体中文。
	// mygo 的 App.Locale 会按系统语言从这些语言里选出最匹配的一项。
	mygo.App.SetLanguages("en", "zh-Hans", "zh-Hant")

	// 单实例：第二次启动不再起第二个外壳和后端（二者会争用同一数据目录、
	// 全局快捷键和日志文件），而是把命令行交给已运行的实例后立即退出。
	// 放在 initLogging 之前：第二个实例不应打开或轮转共享日志文件。
	// 锁持有到进程退出，所以更新/重启（Relaunch）的新实例会等旧实例清理完再接管。
	if !mygo.App.RequestSingleInstanceLock() {
		log.Printf("[app] another instance is already running; handed over and exiting")
		return
	}

	// 日志同时写文件与 stderr；文件位于 mygo.PathLogs。
	initLogging()
	defer closeLogging()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resourceDir := resolveResourceDir()
	backendMgr := NewBackendManager("", resourceDir)
	// 后端工作目录统一设为可写的应用数据目录：不放进只读安装目录/签名 bundle，
	// 也不随启动方式（资源管理器、运行对话框）漂移。先确保目录存在，
	// 否则 cmd.Dir 指向不存在的路径会让后端启动直接失败。
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("[app] cannot create user data dir %s: %v", dir, err)
		} else {
			backendMgr.SetWorkDir(dir)
		}
	}

	// 全局可访问的 UI 与后端就绪状态（mygo 的窗口方法可从任意 goroutine 调用）。
	// 后端与 UI 初始化并行：onReady 可能先于窗口创建到达，此时记录 readyPort，
	// 由创建窗口的一方直接导航（或直接用后端地址建窗）。
	var (
		mu         sync.Mutex
		mainWindow *mygo.Window
		readyPort  int    // 后端当前就绪端口；0 表示尚未就绪
		failMsg    string // 最近一次连续启动失败原因，供 splash 展示
	)
	getWindow := func() *mygo.Window {
		mu.Lock()
		defer mu.Unlock()
		return mainWindow
	}

	backendMgr.SetFailureNotifier(func(err error) {
		mu.Lock()
		failMsg = err.Error()
		w := mainWindow
		mu.Unlock()
		// 窗口尚未创建时先记下错误，窗口创建后再显示在 splash 上。
		if w != nil {
			showSplashError(w, err.Error())
		}
		showMessage(tr("app.backendStartFailed"), formatBackendFailure(backendMgr, err))
	})

	// 再次双击桌面图标（或命令行再启动）时，把已有主窗口带到前台，而不是新起实例。
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		log.Printf("[app] second instance launched (args=%v); activating main window", args)
		activateMainWindow(getWindow)
	})

	// macOS 点击 Dock 图标且没有可见窗口时，把隐藏的主窗口带回来。
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			activateMainWindow(getWindow)
		}
	})

	// 把窗口导航到后端界面；后端重启后保留当前所在路径（path+query+hash）。
	navigateToBackend := func(port int) {
		w := getWindow()
		if w == nil || w.IsDestroyed() {
			return
		}
		target := fmt.Sprintf("http://127.0.0.1:%d%s", port, currentBackendPath(w))
		log.Printf("[ui] navigating to %s", target)
		_ = w.Page().LoadURL(target)
	}

	// 后端就绪回调：记录就绪端口并通知 UI；窗口尚未创建时仅记录，由 WhenReady
	// 建窗时读取 readyPort 处理（直接以该地址建窗或立即导航）。窗口已销毁则忽略。
	// 导航投递到独立 goroutine：mygo 的窗口调用会同步等待主线程，
	// 若监督循环直接调用，主线程正在 OnBeforeQuit 等监督循环结束时会造成互相等待。
	onReady := func(port int) {
		mu.Lock()
		readyPort = port
		w := mainWindow
		mu.Unlock()
		if w == nil || w.IsDestroyed() {
			return
		}
		go navigateToBackend(port)
	}

	// quitting 标记真正的退出流程已开始：此时窗口关闭不能再被拦截为“隐藏到托盘”。
	var quitting atomic.Bool

	// 退出时优雅停止后端，并等待监督循环完成清理。
	// 正常退出只取消 ctx 并等待监督循环自己停止子进程（保持“只有监督循环
	// 启停子进程”的所有权约束）；超时后才直接 Stop 兜底。
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		quitting.Store(true)
		log.Printf("[app] quitting, stopping backend")
		cancel()
		if backendMgr.Supervised() {
			select {
			case <-backendMgr.Done():
			case <-time.After(stopGracePeriod + 3*time.Second):
				log.Printf("[app] backend supervisor did not stop in time; stopping directly")
			}
		}
		// 监督循环已退出时是幂等空操作；超时未退出时直接停止当前子进程。
		backendMgr.Stop()
	})

	mygo.App.WhenReady(func() {
		log.Printf("[app] ui language=%s", uiLanguage())

		// 创建主窗口，优先于托盘等其余初始化，让首帧尽早显示。
		// 后端已在应用初始化期间并行启动：若此时已就绪，直接用后端地址建窗，
		// 省掉“先加载 splash 再跳转”的一次页面切换；否则先显示内嵌 splash。
		mu.Lock()
		initialPort := readyPort
		pendingFail := failMsg
		mu.Unlock()
		initialURL := splashURL()
		if initialPort > 0 {
			initialURL = fmt.Sprintf("http://127.0.0.1:%d/", initialPort)
		}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "Go Magic",
			URL:             initialURL,
			Width:           1024,
			Height:          800,
			MinWidth:        800,
			MinHeight:       600,
			BackgroundColor: "#ffffff",
			StateKey:        "main", // mygo 内置窗口状态持久化
		})
		mu.Lock()
		mainWindow = win
		// 读取 initialPort 之后、登记窗口之前后端可能刚好就绪或已重启换端口：
		// 期间 onReady 还没看到窗口，这里补一次导航到最新就绪端口。
		navPort := 0
		if readyPort > 0 && readyPort != initialPort {
			navPort = readyPort
		}
		mu.Unlock()
		if initialPort == 0 && pendingFail != "" {
			showSplashError(win, pendingFail)
		}
		if navPort > 0 {
			go navigateToBackend(navPort)
		}

		// 修正 mygo 窗口类 IconSm 沿用 32px 大图标导致任务管理器进程列表图标
		// 被非等比拉伸的问题（详见 windowicon_windows.go）。读取 exe 图标资源
		// 放到后台，不阻塞首帧显示。
		go applyWindowIcons(win.NativeHandle())

		// 托盘状态：OnClose 需要据此判断关闭是隐藏还是退出；托盘本身在窗口创建
		// 之后才建，避免托盘初始化延迟首帧。
		var trayReady atomic.Bool

		// 关闭窗口：有托盘时隐藏窗口保留后端运行；显式退出（托盘/快捷键/系统）照常关闭。
		win.OnClose(func(e *mygo.CloseEvent) {
			if quitting.Load() || !trayReady.Load() {
				return
			}
			e.PreventDefault()
			win.Hide()
			log.Printf("[ui] window hidden to tray; backend keeps running")
		})

		// 导航拦截：本地后端链接留在窗口内，其他链接用系统浏览器打开。
		win.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if isInternalURLForPorts(e.URL, backendMgr.Port(), backendMgr.OwnsPort) {
				return
			}
			// 非内部导航一律拦截；仅白名单外部协议交给系统处理，
			// 避免 file:/ms-msdt:/自定义 scheme 落入 WebView 或系统协议处理器。
			e.PreventDefault()
			if isSafeExternalURL(e.URL) {
				go openExternal(e.URL)
			} else {
				log.Printf("[ui] blocked navigation to %q", e.URL)
			}
		})

		// target=_blank / window.open：站内链接在主窗口内打开（不新开应用窗口，
		// 也不交给系统浏览器——系统浏览器里没有 WebView 的会话，且会暴露
		// 127.0.0.1 后端地址）；仅安全外部链接交给系统浏览器。
		win.Page().SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
			target := req.URL
			// 相对地址的 window.open 先解析到当前后端地址，便于在主窗口加载。
			if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
				if p := backendMgr.Port(); p > 0 {
					target = fmt.Sprintf("http://127.0.0.1:%d%s", p, target)
				}
			}
			if isInternalURLForPorts(target, backendMgr.Port(), backendMgr.OwnsPort) {
				go func(t string) {
					if w := getWindow(); w != nil && !w.IsDestroyed() {
						if err := w.Page().LoadURL(t); err != nil {
							log.Printf("[ui] load popup target %q: %v", t, err)
						}
					}
				}(target)
				return nil
			}
			if isSafeExternalURL(req.URL) {
				go openExternal(req.URL)
			} else if req.URL != "" {
				log.Printf("[ui] blocked popup to %q", req.URL)
			}
			return nil
		})

		// 托盘：关闭窗口时隐藏而不是退出，后端与进行中的任务继续运行。
		// 托盘创建失败则退化为关闭即退出，避免窗口藏起来无法恢复。
		if tray, err := mygo.NewTray(mygo.TrayOptions{
			ID:             "main",
			Icon:           trayIconPNG,
			IconIsTemplate: true,
			ToolTip:        "Go Magic",
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: tr("tray.show"), Click: func(*mygo.MenuItem, *mygo.Window) {
					activateMainWindow(getWindow)
				}},
				mygo.Separator(),
				{Label: tr("tray.quit"), Click: func(*mygo.MenuItem, *mygo.Window) {
					mygo.App.Quit()
				}},
			}),
		}); err != nil {
			log.Printf("[tray] create failed, closing window will quit: %v", err)
		} else {
			trayReady.Store(true)
			// 左键单击托盘图标恢复/置前主窗口（右键仍弹出菜单）。
			tray.OnClick(func() {
				log.Printf("[tray] clicked; activating main window")
				activateMainWindow(getWindow)
			})
		}

		// 注册全局快捷键（best-effort）；失败项在“关于”里展示，避免静默失效。
		setShortcutFailures(registerShortcuts(backendMgr, ctx, getWindow))
	})

	// 尽早启动后端监督循环：后端进程拉起与初始化同 mygo 应用/窗口初始化并行，
	// 不再等窗口创建完成后才开始（首次加载可省下一次完整的后端启动耗时）。
	// 必须放在全部回调注册之后，保证就绪导航与失败通知都能送达。
	backendMgr.StartSupervised(ctx, onReady)

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// isInternalURL 判断 URL 是否属于本地后端或应用自身页面。
// 仅放行：应用内 data:/mygo: 页面、同源相对路径，以及“回环 host + 当前后端端口”。
// 不再按 host 宽松放行任意端口：否则本机其他服务会被加载进 WebView；
// 协议相对 URL（//host/...）也不属于应用内路径。
func isInternalURL(raw string, backendPort int) bool {
	return isInternalURLForPorts(raw, backendPort, nil)
}

// isInternalURLForPorts 与 isInternalURL 相同，并在 owns 非空时额外认可
// owns(port) 为真的回环端口。后端随机端口每次启动都可能变化，停止/重启窗口期
// 内 Port() 为 0 或已是新端口，但页面仍指向本次运行中用过的旧端口；
// 这些地址仍属于本应用，不能当成外部链接交给系统浏览器。
func isInternalURLForPorts(raw string, backendPort int, owns func(int) bool) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "data", "mygo":
		return true
	case "":
		// 仅允许同源相对路径；协议相对 URL（//host/...）属于外部地址。
		return !strings.HasPrefix(raw, "//") && u.Host == ""
	case "http", "https":
	default:
		return false
	}
	if !isLoopbackHost(u.Hostname()) {
		return false
	}
	portStr := u.Port()
	if portStr == "" {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return false
	}
	if backendPort > 0 && port == backendPort {
		return true
	}
	return owns != nil && owns(port)
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// isSafeExternalURL 只允许交给系统处理的外部协议白名单。
func isSafeExternalURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Host != ""
	case "mailto":
		return u.Opaque != "" || u.Path != ""
	default:
		return false
	}
}

// openExternal 只打开白名单外部链接，失败仅记录日志。
func openExternal(raw string) {
	if !isSafeExternalURL(raw) {
		log.Printf("[ui] refused to open unsafe URL %q", raw)
		return
	}
	if err := mygo.Shell.OpenExternal(raw); err != nil {
		log.Printf("[ui] open external %q: %v", raw, err)
	}
}

// splashURL 返回一个内嵌的启动页（data URL，无外部资源依赖）。
func splashURL() string {
	html := `<!doctype html><html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Go Magic</title>
<style>
 html,body{height:100%;margin:0;background:#f7f8fa;font-family:system-ui,-apple-system,"Segoe UI",sans-serif;color:#1f2329}
 .wrap{height:100%;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:16px;padding:0 24px;box-sizing:border-box}
 .logo{width:64px;height:64px;border-radius:16px;background:linear-gradient(135deg,#4f8cff,#7a5cff);display:flex;align-items:center;justify-content:center;color:#fff;font-size:30px;font-weight:700}
 .title{font-size:20px;font-weight:600}
 .msg{color:#8a9099;font-size:14px}
 .spin{width:22px;height:22px;border:3px solid #d8dce3;border-top-color:#4f8cff;border-radius:50%;animation:s 1s linear infinite}
 .err{display:none;max-width:560px;color:#c0392b;font-size:13px;line-height:1.6;white-space:pre-wrap;text-align:center}
 @keyframes s{to{transform:rotate(360deg)}}
</style></head><body><div class="wrap">
<div class="logo">G</div><div class="title">Go Magic</div>
<div class="spin" id="spin"></div><div class="msg" id="msg">` + tr("app.splashStarting") + `</div>
<div class="err" id="err"></div>
</div><script>
window.__gmFail=function(m){var sp=document.getElementById('spin'),msg=document.getElementById('msg'),err=document.getElementById('err');if(sp)sp.style.display='none';if(msg)msg.style.display='none';if(err){err.textContent=m;err.style.display='block'}}
</script></body></html>`
	return "data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte(html))
}

// showSplashError 把启动失败原因显示在内嵌启动页上，避免用户只看到一个
// 永远旋转的加载动画。
func showSplashError(w *mygo.Window, msg string) {
	if w == nil || w.IsDestroyed() {
		return
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return
	}
	go func() {
		if _, err := w.Page().Eval("window.__gmFail && window.__gmFail(" + string(payload) + ")"); err != nil {
			log.Printf("[ui] show splash error: %v", err)
		}
	}()
}

// activateMainWindow 把已有主窗口恢复到前台。
// 正常路径窗口已创建，同步调用（以保留 mygo 在 Linux/Wayland 上转交的激活令牌）；
// 启动瞬间再次启动时窗口可能尚未创建，短暂等待后重试。
func activateMainWindow(getWindow func() *mygo.Window) {
	w := getWindow()
	if w == nil || w.IsDestroyed() {
		go func() {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
				if w := getWindow(); w != nil && !w.IsDestroyed() {
					focusWindow(w)
					return
				}
			}
			log.Printf("[app] no main window to activate")
		}()
		return
	}
	focusWindow(w)
}

// focusWindow 最小化则恢复、隐藏则显示，再置前聚焦。
// Restore 只对最小化窗口生效，不会把最大化窗口还原成普通大小。
func focusWindow(w *mygo.Window) {
	if w.IsMinimized() {
		w.Restore()
	}
	if !w.IsVisible() {
		w.Show()
	}
	w.Focus()
}

// resolveResourceDir 返回资源目录：打包后用 mygo 的 PathResources，开发期用当前目录。
func resolveResourceDir() string {
	if dir, err := mygo.App.Path(mygo.PathResources); err == nil && dir != "" {
		return dir
	}
	wd, _ := os.Getwd()
	return wd
}

// aboutText 生成关于对话框文本。
func aboutText() string {
	var b strings.Builder
	b.WriteString(trf("about.template",
		appVersion, gitCommit, buildTime, backendCommit, goVersion(), runtime.GOOS, runtime.GOARCH))
	if fails := shortcutFailures(); len(fails) > 0 {
		b.WriteString(tr("about.shortcutFailures"))
		for _, f := range fails {
			b.WriteString("  " + f + "\n")
		}
	}
	return b.String()
}

func setShortcutFailures(list []string) {
	shortcutFailMu.Lock()
	shortcutFailed = append([]string(nil), list...)
	shortcutFailMu.Unlock()
}

func shortcutFailures() []string {
	shortcutFailMu.Lock()
	defer shortcutFailMu.Unlock()
	return append([]string(nil), shortcutFailed...)
}

func goVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.GoVersion
	}
	return runtime.Version()
}

// registerShortcuts 注册全局快捷键，返回注册失败项（如 “Ctrl+Alt+B（重启后端）”），
// 供“关于”对话框提示用户。
func registerShortcuts(backendMgr *BackendManager, ctx context.Context, getWindow func() *mygo.Window) []string {
	bindings := []struct {
		acc  string
		desc string
		fn   func()
	}{
		{"Ctrl+Alt+P", tr("shortcut.toggleTop"), func() {
			if w := getWindow(); w != nil {
				w.SetAlwaysOnTop(!w.IsAlwaysOnTop())
			}
		}},
		{"Ctrl+Alt+R", tr("shortcut.reload"), func() {
			if w := getWindow(); w != nil {
				w.Page().Reload()
			}
		}},
		{"Ctrl+Alt+B", tr("shortcut.restart"), func() {
			// 快捷键回调在主线程执行：重启需等待就绪/优雅停止，必须异步避免冻结 UI。
			go func() {
				port, gen, err := backendMgr.Restart(ctx)
				if err != nil {
					// 退出流程中 ctx 被取消属于正常现象，不要弹出“重启失败”。
					if errors.Is(err, context.Canceled) || errors.Is(err, errRestartSuperseded) || ctx.Err() != nil {
						return
					}
					log.Printf("[shortcut] backend restart failed: %v", err)
					showMessage(tr("app.restartFailed"), err.Error())
					return
				}
				log.Printf("[shortcut] backend restarted on port %d (gen %d)", port, gen)
			}()
		}},
		{"Ctrl+Alt+I", tr("shortcut.about"), func() {
			showMessage(tr("app.aboutTitle"), aboutText())
		}},
		{"Ctrl+Alt+L", tr("shortcut.logsDir"), func() {
			openLogDir()
		}},
		{"Ctrl+Alt+D", tr("shortcut.dataDir"), func() {
			openDir(backendDataDir())
		}},
		{"Ctrl+Alt+H", tr("shortcut.docs"), func() {
			go openExternal(docsURL)
		}},
		{"Ctrl+Alt+U", tr("shortcut.checkUpdate"), func() {
			checkForUpdates(ctx, getWindow)
		}},
		{"Ctrl+Alt+Q", tr("shortcut.quit"), func() {
			// 必须走 Quit 触发 OnBeforeQuit；Exit 不触发退出事件，会跳过后端清理。
			mygo.App.Quit()
		}},
	}

	var failed []string
	for _, b := range bindings {
		acc, fn := b.acc, b.fn
		if err := mygo.GlobalShortcut.RegisterWith(acc, mygo.GlobalShortcutOptions{Description: b.desc}, fn); err != nil {
			log.Printf("[shortcut] failed to register %s: %v", acc, err)
			failed = append(failed, trf("shortcut.failedFormat", acc, b.desc))
		}
	}
	return failed
}

// updateCheckInProgress 防止重复触发检查更新。
var updateCheckInProgress atomic.Bool

// dialogMu 让信息对话框串行显示，避免多次失败通知叠加弹窗。
var dialogMu sync.Mutex

// checkForUpdates 检查并安装签名更新（应用内自更新）。
// 开发构建未启用更新或检查出错时，降级为打开 releases 页面。
func checkForUpdates(ctx context.Context, getWindow func() *mygo.Window) {
	if !updateCheckInProgress.CompareAndSwap(false, true) {
		log.Printf("[update] update check already in progress")
		return
	}
	go func() {
		defer updateCheckInProgress.Store(false)
		if !mygo.Updater.Enabled() {
			log.Printf("[update] updates disabled in this build; opening releases page")
			openExternal(releasesURL)
			return
		}

		checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		update, err := mygo.Updater.Check(checkCtx)
		if err != nil {
			log.Printf("[update] check failed: %v", err)
			showMessage(tr("update.checkFailedTitle"), tr("update.checkFailedBody")+err.Error())
			return
		}
		if update == nil {
			showMessage(tr("update.upToDateTitle"), trf("update.upToDateBody", appVersion))
			return
		}

		notes := strings.TrimSpace(update.Notes)
		if notes == "" {
			notes = trf("update.availableNotes", update.Version)
		}
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Type:          mygo.MessageInfo,
			Title:         trf("update.availableTitle", update.Version),
			Message:       trf("update.availablePrompt", appVersion, update.Version),
			Detail:        notes,
			Buttons:       []string{tr("update.buttonNow"), tr("update.buttonLater")},
			DefaultButton: 0,
			CancelButton:  1,
		})
		if err != nil || res.Button != 0 {
			return
		}

		// 下载/安装最长可达数分钟，在窗口标题上显示进度，避免用户以为卡死。
		w := getWindow()
		setTitle := func(s string) {
			if w != nil && !w.IsDestroyed() {
				w.SetTitle(s)
			}
		}
		lastPct := -1
		setTitle(trf("update.downloadingTitle", 0))
		defer setTitle("Go Magic")

		installCtx, installCancel := context.WithTimeout(ctx, 10*time.Minute)
		defer installCancel()
		if err := update.Install(installCtx, func(downloaded, total int64) {
			if total <= 0 {
				return
			}
			pct := int(float64(downloaded) / float64(total) * 100)
			if pct == lastPct {
				return
			}
			lastPct = pct
			log.Printf("[update] downloading %d/%d (%d%%)", downloaded, total, pct)
			if pct%5 == 0 || pct == 100 {
				setTitle(trf("update.downloadingTitle", pct))
			}
		}); err != nil {
			log.Printf("[update] install failed: %v", err)
			showMessage(tr("update.installFailed"), tr("update.installFailedBody")+err.Error())
			return
		}

		// 同步等待用户确认后再重启，避免异步提示框被 Relaunch 立即吞掉而看不到。
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{
			Type:    mygo.MessageInfo,
			Title:   tr("update.readyTitle"),
			Message: tr("update.readyBody"),
		})
		mygo.App.Relaunch()
	}()
}

// showMessage 显示一个信息对话框（可从任意 goroutine 调用）。
// 启动期（后端与 UI 并行启动）也可能触发：此时等应用就绪后再弹，
// 避免在 mygo 事件循环初始化前操作其内部队列。
func showMessage(title, message string) {
	show := func() {
		go func() {
			dialogMu.Lock()
			defer dialogMu.Unlock()
			_, _ = mygo.Dialog.Message(mygo.MessageOptions{
				Type:    mygo.MessageInfo,
				Title:   title,
				Message: message,
			})
		}()
	}
	if mygo.App.IsReady() {
		show()
		return
	}
	mygo.App.WhenReady(show)
}

// backendDataDir 返回 go-magic 后端的数据目录，规则与后端 config.GetMagicHome 一致：
// GO_MAGIC_HOME > $HOME/.magic > 用户主目录/.magic。
func backendDataDir() string {
	if v := strings.TrimSpace(os.Getenv("GO_MAGIC_HOME")); v != "" {
		return v
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".magic")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".magic")
	}
	return filepath.Join(os.TempDir(), ".magic")
}

// openLogDir 打开实际写入日志的目录（与 logging.go 的 logDir 保持一致）。
func openLogDir() {
	openDir(logDir())
}

// openDir 创建目录并用系统文件管理器打开。
func openDir(dir string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[app] mkdir %s: %v", dir, err)
	}
	go func() {
		if err := mygo.Shell.OpenPath(dir); err != nil {
			log.Printf("[app] open %s: %v", dir, err)
		}
	}()
}

// currentBackendPath 返回当前页面在后端内的相对路径（path+query+hash），
// 用于后端重启/崩溃恢复后保留用户所在路由；非后端页面（如 splash）返回 "/"。
func currentBackendPath(w *mygo.Window) string {
	u, err := url.Parse(w.Page().URL())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackHost(u.Hostname()) {
		return "/"
	}
	v, err := w.Page().Eval("location.pathname + location.search + location.hash")
	if err != nil {
		return "/"
	}
	s, _ := v.(string)
	return sanitizeInternalPath(s)
}

// sanitizeInternalPath 只接受以单个 "/" 开头的站内路径，拒绝协议相对地址与控制字符。
func sanitizeInternalPath(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "/"
	}
	if strings.ContainsAny(p, "\r\n\t\x00") {
		return "/"
	}
	return p
}

// truncateForDialog 把过长的单行文本截断到 max 个字符（按 rune 计）并加省略号，
// 避免一条超长后端日志把失败提示对话框撑爆。完整内容仍保留在日志文件中。
func truncateForDialog(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// formatBackendFailure 组装连续启动失败时的用户提示（原因 + 最近 stderr + 日志路径）。
func formatBackendFailure(mgr *BackendManager, err error) string {
	var b strings.Builder
	b.WriteString(tr("backend.failHeader"))
	b.WriteString(err.Error())
	b.WriteString(tr("backend.failRetry"))
	tail := mgr.StderrTail()
	if len(tail) > 10 {
		tail = tail[len(tail)-10:]
	}
	if len(tail) > 0 {
		b.WriteString(tr("backend.failStderr"))
		for i, line := range tail {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(truncateForDialog(line, 400))
		}
	}
	if lp := logFilePath(); lp != "" {
		b.WriteString(tr("backend.failLogPath"))
		b.WriteString(lp)
	}
	return b.String()
}
