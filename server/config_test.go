package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseConfig_Valid(t *testing.T) {
	raw := mustMarshal(t, BuildDefaultConfig())
	config, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if config.Version != ConfigVersion {
		t.Errorf("Version = %d, want %d", config.Version, ConfigVersion)
	}
	if config.Listen != DefaultListenAddr {
		t.Errorf("Listen = %q, want %q", config.Listen, DefaultListenAddr)
	}
}

func TestParseConfig_RejectsWrongVersion(t *testing.T) {
	c := BuildDefaultConfig()
	c.Version = 999
	raw := mustMarshal(t, c)
	_, err := ParseConfig(raw)
	if err == nil {
		t.Fatal("expected error for wrong version")
	}
	if !strings.Contains(err.Error(), "unsupported config version") {
		t.Errorf("error = %q, want mention of unsupported version", err.Error())
	}
}

func TestParseConfig_AppliesDefaults(t *testing.T) {
	raw := []byte("version: 1\nnft:\n  sets: [\"direct_dst\"]\n")
	config, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if config.Listen != DefaultListenAddr {
		t.Errorf("Listen = %q, want default %q", config.Listen, DefaultListenAddr)
	}
	if config.Proxy.DefaultPort != 1081 {
		t.Errorf("DefaultPort = %d, want 1081", config.Proxy.DefaultPort)
	}
	if config.Checker.Method != "HEAD" {
		t.Errorf("Checker.Method = %q, want HEAD", config.Checker.Method)
	}
	if config.Checker.FailureThreshold != 3 {
		t.Errorf("Checker.FailureThreshold = %d, want 3", config.Checker.FailureThreshold)
	}
	if config.Checker.OnFailure != "disable" {
		t.Errorf("Checker.OnFailure = %q, want disable", config.Checker.OnFailure)
	}
	if config.Checker.BarkServer != "https://api.day.app" {
		t.Errorf("Checker.BarkServer = %q, want https://api.day.app", config.Checker.BarkServer)
	}
}

// bark_server 之前完全没有配置入口（server/checker.go 的 sendBarkNotification
// 硬编码 https://api.day.app）。这个测试钉住升级路径：旧 config.yaml 不写
// bark_server 时必须继续推到官方地址，不能因为加了这个字段就静默改变行为；
// 写了就要以配置为准，这是换自建/内网端点的唯一入口。
func TestParseConfig_BarkServer(t *testing.T) {
	t.Run("旧配置不写bark_server_落到官方地址", func(t *testing.T) {
		raw := []byte("version: 1\nnft:\n  sets: [\"direct_dst\"]\nchecker:\n  bark_token: tok\n")
		config, err := ParseConfig(raw)
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if config.Checker.BarkServer != "https://api.day.app" {
			t.Errorf("BarkServer = %q, want https://api.day.app（向后兼容）", config.Checker.BarkServer)
		}
	})

	t.Run("显式指定则以配置为准", func(t *testing.T) {
		raw := []byte("version: 1\nnft:\n  sets: [\"direct_dst\"]\n" +
			"checker:\n  bark_token: tok\n  bark_server: https://bark.internal.example\n")
		config, err := ParseConfig(raw)
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if config.Checker.BarkServer != "https://bark.internal.example" {
			t.Errorf("BarkServer = %q, want 自建端点覆盖默认值", config.Checker.BarkServer)
		}
	})
}

func TestValidate_RejectsInvalidPort(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*AppConfig)
		errSub string
	}{
		{"default_port_negative", func(c *AppConfig) { c.Proxy.DefaultPort = -1 }, "default_port"},
		{"default_port_too_high", func(c *AppConfig) { c.Proxy.DefaultPort = 70000 }, "default_port"},
		{"forced_port_negative", func(c *AppConfig) { c.Proxy.ForcedPort = -1 }, "forced_port"},
		{"forced_port_too_high", func(c *AppConfig) { c.Proxy.ForcedPort = 70000 }, "forced_port"},
		{"self_mark_negative", func(c *AppConfig) { c.Proxy.SelfMark = -1 }, "self_mark"},
		{"self_mark_too_high", func(c *AppConfig) { c.Proxy.SelfMark = 999 }, "self_mark"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := BuildDefaultConfig()
			tt.modify(c)
			raw := mustMarshal(t, c)
			_, err := ParseConfig(raw)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.errSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.errSub)
			}
		})
	}
}

