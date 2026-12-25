package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestNft(t *testing.T) (*NftManager, *MemoryNft, *MemoryFileStore) {
	t.Helper()
	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	config := BuildDefaultConfig()
	nft := NewNftManager(exec, files, config.Proxy, filepath.Join(t.TempDir(), "nft"))
	return nft, exec, files
}

func TestEnsureSetsExist_CreatesMissingSets(t *testing.T) {
	nft, exec, _ := newTestNft(t)
	sets := []string{"direct_src", "proxy_dst"}

	if err := nft.EnsureSetsExist(sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}

	for _, name := range sets {
		exec.mu.Lock()
		_, ok := exec.sets[name]
		exec.mu.Unlock()
		if !ok {
			t.Errorf("set %q was not created", name)
		}
	}
}

func TestEnsureSetsExist_SkipsExisting(t *testing.T) {
	nft, exec, _ := newTestNft(t)

	// Pre-create a set
	exec.mu.Lock()
	exec.sets["direct_src"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	exec.mu.Unlock()

	if err := nft.EnsureSetsExist([]string{"direct_src", "proxy_dst"}); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}

	exec.mu.Lock()
	if len(exec.sets) != 2 {
		t.Errorf("expected 2 sets, got %d", len(exec.sets))
	}
	exec.mu.Unlock()
}

func TestEnsureSetsExist_AllowV6MacUsesEtherAddr(t *testing.T) {
	nft, exec, _ := newTestNft(t)

	if err := nft.EnsureSetsExist([]string{"allow_v6_mac"}); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}

	exec.mu.Lock()
	s, ok := exec.sets["allow_v6_mac"]
	exec.mu.Unlock()
	if !ok {
		t.Fatal("allow_v6_mac was not created")
	}
	if s.setType != "ether_addr" {
		t.Errorf("allow_v6_mac type = %q, want ether_addr", s.setType)
	}
}

