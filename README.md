# Go Magic Desktop (mygo)

用 [mygo](https://github.com/egoist/mygo) 实现的 Go Magic 桌面外壳：把 `go-magic` 后端作为子进程托管，用一个系统 WebView 窗口渲染其 Web 界面。这是原 Tauri/Rust 外壳的纯 Go 替代方案。

为什么用 mygo：

- **纯 Go、无 cgo**：一个模块搞定窗口、菜单、托盘、导航、打包；无需 Node/Rust 工具链。
- **更地道的能力**：内置窗口状态持久化（`StateKey`）、`OnWillNavigate` 导航拦截、类型化 IPC、`Shell.OpenExternal`。
- **更小的心智负担**：外壳逻辑（进程托管、端口探测、健康检查、快捷键）全部是可测试的普通 Go 代码。

## 前置要求

- **Go 1.27.3+**：mygo v0.11.1 的最低要求。本地若是 1.26.x，Go 会通过 `GOTOOLCHAIN=auto` 自动下载 1.27.5 工具链（需可访问代理）。
- `go-magic` 后端源码（默认在 `../go-magic`），或已放在 `resources/` 下的 `go-magic(.exe)` 二进制。

## 目录结构

```
.
├── main.go            # mygo App/Window、导航拦截、快捷键、关于/日志/更新
├── backend.go         # 后端子进程管理（端口探测/健康检查/重启/停止）
├── proc_windows.go    # Windows 进程控制（隐藏窗口/进程树终止）
├── proc_unix.go       # Unix 进程控制（进程组信号）
├── logging.go         # 日志（stderr + 文件）
├── mygo.json          # 应用元数据与打包配置
├── build.sh           # 构建脚本
└── resources/
    ├── icon.png       # 应用图标
    └── go-magic.exe   # 后端二进制（构建脚本生成）
```

## 构建与运行

```bash
# 开发构建：编译后端 + 桌面壳
./build.sh

# 运行（确保 resources/go-magic.exe 存在）
./go-magic-desktop.exe

# 正式打包为各平台安装包（输出到 dist/）
./build.sh release
```

直接 `go run .` 也可以，开发期会从 PATH 查找 `go-magic` 后端。

## 工作方式

1. 启动即显示内嵌 splash 窗口，后端在后台启动。
2. 端口选择：优先 `5000 → 5001 → 5002`，否则随机高位端口（`49152+`）。
3. 后端以 `<binary> server --port <port>` 启动，设 `GOMAGIC_PORT` 环境变量。
4. 后台轮询 `GET /health`，2xx 即就绪，窗口导航到 `http://127.0.0.1:<port>`。
5. 外部链接（`http(s)`）用系统默认浏览器打开；本地链接留在窗口内。
6. 窗口位置/大小/最大化状态由 mygo 的 `StateKey: "main"` 自动持久化到 `window-state.json`。
7. 后端意外退出时指数退避自动重启；应用退出时优雅停止整个进程树。

## 全局快捷键

| 快捷键 | 功能 |
|---|---|
| `Ctrl+Alt+P` | 置顶 / 取消置顶 |
| `Ctrl+Alt+R` | 刷新页面 |
| `Ctrl+Alt+B` | 重启后端 |
| `Ctrl+Alt+I` | 关于（版本 / Git 提交 / 构建时间） |
| `Ctrl+Alt+L` | 打开日志目录 |
| `Ctrl+Alt+D` | 打开数据目录 |
| `Ctrl+Alt+H` | 打开文档 |
| `Ctrl+Alt+U` | 检查更新（打开 releases 页面） |
| `Ctrl+Alt+Q` | 退出 |

## 日志

日志同时输出到 stderr 与 `<exe 目录>/logs/go-magic-desktop.log`。可用 `GOMAGIC_LOG_DIR` 环境变量覆盖日志目录。

## 与原 Tauri 外壳的差异

| 能力 | 原 Tauri 外壳 | mygo 版 |
|---|---|---|
| 外壳语言 | Rust + Tauri | 纯 Go + mygo |
| 窗口状态 | 手动读写 + 防抖 | mygo 内置 `StateKey` |
| 外部链接 | 手动 `on_navigation` 拦截 | `OnWillNavigate` + `Shell.OpenExternal` |
| 进程管理 | Job Object / `taskkill` | 进程组信号 / `taskkill`（等价语义） |
| 更新检查 | 隐藏窗口 + 签名更新 | 轻量：打开 releases 页面 |
| 原生菜单 | 移除（改用快捷键） | 快捷键（一致） |
