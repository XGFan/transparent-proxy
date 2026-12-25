package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

const (
	maxResponseDrainBytes = 64 * 1024
	maxCheckerRedirects   = 10
)

type ipResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Checker performs periodic health checks and toggles proxy state.
type Checker struct {
	nft *NftManager

	config  CheckerConfig
	rootCtx context.Context
	cancel  context.CancelFunc
	started bool
	running bool

	status              int // 1=up, -1=down, 0=unknown
	consecutiveFailures int
	lastCheck           time.Time
	lastError           string
	notifiedDown        bool // true after failure notification sent, reset on recovery

	// clientTransport is a test-only override for the HTTP transport used by
	// checker requests (nil in production, which enforces safe dial-time IP checks).
	clientTransport http.RoundTripper

	proxyMu sync.Mutex   // serializes proxy state transitions
	mu      sync.RWMutex // protects status fields
}

func NewChecker(config CheckerConfig, nft *NftManager) *Checker {
	return &Checker{
		nft:    nft,
		config: config,
	}
}

// Start launches the health check loop in the background.
func (c *Checker) Start(ctx context.Context) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.rootCtx = ctx
	config := c.config
	c.mu.Unlock()

	c.startLoop(ctx, config)
}

// Status returns 1 (up), -1 (down), or 0 (unknown).
func (c *Checker) Status() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

func (c *Checker) IsRunning() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.running
}

func (c *Checker) ConsecutiveFailures() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.consecutiveFailures
}

func (c *Checker) LastCheck() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.lastCheck.IsZero() {
		return ""
	}
	return c.lastCheck.Format(time.RFC3339)
}

func (c *Checker) LastError() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastError
}

// SetProxyEnabled manually toggles the proxy state.
func (c *Checker) SetProxyEnabled(enabled bool) error {
	if c == nil {
		return errors.New("checker is nil")
	}

	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()

	current, err := c.nft.ProxyEnabled()
	if err != nil {
		return fmt.Errorf("read proxy state: %w", err)
	}
	if current == enabled {
		return nil
	}

	if enabled {
		return c.nft.EnableProxy()
	}
	return c.nft.DisableProxy()
}

// ProxyEnabled reads current proxy state from nft.
func (c *Checker) ProxyEnabled() (bool, error) {
	if c == nil || c.nft == nil {
		return false, nil
	}
	return c.nft.ProxyEnabled()
}

// ProxyStatus returns "running", "stopped", or "unknown".
func (c *Checker) ProxyStatus() string {
	enabled, err := c.ProxyEnabled()
	if err != nil {
		return "unknown"
	}
	if enabled {
		return "running"
	}
	return "stopped"
}

// UpdateConfig restarts the health check loop with new config.
func (c *Checker) UpdateConfig(config CheckerConfig) {
	if c == nil {
		return
	}

	c.mu.Lock()
	oldCancel := c.cancel
	started := c.started
	rootCtx := c.rootCtx
	c.config = config
	c.cancel = nil
	c.running = false
	c.status = 0
	c.consecutiveFailures = 0
	c.lastCheck = time.Time{}
	c.lastError = ""
	c.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if started {
		c.startLoop(rootCtx, config)
	}
}