func TestValidate_RejectsInvalidChecker(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*AppConfig)
		errSub string
	}{
		{
			"bad_method",
			func(c *AppConfig) { c.Checker.Method = "DELETE" },
			"checker.method",
		},
		{
			"bad_url_scheme",
			func(c *AppConfig) { c.Checker.URL = "ftp://example.com" },
			"checker.url",
		},
		{
			"bad_url_no_host",
			func(c *AppConfig) { c.Checker.URL = "http://" },
			"checker.url",
		},
		{
			"bad_timeout",
			func(c *AppConfig) { c.Checker.Timeout = "nope" },
			"checker.timeout",
		},
		{
			"bad_interval",
			func(c *AppConfig) { c.Checker.Interval = "nope" },
			"checker.interval",
		},
		{
			"bad_on_failure",
			func(c *AppConfig) { c.Checker.OnFailure = "crash" },
			"on_failure",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := BuildDefaultConfig()
			tt.modify(c)
			raw := mustMarshal(t, c)
			_, err := ParseConfig(raw)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tt.errSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.errSub)
			}
		})
	}
}

func TestSaveConfig_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	original := BuildDefaultConfig()
	original.Listen = ":9999"
	original.Checker.URL = "http://example.com"
	original.Checker.Host = "example.com"

	saved, err := SaveConfig(configPath, original)
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if saved.Listen != ":9999" {
		t.Errorf("saved.Listen = %q, want :9999", saved.Listen)
	}

	loaded, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.Listen != ":9999" {
		t.Errorf("loaded.Listen = %q, want :9999", loaded.Listen)
	}
	if loaded.Checker.URL != "http://example.com" {
		t.Errorf("loaded.Checker.URL = %q, want http://example.com", loaded.Checker.URL)
	}
}

func TestBuildDefaultConfig_IsValid(t *testing.T) {
	c := BuildDefaultConfig()
	raw := mustMarshal(t, c)
	_, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("BuildDefaultConfig produced invalid config: %v", err)
	}
}

func TestParseConfig_RejectsUnknownFields(t *testing.T) {
	raw := []byte("version: 1\nnft:\n  sets: [\"x\"]\nunknown_field: true\n")
	_, err := ParseConfig(raw)
	if err == nil {
		t.Fatal("expected error for unknown field")
	}
}

func TestValidateSetName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"valid", "direct_dst", false},
		{"empty", "", true},
		{"dotdot", "a..b", true},
		{"slash", "a/b", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSetName(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateSetName(%q) err = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestValidateInterfaceName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"br_lan", "br-lan", false},
		{"eth0", "eth0", false},
		{"vlan", "eth0.10", false},
		{"vlan_three_digits", "eth0.100", false},
		{"underscore", "lan_0", false},
		{"wlan_dash", "wlan0-1", false},
		{"max_length_15", "abcdefghijklmno", false},
		{"empty", "", true},
		{"too_long_16", "abcdefghijklmnop", true},
		{"double_quote", `br-lan" accept`, true},
		{"single_quote", "br-lan'", true},
		{"newline", "br-lan\naccept", true},
		{"carriage_return", "br-lan\raccept", true},
		{"space", "br lan", true},
		{"leading_space", " br-lan", true},
		{"trailing_space", "br-lan ", true},
		{"semicolon", "br-lan;drop", true},
		{"braces", "br-lan{0}", true},
		{"slash", "br/lan", true},
		{"backslash", `br\lan`, true},
		{"nul_byte", "br-lan\x00", true},
		{"non_ascii", "br-lán", true},
		{"dot", ".", true},
		{"dotdot", "..", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateInterfaceName(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateInterfaceName(%q) err = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestEnsureDefaultConfig_CreatesAtDefaultPath(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	// Non-default path: should be a no-op
	err := EnsureDefaultConfig(configPath)
	if err != nil {
		t.Fatalf("EnsureDefaultConfig non-default path: %v", err)
	}
	if _, statErr := os.Stat(configPath); !os.IsNotExist(statErr) {
		t.Error("expected no file created for non-default path")
	}
}

// 配置里含 api_key：管理员 chmod 600 之后，UI 保存不能把权限放回 0644。
func TestSaveConfig_PreservesExistingFileMode(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	config := BuildDefaultConfig()
	config.ApiKey = "s3cret"

	if _, err := SaveConfig(configPath, config); err != nil {
		t.Fatalf("SaveConfig (create): %v", err)
	}

	// 新建的配置默认不给 group/other
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("新建配置权限 = %04o, want 0600", got)
	}

	// 管理员放宽或收紧之后，再保存必须保持原样
	for _, mode := range []os.FileMode{0600, 0640, 0644} {
		if err := os.Chmod(configPath, mode); err != nil {
			t.Fatalf("chmod %04o: %v", mode, err)
		}
		if _, err := SaveConfig(configPath, config); err != nil {
			t.Fatalf("SaveConfig (overwrite): %v", err)
		}
		info, err := os.Stat(configPath)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("保存后权限 = %04o, want %04o（应沿用已有权限）", got, mode)
		}
	}

	// 保存后 api_key 仍在文件里
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(raw), "s3cret") {
		t.Error("保存后 api_key 丢失")
	}
}

