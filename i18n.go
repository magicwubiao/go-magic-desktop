package main

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	// mygo 自带控件/对话框文案的简体/繁体中文翻译；未引入时中文系统下系统按钮仍是英文。
	_ "github.com/egoist/mygo/locales/zh-Hans"
	_ "github.com/egoist/mygo/locales/zh-Hant"
)

// 桌面壳界面语言。与 Web UI 的兜底策略保持一致：
// 中文系统用中文，其余（英文及无法识别的语言）一律英文。
type uiLang string

const (
	langEN uiLang = "en"
	langZH uiLang = "zh"
)

var (
	uiLangOnce sync.Once
	uiLangCur  uiLang
)

// uiLanguage 返回当前界面语言：GO_MAGIC_LANG 显式覆盖（zh*/en）> 系统语言。
// 仅在应用就绪后调用（mygo.App.Locale 会等待主循环启动）。
func uiLanguage() uiLang {
	uiLangOnce.Do(func() {
		uiLangCur = resolveUILanguage(os.Getenv("GO_MAGIC_LANG"), mygo.App.Locale())
	})
	return uiLangCur
}

// resolveUILanguage 根据显式覆盖值与系统语言（BCP 47 标签）决定界面语言。
// 拆成纯函数便于测试。
func resolveUILanguage(override, system string) uiLang {
	if v := strings.ToLower(strings.TrimSpace(override)); v != "" {
		if strings.HasPrefix(v, "zh") {
			return langZH
		}
		return langEN
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(system)), "zh") {
		return langZH
	}
	return langEN
}

// messages 为界面文案表；键同时是缺失时的兜底文本（英文）。
var messages = map[string][2]string{
	// 通用
	"app.backendStartFailed": {"Backend failed to start", "后端启动失败"},
	"app.restartFailed":      {"Failed to restart backend", "重启后端失败"},
	"app.aboutTitle":         {"About Go Magic", "关于 Go Magic"},
	"app.splashStarting":     {"Starting service…", "正在启动服务…"},

	// 托盘
	"tray.show": {"Show Main Window", "显示主窗口"},
	"tray.quit": {"Quit Go Magic", "退出 Go Magic"},

	// 关于
	"about.template": {
		"Go Magic Desktop (mygo)\n\nVersion: %s\nGit commit: %s\nBuilt at: %s\nBackend commit: %s\nGo: %s\nPlatform: %s/%s",
		"Go Magic Desktop (mygo)\n\n版本: %s\nGit 提交: %s\n构建时间: %s\n后端提交: %s\nGo: %s\n平台: %s/%s",
	},
	"about.shortcutFailures": {
		"\n\nThe following global shortcuts could not be registered (they may be in use by another app):\n",
		"\n\n以下全局快捷键注册失败（可能被其他程序占用）：\n",
	},
	"shortcut.failedFormat": {"%s (%s)", "%s（%s）"},

	// 快捷键描述
	"shortcut.toggleTop":   {"Toggle always on top", "置顶/取消置顶"},
	"shortcut.reload":      {"Reload page", "刷新页面"},
	"shortcut.restart":     {"Restart backend", "重启后端"},
	"shortcut.about":       {"About", "关于"},
	"shortcut.logsDir":     {"Open logs folder", "打开日志目录"},
	"shortcut.dataDir":     {"Open data folder", "打开数据目录"},
	"shortcut.docs":        {"Open documentation", "打开文档"},
	"shortcut.checkUpdate": {"Check for updates", "检查更新"},
	"shortcut.quit":        {"Quit", "退出"},

	// 更新
	"update.checkFailedTitle": {"Update check failed", "检查更新失败"},
	"update.checkFailedBody": {
		"Could not reach the update server. Please try again later.\n\n",
		"无法连接到更新服务器，请稍后重试。\n\n",
	},
	"update.upToDateTitle": {"You're up to date", "已是最新版本"},
	"update.upToDateBody": {
		"You are running the latest version (%s).",
		"当前已是最新版本（%s）。",
	},
	"update.availableTitle": {"New version %s", "发现新版本 %s"},
	"update.availableNotes": {"Version %s is available.", "发现新版本 %s。"},
	"update.availablePrompt": {
		"You have %s; version %s is available. Update now?",
		"当前版本 %s，有新版本 %s 可用。是否现在更新？",
	},
	"update.buttonNow":     {"Update Now", "立即更新"},
	"update.buttonLater":   {"Later", "稍后"},
	"update.installFailed": {"Update failed", "更新失败"},
	"update.installFailedBody": {
		"An error occurred while downloading or installing the update:\n\n",
		"下载或安装更新时出错：\n\n",
	},
	"update.downloadingTitle": {
		"Go Magic — Downloading update %d%%",
		"Go Magic — 正在下载更新 %d%%",
	},
	"update.readyTitle": {"Update ready", "更新已就绪"},
	"update.readyBody": {
		"The new version has been installed. Click OK to restart the application.",
		"新版本已安装，点击“确定”后应用将重新启动。",
	},

	// 后端启动失败详情
	"backend.failHeader": {
		"Backend failed to start:\n",
		"后端启动失败：\n",
	},
	"backend.failRetry": {
		"\n\nThe app will keep retrying automatically.",
		"\n\n应用会继续自动重试。",
	},
	"backend.failStderr": {
		"\n\nRecent stderr output:\n",
		"\n\n最近 stderr 输出：\n",
	},
	"backend.failLogPath": {
		"\n\nFull log: ",
		"\n\n完整日志：",
	},
}

// msgFor 返回指定语言下的文案；缺键时返回键本身。
func msgFor(l uiLang, key string) string {
	if s, ok := messages[key]; ok {
		if l == langZH && s[1] != "" {
			return s[1]
		}
		if s[0] != "" {
			return s[0]
		}
	}
	return key
}

// tr 返回当前界面语言下的文案；缺键时返回键本身。
func tr(key string) string {
	return msgFor(uiLanguage(), key)
}

// trf 返回格式化后的文案。
func trf(key string, args ...any) string {
	return fmt.Sprintf(tr(key), args...)
}
