package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestChecker(t *testing.T, ts *httptest.Server) (*Checker, *MemoryNft) {
	t.Helper()
	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	config := BuildDefaultConfig()
	nft := NewNftManager(exec, files, config.Proxy, filepath.Join(t.TempDir(), "nft"))

	checkerCfg := CheckerConfig{
		Enabled:          true,
		Method:           "HEAD",
		URL:              ts.URL,
		Host:             "test",
		Timeout:          "2s",
		Interval:         "50ms",
		FailureThreshold: 2,
		OnFailure:        "disable",
	}
	checker := NewChecker(checkerCfg, nft)
	checker.clientTransport = ts.Client().Transport
	return checker, exec
}

func TestChecker_DetectsSuccess(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	checker, exec := newTestChecker(t, ts)

	// Enable proxy so checker can verify it stays enabled
	exec.mu.Lock()
	exec.proxyEnabled = false
	exec.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker.Start(ctx)

	// Wait for at least one check cycle
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for checker to report up")
		default:
		}
		if checker.Status() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if checker.ConsecutiveFailures() != 0 {
		t.Errorf("consecutiveFailures = %d, want 0", checker.ConsecutiveFailures())
	}
}

func TestChecker_DisablesProxyAfterThreshold(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	checker, exec := newTestChecker(t, ts)

	// Enable proxy first
	exec.mu.Lock()
	exec.proxyEnabled = true
	exec.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker.Start(ctx)

	// Wait for proxy to be disabled (threshold = 2, interval = 50ms)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for proxy to be disabled")
		default:
		}
		exec.mu.Lock()
		disabled := !exec.proxyEnabled
		exec.mu.Unlock()
		if disabled {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if checker.Status() != -1 {
		t.Errorf("status = %d, want -1 (down)", checker.Status())
	}
}

func TestChecker_OnFailureKeep_DoesNotDisable(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	config := BuildDefaultConfig()
	nft := NewNftManager(exec, files, config.Proxy, filepath.Join(t.TempDir(), "nft"))

	checkerCfg := CheckerConfig{
		Enabled:          true,
		Method:           "HEAD",
		URL:              ts.URL,
		Host:             "test",
		Timeout:          "2s",
		Interval:         "50ms",
		FailureThreshold: 1,
		OnFailure:        "keep",
	}
	checker := NewChecker(checkerCfg, nft)
	checker.clientTransport = ts.Client().Transport

	// Enable proxy
	exec.mu.Lock()
	exec.proxyEnabled = true
	exec.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker.Start(ctx)

	// Wait for failures to accumulate past threshold
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for failure detection")
		default:
		}
		if checker.ConsecutiveFailures() >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Proxy should still be enabled despite failures
	exec.mu.Lock()
	stillEnabled := exec.proxyEnabled
	exec.mu.Unlock()
	if !stillEnabled {
		t.Error("proxy should remain enabled with on_failure=keep")
	}
}

func TestChecker_ReenablesOnRecovery(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer ts.Close()

	checker, exec := newTestChecker(t, ts)

	// Start with proxy disabled (simulating previous failure)
	exec.mu.Lock()
	exec.proxyEnabled = false
	exec.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker.Start(ctx)

	// Wait for failure detection
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for failure detection")
		default:
		}
		if checker.Status() == -1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Switch to success
	failing.Store(false)

	// Wait for recovery (proxy re-enabled)
	deadline = time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for proxy to be re-enabled")
		default:
		}
		exec.mu.Lock()
		enabled := exec.proxyEnabled
		exec.mu.Unlock()
		if enabled {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if checker.Status() != 1 {
		t.Errorf("status = %d, want 1 (up) after recovery", checker.Status())
	}
}

func TestChecker_SetProxyEnabled(t *testing.T) {
	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	config := BuildDefaultConfig()
	nft := NewNftManager(exec, files, config.Proxy, filepath.Join(t.TempDir(), "nft"))
	checker := NewChecker(config.Checker, nft)

	// Initially disabled
	enabled, err := checker.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled: %v", err)
	}
	if enabled {
		t.Error("proxy should be disabled initially")
	}

	// Enable
	if err := checker.SetProxyEnabled(true); err != nil {
		t.Fatalf("SetProxyEnabled(true): %v", err)
	}
	enabled, err = checker.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled after enable: %v", err)
	}
	if !enabled {
		t.Error("proxy should be enabled")
	}

	// Disable
	if err := checker.SetProxyEnabled(false); err != nil {
		t.Fatalf("SetProxyEnabled(false): %v", err)
	}
	enabled, err = checker.ProxyEnabled()
	if err != nil {
		t.Fatalf("ProxyEnabled after disable: %v", err)
	}
	if enabled {
		t.Error("proxy should be disabled")
	}

	// Idempotent: disable again
	if err := checker.SetProxyEnabled(false); err != nil {
		t.Fatalf("SetProxyEnabled(false) idempotent: %v", err)
	}
}

