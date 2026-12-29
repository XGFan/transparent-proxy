package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

func testApp(t *testing.T) *App {
	t.Helper()
	config := BuildDefaultConfig()
	exec := NewMemoryNft()
	files := NewMemoryFileStore()
	nft := NewNftManager(exec, files, config.Proxy, config.Nft.StatePath)
	checker := NewChecker(config.Checker, nft)
	fetcher := &MemoryFetcher{Data: map[string][]byte{}}
	chnRoute := NewChnRouteManager(fetcher, files, config.Nft.StatePath, config.ChnRoute, nft.LoadSet)
	app := NewApp(config, nft, checker, chnRoute)
	app.configPath = filepath.Join(t.TempDir(), "config.yaml")
	// Save initial config so checker update can read it
	raw, _ := yaml.Marshal(config)
	os.WriteFile(app.configPath, raw, 0644)
	return app
}

func testRouter(app *App) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerAPIRoutes(r.Group("/api"), app)
	return r
}

func doRequest(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func parseResponse(t *testing.T, w *httptest.ResponseRecorder) apiResponse {
	t.Helper()
	var resp apiResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse response: %v\nbody: %s", err, w.Body.String())
	}
	return resp
}

// --- Status ---

func TestAPI_GetStatus(t *testing.T) {
	app := testApp(t)
	// Bootstrap to create sets
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/status", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", w.Code)
	}
	resp := parseResponse(t, w)
	if resp.Code != "ok" {
		t.Errorf("code = %q, want ok", resp.Code)
	}

	data, ok := resp.Data.(map[string]any)
	if !ok {
		t.Fatal("data is not an object")
	}
	if _, ok := data["proxy"]; !ok {
		t.Error("response missing proxy field")
	}
	if _, ok := data["checker"]; !ok {
		t.Error("response missing checker field")
	}
	if _, ok := data["rules"]; !ok {
		t.Error("response missing rules field")
	}
}

// --- Proxy Toggle ---

