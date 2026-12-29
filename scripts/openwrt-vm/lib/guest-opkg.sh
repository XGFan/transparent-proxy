#!/usr/bin/env bash

build_feed() {
  local output_dir="$1"
  shift
  local python_bin="${PYTHON_BIN:-python3}"
  local ipk_path filename packages_path control_dir size checksum

  mkdir -p "${output_dir}"
  packages_path="${output_dir}/Packages"
  : > "${packages_path}"

  for ipk_path in "$@"; do
    filename="$(basename "${ipk_path}")"
    control_dir="$(mktemp -d "${output_dir}/control.XXXXXX")"
    TMP_DIRS+=("${control_dir}")

    cp "${ipk_path}" "${output_dir}/${filename}"
    "${python_bin}" - "${ipk_path}" "${control_dir}/control.tar.gz" <<'PY'
import pathlib
import sys
import tarfile

ipk_path = pathlib.Path(sys.argv[1])
output_path = pathlib.Path(sys.argv[2])

with tarfile.open(ipk_path, 'r:gz') as outer:
    member = outer.extractfile('./control.tar.gz') or outer.extractfile('control.tar.gz')
    if member is None:
        raise SystemExit('control.tar.gz not found in ipk')
    output_path.write_bytes(member.read())
PY
    tar -xzf "${control_dir}/control.tar.gz" -C "${control_dir}"

    size="$(wc -c < "${ipk_path}" | tr -d ' ')"
    if command -v sha256sum >/dev/null 2>&1; then
      checksum="$(sha256sum "${ipk_path}" | awk '{print $1}')"
    else
      checksum="$(shasum -a 256 "${ipk_path}" | awk '{print $1}')"
    fi

    {
      cat "${control_dir}/control"
      printf 'Filename: %s\n' "${filename}"
      printf 'Size: %s\n' "${size}"
      printf 'SHA256sum: %s\n\n' "${checksum}"
    } >> "${packages_path}"
  done
}

emit_guest_remove_package_helper() {
  cat <<'EOF'
remove_package() {
  package_name="$1"
  opkg remove "${package_name}" >/dev/null 2>&1 || true
  rm -f /usr/lib/opkg/info/${package_name}.*
}
EOF
}

emit_guest_reset_layout_helper() {
  local status_suffix="$1"
  local include_luci="$2"
  local kill_server="$3"
  shift 3
  local path idx total

  emit_guest_remove_package_helper
  cat <<'EOF'

reset_guest_layout() {
  if [ -x /etc/init.d/transparent-proxy ]; then
    /etc/init.d/transparent-proxy stop >/dev/null 2>&1 || true
    /etc/init.d/transparent-proxy disable >/dev/null 2>&1 || true
  fi
EOF

  if [[ "${kill_server}" == "1" ]]; then
    cat <<'EOF'

  killall server >/dev/null 2>&1 || true
  killall -9 server >/dev/null 2>&1 || true
EOF
  fi

  cat <<'EOF'

  remove_package transparent-proxy
EOF

  if [[ "${include_luci}" == "1" ]]; then
    cat <<'EOF'
  remove_package luci-app-transparent-proxy
EOF
  fi

  printf '\n  if [ -f /usr/lib/opkg/status ]; then\n'
  printf '    status_tmp="/usr/lib/opkg/status.%s.$$"\n' "${status_suffix}"
  if [[ "${include_luci}" == "1" ]]; then
    cat <<'EOF'
    awk -v RS='' -v ORS='\n\n' '\
$0 !~ /^Package: transparent-proxy(\n|$)/ && \
$0 !~ /^Package: luci-app-transparent-proxy(\n|$)/\
' /usr/lib/opkg/status > "${status_tmp}"
EOF
  else
    cat <<'EOF'
    awk -v RS='' -v ORS='\n\n' '$0 !~ /^Package: transparent-proxy(\n|$)/' /usr/lib/opkg/status > "${status_tmp}"
EOF
  fi
  cat <<'EOF'
    mv "${status_tmp}" /usr/lib/opkg/status
  fi
EOF

  if [[ $# -gt 0 ]]; then
    printf '\n  for path in \\\n'
    idx=0
    total=$#
    for path in "$@"; do
      idx=$((idx + 1))
      if (( idx < total )); then
        printf '    %s \\\n' "${path}"
      else
        printf '    %s\n' "${path}"
      fi
    done
    cat <<'EOF'
  do
    rm -f "${path}"
  done
EOF
  fi

  if [[ "${include_luci}" == "1" ]]; then
    cat <<'EOF'

  rm -f /tmp/luci-indexcache.*
  rm -rf /tmp/luci-modulecache/
  rmdir /www/luci-static/resources/view/transparent-proxy >/dev/null 2>&1 || true
  rmdir /www/luci-static/resources/view >/dev/null 2>&1 || true
EOF
  fi

  cat <<'EOF'
  rmdir /etc/transparent-proxy/state >/dev/null 2>&1 || true
  rmdir /etc/transparent-proxy >/dev/null 2>&1 || true
}
EOF
}

emit_guest_restore_feeds_helper() {
  local backup_suffix="$1"

  printf 'restore_feeds() {\n'
  printf '  for conf in "${distfeeds_conf}" "${customfeeds_conf}"; do\n'
  printf '    if [ -f "${conf}%s" ]; then\n' "${backup_suffix}"
  printf '      mv "${conf}%s" "${conf}"\n' "${backup_suffix}"
  printf '    fi\n'
  printf '  done\n'
  printf '}\n'
}

emit_guest_disable_default_feeds_helper() {
  local backup_suffix="$1"

  printf 'disable_default_feeds() {\n'
  printf '  for conf in "${distfeeds_conf}" "${customfeeds_conf}"; do\n'
  printf '    if [ -f "${conf}" ]; then\n'
  printf '      cp "${conf}" "${conf}%s"\n' "${backup_suffix}"
  printf '      : > "${conf}"\n'
  printf '    fi\n'
  printf '  done\n'
  printf '}\n'
}

emit_guest_feed_helpers() {
  local backup_suffix="$1"

  emit_guest_restore_feeds_helper "${backup_suffix}"
  printf '\n'
  emit_guest_disable_default_feeds_helper "${backup_suffix}"
}
