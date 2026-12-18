#!/bin/sh
# tproxy 的策略路由：fwmark 1 → table 100 → 本机（lo）。IPv4、IPv6 各一份。
# 服务启动和 WAN 上下线时调用：policy-route.sh up|down

drop_rules() {
    while ip "$1" rule list 2>/dev/null | grep -q 'fwmark 0x1.*lookup 100'; do
        ip "$1" rule del fwmark 1 table 100 2>/dev/null || break
    done
}

case "${1:-}" in
up)
    for fam in -4 -6; do
        drop_rules "$fam"
        ip "$fam" rule add fwmark 1 table 100 2>/dev/null || true
    done
    ip -4 route replace local 0.0.0.0/0 dev lo table 100 2>/dev/null || true
    ip -6 route replace local ::/0 dev lo table 100 2>/dev/null || true
    ;;
down)
    for fam in -4 -6; do
        drop_rules "$fam"
    done
    ip -4 route del local 0.0.0.0/0 dev lo table 100 2>/dev/null || true
    ip -6 route del local ::/0 dev lo table 100 2>/dev/null || true
    ;;
*)
    echo "usage: $0 up|down" >&2
    exit 1
    ;;
esac
exit 0
