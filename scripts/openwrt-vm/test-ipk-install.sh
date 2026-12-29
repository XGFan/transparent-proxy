#!/usr/bin/env bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/env.sh"

CURL_BIN="${CURL_BIN:-curl}"
SSH_BIN="${SSH_BIN:-ssh}"
SCP_BIN="${SCP_BIN:-scp}"

VERSION="v0.0.0-test"
SERVICE_ONLY=0
KEEP_DIST_OUTPUT="${KEEP_DIST_OUTPUT:-0}"

SERVICE_IPK=""
BUILD_OUTPUT_ROOT=""
GUEST_STAGE=""
TMP_DIR=""

EVIDENCE_DIR="${OPENWRT_VM_REPO_ROOT}/.sisyphus/evidence"
EVIDENCE_FILE="${EVIDENCE_DIR}/task-10-service-only.txt"

SSH_BASE=()
SCP_BASE=()

log() {
  printf '[test-ipk-install] %s\n' "$*" >&2
}

fail() {
  printf '[test-ipk-install][ERROR] %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: bash scripts/openwrt-vm/test-ipk-install.sh --service-only [--version <vX.Y.Z>]

Options:
  --service-only      Run Task 10 service-only opkg install regression
  --version VERSION   Package version to build (default: v0.0.0-test)
  -h, --help          Show this help
EOF
}

cleanup() {
  local exit_code=$?

  if [[ -n "${TMP_DIR}" && -d "${TMP_DIR}" ]]; then
    rm -rf "${TMP_DIR}"
  fi

  if [[ "${KEEP_DIST_OUTPUT}" != "1" && -n "${BUILD_OUTPUT_ROOT}" && -d "${BUILD_OUTPUT_ROOT}" ]]; then
    rm -rf "${BUILD_OUTPUT_ROOT}"
  fi

  trap - EXIT
  exit "${exit_code}"
}
trap cleanup EXIT

parse_args() {
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --service-only)
        SERVICE_ONLY=1
        shift
        ;;
      --version)
        [[ $# -ge 2 ]] || fail '--version 缺少值'
        VERSION="$2"
        shift 2
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      *)
        usage
        fail "未知参数: $1"
        ;;
    esac
  done

  (( SERVICE_ONLY == 1 )) || fail '当前 Task 10 仅支持 --service-only 模式'
}