func TestChecker_UpdateConfig_RestartsLoop(t *testing.T) {
	callCount := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	checker, _ := newTestChecker(t, ts)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checker.Start(ctx)

	// Wait for first check
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for first check")
		default:
		}
		if checker.Status() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Update config (disable checker)
	newCfg := CheckerConfig{
		Enabled:          false,
		Method:           "HEAD",
		URL:              ts.URL,
		Host:             "test",
		Timeout:          "2s",
		Interval:         "50ms",
		FailureThreshold: 2,
		OnFailure:        "disable",
	}
	checker.UpdateConfig(newCfg)

	// After update with enabled=false, the loop should stop
	time.Sleep(200 * time.Millisecond)
	if checker.IsRunning() {
		t.Error("checker should not be running after disable")
	}
	if checker.Status() != 0 {
		t.Errorf("status = %d, want 0 (unknown) after config reset", checker.Status())
	}
}

func TestChecker_ProxyStatus(t *testing.T) {
	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	config := BuildDefaultConfig()
	nft := NewNftManager(exec, files, config.Proxy, filepath.Join(t.TempDir(), "nft"))
	checker := NewChecker(config.Checker, nft)

	status := checker.ProxyStatus()
	if status != "stopped" {
		t.Errorf("ProxyStatus = %q, want stopped", status)
	}

	exec.mu.Lock()
	exec.proxyEnabled = true
	exec.mu.Unlock()

	status = checker.ProxyStatus()
	if status != "running" {
		t.Errorf("ProxyStatus = %q, want running", status)
	}
}

func TestChecker_NilSafety(t *testing.T) {
	var checker *Checker

	if checker.Status() != 0 {
		t.Error("nil checker Status should return 0")
	}
	if checker.IsRunning() {
		t.Error("nil checker IsRunning should return false")
	}
	if checker.ConsecutiveFailures() != 0 {
		t.Error("nil checker ConsecutiveFailures should return 0")
	}
	if checker.LastCheck() != "" {
		t.Error("nil checker LastCheck should return empty")
	}
	if checker.LastError() != "" {
		t.Error("nil checker LastError should return empty")
	}
	// Start should not panic
	checker.Start(context.Background())
	checker.UpdateConfig(CheckerConfig{})
}

// buildBarkURL 之前是硬编码 https://api.day.app，没有配置入口。这个测试覆盖
// server 的默认回落、自建端点覆盖、以及去尾斜杠（避免拼出 "example.com//token"
// 这种双斜杠 URL）。
func TestBuildBarkURL(t *testing.T) {
	tests := []struct {
		name    string
		server  string
		token   string
		message string
		want    string
	}{
		{
			name:   "空_server_回落官方地址",
			server: "", token: "tok", message: "msg",
			want: "https://api.day.app/tok/msg",
		},
		{
			name:   "自建端点以配置为准",
			server: "https://bark.internal.example", token: "tok", message: "msg",
			want: "https://bark.internal.example/tok/msg",
		},
		{
			name:   "去掉尾部斜杠避免双斜杠",
			server: "https://bark.internal.example/", token: "tok", message: "msg",
			want: "https://bark.internal.example/tok/msg",
		},
		{
			name:   "token或message里的特殊字符会被转义",
			server: "", token: "a/b", message: "透明代理错误，操作：禁用代理",
			want: "https://api.day.app/a%2Fb/%E9%80%8F%E6%98%8E%E4%BB%A3%E7%90%86%E9%94%99%E8%AF%AF%EF%BC%8C%E6%93%8D%E4%BD%9C%EF%BC%9A%E7%A6%81%E7%94%A8%E4%BB%A3%E7%90%86",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildBarkURL(tt.server, tt.token, tt.message)
			if got != tt.want {
				t.Errorf("buildBarkURL(%q, %q, %q) = %q, want %q", tt.server, tt.token, tt.message, got, tt.want)
			}
		})
	}
}

type staticResolver struct {
	ips map[string][]netip.Addr
}

func (r staticResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	return r.ips[host], nil
}

