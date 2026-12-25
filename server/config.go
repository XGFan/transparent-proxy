package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	DefaultConfigPath   = "/etc/transparent-proxy/config.yaml"
	DefaultListenAddr   = ":1444"
	DefaultNftStatePath = "/etc/nftables.d"
	ConfigVersion       = 1
	// configFilePerm 是**新建**配置文件的权限；配置可能含 api_key，默认不给 group/other。
	// 已存在的文件由 writeFileAtomically 沿用其现有权限。
	configFilePerm = 0600
)

// AppConfig is the top-level configuration.
type AppConfig struct {
	Version int    `yaml:"version"`
	Listen  string `yaml:"listen,omitempty"`
	// ApiKey 非空时所有 /api/* 请求需带 X-Api-Key 头；留空表示不启用鉴权。
	// 不在 /api/config 中暴露或修改，避免通过 API 泄露/清空。
	ApiKey   string         `yaml:"api_key,omitempty"`
	Proxy    ProxyConfig    `yaml:"proxy,omitempty"`
	Checker  CheckerConfig  `yaml:"checker,omitempty"`
	Nft      NftConfig      `yaml:"nft,omitempty"`
	ChnRoute ChnRouteConfig `yaml:"chnroute,omitempty"`
}

type ProxyConfig struct {
	LanInterface string `yaml:"lan_interface,omitempty" json:"lan_interface"`
	DefaultPort  int    `yaml:"default_port,omitempty" json:"default_port"`
	ForcedPort   int    `yaml:"forced_port,omitempty" json:"forced_port"`
	SelfMark     int    `yaml:"self_mark,omitempty" json:"self_mark"`
}

type CheckerConfig struct {
	Enabled          bool   `yaml:"enabled,omitempty" json:"enabled"`
	Method           string `yaml:"method,omitempty" json:"method"`
	URL              string `yaml:"url,omitempty" json:"url"`
	Host             string `yaml:"host,omitempty" json:"host,omitempty"`
	Timeout          string `yaml:"timeout,omitempty" json:"timeout"`
	Interval         string `yaml:"interval,omitempty" json:"interval"`
	FailureThreshold int    `yaml:"failure_threshold,omitempty" json:"failure_threshold"`
	OnFailure        string `yaml:"on_failure,omitempty" json:"on_failure"`
	Proxy            string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	// AllowLocalProxy permits a loopback checker.proxy (e.g. 127.0.0.1:1080).
	// Static config only (json:"-") so unauthenticated API callers cannot point
	// checker.proxy at loopback services.
	AllowLocalProxy bool   `yaml:"allow_local_proxy,omitempty" json:"-"`
	BarkToken       string `yaml:"bark_token,omitempty" json:"bark_token,omitempty"`
	// BarkServer is the Bark server notifications are pushed to. Empty means
	// the official https://api.day.app — applyDefaults/BuildDefaultConfig
	// both fill it in so upgrading an existing config.yaml that doesn't
	// mention this field keeps pushing to the same place it always did.
	BarkServer string `yaml:"bark_server,omitempty" json:"bark_server,omitempty"`
}

type NftConfig struct {
	StatePath string   `yaml:"state_path,omitempty" json:"state_path"`
	Sets      []string `yaml:"sets,omitempty" json:"sets"`
}

type ChnRouteConfig struct {
	AutoRefresh     bool   `yaml:"auto_refresh,omitempty" json:"auto_refresh"`
	RefreshInterval string `yaml:"refresh_interval,omitempty" json:"refresh_interval"`
}

// LoadConfig reads and parses a YAML config file.
func LoadConfig(configPath string) (*AppConfig, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", configPath, err)
	}
	return ParseConfig(raw)
}

// ParseConfig parses raw YAML bytes into an AppConfig.
func ParseConfig(raw []byte) (*AppConfig, error) {
	config := new(AppConfig)
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(config); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	config.applyDefaults()
	if err := config.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// SaveConfig validates, normalizes and atomically writes config to disk.
func SaveConfig(configPath string, config *AppConfig) (*AppConfig, error) {
	if config == nil {
		return nil, errors.New("config must not be nil")
	}

	raw, err := yaml.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}

	normalized, err := ParseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}

	raw, err = yaml.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("marshal normalized config: %w", err)
	}

	if err := writeFileAtomically(configPath, raw, configFilePerm); err != nil {
		return nil, err
	}
	return normalized, nil
}

