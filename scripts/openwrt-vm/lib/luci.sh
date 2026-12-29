#!/usr/bin/env bash

assert_fallback_branch_locked() {
  [[ -f "${FALLBACK_ENV_FILE}" ]] || fail "缺少 fallback 真值文件: ${FALLBACK_ENV_FILE}"
  source "${FALLBACK_ENV_FILE}"
  [[ "${SAME_ORIGIN_SUPPORTED:-}" == '0' ]] || fail "当前分支并非 fallback-only：SAME_ORIGIN_SUPPORTED=${SAME_ORIGIN_SUPPORTED:-<empty>}"
}

start_luci_tunnel() {
  local probe_path="${1:-/cgi-bin/luci}"
  local on_failure="${2:-fail}"
  local log_ready="${3:-0}"

  if [[ -n "${TUNNEL_PID:-}" ]] && kill -0 "${TUNNEL_PID}" >/dev/null 2>&1; then
    return 0
  fi

  LUCI_TUNNEL_PORT="$("${PYTHON_BIN}" - <<'PY'
import socket

sock = socket.socket()
sock.bind(('127.0.0.1', 0))
print(sock.getsockname()[1])
sock.close()
PY
)"

  "${SSH_BASE[@]}" -N -L "127.0.0.1:${LUCI_TUNNEL_PORT}:127.0.0.1:80" >/dev/null 2>&1 &
  TUNNEL_PID="$!"

  local tunnel_url="http://127.0.0.1:${LUCI_TUNNEL_PORT}${probe_path}"
  local attempt
  for attempt in $(seq 1 20); do
    if ! kill -0 "${TUNNEL_PID}" >/dev/null 2>&1; then
      break
    fi
    if "${CURL_BIN}" -sS -o /dev/null --connect-timeout 1 --max-time 2 "${tunnel_url}" >/dev/null 2>&1; then
      if [[ "${log_ready}" == "1" ]]; then
        log "LuCI/uhttpd tunnel ready: ${tunnel_url}"
      fi
      return 0
    fi
    sleep 1
  done

  if [[ "${on_failure}" == "add_failure_reason" ]]; then
    add_failure_reason "无法建立 LuCI/uhttpd 本地 tunnel: ${tunnel_url}"
    return 0
  fi

  fail "无法建立 LuCI tunnel: ${tunnel_url}"
}

http_probe() {
  local url="$1"
  local body_file="$2"
  local header_file="$3"
  shift 3
  local code

  set +e
  code="$("${CURL_BIN}" -sS -o "${body_file}" -D "${header_file}" -w '%{http_code}' --connect-timeout 5 --max-time 20 "$@" "${url}")"
  local curl_rc=$?
  set -e

  if (( curl_rc != 0 )); then
    printf 'curl-exit-%s' "${curl_rc}"
    return 0
  fi

  if [[ -z "${code}" ]]; then
    printf 'curl-empty-status'
    return 0
  fi

  printf '%s' "${code}"
}

extract_header_value() {
  local header_file="$1"
  local header_name="$2"

  "${PYTHON_BIN}" - "${header_file}" "${header_name}" <<'PY'
import pathlib
import sys

header_path = pathlib.Path(sys.argv[1])
header_name = sys.argv[2].lower().strip()
value = ''

for line in header_path.read_text(encoding='utf-8', errors='ignore').splitlines():
    if not line:
        continue
    lower = line.lower()
    if lower.startswith(header_name + ':'):
        value = line.split(':', 1)[1].strip()

print(value)
PY
}

extract_auth_cookie() {
  local header_file="$1"

  "${PYTHON_BIN}" - "${header_file}" <<'PY'
import pathlib
import sys

header_path = pathlib.Path(sys.argv[1])
candidate = ''

for line in header_path.read_text(encoding='utf-8', errors='ignore').splitlines():
    if not line.lower().startswith('set-cookie:'):
        continue
    cookie = line.split(':', 1)[1].strip().split(';', 1)[0].strip()
    if cookie.startswith('sysauth_http='):
        print(cookie)
        raise SystemExit(0)
    if cookie.startswith('sysauth=') and not candidate:
        candidate = cookie

print(candidate)
PY
}
