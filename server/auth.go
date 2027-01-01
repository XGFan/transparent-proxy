package main

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// apiKeyHeader 面板契约约定的鉴权请求头。
const apiKeyHeader = "X-Api-Key"

// apiKeyAuth 校验 /api/* 请求的 X-Api-Key。
// config.api_key 为空时不启用鉴权（向后兼容旧配置）。
func apiKeyAuth(app *App) gin.HandlerFunc {
	return func(c *gin.Context) {
		expected := app.Config().ApiKey
		if expected == "" {
			c.Next()
			return
		}

		provided := c.GetHeader(apiKeyHeader)
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			apiError(c, http.StatusUnauthorized, "unauthorized", "invalid or missing api key", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

// hostGuard 在未配置 api_key 时校验所有 /api/* 请求的 Host 头属于本地允许列表
// （IP 字面量、localhost、.local/.lan、或配置的 allowed_hosts），防止 DNS rebinding。
// 配置了 api_key 时跳过，以免挡掉通过反代注入 X-Api-Key 的合法请求。
func hostGuard(app *App) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := app.Config()
		if cfg.ApiKey != "" {
			c.Next()
			return
		}
		if !hostAllowed(c.Request.Host, cfg.AllowedHosts) {
			apiError(c, http.StatusForbidden, "forbidden", "host not allowed", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

// writeGuard 给状态变更方法加两道廉价的 CSRF 兜底（形状对齐 dns-switchy 的 guardWrite）：
//
//  1. Content-Type 必须是 application/json —— **始终生效，配了 api_key 也不跳过**。
//     跨站「简单请求」只能把 Content-Type 设成 text/plain 等三种之一，要求 JSON 即可
//     逼出预检、而我们不回 CORS 头。这条不能省：console 反代会代为注入 api-key，
//     所以「配了 key」并不能挡住经壳打过来的跨站简单请求。
//  2. 未配 api_key 时补 Host 校验与同源校验 —— 那是无鉴权服务的兜底。配了 key 之后不再校验：
//     浏览器跨站请求带不上自定义头 X-Api-Key，鉴权本身就是更强的防护，
//     此时再卡同源反而会挡掉反代宿主等合法调用方。
func writeGuard(app *App) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isWriteMethod(c.Request.Method) {
			c.Next()
			return
		}

		if !isJSONContentType(c.GetHeader("Content-Type")) {
			apiError(c, http.StatusUnsupportedMediaType, "unsupported_media_type",
				"content-type must be application/json", nil)
			c.Abort()
			return
		}

		cfg := app.Config()
		if cfg.ApiKey == "" {
			if !hostAllowed(c.Request.Host, cfg.AllowedHosts) {
				apiError(c, http.StatusForbidden, "forbidden", "host not allowed", nil)
				c.Abort()
				return
			}
			if !sameOriginOK(c.Request) {
				apiError(c, http.StatusForbidden, "forbidden", "cross-origin request rejected", nil)
				c.Abort()
				return
			}
		}
		c.Next()
	}
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// isJSONContentType 只看 media type，忽略 charset 等参数。
func isJSONContentType(value string) bool {
	if i := strings.IndexByte(value, ';'); i >= 0 {
		value = value[:i]
	}
	return strings.TrimSpace(strings.ToLower(value)) == "application/json"
}

// hostAllowed reports whether rawHost (from r.Host) is a valid local host:
// an IP literal, localhost (*.localhost), .local or .lan hostname, or an entry
// in allowedHosts. Malformed Host headers are rejected.
func hostAllowed(rawHost string, allowedHosts []string) bool {
	host, _, ok := parseHostPort(rawHost)
	if !ok {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") {
		return true
	}
	for _, entry := range allowedHosts {
		if norm, ok := normalizeAllowedHost(entry); ok && host == norm {
			return true
		}
	}
	return false
}

// parseHostPort parses an HTTP Host header or URL authority (host or host:port),
// handling bracketed IPv6 literals, validating numeric ports (1..65535), and
// normalizing hostnames (lowercase, single trailing dot stripped) and IP
// literals (canonical netip.Addr form).
func parseHostPort(raw string) (host, port string, ok bool) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/@?#\\") {
		return "", "", false
	}
	if strings.HasPrefix(raw, "[") {
		if strings.HasSuffix(raw, "]") {
			h := raw[1 : len(raw)-1]
			addr, err := netip.ParseAddr(h)
			if err != nil || !addr.Is6() {
				return "", "", false
			}
			return addr.String(), "", true
		}
		h, p, err := net.SplitHostPort(raw)
		if err != nil || !validPort(p) {
			return "", "", false
		}
		addr, err := netip.ParseAddr(h)
		if err != nil || !addr.Is6() {
			return "", "", false
		}
		return addr.String(), p, true
	}
	if strings.ContainsAny(raw, "[]") {
		return "", "", false
	}
	h := raw
	if strings.Contains(raw, ":") {
		var err error
		h, port, err = net.SplitHostPort(raw)
		if err != nil || !validPort(port) {
			return "", "", false
		}
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		if addr.Is6() {
			// Unbracketed IPv6 literal is malformed in HTTP Host headers.
			return "", "", false
		}
		return addr.String(), port, true
	}
	norm, valid := normalizeHostname(h)
	if !valid {
		return "", "", false
	}
	return norm, port, true
}

func validPort(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func normalizeHostname(h string) (string, bool) {
	if h == "" {
		return "", false
	}
	h = strings.ToLower(h)
	h = strings.TrimSuffix(h, ".")
	if h == "" || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") || strings.Contains(h, "..") {
		return "", false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.'
		if !isValid {
			return "", false
		}
	}
	return h, true
}

func normalizeAllowedHost(entry string) (string, bool) {
	e := strings.TrimSpace(entry)
	if e == "" {
		return "", false
	}
	return normalizeHostname(e)
}

// sameOriginOK 用 Origin（优先）或 Referer 的 host 与请求 Host 比对来挡跨站请求。
// 两个头都没有时放行（curl 等非浏览器客户端）。
func sameOriginOK(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		return originHostMatches(origin, r.Host)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return originHostMatches(referer, r.Host)
	}
	return true
}

func originHostMatches(rawURL, host string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	oHost, oPort, ok := parseHostPort(u.Host)
	if !ok {
		return false
	}
	rHost, rPort, ok := parseHostPort(host)
	if !ok {
		return false
	}
	return oHost == rHost && oPort == rPort
}