// BuildDefaultConfig returns a default configuration.
func BuildDefaultConfig() *AppConfig {
	c := &AppConfig{
		Version: ConfigVersion,
		Listen:  DefaultListenAddr,
		Proxy: ProxyConfig{
			LanInterface: "br-lan",
			DefaultPort:  1081,
			ForcedPort:   1082,
			SelfMark:     255,
		},
		Checker: CheckerConfig{
			Enabled:          true,
			Method:           "HEAD",
			URL:              "http://www.google.com",
			Timeout:          "10s",
			Interval:         "30s",
			FailureThreshold: 3,
			OnFailure:        "disable",
			BarkServer:       "https://api.day.app",
		},
		Nft: NftConfig{
			StatePath: DefaultNftStatePath,
			Sets:      append([]string(nil), requiredSets...),
		},
		ChnRoute: ChnRouteConfig{
			AutoRefresh:     true,
			RefreshInterval: "168h",
		},
	}
	return c
}

func (c *AppConfig) applyDefaults() {
	if c.Listen == "" {
		c.Listen = DefaultListenAddr
	}
	if c.Proxy.LanInterface == "" {
		c.Proxy.LanInterface = "br-lan"
	}
	if c.Proxy.DefaultPort == 0 {
		c.Proxy.DefaultPort = 1081
	}
	if c.Proxy.ForcedPort == 0 {
		c.Proxy.ForcedPort = 1082
	}
	if c.Proxy.SelfMark == 0 {
		c.Proxy.SelfMark = 255
	}
	if c.Checker.Method == "" {
		c.Checker.Method = "HEAD"
	}
	if c.Checker.Timeout == "" {
		c.Checker.Timeout = "10s"
	}
	if c.Checker.Interval == "" {
		c.Checker.Interval = "30s"
	}
	if c.Checker.FailureThreshold <= 0 {
		c.Checker.FailureThreshold = 3
	}
	if c.Checker.OnFailure == "" {
		c.Checker.OnFailure = "disable"
	}
	if c.Checker.BarkServer == "" {
		c.Checker.BarkServer = "https://api.day.app"
	}
	if c.Nft.StatePath == "" {
		c.Nft.StatePath = DefaultNftStatePath
	}
	// 旧配置只列了引入 IPv6 分流之前的集合；缺的必备集合在这里补上。
	c.Nft.Sets = mergeRequiredSets(c.Nft.Sets)
	if c.ChnRoute.RefreshInterval == "" {
		c.ChnRoute.RefreshInterval = "168h"
	}
}

func (c *AppConfig) validate() error {
	if c.Version != ConfigVersion {
		return fmt.Errorf("unsupported config version %d: only %d is supported", c.Version, ConfigVersion)
	}
	if len(c.Nft.Sets) == 0 {
		return fmt.Errorf("nft.sets must not be empty")
	}
	for _, name := range c.Nft.Sets {
		if err := validateSetName(name); err != nil {
			return fmt.Errorf("nft.sets: %w", err)
		}
	}
	if err := validateInterfaceName(c.Proxy.LanInterface); err != nil {
		return fmt.Errorf("proxy.lan_interface: %w", err)
	}
	if c.Proxy.DefaultPort < 1 || c.Proxy.DefaultPort > 65535 {
		return fmt.Errorf("proxy.default_port must be 1-65535")
	}
	if c.Proxy.ForcedPort < 1 || c.Proxy.ForcedPort > 65535 {
		return fmt.Errorf("proxy.forced_port must be 1-65535")
	}
	if c.Proxy.SelfMark < 1 || c.Proxy.SelfMark > 255 {
		return fmt.Errorf("proxy.self_mark must be 1-255")
	}
	if err := c.Checker.validate(); err != nil {
		return err
	}
	if c.ChnRoute.RefreshInterval != "" {
		if _, err := time.ParseDuration(c.ChnRoute.RefreshInterval); err != nil {
			return fmt.Errorf("chnroute.refresh_interval: %w", err)
		}
	}
	if c.Checker.OnFailure != "disable" && c.Checker.OnFailure != "keep" {
		return fmt.Errorf("checker.on_failure must be \"disable\" or \"keep\"")
	}
	return nil
}

func (c *CheckerConfig) validate() error {
	method := strings.ToUpper(strings.TrimSpace(c.Method))
	if method != "GET" && method != "HEAD" {
		return fmt.Errorf("checker.method must be GET or HEAD")
	}
	if _, err := time.ParseDuration(c.Timeout); err != nil {
		return fmt.Errorf("checker.timeout: %w", err)
	}
	if _, err := time.ParseDuration(c.Interval); err != nil {
		return fmt.Errorf("checker.interval: %w", err)
	}
	if c.FailureThreshold < 1 {
		return fmt.Errorf("checker.failure_threshold must be at least 1")
	}
	if c.Host != "" {
		if err := validateHostHeader(c.Host); err != nil {
			return fmt.Errorf("checker.host: %w", err)
		}
	}
	if c.Proxy != "" {
		if err := validateProxyAddr(c.Proxy, c.AllowLocalProxy); err != nil {
			return fmt.Errorf("checker.proxy: %w", err)
		}
	}
	if c.BarkServer != "" {
		if err := validateHTTPURL(c.BarkServer, "checker.bark_server", false); err != nil {
			return err
		}
	}
	if c.Enabled || c.URL != "" {
		if err := validateHTTPURL(c.URL, "checker.url", true); err != nil {
			return err
		}
	}
	return nil
}

