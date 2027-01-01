package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// doRequestWithKey 与 doRequest 相同，额外带上 X-Api-Key 头（key 为空则不带）。
func doRequestWithKey(router *gin.Engine, method, path, body, key string) *httptest.ResponseRecorder {
	target := path
	if strings.HasPrefix(target, "/") {
		target = "http://127.0.0.1" + target
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(apiKeyHeader, key)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestAPIKeyAuth_NotConfigured_AllowsAll(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/status", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200 (api_key 未配置应放行)\nbody: %s", w.Code, w.Body.String())
	}
}

func TestAPIKeyAuth_MissingKey_Rejected(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/status", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status code = %d, want 401\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "unauthorized" {
		t.Errorf("code = %q, want unauthorized", resp.Code)
	}
}

func TestAPIKeyAuth_WrongKey_Rejected(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	router := testRouter(app)

	w := doRequestWithKey(router, "GET", "/api/status", "", "wrong")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status code = %d, want 401\nbody: %s", w.Code, w.Body.String())
	}
}

func TestAPIKeyAuth_CorrectKey_Allowed(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequestWithKey(router, "GET", "/api/status", "", "s3cret")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	if resp := parseResponse(t, w); resp.Code != "ok" {
		t.Errorf("code = %q, want ok", resp.Code)
	}
}

// 写操作同样受保护（鉴权不只覆盖 GET）。
func TestAPIKeyAuth_WriteEndpointProtected(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	router := testRouter(app)

	w := doRequest(router, "PUT", "/api/proxy", `{"enabled": true}`)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status code = %d, want 401\nbody: %s", w.Code, w.Body.String())
	}

	w = doRequestWithKey(router, "PUT", "/api/proxy", `{"enabled": true}`, "s3cret")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

// --- 写方法的 CSRF 兜底（Content-Type + 同源）---

// doRequestRaw 允许自定义 Content-Type / Origin，用来模拟跨站「简单请求」。
func doRequestRaw(router *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	target := path
	if strings.HasPrefix(target, "/") {
		target = "http://127.0.0.1" + target
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// 跨站简单请求只能把 Content-Type 设成 text/plain 等三种之一，必须挡掉。
// 这四条 POST 是实际能被简单请求打到的（PUT 必定预检）。
func TestWriteGuard_NonJSONContentTypeRejected(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	for _, path := range []string{"/api/rules/add", "/api/rules/remove", "/api/rules/sync", "/api/refresh-route"} {
		t.Run(path, func(t *testing.T) {
			w := doRequestRaw(router, "POST", path, `{"ip":"1.2.3.4","set":"proxy_src"}`,
				map[string]string{"Content-Type": "text/plain"})
			if w.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status code = %d, want 415\nbody: %s", w.Code, w.Body.String())
			}
			if resp := parseResponse(t, w); resp.Code != "unsupported_media_type" {
				t.Errorf("code = %q, want unsupported_media_type", resp.Code)
			}
		})
	}
}

// 该规则集不应被上面那些被拒的请求写进去。
func TestWriteGuard_RejectedRequestDoesNotMutate(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	doRequestRaw(router, "POST", "/api/rules/add", `{"ip":"1.2.3.4","set":"proxy_src"}`,
		map[string]string{"Content-Type": "text/plain", "Origin": "https://evil.example"})

	_, elems, err := app.nft.GetSet("proxy_src")
	if err != nil {
		t.Fatalf("GetSet: %v", err)
	}
	for _, e := range elems {
		if strings.Contains(e, "1.2.3.4") {
			t.Fatalf("跨站简单请求写进了 nft set: %v", elems)
		}
	}
}

func TestWriteGuard_JSONWithCharsetAccepted(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequestRaw(router, "POST", "/api/rules/add", `{"ip":"1.2.3.4","set":"proxy_src"}`,
		map[string]string{"Content-Type": "application/json; charset=utf-8"})
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

// 未配 api_key 时，同源校验是唯一的 CSRF 兜底。
func TestWriteGuard_CrossOriginRejectedWhenNoKey(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequestRaw(router, "POST", "/api/rules/sync", "",
		map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status code = %d, want 403\nbody: %s", w.Code, w.Body.String())
	}
	if resp := parseResponse(t, w); resp.Code != "forbidden" {
		t.Errorf("code = %q, want forbidden", resp.Code)
	}
}

func TestWriteGuard_SameOriginAndHeaderlessAllowed(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"同源 Origin", map[string]string{"Content-Type": "application/json", "Origin": "http://127.0.0.1"}},
		{"同源 Referer", map[string]string{"Content-Type": "application/json", "Referer": "http://127.0.0.1/panel"}},
		{"无 Origin/Referer（curl）", map[string]string{"Content-Type": "application/json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doRequestRaw(router, "POST", "/api/rules/sync", "", tc.headers)
			if w.Code != http.StatusOK {
				t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
			}
		})
	}
}

