# Go Magic Desktop

用 [mygo](https://github.com/egoist/mygo) 实现的 Go Magic 桌面外壳：把 `go-magic` 后端作为子进程托管，用一个系统 WebView 窗口渲染其 Web 界面。纯 Go、无 cgo，可从任意机器交叉编译 Windows / macOS / Linux 全平台安装包。

## 前置要求

- **Go 1.27.3+**（`go.mod` 指定，缺失时 `GOTOOLCHAIN=auto` 自动下载）。
- **Node.js 22.6+**：仅 release 打包需要，用于求值 `mygo.config.ts`（无需 npm install）。
- `go-magic` 后端源码（默认 `../go-magic`，可用 `GO_MAGIC_DIR` 覆盖）。
- 平台安装包工具：Windows 用 NSIS（Linux runner 需 `apt install nsis`，Windows 上 mygo 自动下载）；macOS 的签名/公证/dmg 必须在 Mac 上完成。

## 目录结构

```
.
├── main.go             # mygo App/Window、导航拦截、快捷键、关于/日志
├── backend.go          # 后端子进程管理（端口探测/健康检查/重启/停止）
├── proc_windows.go     # Windows 进程控制（隐藏窗口/Job Object/进程树终止）
├── proc_unix.go        # Unix 进程组信号
├── windowicon_windows.go # Windows 窗口小图标修正（mygo v0.11.1 兼容）
├── windowicon_other.go
├── logging.go          # 日志（stderr + 文件，大小轮转）
├── i18n.go             # 桌面壳界面文案（中/英）
├── mygo.config.ts      # 应用元数据 + 签名/更新/打包配置（动态，支持环境变量）
├── build.sh            # 构建与发布脚本
├── scripts/
│   └── build-backends.sh  # 后端多平台交叉编译
├── .github/workflows/
│   ├── ci.yml          # push/PR 运行 go vet + go test（Linux 额外跑 -race）
│   └── release.yml     # 打 tag 自动构建/签名/发布
├── LICENSE             # MIT
├── secrets/            # [不入库] 更新签名私钥
├── design/
│   └── tray.miora      # 托盘图标设计源文件（仅设计期保留，不随应用分发）
├── resources/
│   ├── icon.png        # 应用图标（仅构建期生成 exe/AppIcon.icns，不分发）
│   ├── tray.png        # 托盘图标（//go:embed 进主程序，不分发）
│   ├── windows-amd64/backend/go-magic.exe   # 平台专属后端（构建生成）
│   ├── windows-arm64/backend/go-magic.exe
│   ├── darwin-amd64/backend/go-magic
│   ├── darwin-arm64/backend/go-magic
│   ├── linux-amd64/backend/go-magic
│   └── linux-arm64/backend/go-magic
└── dist/               # [不入库] 安装包输出
```

## 构建

```bash
# 开发构建（当前平台）：后端 + 桌面壳到项目根目录
./build.sh

# 运行
./go-magic-desktop.exe        # Windows
./go-magic-desktop            # macOS / Linux

# release：交叉编译全部平台后端 + 打包到 dist/
VERSION=1.2.0 ./build.sh release

# release 并上传 GitHub draft release（需配置 secrets）
VERSION=1.2.0 ./build.sh release --upload

# 只构建指定平台（CI 用法，逗号分隔 GOOS/GOARCH）
PLATFORMS="windows/amd64,windows/arm64" VERSION=1.2.0 ./build.sh release
```

`VERSION` 缺省时取最近的 `v*` git tag；都没有则用 `mygo.config.ts` 的占位版本。

## 发布流程（商业发布）

### 1. 一次性配置密钥与证书

| 用途 | 配置位置 | 说明 |
|---|---|---|
| 自动更新签名 | `secrets/mygo-update.key`（本地）/ GitHub Secret `MYGO_UPDATER_PRIVATE_KEY` | 用 `mygo keygen` 生成；**私钥绝不入库**，公钥已内置在 `mygo.config.ts` |
| Windows Authenticode | GitHub Secret `WINDOWS_CERTIFICATE`（base64 .pfx）+ `WINDOWS_CERTIFICATE_PASSWORD` | 无证书时构建未签名安装包（SmartScreen 会告警） |
| macOS Developer ID | GitHub Secret `MACOS_CERTIFICATE`（base64 .p12）+ `MACOS_CERTIFICATE_PASSWORD` + `MACOS_SIGNING_IDENTITY`（完整身份串） | 无证书时 ad hoc 签名 |
| macOS 公证 | GitHub Secret `APPLE_ID` + `APPLE_TEAM_ID` + `APPLE_APP_PASSWORD`（App 专用密码） | 在 Apple ID 账户页生成 app-specific password |

生成/更换更新密钥：

```bash
go run github.com/egoist/mygo/cmd/mygo@v0.11.1 keygen -o secrets
# 把输出的 publicKey 字面量替换 mygo.config.ts 里的 UPDATE_PUBLIC_KEY
gh secret set MYGO_UPDATER_PRIVATE_KEY < secrets/mygo-update.key
```

后端仓库地址可用 GitHub Variables `BACKEND_REPO`（默认 `magicwubiao/go-magic`）与 `BACKEND_REF`（默认固定为已校验的提交 SHA，保证同一 tag 重复构建得到相同后端；可改成 tag/分支）覆盖。桌面壳关于对话框会显示实际使用的后端提交。

### 2. 打 tag 触发发布

```bash
git tag v1.2.0
git push origin v1.2.0
```

`release.yml` 会：创建 draft release → 三个 runner 并行构建/签名 → 上传安装包、更新清单、`SHA256SUMS`、一键安装脚本。复核 draft 后点发布即完成发布。带 `-` 后缀的 tag（如 `v1.3.0-beta.1`）自动标为预发布。

### 3. 产物

- **Windows**：`go-magic-desktop-setup-<ver>-<arch>.exe`（NSIS 安装包，per-user 安装到 `%LOCALAPPDATA%\Programs`）+ `install.ps1`
- **macOS**：`Go Magic.app` + `go-magic-desktop-<ver>-<arch>.dmg` + `install.sh`
- **Linux**：`go-magic-desktop-<ver>-linux-<arch>.tar.gz` + `.deb` / `.rpm` / `PKGBUILD` + `install.sh`

配置 `updates` 后，每个平台还会生成签名更新清单 `update-<platform>.json`、增量更新（delta）和一键安装脚本。已安装的应用可自更新。

Windows 安装目录（`%LOCALAPPDATA%\Programs\Go Magic`）保持精简：`Go Magic.exe`（主程序）、`backend\go-magic.exe`（内置后端）、`Uninstall.exe`（卸载程序）和 `.mygo-files`（自更新用的文件清单，勿删）。`icon.png`、`tray.png`、`tray.miora` 等仅构建/设计期使用的文件不会随安装包分发（由 `mygo.config.ts` 的 `resourcesExclude` 排除）。

## 工作方式

1. 启动时后端监督循环与 UI 初始化并行：后端进程不等窗口创建就开始拉起，窗口就绪后若后端已就绪直接用后端地址建窗（省掉 splash 页面切换），否则先显示内嵌 splash、就绪后自动导航。
2. 端口选择：不再使用 5000/5001/5002 等固定端口，直接从高位临时端口区间（`49152+`）随机挑选，避免与其他服务冲突或被本机其他进程轻易猜到。
3. 后端以 `<binary> server --port <port> --host <host>` 启动：`--host` 默认 `0.0.0.0`（支持「手机扫码访问」等局域网接入）；只需要本机访问时设置 `GO_MAGIC_BIND_HOST=127.0.0.1`（兼容旧名 `GOMAGIC_BIND_HOST`；仅接受 `127.0.0.1`/`localhost`/`0.0.0.0`，其中 `localhost` 归一化为 `127.0.0.1`，其他值会回退默认值并记日志）。外壳会注入 `GO_MAGIC_DESKTOP_SHELL=1`，后端据此只允许回环地址调用首次初始化接口 `/api/auth/setup`，避免同网段主机抢先设置管理员密码。工作目录统一为 mygo 用户数据目录（可写，不放进安装目录/签名 bundle）。不再设置已废弃的 `GOMAGIC_PORT`。
4. 后台轮询 `GET /api/health`（启动前 2 秒每 50ms，之后 250ms），2xx 且 JSON `status=="healthy"` 即就绪（再做一次 25ms 二次确认），窗口导航到 `http://127.0.0.1:<port>`（后端重启后保留当前 path/query/hash）。
   单次启动等待超过 60 秒仍不就绪会主动停止该进程并退避重试；连续失败 5 次后弹窗提示原因、最近 stderr 与日志路径（仍会继续后台重试）。
5. 后端定位优先级：显式路径 → mygo 资源目录下的 `backend/`（打包后）→ 资源目录根（开发期）→ exe 相对目录（`backend/`、同目录、同目录 `resources/`）。**不再回退 PATH，也不检查安装目录的上级目录**：内置后端缺失时明确报错，避免跑起机器上任意版本的 go-magic，或被放置在用户可写上级目录中的二进制。平台专属后端由 mygo 按目标平台从 `resources/<os>-<arch>/backend/` 合并到安装目录的 `backend/`。
6. 外部链接仅白名单协议（`http`/`https`/`mailto`）用系统默认浏览器打开；其余导航一律拦截。仅“本机回环地址 + 当前或本次运行中用过的后端端口”（及 `data:`/`mygo:` 自身页面）留在窗口内，其他 host 或本地端口都视为外部；站内 `target=_blank`/`window.open` 也在主窗口内打开，只有安全外部链接才交给系统浏览器。
7. 窗口位置/大小/最大化状态由 mygo 的 `StateKey: "main"` 自动持久化。关闭窗口默认隐藏到托盘（后端与进行中的任务继续运行），托盘菜单可“显示主窗口/退出 Go Magic”；左键单击托盘图标也会恢复/置前主窗口。托盘图标使用独立的 32×32 透明底模板图 `resources/tray.png`（随任务栏明暗自动反色），不再直接用 512px 应用图标缩放。托盘创建失败时退化为关闭即退出。`Ctrl+Alt+Q`、托盘“退出”、系统退出走正常退出流程。
8. 单实例：再次双击图标不会新起外壳和后端（避免多个后端争用同一 `~/.magic` 数据目录、快捷键与日志），而是把已运行实例的主窗口恢复/置前（最小化/隐藏则还原）。启动时全局快捷键注册失败会记入日志，并在“关于”对话框中列出。
9. 后端意外退出时指数退避自动重启。停止时先关闭后端子进程的 stdin 管道通知其优雅退出（后端在 `GOMAGIC_EXIT_ON_STDIN_EOF=1` 下监视 stdin EOF，关闭后 `srv.Stop()` 并退出；外壳崩溃时操作系统也会关闭管道，后端自行退出，Unix 不会留下孤儿）；等待最多 3 秒仍未退出再发信号（Unix SIGTERM 进程组 / Windows `taskkill /T /F`），仍不退则 SIGKILL 整组。Windows 另由 Job Object（`KILL_ON_JOB_CLOSE`）兜底。退出菜单/系统退出会等监督循环清理完毕。所有启动/重启由单一监督循环串行管理，手动重启（`Ctrl+Alt+B`）在后台异步执行，就绪后才返回结果。
10. 界面语言：桌面壳文案（托盘菜单、启动页、关于、更新/失败对话框、快捷键说明）跟随系统语言，中文系统显示中文，其余语言（含英文及无法识别的语言）一律回退英文；可用环境变量 `GO_MAGIC_LANG=zh` / `en` 强制指定。Web UI 本身已内置中/英双语，按浏览器语言自动选择并可在界面内切换。

## 全局快捷键

| 快捷键 | 功能 |
|---|---|
| `Ctrl+Alt+P` | 置顶 / 取消置顶 |
| `Ctrl+Alt+R` | 刷新页面 |
| `Ctrl+Alt+B` | 重启后端 |
| `Ctrl+Alt+I` | 关于（版本 / Git 提交 / 构建时间） |
| `Ctrl+Alt+L` | 打开日志目录 |
| `Ctrl+Alt+D` | 打开后端数据目录（`GO_MAGIC_HOME` 或 `~/.magic`） |
| `Ctrl+Alt+H` | 打开文档 |
| `Ctrl+Alt+U` | 检查更新 |
| `Ctrl+Alt+Q` | 退出 |

> 说明：`Ctrl+Alt+U` 触发应用内签名自动更新（检查、确认下载、校验签名安装后重启）；开发构建或未配置更新源时降级为打开 releases 页面。`Ctrl+Alt+Q` 走正常退出流程（触发后端清理）。

## 日志

日志同时写入 `mygo.PathLogs` 下的 `go-magic-desktop.log` 与 stderr（文件优先），单文件超过 5 MiB 轮转为 `.old`：

- macOS：`~/Library/Logs/Go Magic/go-magic-desktop.log`
- Linux：`~/.config/Go Magic/logs/go-magic-desktop.log`
- Windows：`%AppData%\Go Magic\logs\go-magic-desktop.log`

可用 `GO_MAGIC_LOG_DIR`（兼容旧名 `GOMAGIC_LOG_DIR`）覆盖目录；`Ctrl+Alt+L` 打开实际日志目录。日志文件权限为 `0600`（仅当前用户可读）。

## 测试

`go test ./...` / `go vet ./...` 由 `.github/workflows/ci.yml` 在每次 push 与 PR 上跨 Linux/macOS/Windows 运行（Linux 额外运行 `go test -race ./...`）；发布 workflow 仍只在 tag 时触发。
