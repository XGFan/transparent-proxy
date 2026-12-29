#!/usr/bin/env bash

OPENWRT_VM_LOG_PREFIX="${OPENWRT_VM_LOG_PREFIX:-openwrt-vm}"
OPENWRT_VM_LOG_STREAM="${OPENWRT_VM_LOG_STREAM:-stderr}"
OPENWRT_VM_FAIL_EXIT_CODE="${OPENWRT_VM_FAIL_EXIT_CODE:-1}"

configure_logging() {
  if [[ $# -ge 1 && -n "$1" ]]; then
    OPENWRT_VM_LOG_PREFIX="$1"
  fi
  if [[ $# -ge 2 && -n "$2" ]]; then
    OPENWRT_VM_LOG_STREAM="$2"
  fi
  if [[ $# -ge 3 && -n "$3" ]]; then
    OPENWRT_VM_FAIL_EXIT_CODE="$3"
  fi
}

log() {
  local prefix="${OPENWRT_VM_LOG_PREFIX:-openwrt-vm}"
  if [[ "${OPENWRT_VM_LOG_STREAM:-stderr}" == "stdout" ]]; then
    printf '[%s] %s\n' "${prefix}" "$*"
  else
    printf '[%s] %s\n' "${prefix}" "$*" >&2
  fi
}

fail() {
  local prefix="${OPENWRT_VM_LOG_PREFIX:-openwrt-vm}"
  local exit_code="${OPENWRT_VM_FAIL_EXIT_CODE:-1}"
  printf '[%s][ERROR] %s\n' "${prefix}" "$*" >&2
  exit "${exit_code}"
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

resolve_abs_path() {
  local path="$1"
  if [[ "${path}" == /* ]]; then
    printf '%s\n' "${path}"
  else
    printf '%s\n' "${PWD}/${path}"
  fi
}