// 配了 key 之后不再卡同源：浏览器跨站带不上 X-Api-Key，鉴权本身即更强的防护，
// 继续卡同源会挡掉 console 这类反代宿主。但 Content-Type 仍然要求 JSON。
func TestWriteGuard_WithKey_OriginIgnoredButContentTypeStillEnforced(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequestRaw(router, "POST", "/api/rules/sync", "", map[string]string{
		"Content-Type": "application/json",
		"Origin":       "https://console.example",
		apiKeyHeader:   "s3cret",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("带 key 的跨 Origin 请求 status = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}

	w = doRequestRaw(router, "POST", "/api/rules/sync", "", map[string]string{
		"Content-Type": "text/plain",
		apiKeyHeader:   "s3cret",
	})
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("带 key 但 Content-Type 不对 status = %d, want 415\nbody: %s", w.Code, w.Body.String())
	}
}

// 读方法不受写兜底影响（GET 不需要 Content-Type）。
func TestWriteGuard_ReadMethodsUnaffected(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequestRaw(router, "GET", "/api/status", "", map[string]string{"Origin": "https://evil.example"})
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

// --- 路由边界：静态开放、API 关闭 ---

// 用 buildRouter（与 App.Run 同一份路由树）守住边界：配了 api_key 之后，
// /panel.js 与宿主页必须仍然可匿名访问（console 靠 /panel.js 探活），而 /api/* 必须关闭。
func TestBuildRouter_StaticOpenAPIClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	router := buildRouter(app)

	t.Run("GET /panel.js 200 且 no-cache", func(t *testing.T) {
		if _, err := assetData.ReadFile(panelAssetPath); err != nil {
			t.Skip("前端未构建（server/web/panel.js 缺失，构建产物不入库）：先跑 portal npm run build")
		}
		w := doRequestRaw(router, "GET", "/panel.js", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200", w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("Cache-Control = %q, want no-cache", got)
		}
	})

	t.Run("GET / 200", func(t *testing.T) {
		w := doRequestRaw(router, "GET", "/", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200", w.Code)
		}
	})

	t.Run("GET /api/status 401", func(t *testing.T) {
		w := doRequestRaw(router, "GET", "/api/status", "", nil)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status code = %d, want 401\nbody: %s", w.Code, w.Body.String())
		}
	})
}

// api_key 不应出现在 /api/config 的读写契约里，避免泄露或被清空。
func TestAPIKeyAuth_NotExposedByConfigAPI(t *testing.T) {
	app := testApp(t)
	app.config.ApiKey = "s3cret"
	router := testRouter(app)

	w := doRequestWithKey(router, "GET", "/api/config", "", "s3cret")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "s3cret") {
		t.Errorf("GET /api/config 泄露了 api_key: %s", w.Body.String())
	}

	// 更新配置后 api_key 必须保留
	body := `{"listen":":1444","proxy":{"lan_interface":"br-lan","default_port":1081,"forced_port":1082,"self_mark":255},` +
		`"checker":{"enabled":false,"method":"HEAD","url":"http://www.google.com","timeout":"10s","interval":"30s","failure_threshold":3},` +
		`"chnroute":{"auto_refresh":true,"refresh_interval":"168h"}}`
	w = doRequestWithKey(router, "PUT", "/api/config", body, "s3cret")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	if app.Config().ApiKey != "s3cret" {
		t.Errorf("api_key 被配置更新清空了: %q", app.Config().ApiKey)
	}
}