func TestAPI_PutProxy_Enable(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "PUT", "/api/proxy", `{"enabled": true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	if data["enabled"] != true {
		t.Errorf("enabled = %v, want true", data["enabled"])
	}
	if data["status"] != "running" {
		t.Errorf("status = %v, want running", data["status"])
	}
}

func TestAPI_PutProxy_Disable(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	// Enable first
	doRequest(router, "PUT", "/api/proxy", `{"enabled": true}`)

	// Then disable
	w := doRequest(router, "PUT", "/api/proxy", `{"enabled": false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", w.Code)
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	if data["enabled"] != false {
		t.Errorf("enabled = %v, want false", data["enabled"])
	}
}

func TestAPI_PutProxy_MissingEnabled(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "PUT", "/api/proxy", `{}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

func TestAPI_PutProxy_BadBody(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "PUT", "/api/proxy", `not json`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

// --- Rules ---

func TestAPI_GetRules(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/rules", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", w.Code)
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	sets, ok := data["sets"].([]any)
	if !ok {
		t.Fatal("sets is not an array")
	}
	if len(sets) != len(app.Config().Nft.Sets) {
		t.Errorf("sets length = %d, want %d", len(sets), len(app.Config().Nft.Sets))
	}
}

func TestAPI_RuleAdd_Valid(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "ok" {
		t.Errorf("code = %q, want ok", resp.Code)
	}
}

func TestAPI_RuleAdd_CIDR(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "10.0.0.0/8", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

func TestAPI_RuleRemove_Valid(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	// Add first, then remove
	doRequest(router, "POST", "/api/rules/add", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	w := doRequest(router, "POST", "/api/rules/remove", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

func TestAPI_RuleAdd_BadIP(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "not-an-ip", "set": "direct_dst"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

func TestAPI_RuleAdd_UnknownSet(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "1.2.3.4", "set": "nonexistent"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
	resp := parseResponse(t, w)
	if !strings.Contains(resp.Message, "invalid") {
		t.Errorf("message = %q, want mention of invalid", resp.Message)
	}
}

func TestAPI_RuleAdd_MissingFields(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	tests := []struct {
		name string
		body string
	}{
		{"empty_ip", `{"ip": "", "set": "direct_dst"}`},
		{"empty_set", `{"ip": "1.2.3.4", "set": ""}`},
		{"no_body", ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := doRequest(router, "POST", "/api/rules/add", tt.body)
			if w.Code != http.StatusBadRequest {
				t.Errorf("status code = %d, want 400\nbody: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestAPI_RuleSync(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/sync", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "ok" {
		t.Errorf("code = %q, want ok", resp.Code)
	}
}

// --- Checker API ---

func TestAPI_GetChecker(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/checker", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", w.Code)
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	if data["method"] != "HEAD" {
		t.Errorf("method = %v, want HEAD", data["method"])
	}
	if data["enabled"] != true {
		t.Errorf("enabled = %v, want true", data["enabled"])
	}
}

func TestAPI_PutChecker_ValidUpdate(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	body := `{
		"enabled": true,
		"method": "GET",
		"url": "http://example.com",
		"host": "example.com",
		"timeout": "5s",
		"failure_threshold": 5,
		"interval": "60s"
	}`
	w := doRequest(router, "PUT", "/api/checker", body)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	if data["method"] != "GET" {
		t.Errorf("method = %v, want GET", data["method"])
	}
	if data["url"] != "http://example.com" {
		t.Errorf("url = %v, want http://example.com", data["url"])
	}
	// Verify threshold is a number
	threshold, ok := data["failure_threshold"].(float64)
	if !ok || threshold != 5 {
		t.Errorf("failure_threshold = %v, want 5", data["failure_threshold"])
	}
}

// 请求体里没有的字段必须保持原值，否则改一次地址就会丢掉代理和通知配置。
func TestAPI_PutChecker_KeepsFieldsNotInRequest(t *testing.T) {
	app := testApp(t)
	config := *app.Config()
	config.Checker.OnFailure = "keep"
	config.Checker.Proxy = "127.0.0.1:1080"
	config.Checker.BarkToken = "token"
	config.Checker.BarkServer = "https://bark.example.com"
	app.UpdateConfig(&config)

	body := `{
		"enabled": true,
		"method": "GET",
		"url": "http://example.com",
		"timeout": "5s",
		"failure_threshold": 5,
		"interval": "60s"
	}`
	w := doRequest(testRouter(app), "PUT", "/api/checker", body)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}

	saved, err := LoadConfig(app.configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := config.Checker
	want.Method, want.URL, want.Host = "GET", "http://example.com", ""
	want.Timeout, want.FailureThreshold, want.Interval = "5s", 5, "60s"
	if saved.Checker != want {
		t.Errorf("saved checker = %+v\nwant %+v", saved.Checker, want)
	}
}

func TestAPI_PutChecker_InvalidMethod(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	body := `{
		"enabled": true,
		"method": "DELETE",
		"url": "http://example.com",
		"host": "example.com",
		"timeout": "5s",
		"failure_threshold": 3,
		"interval": "30s"
	}`
	w := doRequest(router, "PUT", "/api/checker", body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

func TestAPI_PutChecker_InvalidURL(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	body := `{
		"enabled": true,
		"method": "HEAD",
		"url": "ftp://bad",
		"host": "bad",
		"timeout": "5s",
		"failure_threshold": 3,
		"interval": "30s"
	}`
	w := doRequest(router, "PUT", "/api/checker", body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

func TestAPI_PutChecker_BadJSON(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "PUT", "/api/checker", `{bad json}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400", w.Code)
	}
}

// --- IP ---

func TestAPI_GetIP(t *testing.T) {
	app := testApp(t)
	router := testRouter(app)

	w := doRequest(router, "GET", "/api/ip?ip=1.2.3.4", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", w.Code)
	}
	resp := parseResponse(t, w)
	data := resp.Data.(map[string]any)
	if data["ip"] != "1.2.3.4" {
		t.Errorf("ip = %v, want 1.2.3.4", data["ip"])
	}
}

// --- Validation edge cases ---

