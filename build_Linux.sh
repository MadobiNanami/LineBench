#!/usr/bin/env bash
# LineBench Linux 多架构纯静态构建与打包脚本:
# 可选执行 go vet 与单元测试, 使用 CGO_ENABLED=0 交叉编译 Linux.{x86_64, aarch64, armv7, x86}
# 产物至 out/Linux/<arch> 并打包为 tar.gz 与 SHA256SUMS-Linux.txt 输出至 DIST_DIR.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BINARY_NAME="${BINARY_NAME:-linebench}"
DIST_DIR="${DIST_DIR:-${ROOT_DIR}/dist/Linux}"
VERSION_TAG="${VERSION_TAG:-}"
RUN_TESTS="${RUN_TESTS:-0}"
SKIP_ARCHIVE="${SKIP_ARCHIVE:-0}"
WRITE_CHECKSUMS="${WRITE_CHECKSUMS:-1}"
TARGET_ARCHS="${TARGET_ARCHS:-}"

log_info() {
  printf '[%s] [INFO] %s\n' "$(date -u +"%Y-%m-%d %H:%M:%S UTC")" "$1"
}

log_warn() {
  printf '[%s] [WARN] %s\n' "$(date -u +"%Y-%m-%d %H:%M:%S UTC")" "$1" >&2
}

log_error() {
  printf '[%s] [ERROR] %s\n' "$(date -u +"%Y-%m-%d %H:%M:%S UTC")" "$1" >&2
}

trap 'log_error "Linux multi-arch build aborted unexpectedly at line $LINENO."' ERR

cd "${ROOT_DIR}"

if [[ "${RUN_TESTS}" == "1" ]]; then
  log_info "Running go vet and unit tests..."
  go vet ./...
  go test -count=1 ./...
fi

COMMIT_HASH="${COMMIT_HASH:-$(git -C "${ROOT_DIR}" rev-parse --short=7 HEAD 2>/dev/null || echo "unknown")}"
BUILD_TIME="${BUILD_TIME:-$(date -u +"%Y-%m-%dT%H:%M:%SZ")}"
LDFLAGS="-s -w -X linebench/internal/global.BuildTime=${BUILD_TIME} -X linebench/internal/global.GitCommit=${COMMIT_HASH}"
if [[ -n "${VERSION_TAG}" ]]; then
  LDFLAGS="${LDFLAGS} -X linebench/internal/global.Version=${VERSION_TAG#v}"
fi
SUPPORTED_PLATFORMS="$(go tool dist list)"

log_info "Resolved build metadata: GitCommit=${COMMIT_HASH}, BuildTime=${BUILD_TIME}"

if [[ "${SKIP_ARCHIVE}" != "1" ]]; then
  mkdir -p "${DIST_DIR}"
  DIST_ABS="$(cd "${DIST_DIR}" && pwd)"
fi

ARCHIVE_PREFIX=""
if [[ -n "${VERSION_TAG}" ]]; then
  ARCHIVE_PREFIX="-${VERSION_TAG}"
fi

# 目标列表: ARCH_LABEL|GOARCH|GOARM
TARGETS=(
  "x86_64|amd64|"
  "aarch64|arm64|"
  "armv7|arm|7"
  "x86|386|"
)

BUILT_FILES=()
for entry in "${TARGETS[@]}"; do
  IFS='|' read -r ARCH_LABEL TARGET_GOARCH TARGET_GOARM <<< "${entry}"
  if [[ -n "${TARGET_ARCHS}" ]] && ! printf ' %s ' "${TARGET_ARCHS//,/ }" | grep -q " ${ARCH_LABEL} "; then
    continue
  fi
  PLATFORM_KEY="linux/${TARGET_GOARCH}"

  if ! printf '%s\n' "${SUPPORTED_PLATFORMS}" | grep -qx "${PLATFORM_KEY}"; then
    log_warn "Skipping Linux.${ARCH_LABEL} (${PLATFORM_KEY}): unsupported by $(go version)."
    continue
  fi

  STAGE_DIR="${ROOT_DIR}/out/Linux/${ARCH_LABEL}"
  rm -rf "${STAGE_DIR}"
  mkdir -p "${STAGE_DIR}"

  log_info "Compiling Linux.${ARCH_LABEL} (${PLATFORM_KEY}${TARGET_GOARM:+/v${TARGET_GOARM}})..."
  if [[ -n "${TARGET_GOARM}" ]]; then
    CGO_ENABLED=0 GOOS=linux GOARCH="${TARGET_GOARCH}" GOARM="${TARGET_GOARM}" \
      go build -trimpath -ldflags "${LDFLAGS}" -o "${STAGE_DIR}/${BINARY_NAME}" .
  else
    CGO_ENABLED=0 GOOS=linux GOARCH="${TARGET_GOARCH}" \
      go build -trimpath -ldflags "${LDFLAGS}" -o "${STAGE_DIR}/${BINARY_NAME}" .
  fi

  chmod +x "${STAGE_DIR}/${BINARY_NAME}"
  if [[ -f "${ROOT_DIR}/config.example.json" ]]; then
    cp "${ROOT_DIR}/config.example.json" "${STAGE_DIR}/config.example.json"
  fi
  if [[ -d "${ROOT_DIR}/deploy" ]]; then
    cp -R "${ROOT_DIR}/deploy" "${STAGE_DIR}/deploy"
  fi

  if [[ "${SKIP_ARCHIVE}" != "1" ]]; then
    ARCHIVE_NAME="${BINARY_NAME}${ARCHIVE_PREFIX}-Linux-${ARCH_LABEL}.tar.gz"
    ARCHIVE_PATH="${DIST_ABS}/${ARCHIVE_NAME}"
    tar -czf "${ARCHIVE_PATH}" -C "${STAGE_DIR}" .
    BUILT_FILES+=("${ARCHIVE_NAME}")
    log_info "Packaged ${ARCHIVE_PATH}"
  fi
done

if [[ "${SKIP_ARCHIVE}" != "1" && "${WRITE_CHECKSUMS}" == "1" && ${#BUILT_FILES[@]} -gt 0 ]]; then
  (cd "${DIST_ABS}" && sha256sum "${BUILT_FILES[@]}" > SHA256SUMS-Linux.txt)
  log_info "Linux build complete. Artifacts in ${DIST_ABS}:"
  ls -lh "${DIST_ABS}"
fi