func TestHostAllowed(t *testing.T) {
	allowed := []string{"proxy.home.arpa", "Router-Custom."}
	cases := []struct {
		name string
		host string
		want bool
	}{
		{"ipv4 bare", "192.168.1.1", true},
		{"ipv4 with port", "127.0.0.1:1444", true},
		{"ipv6 bare", "[::1]", true},
		{"ipv6 with port", "[::1]:1444", true},
		{"ipv6 ula with port", "[fd00::1]:1444", true},
		{"ipv6 unbracketed rejected", "::1", false},
		{"ipv4 in brackets rejected", "[127.0.0.1]:1444", false},
		{"localhost bare", "localhost", true},
		{"localhost upper trailing dot", "LOCALHOST.:1444", true},
		{"sub localhost", "tp.localhost:1444", true},
		{"dot local", "router.local:1444", true},
		{"dot local upper trailing dot", "ROUTER.LOCAL.", true},
		{"dot lan", "openwrt.lan:1444", true},
		{"bare dot local rejected", ".local", false},
		{"bare dot lan rejected", ".lan", false},
		{"double trailing dot rejected", "localhost..", false},
		{"double dot rejected", "a..local", false},
		{"configured allowed_hosts", "proxy.home.arpa:1444", true},
		{"configured allowed_hosts case and dot", "PROXY.HOME.ARPA.", true},
		{"configured single label", "router-custom:1444", true},
		{"unconfigured single label rejected", "router:1444", false},
		{"external domain rejected", "inert-rebind.invalid:1444", false},
		{"external domain bare rejected", "evil.example", false},
		{"localhost prefix spoof rejected", "localhost.evil.com:1444", false},
		{"local suffix spoof rejected", "router.local.evil.com:1444", false},
		{"embedded userinfo rejected", "localhost@evil.com:1444", false},
		{"embedded userinfo reverse rejected", "evil.com@localhost:1444", false},
		{"empty port rejected", "127.0.0.1:", false},
		{"bad port alpha rejected", "localhost:abc", false},
		{"bad port zero rejected", "localhost:0", false},
		{"bad port overflow rejected", "localhost:65536", false},
		{"path in host rejected", "localhost:1444/api", false},
		{"empty host rejected", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostAllowed(tc.host, allowed); got != tc.want {
				t.Fatalf("hostAllowed(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestOriginHostMatches(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		host   string
		want   bool
	}{
		{"ipv4 match", "http://127.0.0.1:1444", "127.0.0.1:1444", true},
		{"ipv6 canonical match", "http://[0:0:0:0:0:0:0:1]:1444", "[::1]:1444", true},
		{"case and trailing dot match", "http://LOCALHOST.:1444", "localhost:1444", true},
		{"referer with path match", "http://router.local:1444/panel?x=1", "ROUTER.LOCAL.:1444", true},
		{"port mismatch", "http://localhost:8080", "localhost:1444", false},
		{"null origin rejected", "null", "localhost:1444", false},
		{"missing scheme rejected", "localhost:1444", "localhost:1444", false},
		{"non-http scheme rejected", "javascript:alert(1)", "localhost:1444", false},
		{"userinfo rejected", "http://user@localhost:1444", "localhost:1444", false},
		{"malformed host rejected", "http://localhost:1444", "localhost:bad", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := originHostMatches(tc.origin, tc.host); got != tc.want {
				t.Fatalf("originHostMatches(%q, %q) = %v, want %v", tc.origin, tc.host, got, tc.want)
			}
		})
	}
}

func TestHostGuard_RebindRejectedAndLocalAllowed(t *testing.T) {
	app := testApp(t)
	app.config.AllowedHosts = []string{"proxy.home.arpa"}
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	t.Run("external host rejected on reads and writes", func(t *testing.T) {
		reqs := []struct {
			method, path, body string
		}{
			{"GET", "/api/config", ""},
			{"GET", "/api/status", ""},
			{"PUT", "/api/proxy", `{"enabled":false}`},
			{"POST", "/api/rules/sync", ""},
		}
		for _, tc := range reqs {
			headers := map[string]string{
				"Host":   "inert-rebind.invalid:1444",
				"Origin": "http://inert-rebind.invalid:1444",
			}
			if tc.method != "GET" {
				headers["Content-Type"] = "application/json"
			}
			w := doRequestRaw(router, tc.method, tc.path, tc.body, headers)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s %s with rebound Host = %d, want 403 (body=%s)", tc.method, tc.path, w.Code, w.Body.String())
			}
		}
	})

	t.Run("local and configured hosts allowed", func(t *testing.T) {
		for _, host := range []string{"127.0.0.1:1444", "[::1]:1444", "localhost:1444", "router.local:1444", "PROXY.HOME.ARPA.:1444"} {
			w := doRequestRaw(router, "PUT", "/api/proxy", `{"enabled":false}`, map[string]string{
				"Host":         host,
				"Origin":       "http://" + host,
				"Content-Type": "application/json",
			})
			if w.Code != http.StatusOK {
				t.Fatalf("Host %q = %d, want 200 (body=%s)", host, w.Code, w.Body.String())
			}
		}
	})

	t.Run("external host allowed when api_key is set and provided", func(t *testing.T) {
		app.config.ApiKey = "s3cret"
		w := doRequestRaw(router, "PUT", "/api/proxy", `{"enabled":false}`, map[string]string{
			"Host":         "proxy.public.example.com",
			"Content-Type": "application/json",
			apiKeyHeader:   "s3cret",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("with api_key and external Host = %d, want 200 (body=%s)", w.Code, w.Body.String())
		}
	})
}

func TestAllowedHosts_ConfigParseAndPreservedOnUpdate(t *testing.T) {
	cfg, err := ParseConfig([]byte("version: 1\nallowed_hosts:\n  - \" Proxy.Home.Arpa. \"\n  - router\n"))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if len(cfg.AllowedHosts) != 2 || cfg.AllowedHosts[0] != "proxy.home.arpa" || cfg.AllowedHosts[1] != "router" {
		t.Fatalf("AllowedHosts = %v, want [proxy.home.arpa router]", cfg.AllowedHosts)
	}
	if _, err := ParseConfig([]byte("version: 1\nallowed_hosts:\n  - \"bad:1444\"\n")); err == nil {
		t.Fatal("expected error for allowed_hosts entry with port")
	}

	app := testApp(t)
	app.config.AllowedHosts = []string{"proxy.home.arpa"}
	router := testRouter(app)
	body := `{"listen":":1444","proxy":{"lan_interface":"br-lan","default_port":1081,"forced_port":1082,"self_mark":255},` +
		`"checker":{"enabled":false,"method":"HEAD","url":"http://www.google.com","timeout":"10s","interval":"30s","failure_threshold":3},` +
		`"chnroute":{"auto_refresh":true,"refresh_interval":"168h"}}`
	w := doRequest(router, "PUT", "/api/config", body)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if len(app.Config().AllowedHosts) != 1 || app.Config().AllowedHosts[0] != "proxy.home.arpa" {
		t.Fatalf("AllowedHosts after PUT /api/config = %v, want [proxy.home.arpa]", app.Config().AllowedHosts)
	}
}
