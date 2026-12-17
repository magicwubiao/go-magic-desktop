package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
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
//   - 全局快捷键：置顶、刷新、重启后端、关于、日志/数据目录、文档、退出
//   - 后端意外退出时指数退避自动重启

const (
	docsURL     = "https://magictech.cc/docs.html"
	releasesURL = "https://github.com/magicwubiao/go-magic-desktop/releases"
)

var (
	appVersion = "dev" // 由构建脚本 -ldflags 注入
	gitCommit  = "unknown"
	buildTime  = "unknown"
)

func main() {
	// 日志同时写文件（stdout 由 mygo 运行器捕获）。
	initLogging()
	defer closeLogging()

	// 应用元数据：go run 下用 SetName/SetVersion 兜底（mygo.json 在打包时生效）。
	mygo.App.SetName("Go Magic")
	mygo.App.SetVersion(appVersion)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resourceDir := resolveResourceDir()
	backendMgr := NewBackendManager("", resourceDir)

	// 全局可访问的 UI 句柄（mygo 的窗口方法可从任意 goroutine 调用）。
	var (
		mu         sync.Mutex
		mainWindow *mygo.Window
	)
	setWindow := func(w *mygo.Window) {
		mu.Lock()
		mainWindow = w
		mu.Unlock()
	}
	getWindow := func() *mygo.Window {
		mu.Lock()
		defer mu.Unlock()
		return mainWindow
	}

	// 把窗口导航到后端界面。
	navigateToBackend := func(port int) {
		w := getWindow()
		if w == nil || w.IsDestroyed() {
			return
		}
		target := fmt.Sprintf("http://127.0.0.1:%d/", port)
		log.Printf("[ui] navigating to %s", target)
		_ = w.Page().LoadURL(target)
	}

	// 后端就绪回调：通知 UI；若窗口已销毁则忽略。
	onReady := func(port int) {
		navigateToBackend(port)
	}

	// 退出时优雅停止后端。
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		log.Printf("[app] quitting, stopping backend")
		cancel()
		backendMgr.Stop()
	})

	mygo.App.WhenReady(func() {
		// 注册全局快捷键（best-effort）。
		registerShortcuts(backendMgr, ctx, getWindow)

		// 创建主窗口：先显示 splash，后端就绪后再导航。
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "Go Magic",
			URL:             splashURL(),
			Width:           1024,
			Height:          800,
			MinWidth:        800,
			MinHeight:       600,
			BackgroundColor: "#ffffff",
			StateKey:        "main", // mygo 内置窗口状态持久化
		})
		setWindow(win)

		// 导航拦截：本地后端链接留在窗口内，其他链接用系统浏览器打开。
		win.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if isInternalURL(e.URL, backendMgr.Port()) {
				return
			}
			if u, err := url.Parse(e.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				e.PreventDefault()
				go func() {
					if err := mygo.Shell.OpenExternal(e.URL); err != nil {
						log.Printf("[ui] open external %q: %v", e.URL, err)
					}
				}()
			}
		})

		// target=_blank / window.open：一律用系统浏览器打开，不新开应用窗口。
		win.Page().SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
			if req.URL != "" {
				go func() { _ = mygo.Shell.OpenExternal(req.URL) }()
			}
			return nil
		})

		// 后台监督启动后端；就绪后通过回调导航窗口。
		go backendMgr.RunSupervised(ctx, onReady)
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// isInternalURL 判断 URL 是否属于本地后端或应用自身页面。
func isInternalURL(raw string, port int) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	// 应用内页面 / data URL
	if u.Scheme == "" || u.Scheme == "data" || u.Scheme == "mygo" {
		return true
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true // 本地地址留在窗口内
	}
	// 后端当前端口（即便 host 是局域网地址也放行）
	if port > 0 && (u.Port() == fmt.Sprintf("%d", port)) {
		return true
	}
	return false
}

// splashURL 返回一个内嵌的启动页（data URL，无外部资源依赖）。
func splashURL() string {
	html := `<!doctype html><html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Go Magic</title>
<style>
 html,body{height:100%;margin:0;background:#f7f8fa;font-family:system-ui,-apple-system,"Segoe UI",sans-serif;color:#1f2329}
 .wrap{height:100%;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:16px}
 .logo{width:64px;height:64px;border-radius:16px;background:linear-gradient(135deg,#4f8cff,#7a5cff);display:flex;align-items:center;justify-content:center;color:#fff;font-size:30px;font-weight:700}
 .title{font-size:20px;font-weight:600}
 .msg{color:#8a9099;font-size:14px}
 .spin{width:22px;height:22px;border:3px solid #d8dce3;border-top-color:#4f8cff;border-radius:50%;animation:s 1s linear infinite}
 @keyframes s{to{transform:rotate(360deg)}}
</style></head><body><div class="wrap">
<div class="logo">G</div><div class="title">Go Magic</div>
<div class="spin"></div><div class="msg">正在启动服务…</div>
</div></body></html>`
	return "data:text/html;base64," + base64Encode(html)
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
	return fmt.Sprintf("Go Magic Desktop (mygo)\n\n版本: %s\nGit 提交: %s\n构建时间: %s\nGo: %s\n平台: %s/%s",
		appVersion, gitCommit, buildTime, goVersion(), runtime.GOOS, runtime.GOARCH)
}

func goVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.GoVersion
	}
	return runtime.Version()
}

// registerShortcuts 注册全局快捷键。
func registerShortcuts(backendMgr *BackendManager, ctx context.Context, getWindow func() *mygo.Window) {
	bindings := []struct {
		acc  string
		desc string
		fn   func()
	}{
		{"Ctrl+Alt+P", "置顶/取消置顶", func() {
			if w := getWindow(); w != nil {
				w.SetAlwaysOnTop(!w.IsAlwaysOnTop())
			}
		}},
		{"Ctrl+Alt+R", "刷新页面", func() {
			if w := getWindow(); w != nil {
				w.Page().Reload()
			}
		}},
		{"Ctrl+Alt+B", "重启后端", func() {
			port, gen, err := backendMgr.Restart(ctx)
			if err != nil {
				showMessage("重启后端失败", err.Error())
				return
			}
			log.Printf("[shortcut] backend restarted on port %d (gen %d)", port, gen)
		}},
		{"Ctrl+Alt+I", "关于", func() {
			showMessage("关于 Go Magic", aboutText())
		}},
		{"Ctrl+Alt+L", "打开日志目录", func() {
			openAppDir(mygo.PathLogs)
		}},
		{"Ctrl+Alt+D", "打开数据目录", func() {
			openAppDir(mygo.PathAppData)
		}},
		{"Ctrl+Alt+H", "打开文档", func() {
			go func() { _ = mygo.Shell.OpenExternal(docsURL) }()
		}},
		{"Ctrl+Alt+U", "检查更新", func() {
			checkForUpdates(ctx)
		}},
		{"Ctrl+Alt+Q", "退出", func() {
			mygo.App.Exit(0)
		}},
	}

	for _, b := range bindings {
		acc, fn := b.acc, b.fn
		if err := mygo.GlobalShortcut.RegisterWith(acc, mygo.GlobalShortcutOptions{Description: b.desc}, fn); err != nil {
			log.Printf("[shortcut] failed to register %s: %v", acc, err)
		}
	}
}

// checkForUpdates 检查并安装签名更新（应用内自更新）。
// 开发构建未启用更新或检查出错时，降级为打开 releases 页面。
func checkForUpdates(ctx context.Context) {
	go func() {
		if !mygo.Updater.Enabled() {
			log.Printf("[update] updates disabled in this build; opening releases page")
			_ = mygo.Shell.OpenExternal(releasesURL)
			return
		}

		checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		update, err := mygo.Updater.Check(checkCtx)
		if err != nil {
			log.Printf("[update] check failed: %v", err)
			showMessage("检查更新失败", "无法连接到更新服务器，请稍后重试。\n\n"+err.Error())
			return
		}
		if update == nil {
			showMessage("已是最新版本", "当前已是最新版本（"+appVersion+"）。")
			return
		}

		notes := strings.TrimSpace(update.Notes)
		if notes == "" {
			notes = "发现新版本 " + update.Version + "。"
		}
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Type:          mygo.MessageInfo,
			Title:         "发现新版本 " + update.Version,
			Message:       "当前版本 " + appVersion + "，有新版本 " + update.Version + " 可用。是否现在更新？",
			Detail:        notes,
			Buttons:       []string{"立即更新", "稍后"},
			DefaultButton: 0,
			CancelButton:  1,
		})
		if err != nil || res.Button != 0 {
			return
		}

		installCtx, installCancel := context.WithTimeout(ctx, 10*time.Minute)
		defer installCancel()
		if err := update.Install(installCtx, func(downloaded, total int64) {
			if total > 0 {
				log.Printf("[update] downloading %d/%d (%.0f%%)", downloaded, total,
					float64(downloaded)/float64(total)*100)
			}
		}); err != nil {
			log.Printf("[update] install failed: %v", err)
			showMessage("更新失败", "下载或安装更新时出错：\n\n"+err.Error())
			return
		}

		showMessage("更新已就绪", "新版本已安装，应用将重新启动。")
		mygo.App.Relaunch()
	}()
}

// showMessage 显示一个信息对话框（可从任意 goroutine 调用）。
func showMessage(title, message string) {
	go func() {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{
			Type:    mygo.MessageInfo,
			Title:   title,
			Message: message,
		})
	}()
}

// openAppDir 打开应用数据/日志目录，不存在则先创建。
func openAppDir(name mygo.PathName) {
	dir, err := mygo.App.Path(name)
	if err != nil {
		log.Printf("[app] resolve path %s: %v", name, err)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[app] mkdir %s: %v", dir, err)
	}
	go func() {
		if err := mygo.Shell.OpenPath(dir); err != nil {
			log.Printf("[app] open %s: %v", dir, err)
		}
	}()
}

// base64Encode 用标准库做 base64 编码（避免额外依赖）。
func base64Encode(s string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	b := []byte(s)
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		n = uint32(b[i]) << 16
		if rem > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(b[i+2])
		}
		out.WriteByte(alphabet[(n>>18)&0x3f])
		out.WriteByte(alphabet[(n>>12)&0x3f])
		if rem > 1 {
			out.WriteByte(alphabet[(n>>6)&0x3f])
		} else {
			out.WriteByte('=')
		}
		if rem > 2 {
			out.WriteByte(alphabet[n&0x3f])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}
