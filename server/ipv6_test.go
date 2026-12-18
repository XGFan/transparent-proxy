package main

import (
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestEnsureSetsExist_TypeByName(t *testing.T) {
	nft, exec, _ := newTestNft(t)
	want := map[string]string{
		"direct_dst":   setTypeIPv4,
		"direct_dst6":  setTypeIPv6,
		"chnroute6":    setTypeIPv6,
		"direct_src6":  setTypeMAC,
		"proxy_src6":   setTypeMAC,
		"my_own_set":   setTypeIPv4,
		"allow_v6_mac": setTypeMAC,
	}
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	if err := nft.EnsureSetsExist(names); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	for name, typ := range want {
		if got := exec.sets[name].setType; got != typ {
			t.Errorf("%s type = %q, want %q", name, got, typ)
		}
	}
}

// 内核里没有集合、磁盘上有它的文件时（例如 fw4 那次加载失败），必须从文件恢复。
// 建一个空集合再同步回磁盘，会把白名单和例外名单清空。
func TestEnsureSetsExist_RestoresFromStateFileInsteadOfEmptying(t *testing.T) {
	nft, exec, files := newTestNft(t)
	path := filepath.Join(nft.statePath, "allow_v6_mac.nft")
	saved := "set allow_v6_mac {\n    type ether_addr\n    elements = { 00:16:3e:c7:a4:3b,\n                 bc:24:11:0a:61:97 }\n}\n"
	if err := files.WriteFile(path, []byte(saved), 0644); err != nil {
		t.Fatal(err)
	}

	if err := nft.EnsureSetsExist([]string{"allow_v6_mac"}); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	if err := nft.SyncAllSets([]string{"allow_v6_mac"}); err != nil {
		t.Fatalf("SyncAllSets: %v", err)
	}

	exec.mu.Lock()
	n := len(exec.sets["allow_v6_mac"].elements)
	exec.mu.Unlock()
	if n != 2 {
		t.Fatalf("restored set has %d elements, want 2", n)
	}
	data, _ := files.GetFile(path)
	for _, mac := range []string{"00:16:3e:c7:a4:3b", "bc:24:11:0a:61:97"} {
		if !strings.Contains(string(data), mac) {
			t.Errorf("state file lost %s after sync:\n%s", mac, data)
		}
	}
}

func TestRenderProxyRules_IPv6Chain(t *testing.T) {
	nft, exec, files := newTestNft(t)
	if err := nft.RenderAndLoadProxyRules(); err != nil {
		t.Fatalf("RenderAndLoadProxyRules: %v", err)
	}
	data, _ := files.GetFile(filepath.Join(nft.statePath, "proxy.nft"))
	content := string(data)

	chain := content[strings.Index(content, "chain transparent_proxy6 {"):]
	chain = chain[:strings.Index(chain, "\n}")]
	rules := []string{}
	for _, line := range strings.Split(chain, "\n")[1:] {
		if line = strings.TrimSpace(line); line != "" {
			rules = append(rules, line)
		}
	}
	// 回包放行必须是第一条：否则 LAN 设备上被外网连入的服务，回包会被当成出站流量截走。
	if rules[0] != "ct direction reply return" {
		t.Errorf("first rule = %q, want the reply-direction bypass", rules[0])
	}
	for _, want := range []string{
		`fib daddr oifname "br-lan" return`,
		"ip6 daddr @reserved_ip6 return",
		"ether saddr @proxy_src6 tproxy ip6 to [::1]:1082 mark set 1 accept",
		"ether saddr @direct_src6 return",
		"ip6 daddr @proxy_dst6 tproxy ip6 to [::1]:1082 mark set 1 accept",
		"ip6 daddr @direct_dst6 return",
		"ip6 daddr @chnroute6 return",
		"tproxy ip6 to [::1]:1081 mark set 1 accept",
	} {
		if !strings.Contains(chain, want) {
			t.Errorf("transparent_proxy6 is missing %q", want)
		}
	}

	// 三条链在同一批里清空再重建：重启不会重复追加规则。
	batch := exec.Batches[len(exec.Batches)-1]
	for _, c := range proxyChains {
		if !strings.Contains(batch, "flush chain inet fw4 "+c+"\n") {
			t.Errorf("load batch does not flush %s", c)
		}
	}
}

func TestRenderAndLoadProxyRules_LoadFailureKeepsPreviousFile(t *testing.T) {
	nft, exec, files := newTestNft(t)
	path := filepath.Join(nft.statePath, "proxy.nft")
	if err := files.WriteFile(path, []byte("previous"), 0644); err != nil {
		t.Fatal(err)
	}
	exec.FailLoad = func(string) error { return errors.New("no such set") }

	if err := nft.RenderAndLoadProxyRules(); err == nil {
		t.Fatal("expected an error when nft rejects the rules")
	}
	if data, _ := files.GetFile(path); string(data) != "previous" {
		t.Errorf("proxy.nft was overwritten although the new rules did not load")
	}
}

// 升级后模板变了，只有重写挂钩才会有 v6 的跳转；代理关着的时候不能因此被打开。
func TestRefreshHooks(t *testing.T) {
	t.Run("enabled: hooks are rewritten from the current template", func(t *testing.T) {
		nft, exec, files := newTestNft(t)
		exec.mu.Lock()
		exec.proxyEnabled = true
		exec.mu.Unlock()
		if err := files.WriteFile(tablePostPath, []byte("chain mangle_prerouting {\n    jump transparent_proxy\n}\n"), 0644); err != nil {
			t.Fatal(err)
		}

		if err := nft.RefreshHooks(); err != nil {
			t.Fatalf("RefreshHooks: %v", err)
		}
		data, _ := files.GetFile(tablePostPath)
		want := `iifname "br-lan" meta nfproto ipv6 ether saddr @allow_v6_mac jump transparent_proxy6`
		if !strings.Contains(string(data), want) {
			t.Errorf("table-post file has no IPv6 jump:\n%s", data)
		}
	})
	t.Run("disabled: nothing is loaded or written", func(t *testing.T) {
		nft, exec, files := newTestNft(t)
		if err := nft.RefreshHooks(); err != nil {
			t.Fatalf("RefreshHooks: %v", err)
		}
		if _, ok := files.GetFile(tablePostPath); ok {
			t.Error("table-post file written while the proxy is disabled")
		}
		if enabled, _ := nft.ProxyEnabled(); enabled || len(exec.Batches) != 0 {
			t.Error("RefreshHooks enabled the proxy")
		}
	})
}

// 冷启动时 fw4 只靠 state 目录里的文件建表，规则引用了没有文件定义的集合就整体加载失败。
// reserved_ip 由 ipk 安装，其余被引用的集合都必须在 Bootstrap 之后有文件。
func TestBootstrap_EveryReferencedSetHasAStateFile(t *testing.T) {
	for _, fetchFails := range []bool{false, true} {
		app := testApp(t)
		if fetchFails {
			app.chnRoute.fetcher = &MemoryFetcher{Err: errors.New("offline")}
		} else {
			app.chnRoute.fetcher = &MemoryFetcher{Data: map[string][]byte{chnRouteURL: []byte(apnicFixture)}}
		}
		if err := app.Bootstrap(); err != nil {
			t.Fatalf("Bootstrap (fetchFails=%v): %v", fetchFails, err)
		}
		files := app.nft.files.(*MemoryFileStore)
		proxy, _ := files.GetFile(filepath.Join(app.nft.statePath, "proxy.nft"))
		hooks, _ := app.nft.renderTransparent()
		for _, m := range regexp.MustCompile(`@(\w+)`).FindAllStringSubmatch(string(proxy)+hooks, -1) {
			if m[1] == "reserved_ip" {
				continue
			}
			if _, ok := files.GetFile(filepath.Join(app.nft.statePath, m[1]+".nft")); !ok {
				t.Errorf("fetchFails=%v: rules reference @%s but it has no state file", fetchFails, m[1])
			}
		}
	}
}

func TestParseConfig_MergesRequiredSetsIntoOldConfig(t *testing.T) {
	raw := []byte("version: 1\nnft:\n  sets: [direct_src, direct_dst, proxy_src, proxy_dst, allow_v6_mac, my_own_set]\n")
	config, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	got := strings.Join(config.Nft.Sets, ",")
	want := "direct_src,direct_dst,proxy_src,proxy_dst,allow_v6_mac,my_own_set,direct_src6,proxy_src6,direct_dst6,proxy_dst6"
	if got != want {
		t.Errorf("sets = %s\nwant   %s", got, want)
	}
}

func TestAPI_RuleAdd_ValidatesAgainstSetType(t *testing.T) {
	tests := []struct {
		set, value string
		status     int
		stored     string
	}{
		{"direct_src6", "BC:24:11:59:7A:BB", http.StatusOK, "bc:24:11:59:7a:bb"},
		{"allow_v6_mac", "00-16-3e-c7-a4-3b", http.StatusOK, "00:16:3e:c7:a4:3b"},
		{"direct_src6", "192.168.2.205", http.StatusBadRequest, ""},
		{"direct_src6", "bc:24:11:59:7a", http.StatusBadRequest, ""},
		{"direct_dst6", "2406:DA14::/32", http.StatusOK, "2406:da14::/32"},
		{"direct_dst6", "2001:db8::1-2001:db8::ff", http.StatusOK, "2001:db8::1-2001:db8::ff"},
		{"direct_dst6", "1.2.3.4", http.StatusBadRequest, ""},
		{"direct_dst6", "fe80::1%eth0", http.StatusBadRequest, ""},
		{"direct_dst", "2001:db8::1", http.StatusBadRequest, ""},
		{"direct_dst", "10.0.0.1-2001:db8::1", http.StatusBadRequest, ""},
		{"direct_dst", "10.0.0.0/8", http.StatusOK, "10.0.0.0/8"},
	}
	for _, tt := range tests {
		t.Run(tt.set+" "+tt.value, func(t *testing.T) {
			app := testApp(t)
			if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
				t.Fatalf("EnsureSetsExist: %v", err)
			}
			w := doRequest(testRouter(app), "POST", "/api/rules/add", `{"ip": "`+tt.value+`", "set": "`+tt.set+`"}`)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d\nbody: %s", w.Code, tt.status, w.Body.String())
			}
			if tt.stored == "" {
				return
			}
			_, elems, err := app.nft.GetSet(tt.set)
			if err != nil || len(elems) != 1 || elems[0] != tt.stored {
				t.Errorf("stored = %v (err %v), want [%s]", elems, err, tt.stored)
			}
		})
	}
}