func (c *Checker) startLoop(ctx context.Context, config CheckerConfig) {
	if ctx == nil || !config.Enabled || strings.TrimSpace(config.URL) == "" {
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.cancel = cancel
	c.running = true
	c.mu.Unlock()

	timeout := parseDuration(config.Timeout, 10*time.Second)
	client := c.buildClient(timeout, config)

	go func() {
		defer func() {
			c.mu.Lock()
			c.running = false
			c.cancel = nil
			c.mu.Unlock()
		}()

		interval := parseDuration(config.Interval, 30*time.Second)
		for {
			if runCtx.Err() != nil {
				return
			}
			c.checkOnce(runCtx, config, client)
			select {
			case <-runCtx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
}

func (c *Checker) checkOnce(ctx context.Context, config CheckerConfig, client *http.Client) {
	now := time.Now().UTC()
	success, err := doCheckerRequest(ctx, config, client)
	if ctx.Err() != nil {
		return
	}

	if success {
		c.mu.Lock()
		wasDown := c.notifiedDown
		c.status = 1
		c.consecutiveFailures = 0
		c.lastCheck = now
		c.lastError = ""
		c.notifiedDown = false
		c.mu.Unlock()

		if actionErr := c.tryEnableProxy(); actionErr != nil {
			log.Printf("checker: enable proxy failed: %v", actionErr)
			c.mu.Lock()
			c.lastError = actionErr.Error()
			c.mu.Unlock()
		}

		if wasDown {
			sendBarkNotification(config.BarkServer, config.BarkToken, "透明代理恢复")
		}
		return
	}

	lastError := "checker failed"
	if err != nil {
		lastError = err.Error()
	}
	log.Printf("checker: health check failed: %s", lastError)

	c.mu.Lock()
	c.status = -1
	c.consecutiveFailures++
	c.lastCheck = now
	c.lastError = lastError
	threshold := config.FailureThreshold
	if threshold < 1 {
		threshold = 1
	}
	thresholdReached := c.consecutiveFailures >= threshold
	onFailure := config.OnFailure
	alreadyNotified := c.notifiedDown
	c.mu.Unlock()

	if !thresholdReached {
		return
	}

	// Send failure notification once
	if !alreadyNotified {
		c.mu.Lock()
		c.notifiedDown = true
		c.mu.Unlock()

		action := "禁用代理"
		if onFailure == "keep" {
			action = "保持代理"
		}
		sendBarkNotification(config.BarkServer, config.BarkToken, fmt.Sprintf("透明代理错误，操作：%s", action))
	}

	if onFailure == "keep" {
		return
	}

	if actionErr := c.tryDisableProxy(); actionErr != nil {
		log.Printf("checker: disable proxy failed: %v", actionErr)
		c.mu.Lock()
		c.lastError = fmt.Sprintf("%s; %s", lastError, actionErr.Error())
		c.mu.Unlock()
	}
}

func (c *Checker) tryEnableProxy() error {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()

	enabled, err := c.nft.ProxyEnabled()
	if err != nil {
		return err
	}
	if !enabled {
		return c.nft.EnableProxy()
	}
	return nil
}

func (c *Checker) tryDisableProxy() error {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()

	enabled, err := c.nft.ProxyEnabled()
	if err != nil {
		return err
	}
	if enabled {
		return c.nft.DisableProxy()
	}
	return nil
}

func doCheckerRequest(ctx context.Context, config CheckerConfig, client *http.Client) (bool, error) {
	method := strings.ToUpper(strings.TrimSpace(config.Method))
	if method != http.MethodGet {
		method = http.MethodHead
	}

	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSpace(config.URL), nil)
	if err != nil {
		return false, fmt.Errorf("create request: %w", err)
	}
	if host := strings.TrimSpace(config.Host); host != "" {
		req.Host = host
	}

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, err
		}
		return false, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseDrainBytes))

	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return true, nil
	}
	return false, fmt.Errorf("status %d", resp.StatusCode)
}

func parseDuration(raw string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func (c *Checker) buildClient(timeout time.Duration, config CheckerConfig) *http.Client {
	if c.clientTransport != nil {
		return &http.Client{
			Timeout:   timeout,
			Transport: c.clientTransport,
		}
	}
	return buildCheckerClient(timeout, config.Proxy, config.AllowLocalProxy)
}

type contextDialerFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f contextDialerFunc) Dial(network, addr string) (net.Conn, error) {
	return f(context.Background(), network, addr)
}

func (f contextDialerFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

func safeControl(allowLoopback bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("invalid dial address %q: %w", address, err)
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("invalid dial IP %q: %w", host, err)
		}
		if isBlockedIP(addr, allowLoopback) {
			return fmt.Errorf("blocked target IP %s", addr.Unmap())
		}
		return nil
	}
}