func TestAddToSet_AddsElementAndPersists(t *testing.T) {
	nft, exec, files := newTestNft(t)

	// Create set first
	exec.mu.Lock()
	exec.sets["direct_dst"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	exec.mu.Unlock()

	if err := nft.AddToSet("direct_dst", "1.2.3.4"); err != nil {
		t.Fatalf("AddToSet: %v", err)
	}

	// Element should exist in memory
	exec.mu.Lock()
	_, elemOK := exec.sets["direct_dst"].elements["1.2.3.4"]
	exec.mu.Unlock()
	if !elemOK {
		t.Error("element 1.2.3.4 not found in set")
	}

	// File should be persisted
	path := filepath.Join(nft.statePath, "direct_dst.nft")
	data, ok := files.GetFile(path)
	if !ok {
		t.Error("set file not persisted")
	}
	if !strings.Contains(string(data), "1.2.3.4") {
		t.Errorf("persisted file does not contain element: %s", data)
	}
}

func TestRemoveFromSet_RemovesElementAndPersists(t *testing.T) {
	nft, exec, files := newTestNft(t)

	// Create set with element
	exec.mu.Lock()
	exec.sets["direct_dst"] = &memorySet{
		setType:  "ipv4_addr",
		elements: map[string]struct{}{"1.2.3.4": {}, "5.6.7.8": {}},
	}
	exec.mu.Unlock()

	if err := nft.RemoveFromSet("direct_dst", "1.2.3.4"); err != nil {
		t.Fatalf("RemoveFromSet: %v", err)
	}

	// Element should be gone
	exec.mu.Lock()
	_, elemOK := exec.sets["direct_dst"].elements["1.2.3.4"]
	_, otherOK := exec.sets["direct_dst"].elements["5.6.7.8"]
	exec.mu.Unlock()
	if elemOK {
		t.Error("element 1.2.3.4 should have been removed")
	}
	if !otherOK {
		t.Error("element 5.6.7.8 should still exist")
	}

	// File should be persisted without the removed element
	path := filepath.Join(nft.statePath, "direct_dst.nft")
	data, ok := files.GetFile(path)
	if !ok {
		t.Error("set file not persisted after remove")
	}
	if strings.Contains(string(data), "1.2.3.4") {
		t.Errorf("persisted file still contains removed element: %s", data)
	}
}

func TestGetSet_ReturnsTypeAndElements(t *testing.T) {
	nft, exec, _ := newTestNft(t)

	exec.mu.Lock()
	exec.sets["proxy_dst"] = &memorySet{
		setType:  "ipv4_addr",
		elements: map[string]struct{}{"10.0.0.1": {}},
	}
	exec.mu.Unlock()

	typ, elems, err := nft.GetSet("proxy_dst")
	if err != nil {
		t.Fatalf("GetSet: %v", err)
	}
	if typ != "ipv4_addr" {
		t.Errorf("type = %q, want ipv4_addr", typ)
	}
	if len(elems) != 1 || elems[0] != "10.0.0.1" {
		t.Errorf("elems = %v, want [10.0.0.1]", elems)
	}
}

func TestGetSet_EmptySet(t *testing.T) {
	nft, exec, _ := newTestNft(t)

	exec.mu.Lock()
	exec.sets["empty"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	exec.mu.Unlock()

	typ, elems, err := nft.GetSet("empty")
	if err != nil {
		t.Fatalf("GetSet: %v", err)
	}
	if typ != "ipv4_addr" {
		t.Errorf("type = %q, want ipv4_addr", typ)
	}
	if elems != nil {
		t.Errorf("elems = %v, want nil for empty set", elems)
	}
}

func TestProxyEnabled_DefaultFalse(t *testing.T) {
	nft, _, _ := newTestNft(t)

	enabled, err := nft.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled: %v", err)
	}
	if enabled {
		t.Error("proxy should be disabled by default")
	}
}

func TestEnableDisableProxy(t *testing.T) {
	nft, _, files := newTestNft(t)

	// Enable
	if err := nft.EnableProxy(); err != nil {
		t.Fatalf("EnableProxy: %v", err)
	}
	enabled, err := nft.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled after enable: %v", err)
	}
	if !enabled {
		t.Error("proxy should be enabled after EnableProxy")
	}

	// Persistence file should exist
	_, ok := files.GetFile(tablePostPath)
	if !ok {
		t.Error("table-post file not written after EnableProxy")
	}

	// Disable
	if err := nft.DisableProxy(); err != nil {
		t.Fatalf("DisableProxy: %v", err)
	}
	enabled, err = nft.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled after disable: %v", err)
	}
	if enabled {
		t.Error("proxy should be disabled after DisableProxy")
	}

	// Persistence file should be removed
	_, ok = files.GetFile(tablePostPath)
	if ok {
		t.Error("table-post file should be removed after DisableProxy")
	}
}

func TestRenderAndLoadProxyRules(t *testing.T) {
	nft, _, files := newTestNft(t)

	if err := nft.RenderAndLoadProxyRules(); err != nil {
		t.Fatalf("RenderAndLoadProxyRules: %v", err)
	}

	path := filepath.Join(nft.statePath, "proxy.nft")
	data, ok := files.GetFile(path)
	if !ok {
		t.Fatal("proxy.nft not written")
	}

	content := string(data)
	if !strings.Contains(content, "transparent_proxy") {
		t.Error("proxy.nft should contain transparent_proxy chain")
	}
	if !strings.Contains(content, "transparent_proxy_mask") {
		t.Error("proxy.nft should contain transparent_proxy_mask chain")
	}
	// Check default port is rendered
	if !strings.Contains(content, "1081") {
		t.Error("proxy.nft should contain default port 1081")
	}
	if !strings.Contains(content, "1082") {
		t.Error("proxy.nft should contain forced port 1082")
	}
}

