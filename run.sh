#!/usr/bin/env bash
# LineBench 本地调试运行脚本:
# 自动注入 BuildTime 与 GitCommit 信息并通过 go run 运行根目录入口, 透传全部 CLI 参数.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

log_info() {
  printf '[%s] [INFO] %s\n' "$(date -u +"%Y-%m-%d %H:%M:%S UTC")" "$1"
}

log_error() {
  printf '[%s] [ERROR] %s\n' "$(date -u +"%Y-%m-%d %H:%M:%S UTC")" "$1" >&2
}

trap 'log_error "Run aborted unexpectedly at line $LINENO."' ERR

cd "${ROOT_DIR}"

COMMIT_HASH="${COMMIT_HASH:-$(git -C "${ROOT_DIR}" rev-parse --short=7 HEAD 2>/dev/null || echo "unknown")}"
BUILD_TIME="${BUILD_TIME:-$(date -u +"%Y-%m-%dT%H:%M:%SZ")}"
LDFLAGS="-X linebench/internal/global.BuildTime=${BUILD_TIME} -X linebench/internal/global.GitCommit=${COMMIT_HASH}"

log_info "Resolved build metadata: GitCommit=${COMMIT_HASH}, BuildTime=${BUILD_TIME}"
log_info "Running LineBench from ${ROOT_DIR}..."

exec go run -ldflags "${LDFLAGS}" . "$@"