func safeDialContext(resolver ipResolver, allowLoopback bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	baseDialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   safeControl(allowLoopback),
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid target address %q: %w", addr, err)
		}
		if err := validateTargetHost(host, allowLoopback); err != nil {
			return nil, err
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			return baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		ips, err := resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("resolve %q: no IP addresses found", host)
		}
		for _, ip := range ips {
			if isBlockedIP(ip, allowLoopback) {
				return nil, fmt.Errorf("blocked resolved IP %s for %q", ip.Unmap(), host)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, err := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

func safeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxCheckerRedirects {
		return fmt.Errorf("stopped after %d redirects", maxCheckerRedirects)
	}
	if req == nil || req.URL == nil {
		return errors.New("redirect missing target URL")
	}
	if err := validateHTTPURL(req.URL.String(), "redirect target", true); err != nil {
		return fmt.Errorf("blocked redirect: %w", err)
	}
	return nil
}

func newSafeTransport(resolver ipResolver, allowLoopback bool) *http.Transport {
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.Proxy = nil
	tr.DialContext = safeDialContext(resolver, allowLoopback)
	return tr
}

func newSafeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     newSafeTransport(nil, false),
		CheckRedirect: safeCheckRedirect,
	}
}

// buildCheckerClient creates an HTTP client with dial-time IP checks, optionally via SOCKS5 proxy.
func buildCheckerClient(timeout time.Duration, proxyAddr string, allowLocalProxy bool) *http.Client {
	proxyAddr = strings.TrimSpace(proxyAddr)
	if proxyAddr == "" {
		return newSafeHTTPClient(timeout)
	}

	if err := validateProxyAddr(proxyAddr, allowLocalProxy); err != nil {
		return &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					return nil, fmt.Errorf("invalid socks5 proxy: %w", err)
				},
			},
			CheckRedirect: safeCheckRedirect,
		}
	}

	forwardDialer := contextDialerFunc(safeDialContext(nil, allowLocalProxy))
	socksDialer, err := proxy.SOCKS5("tcp", proxyAddr, nil, forwardDialer)
	if err != nil {
		log.Printf("checker: invalid socks5 proxy %q: %v", proxyAddr, err)
		return &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					return nil, fmt.Errorf("invalid socks5 proxy %q: %w", proxyAddr, err)
				},
			},
			CheckRedirect: safeCheckRedirect,
		}
	}

	tr := newSafeTransport(nil, false)
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid target address %q: %w", addr, err)
		}
		if err := validateTargetHost(host, false); err != nil {
			return nil, err
		}
		if cd, ok := socksDialer.(proxy.ContextDialer); ok {
			return cd.DialContext(ctx, network, addr)
		}
		return socksDialer.Dial(network, addr)
	}

	return &http.Client{
		Timeout:       timeout,
		Transport:     tr,
		CheckRedirect: safeCheckRedirect,
	}
}

func buildBarkClient(timeout time.Duration) *http.Client {
	return newSafeHTTPClient(timeout)
}

func doBarkRequest(ctx context.Context, barkURL string, client *http.Client) error {
	if err := validateHTTPURL(barkURL, "checker.bark_server", true); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, barkURL, nil)
	if err != nil {
		return fmt.Errorf("create bark request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseDrainBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("status %d", resp.StatusCode)
}

// sendBarkNotification sends a push notification via Bark.
// Failures are logged but never affect the caller.
//
// server empty falls back to the official https://api.day.app — this is the
// backward-compat path for config.yaml files written before bark_server
// existed: upgrading without touching the file must keep pushing to the
// same place it always did.
func sendBarkNotification(server, token, message string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}

	barkURL := buildBarkURL(server, token, message)

	go func() {
		if err := doBarkRequest(context.Background(), barkURL, buildBarkClient(10*time.Second)); err != nil {
			log.Printf("bark notification failed: %v", err)
			return
		}
		log.Printf("bark notification sent: %s", message)
	}()
}

// buildBarkURL builds the push URL without sending anything — a pure
// function so the server-default/trailing-slash/escaping behavior can be
// unit tested without a network mock.
func buildBarkURL(server, token, message string) string {
	server = strings.TrimSpace(server)
	if server == "" {
		server = "https://api.day.app"
	}
	server = strings.TrimSuffix(server, "/")
	return fmt.Sprintf("%s/%s/%s", server, url.PathEscape(token), url.PathEscape(message))
}