func validateHTTPURL(rawURL, field string, allowQueryOrFragment bool) error {
	if rawURL == "" || rawURL != strings.TrimSpace(rawURL) {
		return fmt.Errorf("%s must be a valid absolute URL without surrounding whitespace", field)
	}
	for _, r := range rawURL {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("%s must not contain whitespace or control characters", field)
		}
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || parsedURL.Scheme == "" {
		return fmt.Errorf("%s must be a valid absolute URL", field)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("%s scheme must be http or https", field)
	}
	if parsedURL.User != nil {
		return fmt.Errorf("%s must not include userinfo", field)
	}
	if parsedURL.Host == "" {
		return fmt.Errorf("%s must include a host", field)
	}
	if !allowQueryOrFragment && (parsedURL.RawQuery != "" || parsedURL.Fragment != "") {
		return fmt.Errorf("%s must not include query or fragment", field)
	}
	if port := parsedURL.Port(); port != "" {
		if err := validatePort(port); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	if err := validateTargetHost(parsedURL.Hostname(), false); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

func validateProxyAddr(raw string, allowLoopback bool) error {
	if raw != strings.TrimSpace(raw) {
		return fmt.Errorf("proxy address must not contain surrounding whitespace")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("proxy address must not contain whitespace or control characters")
		}
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return fmt.Errorf("must be valid host:port syntax")
	}
	if err := validatePort(port); err != nil {
		return err
	}
	return validateTargetHost(host, allowLoopback)
}

func validateHostHeader(host string) error {
	for _, r := range host {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("must not contain whitespace or control characters")
		}
	}
	return nil
}

func validatePort(port string) error {
	if port == "" {
		return fmt.Errorf("port must not be empty")
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return fmt.Errorf("invalid port %q", port)
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port must be 1-65535")
	}
	return nil
}

func validateTargetHost(host string, allowLoopback bool) error {
	if host == "" {
		return fmt.Errorf("host must not be empty")
	}
	for _, r := range host {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("host must not contain whitespace or control characters")
		}
	}
	if isLocalhostName(host) {
		if allowLoopback {
			return nil
		}
		return fmt.Errorf("host %q is not allowed", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if isBlockedIP(addr, allowLoopback) {
			return fmt.Errorf("target IP %q is not allowed", host)
		}
	}
	return nil
}

func isLocalhostName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

func isBlockedIP(addr netip.Addr, allowLoopback bool) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return !allowLoopback
	}
	if addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	return false
}

const maxInterfaceNameLen = 15 // Linux IFNAMSIZ (16) minus trailing NUL

func validateInterfaceName(name string) error {
	if len(name) == 0 || len(name) > maxInterfaceNameLen {
		return fmt.Errorf("interface name %q must be 1-%d characters", name, maxInterfaceNameLen)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("interface name %q is not allowed", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return fmt.Errorf("interface name %q contains invalid characters", name)
		}
	}
	return nil
}

func validateSetName(name string) error {
	if name == "" {
		return fmt.Errorf("set name must not be empty")
	}
	if strings.ContainsAny(name, "/\\\x00") || strings.Contains(name, "..") {
		return fmt.Errorf("set name %q contains invalid characters", name)
	}
	if name != filepath.Base(name) {
		return fmt.Errorf("set name %q must be a plain filename", name)
	}
	return nil
}

// writeFileAtomically writes data to a temp file, then renames to target path.
// perm 只用于**新建**文件；目标已存在时沿用它现有的权限位——配置里含 api_key，
// 管理员 chmod 600 之后不能被一次 UI 保存悄悄改回去。
func writeFileAtomically(targetPath string, data []byte, perm os.FileMode) error {
	if info, err := os.Stat(targetPath); err == nil {
		perm = info.Mode().Perm()
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(targetPath)+"-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", targetPath, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpPath, targetPath, err)
	}
	cleanup = false
	return nil
}

// EnsureDefaultConfig creates a default config file if it doesn't exist at the default path.
func EnsureDefaultConfig(configPath string) error {
	abs, _ := filepath.Abs(configPath)
	defaultAbs, _ := filepath.Abs(DefaultConfigPath)
	if abs != defaultAbs {
		return nil
	}
	if _, err := os.Stat(configPath); err == nil {
		return nil
	}
	raw, err := yaml.Marshal(BuildDefaultConfig())
	if err != nil {
		return fmt.Errorf("marshal default config: %w", err)
	}
	return writeFileAtomically(configPath, raw, configFilePerm)
}
