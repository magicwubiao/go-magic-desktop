#!/usr/bin/env bash
# Go Magic Desktop (mygo edition) 构建脚本
#
# 用法：
#   ./build.sh              # 开发构建：编译后端 + 桌面壳到项目根目录
#   ./build.sh release      # 用 mygo CLI 打包各平台安装包（输出到 dist/）
#
# 环境变量：
#   GO_MAGIC_DIR   go-magic 源码目录（默认 ../go-magic）
#   VERSION        应用版本（默认取 git tag 或 dev）
set -e

# 项目根目录（本脚本所在目录），转成绝对路径
ROOT="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT"

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; NC='\033[0m'
ok()   { echo -e "${GREEN}$*${NC}"; }
info() { echo -e "${YELLOW}$*${NC}"; }

GO_MAGIC_DIR="${GO_MAGIC_DIR:-$ROOT/../go-magic}"
_version_from_git="$(git describe --tags --abbrev=0 2>/dev/null | sed 's/^v//' || true)"
VERSION="${VERSION:-${_version_from_git:-dev}}"
GIT_COMMIT="$(git rev-parse --short=8 HEAD 2>/dev/null || echo unknown)"
GIT_COMMIT="${GIT_COMMIT:-unknown}"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

LDFLAGS="-X main.appVersion=${VERSION} -X main.gitCommit=${GIT_COMMIT} -X main.buildTime=${BUILD_TIME}"

info "==> 版本 ${VERSION} (${GIT_COMMIT})"

# mygo v0.11.1 需要 Go 1.27.3+，Go 会自动切换工具链；确保代理/校验可用。
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
export GOSUMDB="${GOSUMDB:-sum.golang.google.cn}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

# 判断可执行文件后缀
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) EXT=".exe" ;;
  *) EXT="" ;;
esac

# 1) 构建后端二进制到 resources/
info "==> 构建 go-magic 后端 -> resources/go-magic${EXT}"
if [ -f "$GO_MAGIC_DIR/go.mod" ]; then
    (cd "$GO_MAGIC_DIR" && go build -o "$ROOT/resources/go-magic${EXT}" ./cmd/magic)
    ok "    后端就绪：$ROOT/resources/go-magic${EXT}"
else
    if [ -f "$ROOT/resources/go-magic${EXT}" ]; then
        ok "    跳过构建：使用已有 resources/go-magic${EXT}"
    else
        echo "错误：未找到 go-magic 源码，且 resources/ 中没有后端二进制。" >&2
        exit 1
    fi
fi

if [ "$1" = "release" ]; then
    # 2) 正式打包：mygo CLI 读取 mygo.json，产出各平台安装包到 dist/
    info "==> mygo 打包（各平台）"
    go run github.com/egoist/mygo/cmd/mygo@v0.11.1 build
    ok "==> 安装包输出到 dist/"
else
    # 2) 开发构建：直接 go build，注入版本信息
    info "==> 构建桌面壳 -> go-magic-desktop${EXT}"
    go build -ldflags "$LDFLAGS" -o "go-magic-desktop${EXT}" .
    ok "==> 完成：go-magic-desktop${EXT}"
fi