func TestParseNftSetNames(t *testing.T) {
	data := []byte(`{"nftables":[{"metainfo":{"version":"1.0"}},{"set":{"name":"direct_src","type":"ipv4_addr","family":"inet","table":"fw4"}},{"set":{"name":"proxy_dst","type":"ipv4_addr","family":"inet","table":"fw4"}}]}`)
	names, err := parseNftSetNames(data)
	if err != nil {
		t.Fatalf("parseNftSetNames: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("expected 2 names, got %d", len(names))
	}
	want := map[string]bool{"direct_src": true, "proxy_dst": true}
	for _, n := range names {
		if !want[n] {
			t.Errorf("unexpected set name: %q", n)
		}
	}
}

func TestParseNftSetJSON_StringElements(t *testing.T) {
	data := []byte(`{"nftables":[{"metainfo":{"version":"1.0"}},{"set":{"name":"test","type":"ipv4_addr","family":"inet","table":"fw4","elem":["1.2.3.4","5.6.7.8"]}}]}`)
	typ, elems, err := parseNftSetJSON(data)
	if err != nil {
		t.Fatalf("parseNftSetJSON: %v", err)
	}
	if typ != "ipv4_addr" {
		t.Errorf("type = %q, want ipv4_addr", typ)
	}
	if len(elems) != 2 {
		t.Fatalf("expected 2 elements, got %d", len(elems))
	}
}

func TestParseNftSetJSON_Prefix(t *testing.T) {
	data := []byte(`{"nftables":[{"metainfo":{"version":"1.0"}},{"set":{"name":"test","type":"ipv4_addr","family":"inet","table":"fw4","elem":[{"prefix":{"addr":"10.0.0.0","len":8}}]}}]}`)
	_, elems, err := parseNftSetJSON(data)
	if err != nil {
		t.Fatalf("parseNftSetJSON: %v", err)
	}
	if len(elems) != 1 || elems[0] != "10.0.0.0/8" {
		t.Errorf("elems = %v, want [10.0.0.0/8]", elems)
	}
}

func TestParseNftSetJSON_Range(t *testing.T) {
	data := []byte(`{"nftables":[{"metainfo":{"version":"1.0"}},{"set":{"name":"test","type":"ipv4_addr","family":"inet","table":"fw4","elem":[{"range":["10.0.0.1","10.0.0.255"]}]}}]}`)
	_, elems, err := parseNftSetJSON(data)
	if err != nil {
		t.Fatalf("parseNftSetJSON: %v", err)
	}
	if len(elems) != 1 || elems[0] != "10.0.0.1-10.0.0.255" {
		t.Errorf("elems = %v, want [10.0.0.1-10.0.0.255]", elems)
	}
}

func TestParseNftSetJSON_EmptySet(t *testing.T) {
	data := []byte(`{"nftables":[{"metainfo":{"version":"1.0"}},{"set":{"name":"test","type":"ipv4_addr","family":"inet","table":"fw4"}}]}`)
	typ, elems, err := parseNftSetJSON(data)
	if err != nil {
		t.Fatalf("parseNftSetJSON: %v", err)
	}
	if typ != "ipv4_addr" {
		t.Errorf("type = %q, want ipv4_addr", typ)
	}
	if elems != nil {
		t.Errorf("elems = %v, want nil", elems)
	}
}

func TestSyncAllSets(t *testing.T) {
	nft, exec, files := newTestNft(t)

	sets := []string{"a", "b"}
	exec.mu.Lock()
	exec.sets["a"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{"1.1.1.1": {}}}
	exec.sets["b"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	exec.mu.Unlock()

	if err := nft.SyncAllSets(sets); err != nil {
		t.Fatalf("SyncAllSets: %v", err)
	}

	for _, name := range sets {
		path := filepath.Join(nft.statePath, name+".nft")
		if _, ok := files.GetFile(path); !ok {
			t.Errorf("set file %s not persisted", path)
		}
	}
}

func TestSyncAllSets_MissingSetReturnsError(t *testing.T) {
	nft, _, _ := newTestNft(t)

	// "ghost" was never created in MemoryNft, so textListSet will return an error.
	err := nft.SyncAllSets([]string{"ghost"})
	if err == nil {
		t.Fatal("expected error for missing set, got nil")
	}
	if !strings.Contains(err.Error(), "ghost") {
		t.Errorf("error = %q, want mention of set name ghost", err.Error())
	}
}

// delayedNftExecutor wraps MemoryNft to simulate nft subprocess latency while
// allowing concurrent calls to overlap naturally (just like real ExecNftRunner).
type delayedNftExecutor struct {
	inner            *MemoryNft
	readDelay        time.Duration
	slowBatchMatch   string
	slowBatchDelay   time.Duration
	onSlowBatchStart func()
	onRun            func(args []string) func()
}

func (d *delayedNftExecutor) Run(args ...string) ([]byte, error) {
	if d.onRun != nil {
		if done := d.onRun(args); done != nil {
			defer done()
		}
	}

	if len(args) >= 2 && args[0] == "-f" && d.slowBatchMatch != "" && d.slowBatchDelay > 0 {
		if data, err := os.ReadFile(args[1]); err == nil && strings.Contains(string(data), d.slowBatchMatch) {
			if d.onSlowBatchStart != nil {
				d.onSlowBatchStart()
			}
			time.Sleep(d.slowBatchDelay)
		}
	} else if d.readDelay > 0 && isReadNftCommand(args) {
		time.Sleep(d.readDelay)
	}

	return d.inner.Run(args...)
}

func isReadNftCommand(args []string) bool {
	if len(args) >= 3 && args[0] == "-j" && args[1] == "list" {
		return true
	}
	if len(args) >= 2 && args[0] == "list" {
		return true
	}
	return false
}

// Regression test: fails if a single global mutex is restored on NftManager.
func TestNftManager_LoadSetDoesNotBlockUnrelatedReadsAndProxyToggle(t *testing.T) {
	inner := NewMemoryNft()
	files := NewMemoryFileStore()
	loadStarted := make(chan struct{}, 1)

	exec := &delayedNftExecutor{
		inner:          inner,
		readDelay:      5 * time.Millisecond,
		slowBatchMatch: "set chnroute",
		slowBatchDelay: 200 * time.Millisecond,
		onSlowBatchStart: func() {
			select {
			case loadStarted <- struct{}{}:
			default:
			}
		},
	}

	cfg := BuildDefaultConfig()
	nft := NewNftManager(exec, files, cfg.Proxy, filepath.Join(t.TempDir(), "nft"))
	checker := NewChecker(cfg.Checker, nft)

	inner.mu.Lock()
	inner.sets["chnroute"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	inner.sets["direct_dst"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{"1.2.3.4": {}}}
	inner.mu.Unlock()

	loadErrCh := make(chan error, 1)
	go func() {
		def := "set chnroute {\n    type ipv4_addr\n    flags interval\n    auto-merge\n    elements = { 1.0.1.0/24 }\n}\n"
		loadErrCh <- nft.LoadSet("chnroute", def)
	}()

	select {
	case <-loadStarted:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for LoadSet(chnroute) to start")
	}

	const maxLatency = 25 * time.Millisecond
	var wg sync.WaitGroup

	// 4 concurrent GetSet("direct_dst") calls should not stall on chnroute.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			start := time.Now()
			_, elems, err := nft.GetSet("direct_dst")
			elapsed := time.Since(start)
			if err != nil {
				t.Errorf("GetSet[%d] error: %v", idx, err)
				return
			}
			if len(elems) != 1 || elems[0] != "1.2.3.4" {
				t.Errorf("GetSet[%d] elems = %v, want [1.2.3.4]", idx, elems)
			}
			if elapsed >= maxLatency {
				t.Errorf("GetSet[%d] stalled for %v during LoadSet(chnroute), want < %v", idx, elapsed, maxLatency)
			}
		}(i)
	}

	// ProxyEnabled should not stall on chnroute.
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		_, err := nft.ProxyEnabled()
		elapsed := time.Since(start)
		if err != nil {
			t.Errorf("ProxyEnabled error: %v", err)
			return
		}
		if elapsed >= maxLatency {
			t.Errorf("ProxyEnabled stalled for %v during LoadSet(chnroute), want < %v", elapsed, maxLatency)
		}
	}()

	// Checker.SetProxyEnabled should not stall on chnroute.
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		err := checker.SetProxyEnabled(true)
		elapsed := time.Since(start)
		if err != nil {
			t.Errorf("Checker.SetProxyEnabled(true) error: %v", err)
			return
		}
		if elapsed >= maxLatency {
			t.Errorf("Checker.SetProxyEnabled stalled for %v during LoadSet(chnroute), want < %v", elapsed, maxLatency)
		}
	}()

	wg.Wait()

	if err := <-loadErrCh; err != nil {
		t.Fatalf("LoadSet(chnroute) error: %v", err)
	}

	enabled, err := nft.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled after toggle: %v", err)
	}
	if !enabled {
		t.Error("expected proxy to be enabled")
	}
}

