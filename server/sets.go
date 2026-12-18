package main

// nft set 的元素类型。
const (
	setTypeIPv4 = "ipv4_addr"
	setTypeIPv6 = "ipv6_addr"
	setTypeMAC  = "ether_addr"
)

// knownSetTypes 登记本项目自己定义的集合。没登记的名字（用户在 nft.sets 里自加的集合）
// 按 ipv4_addr 处理，与引入 IPv6 之前的行为一致。
var knownSetTypes = map[string]string{
	"direct_src":   setTypeIPv4,
	"direct_dst":   setTypeIPv4,
	"proxy_src":    setTypeIPv4,
	"proxy_dst":    setTypeIPv4,
	"reserved_ip":  setTypeIPv4,
	"chnroute":     setTypeIPv4,
	"allow_v6_mac": setTypeMAC,
	"direct_src6":  setTypeMAC, // IPv6 的源例外按 MAC：v6 源地址不稳定，白名单本身也按 MAC
	"proxy_src6":   setTypeMAC,
	"direct_dst6":  setTypeIPv6,
	"proxy_dst6":   setTypeIPv6,
	"reserved_ip6": setTypeIPv6,
	"chnroute6":    setTypeIPv6,
}

// requiredSets 是 proxy.nft、transparent.nft、v6block.nft 引用的可编辑集合。
// 少任何一个，规则都加载不了，所以加载配置时会把缺的补进 nft.sets。
var requiredSets = []string{
	"direct_src", "direct_dst", "proxy_src", "proxy_dst",
	"allow_v6_mac",
	"direct_src6", "proxy_src6", "direct_dst6", "proxy_dst6",
}

func setTypeOf(name string) string {
	if t, ok := knownSetTypes[name]; ok {
		return t
	}
	return setTypeIPv4
}

// mergeRequiredSets 保留用户列的集合及顺序，把缺的必备集合追加在后面。
func mergeRequiredSets(sets []string) []string {
	have := make(map[string]struct{}, len(sets))
	for _, s := range sets {
		have[s] = struct{}{}
	}
	merged := append([]string(nil), sets...)
	for _, s := range requiredSets {
		if _, ok := have[s]; !ok {
			merged = append(merged, s)
		}
	}
	return merged
}

// reservedIP6Set 是不该进代理的 IPv6 目的地址（环回、映射地址、文档段、ULA、链路本地、组播）。
// 由服务在启动时写入 state_path 并载入，不随 ipk 分发：它必须先于引用它的 proxy.nft 就位。
const reservedIP6Set = `set reserved_ip6 {
    type ipv6_addr
    flags interval
    auto-merge
    elements = {
        ::/127,
        ::ffff:0:0/96,
        64:ff9b::/96,
        100::/64,
        2001:db8::/32,
        fc00::/7,
        fe80::/10,
        ff00::/8
    }
}
`
