# Go Magic Desktop

> **A Tauri-powered desktop shell for [Go Magic](https://github.com/magicwubiao/go-magic).**

[English](README.md) | [中文](README.zh-CN.md)

Go Magic Desktop wraps the Go Magic web application into a native, cross-platform
desktop app. It bundles the `go-magic` backend, manages it as a child process, and
renders its web UI inside a lightweight Tauri WebView — no browser tab, no manual
server setup, no extra configuration.

---

## Table of Contents

- [Why a Desktop App?](#why-a-desktop-app)
- [Highlights](#highlights)
- [Getting Started](#getting-started)
- [Using the App](#using-the-app)
- [Project Layout](#project-layout)
- [Prerequisites](#prerequisites)
- [Development](#development)
- [Building & Packaging](#building--packaging)
- [How It Works](#how-it-works)
- [Configuration](#configuration)
- [Update Check](#update-check)
- [Security Model](#security-model)
- [Logs & Troubleshooting](#logs--troubleshooting)
- [CI/CD & Releases](#cicd--releases)
- [Versioning](#versioning)
- [License & Contributing](#license--contributing)

---

## Why a Desktop App?

`go-magic` is a standalone Go program, not a library. Rather than re-implementing
its backend or forking its source, this project treats it as a **black box** and
supervises it as a child process. That design buys three things:

- **Shared backend** — the CLI and the desktop app run the exact same code.
- **Zero source changes** — go-magic is never modified.
- **Effortless upgrades** — swap in a newer binary and you're done.

## Highlights

| Area | What you get |
|------|--------------|
| **Cross-platform** | Windows · macOS (Intel & Apple Silicon) · Linux |
| **Embedded backend** | go-magic is auto-started, supervised, and shut down with the app |
| **Instant window** | The UI appears immediately; health checks run on a background thread (no 60s startup freeze) |
| **Smart ports** | Conflicts avoided via automatic port selection |
| **Robust process mgmt** | stdout/stderr drained continuously (no pipe deadlock), graceful shutdown before force-kill, child reaped on exit, whole process tree killed on Windows |
| **State persistence** | Window position, size, and maximized state restored across sessions |
| **Hi-DPI aware** | Correct window sizing and placement under display scaling |
| **External links** | `http`/`https` links open in the system browser; local ones stay in-app |
| **In-app restart** | Restart the backend without closing the app or blocking the UI |
| **Runtime app info** | Version, git commit, branch, and build metadata at your fingertips |
| **Structured logging** | Logs go to stdout **and** a file, covering both the shell and the backend |
| **Hardened security** | Least-privilege capabilities, strict CSP, no TLS stack, no devtools in release |

---

## Getting Started

### 1. Download

Grab the installer for your platform from the
[Releases](https://github.com/magicwubiao/go-magic-desktop/releases) page:

| Platform | Installer |
| --- | --- |
| Windows | `.exe` (NSIS) |
| macOS | `.dmg` (Intel & Apple Silicon) |
| Linux | `.AppImage` · `.deb` |

### 2. Launch

Open the app (window title: **"Go Magic"**). On startup it automatically:

1. Locates the bundled `go-magic` backend executable.
2. Picks an available port (preferred `5000 → 5001 → 5002`, otherwise a random high ephemeral port).
3. Shows the window **immediately** while the backend starts in the background
   (health check budget: up to 60 seconds).
4. Loads the Go Magic web UI as soon as the backend answers.

### 3. Use it

Everything runs inside the window — the standard Go Magic web interface, no setup
required.

---

## Using the App

### Backend management

- The backend is **fully managed** — it starts with the app and stops when you close the window.
- **Restart from the UI**: if the backend becomes unresponsive, trigger the in-app restart (`restart_backend_cmd`) — no need to quit.
- **App info**: query version, git commit, and build metadata at any time via `get_app_info`.

### Links & navigation

- Links to `127.0.0.1` / `localhost` open **inside** the app.
- Any **external** link opens in your **system default browser**.

### Window & layout

- Default size is **1024×800** (minimum **800×600**).
- Position and size are **persisted across sessions** and restored on next launch, with Hi-DPI adaptation.
- A **maximized** window is restored as maximized: only the flag is remembered, while the underlying geometry stays at its pre-maximize size. (Persisting the maximized geometry instead would restore a monitor-sized *normal* window that lands a few pixels short because of the frame border.)

### Exiting

Closing the window quits the app — it saves the window state and gracefully stops the backend.

---

## Project Layout

```
go-magic-desktop/
├── src-tauri/                  # Rust shell + backend supervision
│   ├── src/main.rs             # Entry point (builder, menu, IPC commands)
│   ├── src/backend.rs          # Spawn / supervise / restart / stop the backend
│   ├── src/window_state.rs     # Persisted window geometry
│   ├── src/update.rs           # Hidden update-check window + dialog flow
│   ├── src/locales.rs          # Shell text tables per OS language
│   ├── src/tests.rs            # Rust unit tests
│   ├── build.rs                # Embeds version / commit / build-time metadata
│   ├── Cargo.toml              # Rust dependencies
│   ├── tauri.conf.json         # Tauri config (window, CSP, bundling)
│   ├── capabilities/           # Least-privilege permission sets
│   ├── icons/                  # Application icons
│   └── resources/              # Bundled backend binary (populated at build time)
├── scripts/sync-version.mjs    # Stamps the git tag into all version fields
├── scripts/release-tag.mjs     # Safe tagging: dodges skip-ci, verifies CI run
├── .github/workflows/build.yml # Multi-platform CI + release
└── package.json                # Node.js configuration
```

---

## Prerequisites

### Required software

| Tool | Version | Notes |
| --- | --- | --- |
| **Rust** | 1.77.2+ | `curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh` |
| **Node.js** | 18+ | |
| **Tauri CLI** | — | `npm install -g @tauri-apps/cli` |
| **Go** | 1.22+ | For building the backend — https://go.dev/dl/ |

### System dependencies

- **Windows** — Microsoft Visual Studio C++ Build Tools, WebView2 Runtime.
- **macOS** — Xcode Command Line Tools.
- **Linux** —
  ```bash
  sudo apt install libwebkit2gtk-4.1-dev libgtk-3-dev librsvg2-dev patchelf
  ```
  No OpenSSL development package is needed: neither the shell nor the Tauri crates
  it depends on link a TLS backend, so `openssl-sys`, `native-tls`, and `rustls`
  never enter the build.

---

## Development

```bash
# 1. Enter the project
cd go-magic-desktop

# 2. Install JS dependencies
npm install

# 3. Clone the Go Magic main repo (into the same parent dir)
cd ../ && git clone https://github.com/magicwubiao/go-magic.git
cd go-magic-desktop

# 4. Build the Go Magic backend into the resources dir
cd ../go-magic && go build -o ../go-magic-desktop/src-tauri/resources/go-magic ./cmd/magic

# 5. Run in dev mode
npm run dev
```

### Tests, formatting & linting

```bash
npm test               # cargo test — unit tests for pure helpers
npm run test:web       # node --test — update-check version comparison
npm run fmt            # cargo fmt
npm run clippy         # cargo clippy --all-targets -- -D warnings
npm run version:sync   # stamp current git tag into package.json / Cargo.toml / tauri.conf.json
```

CI enforces all four checks (`cargo fmt --check`, `cargo clippy -D warnings`,
`cargo test`, `npm run test:web`) in a dedicated, **blocking** lint job that
gates the multi-platform build.

---

## Building & Packaging

### Quick build

```bash
npm run build          # build frontend + package the desktop app
npm run build:linux    # or target a specific platform
```

### Step-by-step build

```bash
# 1. Build the frontend
cd ../go-magic/web && npm run build

# 2. Build the backend
cd ../go-magic && go build -o ../go-magic-desktop/src-tauri/resources/go-magic ./cmd/magic

# 3. Package the desktop app
cd ../go-magic-desktop && tauri build
```

### Multi-platform build

Tauri apps aren't practical to cross-compile, so each platform is built on its own
runner (or machine) via the npm scripts:

```bash
npm run build:windows    # x86_64-pc-windows-msvc
npm run build:macos      # x86_64-apple-darwin
npm run build:macos-arm  # aarch64-apple-darwin
npm run build:linux      # x86_64-unknown-linux-gnu
```

CI mirrors this for all four targets — just push a tag.

### Build output

Installers land in:

| Platform | Location |
| --- | --- |
| Windows NSIS | `src-tauri/target/release/bundle/nsis/*.exe` |
| macOS | `src-tauri/target/release/bundle/dmg/*.dmg` |
| Linux AppImage | `src-tauri/target/release/bundle/appimage/*.AppImage` |
| Linux DEB | `src-tauri/target/release/bundle/deb/*.deb` |

---

## How It Works

### Go Magic integration

The Tauri app orchestrates the whole lifecycle automatically:

1. **Detect** the go-magic executable in the `resources` directory.
2. **Start** `go-magic server --port <PORT>`.
3. **Health-check** — wait for readiness (60s budget, then show an error and exit).
4. **Load** `http://127.0.0.1:<PORT>/` in the WebView.
5. **Show** the main window and focus it.
6. **Shut down** the backend on window close.

### Port priority

Preferred ports are tried in order: `5000 → 5001 → 5002`. If all are taken, up to 64 random candidates are probed in the high ephemeral range (`49152–65535`). The randomization keeps two instances (or anything else scanning a fixed list) from always settling on the same candidate — the old fixed fallbacks (`8080`/`3000`) sat exactly where dev servers like to bind.

### Process model

```
┌─────────────────────────────────────┐
│         Tauri Main Process          │
│  ┌─────────────────────────────┐   │
│  │   Rust Backend Manager      │   │
│  │  · Process spawn / kill     │   │
│  │  · Health check             │   │
│  │  · Port allocation          │   │
│  └─────────────┬───────────────┘   │
│                │                    │
│  ┌─────────────▼───────────────┐   │
│  │   go-magic Backend Process  │   │
│  │   (standalone subprocess)   │   │
│  └─────────────┬───────────────┘   │
│                │                    │
│  ┌─────────────▼───────────────┐   │
│  │   WebView (user interface)  │   │
│  └─────────────────────────────┘   │
└─────────────────────────────────────┘
```

### Tauri commands

| Command | Purpose |
| --- | --- |
| `get_backend_port` | Get the port the backend is running on |
| `restart_backend_cmd` | Restart the backend process |
| `get_app_info` | Get version, git commit, build time, and profile |
| `check_backend_health_cmd` | Check whether the backend is healthy |
| `notify_update_available` | Show the native "new version" dialog and open the download page |
| `update_check_finished` | Close the hidden update-check window (invoked by the page itself) |

---

## Configuration

### Tauri configuration

Edit `tauri.conf.json` to adjust window size/title, permission settings, and
packaging options.

### Environment variables

| Variable | Description |
| --- | --- |
| `GOMAGIC_PORT` | Backend listening port (also passed as `--port`) |
| `RUST_BACKTRACE` | Set to `1` for the backend **in debug builds only** |

Bundle-time metadata (`APP_VERSION`, `GIT_COMMIT`, `GIT_BRANCH`, `BUILD_TIME`,
`BUILD_PROFILE`) is injected by `src-tauri/build.rs` and surfaced through
`get_app_info`.

---

## Update Check

The app ships a lightweight "check & prompt" update flow — no in-place updater,
no extra dependencies:

1. At most once every **7 days** the shell opens a **hidden window**
   (`update-check`) that loads `src-tauri/splash/update-check.html`. The launch
   check is throttled: a successful automatic check stamps
   `update-check-state.json` in the app data dir, and later launches within the
   7-day window skip it. A failed check is not stamped, so it is retried on the
   next launch; the manual check (`Ctrl+Alt+U`) is never throttled.
2. The page fetches the update manifest from several sources in parallel — the
   GitHub Releases API (authoritative, never cached) plus `latest.json` on
   `master` via jsDelivr/Raw (fast in mainland China) — and takes the **highest**
   version it sees, compared against the running build (via `get_app_info`).
3. If a newer version exists, a **native dialog** offers to open the manifest's
   `downloadUrl` in the system browser. Otherwise the page stays silent.
4. Once the user dismisses that dialog (either button), the shell records the
   `(current -> latest)` pair in `update-notice.json` under the app data dir,
   and the automatic launch-time check stays silent for that pair — no popup on
   every start. The manual check (`Ctrl+Alt+U`) always prompts regardless, and
   the record stops matching (so prompts resume) after the app is upgraded or
   an even newer release ships.

A hidden window is used instead of the splash page because on warm starts the
backend binds its port almost immediately and the main window navigates away
within the first second, which would cut a splash-page fetch short. The check
therefore never delays startup and still runs to completion when scheduled; a
20s lifetime bound closes the hidden window even when the network hangs.

### Keyboard shortcuts

On Windows 10 the native menu bar is drawn by uxtheme with a light-gray
background (`#F0F0F0`) that clashes with the white webview page and cannot be
recoloured through Tauri, so the menu bar was removed and replaced with
**global shortcuts**:

| Shortcut | Action |
| --- | --- |
| `Ctrl+Alt+P` | Toggle always-on-top |
| `Ctrl+Alt+R` | Reload page |
| `Ctrl+Alt+U` | Check for updates (always reports the result) |
| `Ctrl+Alt+I` | About Go Magic (version / git commit / build time) |
| `Ctrl+Alt+L` | Open log directory |
| `Ctrl+Alt+D` | Open data directory |
| `Ctrl+Alt+B` | Restart backend service |
| `Ctrl+Alt+H` | Open online documentation |

Cut / copy / paste / select-all still use the standard webview shortcuts
(`Ctrl+C/V/X/A`), minimize / maximize use the native window buttons, and
quitting uses the window close button or `Alt+F4` (both shut the backend down
first). Shortcut registration is best-effort: a combination already taken by
another app is logged and skipped without blocking startup.

### Shipping an update

1. Tag a release — CI builds the installers, creates the GitHub Release, and
   **publishes `latest.json` on `master`** (with the tag version, the release
   page as `downloadUrl`, and the release body as `notes`), then purges the
   jsDelivr cache. See `publish-manifest` in `.github/workflows/build.yml`.
   Installed clients then prompt on their next launch — no manual step.
2. Non-tag builds never touch the manifest, so a broken master build can't
   advertise itself.

### Customizing

- **Manifest sources** — edit `MANIFEST_SOURCES` in
  `src-tauri/splash/update-check.html`. Each entry is `{ url, timeoutMs }`; the
  page fetches all of them and trusts the highest version, so a stale CDN can
  only under-report, never hide a release. Any URL returning the JSON below (or
  GitHub's `/releases/latest` payload) works: GitHub Raw, your own server,
  OSS/CDN.
- **Manifest format** — `{"version": "1.2.3", "downloadUrl": "https://…", "notes": "…"}`
  Versions compare per numeric segment (`v` prefixes tolerated); `downloadUrl`
  must be http(s) or the prompt is skipped.
- The whole check is best-effort: network failures, a missing manifest, or a
  hung fetch never block startup or surface errors.

---

## Security Model

- **CSP** — script/style/connect targets are restricted to the app itself and the
  local backend, plus `object-src 'none'`, `base-uri 'self'`, and
  `frame-ancestors 'none'`. `'unsafe-eval'` is disallowed; `'unsafe-inline'` is
  still required by the bundled UI's inline script/style, and `img-src` also allows
  `https:` and `data:`. `connect-src` additionally allows `https:` so the hidden
  update-check window can fetch the update manifest — this applies to local pages
  only, never to the remote backend UI.
- **Port binding** — the backend only ever binds `127.0.0.1`.
- **Permissions** — `src-tauri/capabilities/default.json` grants only `core:default`,
  and only to **local** content. The Go Magic UI is served by the bundled backend
  over `http://127.0.0.1:<port>`, which Tauri classifies as *remote* content — so
  the UI deliberately gets **no** access to Tauri commands or plugins. If that
  origin ever needs IPC, add an explicit `remote` capability rather than widening
  the default one.
- **No devtools in release** — the `devtools` cargo feature is off by default, and
  the window builder disables devtools when `debug_assertions` is off.
- **TLS-free** — the shell brings no HTTP client of its own; its only request
  (`GET /health` on `127.0.0.1`) goes over a raw socket. `Cargo.lock` carries no TLS
  crate at all (`openssl`, `native-tls`, `rustls`, `ring` are all absent), and the
  desktop build pulls in neither `reqwest` nor `hyper` — Tauri only needs them for
  non-desktop targets.
- **External links** — only `http`/`https` URLs are handed to the OS.

---

## Logs & Troubleshooting

### Log locations

- **Windows** — `%APPDATA%/go-magic-desktop/logs/`
- **macOS** — `~/Library/Logs/go-magic-desktop/`
- **Linux** — `~/.local/share/go-magic-desktop/logs/`

### Log files

- `go-magic.log` — application main log
- `go-magic.log.0` — rotated log

### FAQ

**WebView2 missing (Windows)**
```powershell
winget install Microsoft.WebView2
```

**Backend fails to start**
1. Check that `src-tauri/resources/go-magic.exe` exists.
2. Review the error messages in the log files.
3. Verify the port isn't occupied.

**macOS security warning**
System Preferences → Security & Privacy → Allow anyway.

---

## CI/CD & Releases

Automated builds run on GitHub Actions:

- **lint** — `cargo fmt --check`, `cargo clippy -D warnings`, `cargo test`, and
  the node tests for the update-check version comparison (all blocking).
- **build** — multi-platform (Windows / macOS-x64 / macOS-arm64 / Linux) with npm +
  cargo caching, gated on the lint job, and a hard failure
  when a leg produces no installer.
- **release** — automated GitHub Release with checksums on tag push.

The backend is built from `magicwubiao/go-magic` at `GO_MAGIC_REF` (workflow input
or repository variable, default `main`) — pin it to a tag or commit SHA for
reproducible builds.

macOS builds are signed and notarized automatically when the `APPLE_CERTIFICATE`,
`APPLE_CERTIFICATE_PASSWORD`, `APPLE_SIGNING_IDENTITY`, `APPLE_ID`,
`APPLE_PASSWORD`, and `APPLE_TEAM_ID` secrets exist, and are skipped silently when
they don't.

---

## Versioning

Versions are derived **entirely from git tags** — no version field in any config
file is maintained by hand. `package.json`, `Cargo.toml`, and `tauri.conf.json`
all keep a placeholder `0.0.0`.

At build time, `build.rs` decides `APP_VERSION`: on tag pushes CI first runs
`scripts/sync-version.mjs <tag>` to stamp the tag into `package.json`,
`src-tauri/Cargo.toml`, `src-tauri/tauri.conf.json`, and `latest.json` (the
update-check manifest); `build.rs` then prefers the stamped `Cargo.toml`
version. Local builds (where `Cargo.toml` is still the `0.0.0` placeholder)
fall back to `git describe --tags`. Preferring the stamped version matters:
when two tags point at the same commit, `git describe` silently resolves to
the *older* one — v0.6.23 and v0.6.24 shared a commit, so the "0.6.24"
installers reported themselves as 0.6.23 and nagged about updates forever.

### Release flow

Use the helper script — it sidesteps GitHub's silent `[skip ci]` trap, pushes via
proxy, and verifies that CI was actually triggered:

```bash
npm run release -- v1.0.0            # wraps scripts/release-tag.mjs
npm run release -- v1.0.0 --dry-run  # preview without changing anything
```

> **Why**: GitHub skips the tag-push workflow entirely (with no run recorded)
> when the commit a tag points at contains `[skip ci]` / `[no ci]` /
> `[skip actions]` / `skip-checks:true`. CI's automated `latest.json` commit used
> to carry that marker, so tagging on top of it looked like "tag did nothing".
> The script walks back from HEAD to the nearest clean commit and confirms the
> run on the CI side. Proxy defaults to `http://127.0.0.1:7897`; override with
> `RELEASE_PROXY` or pass `--no-proxy`.

Manual tagging is fine too, but **make sure the base commit has no skip marker**:

```bash
git log -1 --format=%B HEAD | grep -iE '\[(skip ci|no ci|skip actions)\]|skip-checks' && echo "dirty base, pick another" || true
git tag -a v1.0.0 -m v1.0.0
git push origin v1.0.0
```

CI then builds for Windows, macOS (x64 + arm64), and Linux, and creates a GitHub
Release with checksums.

### Local builds

Builds without a tag produce version `0.0.0-dev`. To build with a specific version,
create a tag first:

```bash
git tag v0.5.1
npm run build
```

---

## License & Contributing

- **License**: MIT
- **Contributing**: Issues and Pull Requests are welcome!