// Regression test: 8 concurrent 10ms GetSet calls must run in parallel (< 30ms),
// not serialize behind an exclusive mutex (~80ms).
func TestNftManager_ConcurrentGetSetRunsInParallel(t *testing.T) {
	inner := NewMemoryNft()
	files := NewMemoryFileStore()
	exec := &delayedNftExecutor{
		inner:     inner,
		readDelay: 10 * time.Millisecond,
	}

	cfg := BuildDefaultConfig()
	nft := NewNftManager(exec, files, cfg.Proxy, filepath.Join(t.TempDir(), "nft"))

	inner.mu.Lock()
	inner.sets["direct_dst"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{"8.8.8.8": {}}}
	inner.mu.Unlock()

	const numReaders = 8
	var wg sync.WaitGroup
	start := time.Now()

	for i := 0; i < numReaders; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			typ, elems, err := nft.GetSet("direct_dst")
			if err != nil {
				t.Errorf("GetSet[%d]: %v", idx, err)
				return
			}
			if typ != "ipv4_addr" || len(elems) != 1 || elems[0] != "8.8.8.8" {
				t.Errorf("GetSet[%d] = (%q, %v), want (ipv4_addr, [8.8.8.8])", idx, typ, elems)
			}
		}(i)
	}

	wg.Wait()
	elapsed := time.Since(start)

	if elapsed >= 30*time.Millisecond {
		t.Errorf("%d concurrent 10ms GetSet calls took %v, want < 30ms (reads appear serialized)", numReaders, elapsed)
	}
}