resolve_command() {
  local cmd="$1"

  if [[ "${cmd}" == */* ]]; then
    [[ -x "${cmd}" ]] || return 1
    printf '%s\n' "${cmd}"
    return 0
  fi

  command -v "${cmd}"
}

prepare_tools() {
  CURL_BIN="$(resolve_command "${CURL_BIN}")" || fail "缺少 curl 可执行文件: ${CURL_BIN}"
  SSH_BIN="$(resolve_command "${SSH_BIN}")" || fail "缺少 ssh 可执行文件: ${SSH_BIN}"
  SCP_BIN="$(resolve_command "${SCP_BIN}")" || fail "缺少 scp 可执行文件: ${SCP_BIN}"
  [[ -f "${OPENWRT_TEST_KEY_PATH}" ]] || fail "测试 SSH 私钥不存在: ${OPENWRT_TEST_KEY_PATH}"

  mkdir -p "${OPENWRT_VM_RUN_DIR}" "${OPENWRT_VM_LOG_DIR}" "${EVIDENCE_DIR}"
  TMP_DIR="$(mktemp -d "${OPENWRT_VM_RUN_DIR}/task10-service-only.XXXXXX")"

  SSH_BASE=(
    "${SSH_BIN}"
    -o StrictHostKeyChecking=no
    -o UserKnownHostsFile=/dev/null
    -o ConnectTimeout=5
    -o BatchMode=yes
    -i "${OPENWRT_TEST_KEY_PATH}"
    -p "${SSH_PORT}"
    "root@${QEMU_HOST}"
  )

  SCP_BASE=(
    "${SCP_BIN}"
    -O
    -o StrictHostKeyChecking=no
    -o UserKnownHostsFile=/dev/null
    -o ConnectTimeout=5
    -o BatchMode=yes
    -i "${OPENWRT_TEST_KEY_PATH}"
    -P "${SSH_PORT}"
  )
}

run_ssh() {
  "${SSH_BASE[@]}" "$@"
}

run_scp() {
  "${SCP_BASE[@]}" "$@"
}

build_service_ipk() {
  BUILD_OUTPUT_ROOT="${OPENWRT_VM_REPO_ROOT}/dist/ipk/${VERSION}"
  rm -rf "${BUILD_OUTPUT_ROOT}"

  log "构建 service ipk（version=${VERSION}）"
  bash "${OPENWRT_VM_REPO_ROOT}/scripts/build-openwrt-ipk.sh" \
    --version "${VERSION}" \
    --package transparent-proxy \
    --skip-frontend

  shopt -s nullglob
  local matches=("${BUILD_OUTPUT_ROOT}/artifacts/transparent-proxy_"*.ipk)
  shopt -u nullglob
  [[ ${#matches[@]} -eq 1 ]] || fail "service ipk 数量异常，期望 1 个，实际 ${#matches[@]}"
  SERVICE_IPK="${matches[0]}"
}

wait_for_api_ready() {
  local url="${TP_API_BASE_URL}/api/status"
  local body_file="${TMP_DIR}/api-status.body"
  local status=''
  local attempt

  for attempt in $(seq 1 30); do
    status="$(${CURL_BIN} -sS -o "${body_file}" -w '%{http_code}' --connect-timeout 2 --max-time 5 "${url}" || true)"
    if [[ "${status}" == '200' ]]; then
      printf '%s\n' "${status}"
      return 0
    fi
    sleep 1
  done

  fail "service health check 失败: ${url} 最终状态 ${status:-<empty>}"
}

record_service_health() {
  {
    printf '\n== service health ==\n'
    printf 'api-url=%s/api/status\n' "${TP_API_BASE_URL}"
    printf 'api-status=200\n'
    printf 'api-response=%s\n' "$(tr '\n' ' ' < "${TMP_DIR}/api-status.body")"
  } >> "${EVIDENCE_FILE}"
}

install_service_only_package() {
  GUEST_STAGE="/tmp/task10-service-only"
  run_ssh "rm -rf '${GUEST_STAGE}' && mkdir -p '${GUEST_STAGE}'"
  run_scp "${SERVICE_IPK}" "root@${QEMU_HOST}:${GUEST_STAGE}/service.ipk"

  run_ssh sh -s -- "${GUEST_STAGE}" "${OPENWRT_GUEST_SERVER}" "${OPENWRT_GUEST_CONFIG}" "${OPENWRT_GUEST_INITD}" > "${EVIDENCE_FILE}" <<'EOF'
set -eu

guest_stage="$1"
guest_server="$2"
guest_config="$3"
guest_initd="$4"
expected_service_command="/usr/bin/transparent-proxy -c /etc/transparent-proxy/config.yaml"

remove_package() {
  package_name="$1"
  opkg remove "${package_name}" >/dev/null 2>&1 || true
  rm -f /usr/lib/opkg/info/${package_name}.*
}

reset_guest_layout() {
  if [ -x /etc/init.d/transparent-proxy ]; then
    /etc/init.d/transparent-proxy stop >/dev/null 2>&1 || true
    /etc/init.d/transparent-proxy disable >/dev/null 2>&1 || true
  fi

  killall server >/dev/null 2>&1 || true
  killall -9 server >/dev/null 2>&1 || true

  remove_package transparent-proxy
  remove_package luci-app-transparent-proxy

  if [ -f /usr/lib/opkg/status ]; then
    status_tmp="/usr/lib/opkg/status.task10.reset.$$"
    awk -v RS='' -v ORS='\n\n' '\
$0 !~ /^Package: transparent-proxy(\n|$)/ && \
$0 !~ /^Package: luci-app-transparent-proxy(\n|$)/\
' /usr/lib/opkg/status > "${status_tmp}"
    mv "${status_tmp}" /usr/lib/opkg/status
  fi

  for path in \
    /usr/share/luci/menu.d/transparent-proxy.json \
    /usr/share/rpcd/acl.d/luci-app-transparent-proxy.json \
    /www/luci-static/resources/view/transparent-proxy/index.js \
    /etc/init.d/transparent-proxy \
    /etc/hotplug.d/iface/80-ifup-wan \
    /usr/share/transparent-proxy/policy-route.sh \
    /etc/nftables.d/direct_dst.nft \
    /etc/nftables.d/direct_src.nft \
    /etc/nftables.d/proxy.nft \
    /etc/nftables.d/proxy_dst.nft \
    /etc/nftables.d/proxy_src.nft \
    /etc/nftables.d/reserved_ip.nft \
    /etc/nftables.d/v6block.nft \
    /etc/transparent-proxy/config.yaml \
    /usr/share/nftables.d/table-post/transparent.nft \
    /etc/transparent-proxy/state/managed-records.json \
    /var/run/transparent-proxy.pid
  do
    rm -f "${path}"
  done

  rm -f /tmp/luci-indexcache.*
  rm -rf /tmp/luci-modulecache/
  rmdir /www/luci-static/resources/view/transparent-proxy >/dev/null 2>&1 || true
  rmdir /www/luci-static/resources/view >/dev/null 2>&1 || true
  rmdir /etc/transparent-proxy/state >/dev/null 2>&1 || true
  rmdir /etc/transparent-proxy >/dev/null 2>&1 || true
}

assert_service_only_result() {
  test -x /usr/bin/transparent-proxy
  test -x "${guest_server}"
  test -f "${guest_config}"
  test -f "${guest_initd}"
  grep -F -- "${expected_service_command}" "${guest_initd}" >/dev/null
  "${guest_initd}" enabled >/dev/null 2>&1
  "${guest_initd}" running >/dev/null 2>&1

  for path in \
    /etc/hotplug.d/iface/80-ifup-wan \
    /usr/share/transparent-proxy/policy-route.sh \
    /etc/nftables.d/direct_dst.nft \
    /etc/nftables.d/proxy.nft
  do
    test -f "${path}"
  done

  test ! -e /usr/share/luci/menu.d/transparent-proxy.json
  test ! -e /usr/share/rpcd/acl.d/luci-app-transparent-proxy.json
  test ! -e /www/luci-static/resources/view/transparent-proxy/index.js
  opkg status luci-app-transparent-proxy >/tmp/task10-luci-status.$$ 2>&1 || true
  ! grep -F 'Status: install ok installed' /tmp/task10-luci-status.$$ >/dev/null
  rm -f /tmp/task10-luci-status.$$
}

reset_guest_layout
opkg install "${guest_stage}/service.ipk"
# 集合与 proxy.nft 由服务启动后写出，proxy.nft 最后写
i=0
while [ ! -f /etc/nftables.d/proxy.nft ] && [ "$i" -lt 30 ]; do i=$((i + 1)); sleep 1; done
assert_service_only_result

printf '== install command ==\n'
printf 'opkg install %s/service.ipk\n' "${guest_stage}"
printf '\n== opkg status transparent-proxy ==\n'
opkg status transparent-proxy
printf '\n== opkg status luci-app-transparent-proxy ==\n'
opkg status luci-app-transparent-proxy >/tmp/task10-luci-status.$$ 2>&1 || true
if grep -F 'Status: install ok installed' /tmp/task10-luci-status.$$ >/dev/null; then
  printf 'unexpected: luci-app-transparent-proxy should be absent\n'
  exit 1
else
  printf 'absent (expected service-only mode)\n'
fi
rm -f /tmp/task10-luci-status.$$
printf '\n== canonical files ==\n'
ls -l /usr/bin/transparent-proxy "${guest_server}" "${guest_config}" "${guest_initd}"
printf '\n== service-only assertions ==\n'
printf 'menu-json=%s\n' "$(test -e /usr/share/luci/menu.d/transparent-proxy.json && printf present || printf absent)"
printf 'view-js=%s\n' "$(test -e /www/luci-static/resources/view/transparent-proxy/index.js && printf present || printf absent)"
printf 'acl-json=%s\n' "$(test -e /usr/share/rpcd/acl.d/luci-app-transparent-proxy.json && printf present || printf absent)"
printf '\n== init command assertion ==\n'
grep -nF -- "${expected_service_command}" "${guest_initd}"
printf '\n== service lifecycle ==\n'
printf 'enabled=%s\n' "$("${guest_initd}" enabled >/dev/null 2>&1 && printf yes || printf no)"
printf 'running=%s\n' "$("${guest_initd}" running >/dev/null 2>&1 && printf yes || printf no)"
printf '\n== explicit result ==\n'
printf 'service-only-mode: passed without LuCI package\n'
EOF
}

main() {
  parse_args "$@"
  prepare_tools

  log '调用共享 readiness 真值入口'
  bash "${SCRIPT_DIR}/test-common.sh" --ensure-vm-ready

  build_service_ipk
  install_service_only_package
  wait_for_api_ready >/dev/null
  record_service_health

  log "service-only 证据已写入: ${EVIDENCE_FILE}"
}

main "$@"