func TestAPI_RuleAdd_Range(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "10.0.0.1-10.0.0.255", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

func TestAPI_RuleAdd_InvalidRange(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	// Reversed range: start > end
	w := doRequest(router, "POST", "/api/rules/add", `{"ip": "10.0.0.255-10.0.0.1", "set": "direct_dst"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status code = %d, want 400 for reversed range", w.Code)
	}
}

func TestAPI_RuleAdd_DuplicateIdempotent(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	body := `{"ip": "1.2.3.4", "set": "direct_dst"}`
	w := doRequest(router, "POST", "/api/rules/add", body)
	if w.Code != http.StatusOK {
		t.Fatalf("first add: status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}

	// Adding the same IP again must also succeed (nft add element is idempotent).
	w = doRequest(router, "POST", "/api/rules/add", body)
	if w.Code != http.StatusOK {
		t.Fatalf("duplicate add: status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "ok" {
		t.Errorf("duplicate add: code = %q, want ok", resp.Code)
	}
}

func TestAPI_RuleRemove_DuplicateIdempotent(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	// Add then remove once.
	doRequest(router, "POST", "/api/rules/add", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	w := doRequest(router, "POST", "/api/rules/remove", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("first remove: status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}

	// Removing the same IP again: MemoryNft.deleteElement calls Go's delete() on a
	// missing map key, which is a no-op, so the mock returns nil and the API succeeds.
	w = doRequest(router, "POST", "/api/rules/remove", `{"ip": "1.2.3.4", "set": "direct_dst"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("duplicate remove: status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "ok" {
		t.Errorf("duplicate remove: code = %q, want ok", resp.Code)
	}
}

func TestAPI_RefreshRoute_FetcherError(t *testing.T) {
	app := testApp(t)
	app.chnRoute.fetcher = &MemoryFetcher{Err: fmt.Errorf("network unreachable")}
	router := testRouter(app)

	w := doRequest(router, "POST", "/api/refresh-route", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status code = %d, want 500\nbody: %s", w.Code, w.Body.String())
	}
	resp := parseResponse(t, w)
	if resp.Code != "internal_error" {
		t.Errorf("code = %q, want internal_error", resp.Code)
	}
	if !strings.Contains(resp.Message, "refresh route failed") {
		t.Errorf("message = %q, want mention of refresh route failed", resp.Message)
	}
}

func TestAPI_PutConfig_LanInterfaceValidation(t *testing.T) {
	makePayload := func(t *testing.T, app *App, lanInterface string) string {
		t.Helper()
		cfg := app.Config()
		payload := editableConfig{
			Listen:   cfg.Listen,
			Proxy:    cfg.Proxy,
			Checker:  cfg.Checker,
			ChnRoute: cfg.ChnRoute,
		}
		payload.Proxy.LanInterface = lanInterface
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		return string(raw)
	}

	t.Run("valid_interface_accepted", func(t *testing.T) {
		app := testApp(t)
		router := testRouter(app)

		w := doRequest(router, "PUT", "/api/config", makePayload(t, app, "eth0.10"))
		if w.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
		}
		if got := app.Config().Proxy.LanInterface; got != "eth0.10" {
			t.Errorf("LanInterface = %q, want eth0.10", got)
		}
	})

	t.Run("empty_interface_defaults_to_br_lan", func(t *testing.T) {
		app := testApp(t)
		router := testRouter(app)

		w := doRequest(router, "PUT", "/api/config", makePayload(t, app, ""))
		if w.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
		}
		if got := app.Config().Proxy.LanInterface; got != "br-lan" {
			t.Errorf("LanInterface = %q, want br-lan", got)
		}
	})

	invalidCases := []struct {
		name  string
		iface string
	}{
		{"quote_injection", `br-lan" accept; #`},
		{"newline", "br-lan\naccept"},
		{"space", "br lan"},
		{"semicolon", "br-lan;drop"},
		{"too_long", "abcdefghijklmnop"},
		{"slash", "br/lan"},
	}
	for _, tt := range invalidCases {
		t.Run("rejects_"+tt.name, func(t *testing.T) {
			app := testApp(t)
			router := testRouter(app)
			beforeRaw, err := os.ReadFile(app.configPath)
			if err != nil {
				t.Fatalf("ReadFile before: %v", err)
			}

			w := doRequest(router, "PUT", "/api/config", makePayload(t, app, tt.iface))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status code = %d, want 400\nbody: %s", w.Code, w.Body.String())
			}
			resp := parseResponse(t, w)
			if resp.Code != "invalid_request" {
				t.Errorf("code = %q, want invalid_request", resp.Code)
			}
			if app.Config().Proxy.LanInterface != "br-lan" {
				t.Errorf("LanInterface mutated to %q, want br-lan", app.Config().Proxy.LanInterface)
			}
			afterRaw, err := os.ReadFile(app.configPath)
			if err != nil {
				t.Fatalf("ReadFile after: %v", err)
			}
			if string(afterRaw) != string(beforeRaw) {
				t.Error("config.yaml was modified despite validation error")
			}
		})
	}
}