func TestValidate_CheckerSSRFValidation(t *testing.T) {
	rejectCases := []struct {
		name   string
		modify func(*AppConfig)
		errSub string
	}{
		// checker.url blocked targets
		{"url_ipv4_loopback", func(c *AppConfig) { c.Checker.URL = "http://127.0.0.1:8080/probe" }, "checker.url"},
		{"url_ipv4_loopback_alt", func(c *AppConfig) { c.Checker.URL = "http://127.0.0.2/probe" }, "checker.url"},
		{"url_ipv6_loopback", func(c *AppConfig) { c.Checker.URL = "http://[::1]:8080/probe" }, "checker.url"},
		{"url_ipv4_mapped_loopback", func(c *AppConfig) { c.Checker.URL = "http://[::ffff:127.0.0.1]/probe" }, "checker.url"},
		{"url_localhost", func(c *AppConfig) { c.Checker.URL = "http://localhost:8080/probe" }, "checker.url"},
		{"url_sub_localhost", func(c *AppConfig) { c.Checker.URL = "http://foo.localhost/probe" }, "checker.url"},
		{"url_localhost_dot", func(c *AppConfig) { c.Checker.URL = "http://LOCALHOST./probe" }, "checker.url"},
		{"url_link_local_v4", func(c *AppConfig) { c.Checker.URL = "http://169.254.169.254/latest/meta-data/" }, "checker.url"},
		{"url_link_local_v6", func(c *AppConfig) { c.Checker.URL = "http://[fe80::1]/probe" }, "checker.url"},
		{"url_unspecified_v4", func(c *AppConfig) { c.Checker.URL = "http://0.0.0.0/probe" }, "checker.url"},
		{"url_unspecified_v6", func(c *AppConfig) { c.Checker.URL = "http://[::]/probe" }, "checker.url"},
		{"url_multicast_v4", func(c *AppConfig) { c.Checker.URL = "http://224.0.0.1/probe" }, "checker.url"},
		{"url_multicast_v6", func(c *AppConfig) { c.Checker.URL = "http://[ff02::1]/probe" }, "checker.url"},
		{"url_userinfo", func(c *AppConfig) { c.Checker.URL = "http://user:pass@example.com/probe" }, "checker.url"},
		{"url_disabled_still_validated", func(c *AppConfig) {
			c.Checker.Enabled = false
			c.Checker.URL = "http://127.0.0.1/probe"
		}, "checker.url"},

		// checker.bark_server blocked targets
		{"bark_bad_scheme", func(c *AppConfig) { c.Checker.BarkServer = "ftp://bark.example.com" }, "checker.bark_server"},
		{"bark_userinfo", func(c *AppConfig) { c.Checker.BarkServer = "https://user@bark.example.com" }, "checker.bark_server"},
		{"bark_loopback", func(c *AppConfig) { c.Checker.BarkServer = "http://127.0.0.1:8080/bark" }, "checker.bark_server"},
		{"bark_ipv6_loopback", func(c *AppConfig) { c.Checker.BarkServer = "http://[::1]:8080/bark" }, "checker.bark_server"},
		{"bark_localhost", func(c *AppConfig) { c.Checker.BarkServer = "http://localhost:8080" }, "checker.bark_server"},
		{"bark_link_local", func(c *AppConfig) { c.Checker.BarkServer = "http://169.254.169.254/bark" }, "checker.bark_server"},
		{"bark_unspecified", func(c *AppConfig) { c.Checker.BarkServer = "http://0.0.0.0/bark" }, "checker.bark_server"},
		{"bark_multicast", func(c *AppConfig) { c.Checker.BarkServer = "http://224.0.0.1/bark" }, "checker.bark_server"},
		{"bark_query", func(c *AppConfig) { c.Checker.BarkServer = "https://api.day.app?foo=1" }, "checker.bark_server"},
		{"bark_fragment", func(c *AppConfig) { c.Checker.BarkServer = "https://api.day.app#frag" }, "checker.bark_server"},

		// checker.proxy invalid syntax and blocked targets
		{"proxy_missing_port", func(c *AppConfig) { c.Checker.Proxy = "proxy.example.com" }, "checker.proxy"},
		{"proxy_bad_port", func(c *AppConfig) { c.Checker.Proxy = "proxy.example.com:99999" }, "checker.proxy"},
		{"proxy_zero_port", func(c *AppConfig) { c.Checker.Proxy = "proxy.example.com:0" }, "checker.proxy"},
		{"proxy_scheme", func(c *AppConfig) { c.Checker.Proxy = "socks5://192.168.1.2:1080" }, "checker.proxy"},
		{"proxy_loopback_default_rejected", func(c *AppConfig) { c.Checker.Proxy = "127.0.0.1:1080" }, "checker.proxy"},
		{"proxy_localhost_default_rejected", func(c *AppConfig) { c.Checker.Proxy = "localhost:1080" }, "checker.proxy"},
		{"proxy_ipv6_loopback_default_rejected", func(c *AppConfig) { c.Checker.Proxy = "[::1]:1080" }, "checker.proxy"},
		{"proxy_link_local_rejected_even_with_allow_local", func(c *AppConfig) {
			c.Checker.AllowLocalProxy = true
			c.Checker.Proxy = "169.254.169.254:1080"
		}, "checker.proxy"},
		{"proxy_unspecified_rejected", func(c *AppConfig) { c.Checker.Proxy = "0.0.0.0:1080" }, "checker.proxy"},
		{"proxy_multicast_rejected", func(c *AppConfig) { c.Checker.Proxy = "224.0.0.1:1080" }, "checker.proxy"},

		// checker.host invalid characters
		{"host_space", func(c *AppConfig) { c.Checker.Host = "example.com evil.com" }, "checker.host"},
		{"host_crlf", func(c *AppConfig) { c.Checker.Host = "example.com\r\nX-Injected: 1" }, "checker.host"},
		{"host_tab", func(c *AppConfig) { c.Checker.Host = "example.com\tfoo" }, "checker.host"},
		{"host_nul", func(c *AppConfig) { c.Checker.Host = "example.com\x00" }, "checker.host"},
	}

	for _, tt := range rejectCases {
		t.Run("reject_"+tt.name, func(t *testing.T) {
			c := BuildDefaultConfig()
			tt.modify(c)
			raw := mustMarshal(t, c)
			_, err := ParseConfig(raw)
			if err == nil {
				t.Fatalf("expected validation error containing %q", tt.errSub)
			}
			if !strings.Contains(err.Error(), tt.errSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.errSub)
			}
		})
	}

	acceptCases := []struct {
		name   string
		modify func(*AppConfig)
	}{
		{"default_google_and_bark", func(c *AppConfig) {}},
		{"valid_domain_with_port_and_host", func(c *AppConfig) {
			c.Checker.URL = "https://www.google.com:443/generate_204?v=1"
			c.Checker.Host = "www.google.com"
			c.Checker.BarkServer = "https://bark.internal.example:8443/push"
			c.Checker.Proxy = "192.168.1.2:1080"
		}},
		{"static_allow_local_proxy", func(c *AppConfig) {
			c.Checker.AllowLocalProxy = true
			c.Checker.Proxy = "127.0.0.1:1080"
		}},
	}

	for _, tt := range acceptCases {
		t.Run("accept_"+tt.name, func(t *testing.T) {
			c := BuildDefaultConfig()
			tt.modify(c)
			raw := mustMarshal(t, c)
			if _, err := ParseConfig(raw); err != nil {
				t.Fatalf("expected valid config, got error: %v", err)
			}
		})
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := yaml.Marshal(v)
	if err != nil {
		t.Fatalf("yaml.Marshal: %v", err)
	}
	return raw
}
