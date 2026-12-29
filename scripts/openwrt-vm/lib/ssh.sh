#!/usr/bin/env bash

SSH_BASE=()
SCP_BASE=()

build_ssh_base() {
  local ssh_bin="${1:-${SSH_BIN:-ssh}}"
  local remote_user="${2:-${REMOTE_USER:-root}}"
  local remote_host="${3:-${REMOTE_HOST:-${QEMU_HOST}}}"

  SSH_BASE=(
    "${ssh_bin}"
    -o StrictHostKeyChecking=no
    -o UserKnownHostsFile=/dev/null
    -o ConnectTimeout=5
    -o BatchMode=yes
    -i "${OPENWRT_TEST_KEY_PATH}"
    -p "${SSH_PORT}"
    "${remote_user}@${remote_host}"
  )
}

build_scp_base() {
  local scp_bin="${1:-${SCP_BIN:-scp}}"

  SCP_BASE=(
    "${scp_bin}"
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

wait_for_api_ready() {
  local body_file="${1:-${TMP_DIR}/api-status.body}"
  local url="${TP_API_BASE_URL}/api/status"
  local status=''
  local attempt

  for attempt in $(seq 1 30); do
    status="$("${CURL_BIN}" -sS -o "${body_file}" -w '%{http_code}' --connect-timeout 2 --max-time 5 "${url}" || true)"
    if [[ "${status}" == '200' ]]; then
      printf '%s\n' "${status}"
      return 0
    fi
    sleep 1
  done

  fail "service health check 失败: ${url} 最终状态 ${status:-<empty>}"
}