func TestAPI_RequestBodyLimit_RejectsOversizedAcrossWriteEndpoints(t *testing.T) {
	endpoints := []struct {
		name    string
		method  string
		path    string
		payload string
	}{
		{
			name:   "put_config",
			method: "PUT",
			path:   "/api/config",
			payload: `{"listen":":1444","proxy":{"lan_interface":"br-lan","default_port":1081,"forced_port":1082,"self_mark":255},` +
				`"checker":{"enabled":false,"method":"HEAD","url":"http://www.google.com","timeout":"10s","interval":"30s","failure_threshold":3},` +
				`"chnroute":{"auto_refresh":true,"refresh_interval":"168h"}}`,
		},
		{
			name:    "put_checker",
			method:  "PUT",
			path:    "/api/checker",
			payload: `{"enabled":true,"method":"HEAD","url":"http://example.com","host":"example.com","timeout":"5s","failure_threshold":3,"interval":"30s"}`,
		},
		{
			name:    "put_proxy",
			method:  "PUT",
			path:    "/api/proxy",
			payload: `{"enabled":true}`,
		},
		{
			name:    "post_rules_add",
			method:  "POST",
			path:    "/api/rules/add",
			payload: `{"ip":"192.0.2.1","set":"direct_src"}`,
		},
		{
			name:    "post_rules_remove",
			method:  "POST",
			path:    "/api/rules/remove",
			payload: `{"ip":"192.0.2.1","set":"direct_src"}`,
		},
	}

	padding := strings.Repeat(" ", maxRequestBodyBytes+1)
	giantField := `{"ip":"` + strings.Repeat("a", maxRequestBodyBytes+1) + `","set":"direct_src"}`

	for _, ep := range endpoints {
		for _, tc := range []struct {
			name    string
			body    string
			chunked bool
		}{
			{name: "whitespace_padded_known_length", body: padding + ep.payload, chunked: false},
			{name: "whitespace_padded_chunked", body: padding + ep.payload, chunked: true},
			{name: "giant_string_chunked", body: giantField, chunked: true},
		} {
			t.Run(ep.name+"/"+tc.name, func(t *testing.T) {
				app := testApp(t)
				if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
					t.Fatalf("EnsureSetsExist: %v", err)
				}
				router := testRouter(app)

				req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				if tc.chunked {
					req.ContentLength = -1
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)

				if w.Code != http.StatusRequestEntityTooLarge {
					t.Fatalf("status code = %d, want 413\nbody: %s", w.Code, w.Body.String())
				}
				resp := parseResponse(t, w)
				if resp.Code != "request_too_large" {
					t.Errorf("code = %q, want request_too_large", resp.Code)
				}
				if resp.Message != "request body too large" {
					t.Errorf("message = %q, want %q", resp.Message, "request body too large")
				}
				if w.Body.Len() > 512 {
					t.Errorf("response body unexpectedly large (%d bytes); must not echo client input", w.Body.Len())
				}
			})
		}
	}
}

func TestAPI_RequestBodyLimit_ExactBoundaryAndValidationPreserved(t *testing.T) {
	app := testApp(t)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}
	router := testRouter(app)

	validPayload := `{"ip":"192.0.2.10","set":"direct_src"}`

	t.Run("exactly_at_limit_succeeds", func(t *testing.T) {
		body := strings.Repeat(" ", maxRequestBodyBytes-len(validPayload)) + validPayload
		if len(body) != maxRequestBodyBytes {
			t.Fatalf("body len = %d, want %d", len(body), maxRequestBodyBytes)
		}
		req := httptest.NewRequest("POST", "/api/rules/add", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = -1
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status code = %d, want 200\nbody: %s", w.Code, w.Body.String())
		}
		resp := parseResponse(t, w)
		if resp.Code != "ok" {
			t.Errorf("code = %q, want ok", resp.Code)
		}
	})

	t.Run("one_byte_over_limit_rejected", func(t *testing.T) {
		body := strings.Repeat(" ", maxRequestBodyBytes-len(validPayload)+1) + validPayload
		if len(body) != maxRequestBodyBytes+1 {
			t.Fatalf("body len = %d, want %d", len(body), maxRequestBodyBytes+1)
		}
		req := httptest.NewRequest("POST", "/api/rules/add", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = -1
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status code = %d, want 413\nbody: %s", w.Code, w.Body.String())
		}
		resp := parseResponse(t, w)
		if resp.Code != "request_too_large" {
			t.Errorf("code = %q, want request_too_large", resp.Code)
		}
	})

	t.Run("unknown_field_still_returns_400", func(t *testing.T) {
		w := doRequest(router, "POST", "/api/rules/add", `{"ip":"192.0.2.10","set":"direct_src","extra":true}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status code = %d, want 400\nbody: %s", w.Code, w.Body.String())
		}
		resp := parseResponse(t, w)
		if resp.Code != "invalid_request" {
			t.Errorf("code = %q, want invalid_request", resp.Code)
		}
	})
}
