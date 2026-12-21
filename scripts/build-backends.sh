#!/usr/bin/env bash
# 把 go-magic 后端交叉编译到 mygo 的平台资源目录。
#
# mygo 的平台资源约定（resources/<os>-<arch>/），打包后会合并到安装目录的 backend/：
#   resources/windows-amd64/backend/go-magic.exe
#   resources/windows-arm64/backend/go-magic.exe
#   resources/darwin-amd64/backend/go-magic
#   resources/darwin-arm64/backend/go-magic
#   resources/linux-amd64/backend/go-magic
#   resources/linux-arm64/backend/go-magic
# mygo build 会按目标平台把这些目录合并进对应安装包（安装目录/backend/go-magic），
# 实现"一个后端二进制/平台"，同时不把后端和主程序混在安装根目录。

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; NC='\033[0m'
ok()   { echo -e "${GREEN}$*${NC}"; }
info() { echo -e "${YELLOW}$*${NC}"; }
die()  { echo -e "${RED:-$YELLOW}$*${NC}" >&2; exit 1; }

GO_MAGIC_DIR="${GO_MAGIC_DIR:-$ROOT/../go-magic}"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-sum.golang.google.cn}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

# 目标列表：GOOS/GOARCH -> 资源目录名 -> 输出文件名
TARGETS=(
  "windows/amd64"
  "windows/arm64"
  "darwin/amd64"
  "darwin/arm64"
  "linux/amd64"
  "linux/arm64"
)

# 可通过参数只构建指定目标（空格分隔，如 "windows/amd64 linux/amd64"）
if [ "$#" -gt 0 ]; then
  TARGETS=("$@")
fi

if [ ! -f "$GO_MAGIC_DIR/go.mod" ]; then
  echo "错误：未找到 go-magic 源码：$GO_MAGIC_DIR/go.mod" >&2
  echo "请设置 GO_MAGIC_DIR 指向 go-magic 源码目录。" >&2
  exit 1
fi

# 后端用 //go:embed all:dist 嵌入 Web UI，而 internal/server/dist 被 go-magic
# 的 .gitignore 忽略，CI 全新 clone 后该目录并不存在；直接 go build 会失败：
#   internal/server/server.go:50:12: pattern all:dist: no matching files found
# 复用 go-magic 官方的 gm_ensure_web_dist：缺失或前端源码更新时才构建，
# 避免在桌面仓库重复维护 npm ci / npm run build 逻辑。
COMMON_SH="$GO_MAGIC_DIR/scripts/lib/common.sh"
if [ ! -f "$COMMON_SH" ]; then
  echo "错误：未找到 go-magic 构建库：$COMMON_SH（go-magic 版本过旧？）" >&2
  exit 1
fi
# shellcheck source=/dev/null
source "$COMMON_SH"
gm_ensure_web_dist || die "构建 go-magic Web UI 失败（go:embed all:dist 依赖它）"

build_target() {
  local target="$1"
  local goos="${target%/*}"
  local goarch="${target#*/}"
  local outdir="$ROOT/resources/${goos}-${goarch}/backend"
  local name="go-magic"
  [ "$goos" = "windows" ] && name="go-magic.exe"

  mkdir -p "$outdir"
  info "==> 编译后端 ${goos}/${goarch} -> resources/${goos}-${goarch}/backend/${name}"
  (
    cd "$GO_MAGIC_DIR"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -ldflags="-s -w" -o "$outdir/$name" ./cmd/magic
  )
  ok "    ✓ ${goos}/${goarch} ($(du -h "$outdir/$name" | cut -f1))"
}

for t in "${TARGETS[@]}"; do
  build_target "$t"
done

# 兼容开发期：把当前平台后端也放到 resources/ 根目录（go run / go test 直接使用；
# 该位置已被 mygo.config.ts 的 resourcesExclude 排除，不会进安装包）。
HOST_GOOS="$(go env GOOS)"
HOST_GOARCH="$(go env GOARCH)"
HOST_NAME="go-magic"
[ "$HOST_GOOS" = "windows" ] && HOST_NAME="go-magic.exe"
HOST_SRC="$ROOT/resources/${HOST_GOOS}-${HOST_GOARCH}/backend/${HOST_NAME}"
if [ -f "$HOST_SRC" ]; then
  cp -f "$HOST_SRC" "$ROOT/resources/${HOST_NAME}"
  ok "==> 当前平台后端就位：resources/${HOST_NAME}"
fi

ok "全部后端编译完成。"
