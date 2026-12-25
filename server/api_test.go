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

// --- Batched nft call-count & missing-set regression tests ---

func testAppWithRecorder(t *testing.T, setNames []string) (*App, *MemoryNft, *recordingNftExecutor) {
	t.Helper()
	config := BuildDefaultConfig()
	config.Nft.Sets = append([]string(nil), setNames...)
	mem := NewMemoryNft()
	rec := &recordingNftExecutor{inner: mem}
	files := NewMemoryFileStore()
	nft := NewNftManager(rec, files, config.Proxy, config.Nft.StatePath)
	checker := NewChecker(config.Checker, nft)
	fetcher := &MemoryFetcher{Data: map[string][]byte{}}
	chnRoute := NewChnRouteManager(fetcher, files, config.Nft.StatePath, config.ChnRoute, nft.LoadSet)
	app := NewApp(config, nft, checker, chnRoute)
	app.configPath = filepath.Join(t.TempDir(), "config.yaml")
	raw, _ := yaml.Marshal(config)
	_ = os.WriteFile(app.configPath, raw, 0644)
	return app, mem, rec
}

func TestBatchedNftCallCounts_O1AcrossSetCounts(t *testing.T) {
	sets9 := append([]string(nil), requiredSets...)
	if len(sets9) != 9 {
		t.Fatalf("expected 9 default requiredSets, got %d", len(sets9))
	}
	sets18 := append([]string(nil), sets9...)
	for i := 1; i <= 9; i++ {
		sets18 = append(sets18, fmt.Sprintf("custom_set_%d", i))
	}

	var bootstrapCalls9, bootstrapCalls18 int

	for _, tc := range []struct {
		name string
		sets []string
		boot *int
	}{
		{"S=9", sets9, &bootstrapCalls9},
		{"S=18", sets18, &bootstrapCalls18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, mem, rec := testAppWithRecorder(t, tc.sets)
			router := testRouter(app)

			// 1. Cold App.Bootstrap
			rec.reset()
			if err := app.Bootstrap(); err != nil {
				t.Fatalf("Bootstrap: %v", err)
			}
			*tc.boot = len(rec.calls)
			for _, call := range rec.calls {
				cmd := strings.Join(call, " ")
				if strings.Contains(cmd, "list table inet fw4") {
					t.Errorf("Bootstrap must not run %q", cmd)
				}
			}

			// Seed one element so response payloads are non-trivial.
			mem.mu.Lock()
			mem.sets["direct_src"].elements["1.2.3.4"] = struct{}{}
			mem.mu.Unlock()

			// 2. GET /api/rules -> exactly 1 nft call.
			rec.reset()
			w := doRequest(router, "GET", "/api/rules", "")
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/rules status = %d", w.Code)
			}
			if len(rec.calls) != 1 {
				t.Errorf("GET /api/rules nft calls = %d, want 1: %v", len(rec.calls), rec.calls)
			}

			// 3. GET /api/status (proxy disabled) -> at most 2 nft calls (1 batched call).
			rec.reset()
			w = doRequest(router, "GET", "/api/status", "")
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/status (disabled) status = %d", w.Code)
			}
			if len(rec.calls) > 2 {
				t.Errorf("GET /api/status (disabled) nft calls = %d, want <= 2: %v", len(rec.calls), rec.calls)
			}
			resp := parseResponse(t, w)
			proxyData := resp.Data.(map[string]any)["proxy"].(map[string]any)
			if proxyData["enabled"] != false || proxyData["status"] != "stopped" {
				t.Errorf("proxy status (disabled) = %v, want enabled=false stopped", proxyData)
			}

			// 4. GET /api/status (proxy enabled) -> at most 2 nft calls (1 batched call).
			mem.mu.Lock()
			mem.proxyEnabled = true
			mem.mu.Unlock()
			rec.reset()
			w = doRequest(router, "GET", "/api/status", "")
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/status (enabled) status = %d", w.Code)
			}
			if len(rec.calls) > 2 {
				t.Errorf("GET /api/status (enabled) nft calls = %d, want <= 2: %v", len(rec.calls), rec.calls)
			}
			resp = parseResponse(t, w)
			proxyData = resp.Data.(map[string]any)["proxy"].(map[string]any)
			if proxyData["enabled"] != true || proxyData["status"] != "running" {
				t.Errorf("proxy status (enabled) = %v, want enabled=true running", proxyData)
			}

			// 5. POST /api/rules/sync -> exactly 1 nft call, returning synced set data.
			rec.reset()
			w = doRequest(router, "POST", "/api/rules/sync", "")
			if w.Code != http.StatusOK {
				t.Fatalf("POST /api/rules/sync status = %d\nbody: %s", w.Code, w.Body.String())
			}
			if len(rec.calls) != 1 {
				t.Errorf("POST /api/rules/sync nft calls = %d, want 1: %v", len(rec.calls), rec.calls)
			}
			resp = parseResponse(t, w)
			results := resp.Data.(map[string]any)["results"].([]any)
			if len(results) != len(tc.sets) {
				t.Errorf("sync results len = %d, want %d", len(results), len(tc.sets))
			}
			firstRule := results[0].(map[string]any)["rule"].(map[string]any)
			firstElems := firstRule["elems"].([]any)
			if len(firstElems) != 1 || firstElems[0] != "1.2.3.4" {
				t.Errorf("first synced rule elems = %v, want [1.2.3.4]", firstElems)
			}
		})
	}

	if bootstrapCalls9 != bootstrapCalls18 {
		t.Errorf("cold App.Bootstrap nft calls scaled with set count: S=9 took %d calls, S=18 took %d calls",
			bootstrapCalls9, bootstrapCalls18)
	}
}

