#!/usr/bin/env bash
# 构建节点已经随包提供的 Linux/amd64 静态程序，或为 SA_AUDIT_BIN 提前构建兼容程序。
# 默认写入 bin/sa-audit 并更新 bin/SHA256SUMS。指定输出路径时允许通过 GOOS/GOARCH 选择平台。
set -euo pipefail

GO_TOOLCHAIN=go1.26.0
build_os=linux
build_arch=amd64
if [ "$#" -gt 0 ]; then
    build_os="${GOOS:-linux}"
    build_arch="${GOARCH:-amd64}"
fi

root="$(cd "$(dirname "$0")" && pwd)"
out="${1:-$root/bin/sa-audit}"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac

cd "$root/sa_vendor/sa-audit"
GOTOOLCHAIN="$GO_TOOLCHAIN" GOFLAGS=-mod=readonly CGO_ENABLED=0 \
    GOOS="$build_os" GOARCH="$build_arch" GOAMD64=v1 \
    go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$out" ./cmd/sa-audit

if [ $# -eq 0 ]; then
    cd "$root/bin"
    if command -v sha256sum >/dev/null; then sha256sum sa-audit > SHA256SUMS; else shasum -a 256 sa-audit > SHA256SUMS; fi
    cat SHA256SUMS
fi