// Verifies that concurrent AddToSet, RemoveFromSet, and SyncAllSets on the same
// set stay strictly serialized and keep kernel state and .nft state file consistent.
func TestNftManager_SameSetMutationsStaySerializedAndConsistent(t *testing.T) {
	inner := NewMemoryNft()
	files := NewMemoryFileStore()

	var activeWriters atomic.Int32
	var overlapDetected atomic.Bool

	exec := &delayedNftExecutor{
		inner: inner,
		onRun: func(args []string) func() {
			// Any operation invoked by AddToSet/RemoveFromSet/SyncAllSets on direct_dst
			// runs while holding setLock("direct_dst").Lock(); check that no two overlap.
			if len(args) >= 5 && args[4] == "direct_dst" && (args[0] == "add" || args[0] == "delete" || args[0] == "list") {
				if activeWriters.Add(1) > 1 {
					overlapDetected.Store(true)
				}
				time.Sleep(time.Millisecond)
				return func() {
					activeWriters.Add(-1)
				}
			}
			return nil
		},
	}

	cfg := BuildDefaultConfig()
	nft := NewNftManager(exec, files, cfg.Proxy, filepath.Join(t.TempDir(), "nft"))

	inner.mu.Lock()
	inner.sets["direct_dst"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	inner.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		ip := fmt.Sprintf("10.0.0.%d", i+1)
		wg.Add(3)
		go func(addr string) {
			defer wg.Done()
			if err := nft.AddToSet("direct_dst", addr); err != nil {
				t.Errorf("AddToSet(%s): %v", addr, err)
			}
		}(ip)
		go func(addr string) {
			defer wg.Done()
			if err := nft.RemoveFromSet("direct_dst", addr); err != nil {
				t.Errorf("RemoveFromSet(%s): %v", addr, err)
			}
		}(ip)
		go func() {
			defer wg.Done()
			if err := nft.SyncAllSets([]string{"direct_dst"}); err != nil {
				t.Errorf("SyncAllSets: %v", err)
			}
		}()
	}
	wg.Wait()

	if overlapDetected.Load() {
		t.Error("concurrent mutating operations on the same set overlapped")
	}

	// Verify kernel state matches persisted state file.
	_, kernelElems, err := nft.GetSet("direct_dst")
	if err != nil {
		t.Fatalf("GetSet(direct_dst): %v", err)
	}
	sort.Strings(kernelElems)

	path := filepath.Join(nft.statePath, "direct_dst.nft")
	fileBytes, ok := files.GetFile(path)
	if !ok {
		t.Fatalf("state file %s not found", path)
	}

	// Restore the persisted state file into a fresh MemoryNft and compare elements.
	verifyNft := NewMemoryNft()
	verifyMgr := NewNftManager(verifyNft, NewMemoryFileStore(), cfg.Proxy, filepath.Join(t.TempDir(), "verify"))
	if err := verifyMgr.loadBatch(fmt.Sprintf("table inet fw4 {\n%s}\n", fileBytes)); err != nil {
		t.Fatalf("load persisted state file: %v", err)
	}
	_, fileElems, err := verifyMgr.GetSet("direct_dst")
	if err != nil {
		t.Fatalf("GetSet from restored state file: %v", err)
	}
	sort.Strings(fileElems)

	if !reflect.DeepEqual(kernelElems, fileElems) {
		t.Errorf("state file elements %v != kernel elements %v", fileElems, kernelElems)
	}
}