func TestAPI_ListRuleSets_PreservesPerSetErrorWhenOneSetMissing(t *testing.T) {
	app, mem, _ := testAppWithRecorder(t, requiredSets)
	if err := app.nft.EnsureSetsExist(app.Config().Nft.Sets); err != nil {
		t.Fatalf("EnsureSetsExist: %v", err)
	}

	mem.mu.Lock()
	mem.sets["direct_src"].elements["1.2.3.4"] = struct{}{}
	delete(mem.sets, "proxy_dst")
	mem.mu.Unlock()

	router := testRouter(app)

	for _, endpoint := range []string{"/api/rules", "/api/status"} {
		t.Run(endpoint, func(t *testing.T) {
			w := doRequest(router, "GET", endpoint, "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200", endpoint, w.Code)
			}
			resp := parseResponse(t, w)
			data := resp.Data.(map[string]any)
			var rules []any
			if endpoint == "/api/status" {
				rules = data["rules"].(map[string]any)["rules"].([]any)
			} else {
				rules = data["rules"].([]any)
			}
			if len(rules) != len(requiredSets) {
				t.Fatalf("rules len = %d, want %d", len(rules), len(requiredSets))
			}

			var sawDirectSrc, sawMissingProxyDst bool
			for _, raw := range rules {
				item := raw.(map[string]any)
				switch item["name"] {
				case "direct_src":
					sawDirectSrc = true
					if _, hasErr := item["error"]; hasErr {
						t.Errorf("direct_src unexpectedly has error: %v", item["error"])
					}
					elems := item["elems"].([]any)
					if len(elems) != 1 || elems[0] != "1.2.3.4" {
						t.Errorf("direct_src elems = %v, want [1.2.3.4]", elems)
					}
				case "proxy_dst":
					sawMissingProxyDst = true
					errMsg, hasErr := item["error"].(string)
					if !hasErr || errMsg == "" {
						t.Errorf("missing proxy_dst should include error field, got: %v", item)
					}
				}
			}
			if !sawDirectSrc || !sawMissingProxyDst {
				t.Errorf("expected both direct_src and proxy_dst in response")
			}
		})
	}
}
