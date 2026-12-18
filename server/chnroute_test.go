package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const apnicFixture = `# comment
2|apnic|20261218|1|19830613|20261217|+1000
apnic|CN|ipv4|1.0.1.0|256|20110414|allocated
apnic|CN|ipv4|1.0.2.0|512|20110414|allocated
apnic|JP|ipv4|1.0.16.0|4096|20110412|allocated
apnic|CN|ipv6|2001:250::|35|20000426|allocated
apnic|CN|ipv6|2408:8000::|20|20080715|allocated
apnic|JP|ipv6|2001:200::|35|19990813|allocated
apnic|CN|asn|4134|1|19970826|allocated
apnic|CN|ipv4|not-an-address|256|20110414|allocated
apnic|CN|ipv6|2001:250::; flush ruleset|35|20000426|allocated
apnic|CN|ipv6|2400:da00::|999|20100101|allocated
`

func TestParseChinaPrefixes(t *testing.T) {
	v4, v6 := parseChinaPrefixes([]byte(apnicFixture))
	if got, want := strings.Join(v4, " "), "1.0.1.0/24 1.0.2.0/23"; got != want {
		t.Errorf("v4 = %q, want %q", got, want)
	}
	if got, want := strings.Join(v6, " "), "2001:250::/35 2408:8000::/20"; got != want {
		t.Errorf("v6 = %q, want %q", got, want)
	}
}

func newTestChnRoute(t *testing.T, fetcher RemoteFetcher) (*ChnRouteManager, *NftManager, *MemoryNft, *MemoryFileStore) {
	t.Helper()
	nft, exec, files := newTestNft(t)
	return NewChnRouteManager(fetcher, files, nft.statePath, ChnRouteConfig{}, nft.LoadSet), nft, exec, files
}

func TestChnRouteRefresh_LoadsBothFamiliesIntoKernelAndFiles(t *testing.T) {
	m, nft, exec, files := newTestChnRoute(t, &MemoryFetcher{Data: map[string][]byte{chnRouteURL: []byte(apnicFixture)}})
	if err := m.Refresh(); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	for name, want := range map[string]string{"chnroute": "1.0.2.0/23", "chnroute6": "2408:8000::/20"} {
		exec.mu.Lock()
		_, live := exec.sets[name].elements[want]
		exec.mu.Unlock()
		if !live {
			t.Errorf("%s: %s not loaded into the running set", name, want)
		}
		data, _ := files.GetFile(filepath.Join(nft.statePath, name+".nft"))
		if !strings.Contains(string(data), want) || !strings.Contains(string(data), "type "+setTypeOf(name)) {
			t.Errorf("%s state file is wrong:\n%s", name, data)
		}
	}
}

// 首次拉取失败也要留下两个空集合文件（规则引用了它们），并且下次启动还会再拉：
// 空文件不能被当成「已经有数据」。
func TestChnRouteEnsureExists_PlaceholderDoesNotBlockRetry(t *testing.T) {
	fetcher := &MemoryFetcher{Err: errors.New("offline")}
	m, nft, _, files := newTestChnRoute(t, fetcher)

	if err := m.EnsureExists(); err == nil {
		t.Fatal("expected the fetch error to be reported")
	}
	for _, name := range chnRouteSets {
		data, ok := files.GetFile(filepath.Join(nft.statePath, name+".nft"))
		if !ok || !strings.Contains(string(data), "set "+name+" {") || strings.Contains(string(data), "elements") {
			t.Fatalf("%s: want an empty set file as placeholder, got ok=%v\n%s", name, ok, data)
		}
	}

	fetcher.Err = nil
	fetcher.Data = map[string][]byte{chnRouteURL: []byte(apnicFixture)}
	if err := m.EnsureExists(); err != nil {
		t.Fatalf("EnsureExists after the network is back: %v", err)
	}
	data, _ := files.GetFile(filepath.Join(nft.statePath, "chnroute6.nft"))
	if !strings.Contains(string(data), "2001:250::/35") {
		t.Errorf("chnroute6 was not fetched on the second start:\n%s", data)
	}
}

func TestChnRouteRefresh_FamilyWithoutEntriesKeepsCurrentSet(t *testing.T) {
	onlyV4 := "apnic|CN|ipv4|1.0.1.0|256|20110414|allocated\n"
	m, nft, _, files := newTestChnRoute(t, &MemoryFetcher{Data: map[string][]byte{chnRouteURL: []byte(onlyV4)}})
	path6 := filepath.Join(nft.statePath, "chnroute6.nft")
	previous := renderIPSet("chnroute6", []string{"2001:250::/35"})
	if err := files.WriteFile(path6, []byte(previous), 0644); err != nil {
		t.Fatal(err)
	}

	if err := m.Refresh(); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if data, _ := files.GetFile(path6); string(data) != previous {
		t.Errorf("chnroute6 was replaced although the data had no IPv6 entries:\n%s", data)
	}
}
