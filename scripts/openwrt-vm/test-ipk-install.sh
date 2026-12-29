#!/usr/bin/env bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/env.sh"
source "${SCRIPT_DIR}/lib/core.sh"
source "${SCRIPT_DIR}/lib/ssh.sh"
source "${SCRIPT_DIR}/lib/luci.sh"
source "${SCRIPT_DIR}/lib/guest-opkg.sh"
configure_logging 'test-ipk-install' 'stderr'

CURL_BIN="${CURL_BIN:-curl}"
SSH_BIN="${SSH_BIN:-ssh}"
SCP_BIN="${SCP_BIN:-scp}"
PYTHON_BIN="${PYTHON_BIN:-python3}"

VERSION="v0.0.0-test"
SERVICE_ONLY=0
KEEP_DIST_OUTPUT="${KEEP_DIST_OUTPUT:-0}"

SERVICE_IPK=""
BUILD_OUTPUT_ROOT=""
GUEST_STAGE=""
TMP_DIR=""
TUNNEL_PID=""
LUCI_TUNNEL_PORT=""

EVIDENCE_DIR="${OPENWRT_VM_REPO_ROOT}/.sisyphus/evidence"
EVIDENCE_FILE="${EVIDENCE_DIR}/task-10-service-only.txt"
ROUTE_PATH="/cgi-bin/luci/admin/services/transparent-proxy"
FALLBACK_ENV_FILE="${OPENWRT_VM_WORK_DIR}/luci-probe.env"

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

  if [[ -n "${TUNNEL_PID}" ]] && kill -0 "${TUNNEL_PID}" >/dev/null 2>&1; then
    kill "${TUNNEL_PID}" >/dev/null 2>&1 || true
    wait "${TUNNEL_PID}" >/dev/null 2>&1 || true
  fi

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

prepare_tools() {
  CURL_BIN="$(resolve_command "${CURL_BIN}")" || fail "缺少 curl 可执行文件: ${CURL_BIN}"
  SSH_BIN="$(resolve_command "${SSH_BIN}")" || fail "缺少 ssh 可执行文件: ${SSH_BIN}"
  SCP_BIN="$(resolve_command "${SCP_BIN}")" || fail "缺少 scp 可执行文件: ${SCP_BIN}"
  PYTHON_BIN="$(resolve_command "${PYTHON_BIN}")" || fail "缺少 python3 可执行文件: ${PYTHON_BIN}"
  [[ -f "${OPENWRT_TEST_KEY_PATH}" ]] || fail "测试 SSH 私钥不存在: ${OPENWRT_TEST_KEY_PATH}"

  mkdir -p "${OPENWRT_VM_RUN_DIR}" "${OPENWRT_VM_LOG_DIR}" "${EVIDENCE_DIR}"
  TMP_DIR="$(mktemp -d "${OPENWRT_VM_RUN_DIR}/task10-service-only.XXXXXX")"

  build_ssh_base "${SSH_BIN}"
  build_scp_base "${SCP_BIN}"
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

probe_route_without_luci_package() {
  local login_url="http://127.0.0.1:${LUCI_TUNNEL_PORT}/cgi-bin/luci"
  local route_url="http://127.0.0.1:${LUCI_TUNNEL_PORT}${ROUTE_PATH}"
  local login_body="${TMP_DIR}/route-login.body"
  local login_header="${TMP_DIR}/route-login.headers"
  local body_file="${TMP_DIR}/route-without-luci.body"
  local header_file="${TMP_DIR}/route-without-luci.headers"
  local login_status status auth_cookie

  login_status="$(${CURL_BIN} -sS -o "${login_body}" -D "${login_header}" -w '%{http_code}' --connect-timeout 5 --max-time 20 \
    -X POST \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    --data-urlencode 'luci_username=root' \
    --data-urlencode 'luci_password=' \
    "${login_url}")"
  auth_cookie="$(extract_auth_cookie "${login_header}")"

  [[ "${login_status}" == '200' || "${login_status}" == '302' || "${login_status}" == '303' ]] || fail "LuCI 登录状态异常: ${login_status}"
  [[ -n "${auth_cookie}" ]] || fail 'LuCI 登录未返回 sysauth cookie'

  status="$(${CURL_BIN} -sS -o "${body_file}" -D "${header_file}" -w '%{http_code}' --connect-timeout 5 --max-time 20 -H "Cookie: ${auth_cookie}" "${route_url}")"
  [[ "${status}" == '404' ]] || fail "未安装 LuCI 包时路由状态异常: ${route_url} -> ${status}（期望 404）"

  {
    printf '\n== fallback branch lock ==\n'
    printf 'SAME_ORIGIN_SUPPORTED=0\n'
    printf '\n== service health ==\n'
    printf 'api-url=%s/api/status\n' "${TP_API_BASE_URL}"
    printf 'api-status=200\n'
    printf 'api-response=%s\n' "$(tr '\n' ' ' < "${TMP_DIR}/api-status.body")"
    printf '\n== luci login ==\n'
    printf 'login-url=%s\n' "${login_url}"
    printf 'login-status=%s\n' "${login_status}"
    printf '\n== luci route without package ==\n'
    printf 'route-url=%s\n' "${route_url}"
    printf 'route-status=%s\n' "${status}"
    printf '\n== conclusion ==\n'
    printf 'service-only-mode=passed without LuCI package\n'
  } >> "${EVIDENCE_FILE}"
}

install_service_only_package() {
  GUEST_STAGE="/tmp/task10-service-only"
  run_ssh "rm -rf '${GUEST_STAGE}' && mkdir -p '${GUEST_STAGE}'"
  run_scp "${SERVICE_IPK}" "root@${QEMU_HOST}:${GUEST_STAGE}/service.ipk"

  {
    cat <<'EOF'
set -eu

guest_stage="$1"
guest_server="$2"
guest_config="$3"
guest_initd="$4"
expected_service_command="/usr/bin/transparent-proxy -c /etc/transparent-proxy/config.yaml"

EOF
    emit_guest_reset_layout_helper 'task10.reset' 1 1 \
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
    cat <<'EOF'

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
  } | run_ssh sh -s -- "${GUEST_STAGE}" "${OPENWRT_GUEST_SERVER}" "${OPENWRT_GUEST_CONFIG}" "${OPENWRT_GUEST_INITD}" > "${EVIDENCE_FILE}"
}

main() {
  parse_args "$@"
  prepare_tools
  assert_fallback_branch_locked

  log '调用共享 readiness 真值入口'
  bash "${SCRIPT_DIR}/test-common.sh" --ensure-vm-ready

  build_service_ipk
  install_service_only_package
  wait_for_api_ready >/dev/null
  start_luci_tunnel
  probe_route_without_luci_package

  log "service-only 证据已写入: ${EVIDENCE_FILE}"
}

main "$@"
