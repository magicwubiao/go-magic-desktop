#!/usr/bin/env bash
# Go Magic Desktop 构建与发布脚本
#
# 用法：
#   ./build.sh                     开发构建：编译当前平台后端 + 桌面壳到项目根目录
#   ./build.sh release             release 构建：交叉编译全部平台后端 + mygo 打包到 dist/
#   ./build.sh release --upload    release 构建并上传到 GitHub draft release（需 secrets）
#
# 关键环境变量：
#   VERSION                  应用版本（默认取 git tag，否则 mygo.config.ts 的 version）
#   GO_MAGIC_DIR             go-magic 源码目录（默认 ../go-magic）
#   MYGO_UPDATER_PRIVATE_KEY 更新签名私钥内容（release 启用签名更新时必需）
#   WINDOWS_CERTIFICATE_FILE Windows .pfx 证书路径（启用 Authenticode 签名）
#   MYGO_WINDOWS_CERTIFICATE_PASSWORD  .pfx 密码
#   MACOS_SIGNING_IDENTITY    macOS Developer ID 签名身份（在 Mac 上）
#   NOTARY_KEYCHAIN_PROFILE   macOS 公证 keychain profile
#   SKIP_INSTALLER / SKIP_DMG / SKIP_NOTARIZE   跳过对应打包步骤（本地冒烟测试用）

set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; NC='\033[0m'
ok()   { echo -e "${GREEN}$*${NC}"; }
info() { echo -e "${YELLOW}$*${NC}"; }
die()  { echo -e "${RED}$*${NC}" >&2; exit 1; }

export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-sum.golang.google.cn}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

GO_MAGIC_DIR="${GO_MAGIC_DIR:-$ROOT/../go-magic}"
MYGO_VERSION_PKG="github.com/egoist/mygo/cmd/mygo@v0.11.1"

# 版本：优先显式 VERSION，其次最近的 v* tag，否则交给 mygo.config.ts 的默认值。
_version_from_git="$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null | sed 's/^v//' || true)"
VERSION="${VERSION:-${_version_from_git:-}}"
GIT_COMMIT="$(git rev-parse --short=8 HEAD 2>/dev/null || echo unknown)"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# 后端源码提交：写入关于信息，便于核对发布产物对应哪个 go-magic 版本。
BACKEND_COMMIT="$(git -C "$GO_MAGIC_DIR" rev-parse --short=8 HEAD 2>/dev/null || echo unknown)"
# 让 main.go 里的 about 信息与发布版本一致。
export MYGO_LDFLAGS="${MYGO_LDFLAGS:-}-X main.appVersion=${VERSION:-dev} -X main.gitCommit=${GIT_COMMIT:-unknown} -X main.buildTime=${BUILD_TIME} -X main.backendCommit=${BACKEND_COMMIT:-unknown}"

info "==> 版本 ${VERSION:-<config 默认>} (${GIT_COMMIT:-unknown}) 后端 ${BACKEND_COMMIT:-unknown}"

case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) EXT=".exe" ;;
  *) EXT="" ;;
esac

JSON_VERSION_ARGS=()
[ -n "$VERSION" ] && JSON_VERSION_ARGS=(-version "$VERSION")

cmd="${1:-dev}"

if [ "$cmd" = "dev" ]; then
  info "==> [dev] 构建当前平台后端"
  if [ -f "$GO_MAGIC_DIR/go.mod" ]; then
    # go:embed all:dist 需要 Web UI 产物；dist 被 go-magic 忽略，全新 clone 后不存在。
    # 复用 go-magic 官方 helper（缺失/过期时才构建），保证 go build 能找到 dist。
    COMMON_SH="$GO_MAGIC_DIR/scripts/lib/common.sh"
    [ -f "$COMMON_SH" ] || die "未找到 go-magic 构建库：$COMMON_SH（go-magic 版本过旧？）"
    # shellcheck source=/dev/null
    source "$COMMON_SH"
    gm_ensure_web_dist || die "构建 go-magic Web UI 失败（go:embed all:dist 依赖它）"
    (cd "$GO_MAGIC_DIR" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$ROOT/resources/go-magic${EXT}" ./cmd/magic)
    ok "    后端就绪：resources/go-magic${EXT}"
  elif [ ! -f "$ROOT/resources/go-magic${EXT}" ]; then
    die "未找到 go-magic 源码，且 resources/ 中没有后端二进制。"
  fi

  info "==> [dev] 构建桌面壳 -> go-magic-desktop${EXT}"
  go build -ldflags "-X main.appVersion=${VERSION:-dev} -X main.gitCommit=${GIT_COMMIT:-unknown} -X main.buildTime=${BUILD_TIME} -X main.backendCommit=${BACKEND_COMMIT:-unknown}" -o "go-magic-desktop${EXT}" .
  ok "==> 完成：go-magic-desktop${EXT}"
  exit 0
fi

if [ "$cmd" != "release" ]; then
  die "未知命令：$cmd（可用：dev | release）"
fi

# ---------------- release ----------------
command -v node >/dev/null 2>&1 || die "release 需要 Node.js 22.6+ 来求值 mygo.config.ts"

# PLATFORMS 决定本次构建的目标平台（逗号分隔 GOOS/GOARCH）。
# CI 里每个 runner 只构建自己的平台；本地不设置则构建全部六个。
PLATFORMS="${PLATFORMS:-darwin/arm64,darwin/amd64,windows/amd64,windows/arm64,linux/amd64,linux/arm64}"

# 把逗号分隔的 GOOS/GOARCH 转成空格分隔，传给 build-backends.sh。
BACKEND_TARGETS="$(echo "$PLATFORMS" | tr ',' ' ')"

info "==> [release] 交叉编译后端：${BACKEND_TARGETS}"
GO_MAGIC_DIR="$GO_MAGIC_DIR" ./scripts/build-backends.sh $BACKEND_TARGETS

# 组装 mygo build 参数。
MYGO_ARGS=(build -platform "$PLATFORMS" "${JSON_VERSION_ARGS[@]}")

[ "${SKIP_INSTALLER:-0}" = "1" ] && MYGO_ARGS+=(-skip-installer)
[ "${SKIP_DMG:-0}" = "1" ] && MYGO_ARGS+=(-skip-dmg)
[ "${SKIP_NOTARIZE:-0}" = "1" ] && MYGO_ARGS+=(-skip-notarize)
[ "${2:-}" = "--upload" ] && MYGO_ARGS+=(-upload)

info "==> [release] mygo build ${MYGO_ARGS[*]}"
go run "$MYGO_VERSION_PKG" "${MYGO_ARGS[@]}"

ok "==> release 完成，产物在 dist/"