func TestNftManager_SyncAllSetsAndEnsureSetsExistLockPerSet(t *testing.T) {
	inner := NewMemoryNft()
	files := NewMemoryFileStore()
	loadStarted := make(chan struct{}, 1)

	exec := &delayedNftExecutor{
		inner:          inner,
		slowBatchMatch: "set chnroute",
		slowBatchDelay: 200 * time.Millisecond,
		onSlowBatchStart: func() {
			select {
			case loadStarted <- struct{}{}:
			default:
			}
		},
	}

	cfg := BuildDefaultConfig()
	nft := NewNftManager(exec, files, cfg.Proxy, filepath.Join(t.TempDir(), "nft"))

	inner.mu.Lock()
	inner.sets["chnroute"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{}}
	inner.sets["direct_dst"] = &memorySet{setType: "ipv4_addr", elements: map[string]struct{}{"1.1.1.1": {}}}
	inner.mu.Unlock()

	loadErrCh := make(chan error, 1)
	go func() {
		def := "set chnroute {\n    type ipv4_addr\n    flags interval\n    auto-merge\n    elements = { 1.0.1.0/24 }\n}\n"
		loadErrCh <- nft.LoadSet("chnroute", def)
	}()

	select {
	case <-loadStarted:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for LoadSet(chnroute) to start")
	}

	start := time.Now()
	if err := nft.SyncAllSets([]string{"direct_dst"}); err != nil {
		t.Fatalf("SyncAllSets(direct_dst): %v", err)
	}
	if err := nft.EnsureSetsExist([]string{"proxy_dst"}); err != nil {
		t.Fatalf("EnsureSetsExist(proxy_dst): %v", err)
	}
	elapsed := time.Since(start)

	if elapsed >= 50*time.Millisecond {
		t.Errorf("SyncAllSets/EnsureSetsExist on unrelated sets took %v during LoadSet(chnroute), want < 50ms", elapsed)
	}

	if err := <-loadErrCh; err != nil {
		t.Fatalf("LoadSet(chnroute): %v", err)
	}
}