func TestBuildCheckerClient_BlocksLoopbackDirect(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	client := buildCheckerClient(2*time.Second, "", false)
	cfg := CheckerConfig{Method: "GET", URL: sink.URL}
	ok, err := doCheckerRequest(context.Background(), cfg, client)
	if ok || err == nil {
		t.Fatalf("expected loopback request to fail, got ok=%v err=%v", ok, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 requests to loopback sink, got %d", hits.Load())
	}
}

func TestSafeDialContext_BlocksDNSRebinding(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	_, port, err := strings.Cut(strings.TrimPrefix(sink.URL, "http://"), ":")
	if !err {
		t.Fatalf("failed to extract port from %q", sink.URL)
	}

	blockedIPs := []string{
		"127.0.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"169.254.169.254",
		"fe80::1",
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"ff02::1",
	}

	for _, rawIP := range blockedIPs {
		t.Run(rawIP, func(t *testing.T) {
			resolver := staticResolver{
				ips: map[string][]netip.Addr{
					"rebind.example.test": {netip.MustParseAddr(rawIP)},
				},
			}
			client := &http.Client{
				Timeout:       2 * time.Second,
				Transport:     newSafeTransport(resolver, false),
				CheckRedirect: safeCheckRedirect,
			}
			cfg := CheckerConfig{
				Method: "GET",
				URL:    "http://rebind.example.test:" + port + "/probe",
			}
			ok, reqErr := doCheckerRequest(context.Background(), cfg, client)
			if ok || reqErr == nil {
				t.Fatalf("expected DNS rebinding to %s to be blocked, got ok=%v err=%v", rawIP, ok, reqErr)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 requests to loopback sink, got %d", hits.Load())
	}
}

func TestSafeCheckRedirect_BlocksLoopbackAndInvalidTargets(t *testing.T) {
	var sinkHits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/secret", http.StatusFound)
	}))
	defer redirector.Close()

	// Use redirector's transport so the initial hop reaches the test server,
	// while safeCheckRedirect validates the redirect target.
	client := &http.Client{
		Timeout:       2 * time.Second,
		Transport:     redirector.Client().Transport,
		CheckRedirect: safeCheckRedirect,
	}

	ok, err := doCheckerRequest(context.Background(), CheckerConfig{Method: "GET", URL: redirector.URL}, client)
	if ok || err == nil {
		t.Fatalf("expected redirect to loopback to be blocked, got ok=%v err=%v", ok, err)
	}
	if !strings.Contains(err.Error(), "blocked redirect") {
		t.Errorf("error = %q, want mention of blocked redirect", err.Error())
	}
	if sinkHits.Load() != 0 {
		t.Fatalf("expected 0 requests to loopback sink, got %d", sinkHits.Load())
	}
}

func TestDoBarkRequest_BlocksLoopbackAndRedirects(t *testing.T) {
	var sinkHits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	barkURL := buildBarkURL(sink.URL, "canary-token", "test-msg")
	err := doBarkRequest(context.Background(), barkURL, buildBarkClient(2*time.Second))
	if err == nil {
		t.Fatal("expected Bark request to loopback to be blocked")
	}
	if sinkHits.Load() != 0 {
		t.Fatalf("expected 0 requests to Bark loopback sink, got %d", sinkHits.Load())
	}
}

func TestBuildCheckerClient_BlocksLoopbackProxyUnlessAllowed(t *testing.T) {
	var proxyHits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	proxyAddr := strings.TrimPrefix(sink.URL, "http://")
	client := buildCheckerClient(2*time.Second, proxyAddr, false)
	ok, err := doCheckerRequest(context.Background(), CheckerConfig{
		Method: "GET",
		URL:    "http://example.com",
	}, client)
	if ok || err == nil {
		t.Fatalf("expected loopback SOCKS5 proxy to be blocked, got ok=%v err=%v", ok, err)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("expected 0 connections to loopback proxy, got %d", proxyHits.Load())
	}
}

type countingReadCloser struct {
	r         io.Reader
	bytesRead int
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.bytesRead += n
	return n, err
}

func (c *countingReadCloser) Close() error { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestResponseBodyDrainIsBounded(t *testing.T) {
	oversized := bytes.Repeat([]byte("A"), maxResponseDrainBytes*4)

	t.Run("checker", func(t *testing.T) {
		body := &countingReadCloser{r: bytes.NewReader(oversized)}
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       body,
					Header:     make(http.Header),
				}, nil
			}),
		}
		ok, err := doCheckerRequest(context.Background(), CheckerConfig{
			Method: "GET",
			URL:    "http://example.com",
		}, client)
		if !ok || err != nil {
			t.Fatalf("doCheckerRequest: ok=%v err=%v", ok, err)
		}
		if body.bytesRead > maxResponseDrainBytes {
			t.Fatalf("drained %d bytes, want <= %d", body.bytesRead, maxResponseDrainBytes)
		}
	})

	t.Run("bark", func(t *testing.T) {
		body := &countingReadCloser{r: bytes.NewReader(oversized)}
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       body,
					Header:     make(http.Header),
				}, nil
			}),
		}
		err := doBarkRequest(context.Background(), "https://api.day.app/tok/msg", client)
		if err != nil {
			t.Fatalf("doBarkRequest: %v", err)
		}
		if body.bytesRead > maxResponseDrainBytes {
			t.Fatalf("drained %d bytes, want <= %d", body.bytesRead, maxResponseDrainBytes)
		}
	})
}
