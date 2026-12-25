package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	gjson "github.com/tidwall/gjson"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// NftExecutor runs nft commands. The sole interface to mock for testing.
type NftExecutor interface {
	Run(args ...string) ([]byte, error)
}

// FileStore abstracts file I/O for testing.
type FileStore interface {
	WriteFile(path string, data []byte, perm os.FileMode) error
	ReadFile(path string) ([]byte, error)
	RemoveFile(path string) error
}

// NftManager owns all nftables operations: set management, proxy toggle, template rendering.
type NftManager struct {
	exec       NftExecutor
	files      FileStore
	setLocksMu sync.Mutex
	setLocks   map[string]*sync.RWMutex
	proxyMu    sync.RWMutex
	rulesMu    sync.Mutex
	templates  *template.Template
	config     ProxyConfig
	statePath  string
}

func NewNftManager(executor NftExecutor, files FileStore, proxyConfig ProxyConfig, statePath string) *NftManager {
	funcMap := template.FuncMap{
		"join": func(elems []string, sep string) string { return strings.Join(elems, sep) },
	}
	tmpl := template.Must(template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/*.tmpl"))

	return &NftManager{
		exec:      executor,
		files:     files,
		setLocks:  make(map[string]*sync.RWMutex),
		templates: tmpl,
		config:    proxyConfig,
		statePath: statePath,
	}
}

// setLock returns the RWMutex for a single nft set.
// setLocksMu protects only the map lookup and is always released before returning.
func (m *NftManager) setLock(name string) *sync.RWMutex {
	m.setLocksMu.Lock()
	defer m.setLocksMu.Unlock()

	if m.setLocks == nil {
		m.setLocks = make(map[string]*sync.RWMutex)
	}
	mu, ok := m.setLocks[name]
	if !ok {
		mu = &sync.RWMutex{}
		m.setLocks[name] = mu
	}
	return mu
}

// --- Set Operations ---

// EnsureSetsExist makes sure every named set exists in inet fw4.
// A set that is missing from the kernel but has a state file is restored from that
// file: creating it empty would let the next sync overwrite the saved elements.
func (m *NftManager) EnsureSetsExist(setNames []string) error {
	for _, name := range setNames {
		if err := m.ensureSetExists(name); err != nil {
			return err
		}
	}
	return nil
}

func (m *NftManager) ensureSetExists(name string) error {
	mu := m.setLock(name)
	mu.Lock()
	defer mu.Unlock()

	if m.setExists(name) {
		log.Printf("nft set %s already exists", name)
		return nil
	}
	restored, err := m.restoreSetFromFile(name)
	if err != nil {
		return err
	}
	if restored {
		log.Printf("nft set %s restored from state file", name)
		return nil
	}
	log.Printf("creating nft set %s", name)
	if _, err := m.exec.Run(append([]string{"add", "set", "inet", "fw4", name}, setSpecArgs(name)...)...); err != nil {
		return fmt.Errorf("create set %s: %w", name, err)
	}
	return nil
}

// setSpecArgs is the "{ type ...; }" part of "nft add set". Address sets are interval
// sets so they accept prefixes and ranges; MAC sets hold single addresses.
func setSpecArgs(name string) []string {
	setType := setTypeOf(name)
	if setType == setTypeMAC {
		return []string{"{", "type", setType, ";", "}"}
	}
	return []string{"{", "type", setType, ";", "flags", "interval", ";", "auto-merge", ";", "}"}
}

// setDeclaration is the same spec as an nft file snippet (no elements).
func setDeclaration(name string) string {
	setType := setTypeOf(name)
	if setType == setTypeMAC {
		return fmt.Sprintf("set %s {\n    type %s\n}\n", name, setType)
	}
	return fmt.Sprintf("set %s {\n    type %s\n    flags interval\n    auto-merge\n}\n", name, setType)
}

func (m *NftManager) restoreSetFromFile(name string) (bool, error) {
	path := filepath.Join(m.statePath, name+".nft")
	content, err := m.files.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	if strings.TrimSpace(string(content)) == "" {
		return false, nil
	}
	if err := m.loadBatch(fmt.Sprintf("table inet fw4 {\n%s}\n", content)); err != nil {
		return false, fmt.Errorf("restore set %s from %s: %w", name, path, err)
	}
	return true, nil
}

// LoadSet replaces the content of a set with the given definition ("set name { ... }")
// in one transaction and writes the definition to its state file.
func (m *NftManager) LoadSet(name, definition string) error {
	batch := fmt.Sprintf("table inet fw4 {\n%s}\nflush set inet fw4 %s\ntable inet fw4 {\n%s}\n",
		setDeclaration(name), name, definition)
	tmpPath, cleanup, err := writeBatchTempFile(batch)
	if err != nil {
		return fmt.Errorf("load set %s: %w", name, err)
	}
	defer cleanup()

	mu := m.setLock(name)
	mu.Lock()
	defer mu.Unlock()

	if _, err := m.exec.Run("-f", tmpPath); err != nil {
		return fmt.Errorf("load set %s: %w", name, err)
	}
	path := filepath.Join(m.statePath, name+".nft")
	if err := m.files.WriteFile(path, []byte(definition), 0644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// writeBatchTempFile writes nft batch content to a unique temporary file so
// callers can prepare the file before acquiring resource locks.
func writeBatchTempFile(content string) (string, func(), error) {
	tmpFile, err := os.CreateTemp("", "tp-*.nft")
	if err != nil {
		return "", nil, fmt.Errorf("create temp nft file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmpFile.WriteString(content); err != nil {
		tmpFile.Close()
		cleanup()
		return "", nil, fmt.Errorf("write temp nft file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("close temp nft file: %w", err)
	}
	return tmpPath, cleanup, nil
}

// loadBatch runs "nft -f" on the given text; nft applies a file as one transaction.
func (m *NftManager) loadBatch(content string) error {
	tmpPath, cleanup, err := writeBatchTempFile(content)
	if err != nil {
		return err
	}
	defer cleanup()

	if _, err := m.exec.Run("-f", tmpPath); err != nil {
		return err
	}
	return nil
}

// GetSet returns the type and elements of an nft set.
func (m *NftManager) GetSet(setName string) (string, []string, error) {
	mu := m.setLock(setName)
	mu.RLock()
	defer mu.RUnlock()
	return m.getSetJSON(setName)
}

// AddToSet adds an element to an nft set and persists to file.
func (m *NftManager) AddToSet(setName, data string) error {
	mu := m.setLock(setName)
	mu.Lock()
	defer mu.Unlock()

	if _, err := m.exec.Run("add", "element", "inet", "fw4", setName, fmt.Sprintf("{%s}", data)); err != nil {
		return fmt.Errorf("add element to %s: %w", setName, err)
	}
	log.Printf("nft add element %s {%s}", setName, data)
	return m.syncSetToFile(setName)
}

// RemoveFromSet removes an element from an nft set and persists to file.
func (m *NftManager) RemoveFromSet(setName, data string) error {
	mu := m.setLock(setName)
	mu.Lock()
	defer mu.Unlock()

	if _, err := m.exec.Run("delete", "element", "inet", "fw4", setName, fmt.Sprintf("{%s}", data)); err != nil {
		return fmt.Errorf("remove element from %s: %w", setName, err)
	}
	log.Printf("nft delete element %s {%s}", setName, data)
	return m.syncSetToFile(setName)
}

// SyncAllSets persists all managed sets to files.
func (m *NftManager) SyncAllSets(setNames []string) error {
	for _, name := range setNames {
		if err := m.syncSetLocked(name); err != nil {
			return err
		}
	}
	return nil
}

func (m *NftManager) syncSetLocked(setName string) error {
	mu := m.setLock(setName)
	mu.Lock()
	defer mu.Unlock()
	return m.syncSetToFile(setName)
}

func (m *NftManager) syncSetToFile(setName string) error {
	output, err := m.exec.Run("list", "set", "inet", "fw4", setName)
	if err != nil {
		return fmt.Errorf("list set %s: %w", setName, err)
	}
	// Strip the outer "table inet fw4 {" wrapper, keep inner content
	lines := strings.Split(string(output), "\n")
	if len(lines) >= 2 {
		lines = lines[1 : len(lines)-2]
	}
	for i := range lines {
		lines[i] = strings.Replace(lines[i], "\t", "", 1)
	}
	lines = append(lines, "")
	content := strings.Join(lines, "\n")

	targetPath := filepath.Join(m.statePath, setName+".nft")
	if err := m.files.WriteFile(targetPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("sync set %s to %s: %w", setName, targetPath, err)
	}
	return nil
}

// setExists checks if a named set exists by trying to list it.
func (m *NftManager) setExists(name string) bool {
	_, err := m.exec.Run("-j", "list", "set", "inet", "fw4", name)
	return err == nil
}

func (m *NftManager) getSetJSON(setName string) (string, []string, error) {
	output, err := m.exec.Run("-j", "list", "set", "inet", "fw4", setName)
	if err != nil {
		return "", nil, err
	}
	return parseNftSetJSON(output)
}

// --- Proxy Toggle ---

const (
	transparentNftPath = "/etc/transparent-proxy/transparent.nft"
	tablePostPath      = "/usr/share/nftables.d/table-post/transparent.nft"
)

// ProxyEnabled reads nft chain state to determine if proxy is active.
func (m *NftManager) ProxyEnabled() (bool, error) {
	m.proxyMu.RLock()
	defer m.proxyMu.RUnlock()
	return m.proxyEnabled()
}

func (m *NftManager) proxyEnabled() (bool, error) {
	prerouting, err := m.exec.Run("list", "chain", "inet", "fw4", "mangle_prerouting")
	if err != nil {
		return false, fmt.Errorf("list mangle_prerouting: %w", err)
	}
	output, err := m.exec.Run("list", "chain", "inet", "fw4", "mangle_output")
	if err != nil {
		return false, fmt.Errorf("list mangle_output: %w", err)
	}
	return strings.Contains(string(prerouting), "jump transparent_proxy") ||
		strings.Contains(string(output), "jump transparent_proxy_mask"), nil
}

// EnableProxy loads transparent proxy rules and persists them.
func (m *NftManager) EnableProxy() error {
	partial, err := m.renderTransparent()
	if err != nil {
		return err
	}
	batch := transparentBatch(partial)
	tmpPath, cleanup, err := writeBatchTempFile(batch)
	if err != nil {
		return fmt.Errorf("load transparent rules: %w", err)
	}
	defer cleanup()

	m.proxyMu.Lock()
	defer m.proxyMu.Unlock()
	return m.applyTransparentBatch(tmpPath, partial)
}

// RefreshHooks re-renders the hook chains when the proxy is enabled. The hooks are
// only ever written by EnableProxy, so after an upgrade that changes the template
// they would stay as the previous version left them.
func (m *NftManager) RefreshHooks() error {
	enabled, err := m.ProxyEnabled()
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}

	partial, err := m.renderTransparent()
	if err != nil {
		return err
	}
	batch := transparentBatch(partial)
	tmpPath, cleanup, err := writeBatchTempFile(batch)
	if err != nil {
		return fmt.Errorf("load transparent rules: %w", err)
	}
	defer cleanup()

	m.proxyMu.Lock()
	defer m.proxyMu.Unlock()

	enabled, err = m.proxyEnabled()
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	return m.applyTransparentBatch(tmpPath, partial)
}

func transparentBatch(partial string) string {
	// Flush and reload in one transaction: on failure the hooks stay as they were.
	return fmt.Sprintf("flush chain inet fw4 mangle_prerouting\nflush chain inet fw4 mangle_output\ntable inet fw4 {\n%s}\n", partial)
}

func (m *NftManager) applyTransparentBatch(tmpPath, partial string) error {
	if _, err := m.exec.Run("-f", tmpPath); err != nil {
		return fmt.Errorf("load transparent rules: %w", err)
	}

	// Persist partial rules for fw4 table-post (survives fw4 restart)
	if err := m.files.WriteFile(tablePostPath, []byte(partial), 0644); err != nil {
		return fmt.Errorf("proxy enabled but persistence failed: %w", err)
	}
	return nil
}

// DisableProxy flushes proxy rules and removes persistence.
func (m *NftManager) DisableProxy() error {
	m.proxyMu.Lock()
	defer m.proxyMu.Unlock()

	if err := m.flushProxyChains(); err != nil {
		return err
	}
	if err := m.files.RemoveFile(tablePostPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove table-post file: %w", err)
	}
	return nil
}

func (m *NftManager) flushProxyChains() error {
	if _, err := m.exec.Run("flush", "chain", "inet", "fw4", "mangle_prerouting"); err != nil {
		return fmt.Errorf("flush mangle_prerouting: %w", err)
	}
	if _, err := m.exec.Run("flush", "chain", "inet", "fw4", "mangle_output"); err != nil {
		return fmt.Errorf("flush mangle_output: %w", err)
	}
	return nil
}

// --- Template Rendering ---

// proxyChains are the chains defined by proxy.nft.
var proxyChains = []string{"transparent_proxy", "transparent_proxy6", "transparent_proxy_mask"}

// RenderAndLoadProxyRules renders proxy.nft from template and loads via nft.
// Every set the template references must already exist, both in the kernel and as
// a state file. On a cold start (boot, fw4 restart) fw4 builds its table from the
// state directory alone and fails as a whole when proxy.nft names a set no file
// defines; a hot reload hides this, because the kernel still has the set.
func (m *NftManager) RenderAndLoadProxyRules() error {
	content, err := m.renderProxy()
	if err != nil {
		return err
	}

	// Declare, flush and redefine the chains in one transaction, so a restart neither
	// duplicates rules nor leaves a chain empty when the new rules do not load.
	var batch strings.Builder
	batch.WriteString("table inet fw4 {\n")
	for _, chain := range proxyChains {
		fmt.Fprintf(&batch, "chain %s {\n}\n", chain)
	}
	batch.WriteString("}\n")
	for _, chain := range proxyChains {
		fmt.Fprintf(&batch, "flush chain inet fw4 %s\n", chain)
	}
	fmt.Fprintf(&batch, "table inet fw4 {\n%s}\n", content)

	tmpPath, cleanup, loadErr := writeBatchTempFile(batch.String())
	if cleanup != nil {
		defer cleanup()
	}

	m.rulesMu.Lock()
	defer m.rulesMu.Unlock()

	targetPath := filepath.Join(m.statePath, "proxy.nft")
	if loadErr == nil {
		_, loadErr = m.exec.Run("-f", tmpPath)
	}
	if loadErr != nil {
		// Keep the previous proxy.nft: it matches what is still loaded. Only a first
		// install has nothing to keep, and there the file lets fw4 pick the rules up.
		if _, err := m.files.ReadFile(targetPath); err == nil {
			return fmt.Errorf("load proxy rules: %w", loadErr)
		}
	}
	if err := m.files.WriteFile(targetPath, content, 0644); err != nil {
		return fmt.Errorf("write proxy.nft: %w", err)
	}
	if loadErr != nil {
		return fmt.Errorf("load proxy rules: %w", loadErr)
	}
	return nil
}

func (m *NftManager) renderProxy() ([]byte, error) {
	data := struct {
		SelfMark     int
		ForcedPort   int
		DefaultPort  int
		LanInterface string
	}{
		SelfMark:     m.config.SelfMark,
		ForcedPort:   m.config.ForcedPort,
		DefaultPort:  m.config.DefaultPort,
		LanInterface: m.config.LanInterface,
	}

	var buf bytes.Buffer
	if err := m.templates.ExecuteTemplate(&buf, "proxy.nft.tmpl", data); err != nil {
		return nil, fmt.Errorf("render proxy.nft: %w", err)
	}
	return buf.Bytes(), nil
}

func (m *NftManager) renderTransparent() (string, error) {
	data := struct {
		LanInterface string
	}{
		LanInterface: m.config.LanInterface,
	}

	var buf bytes.Buffer
	if err := m.templates.ExecuteTemplate(&buf, "transparent.nft.tmpl", data); err != nil {
		return "", fmt.Errorf("render transparent.nft: %w", err)
	}
	return buf.String(), nil
}

// --- JSON Parsing (via gjson) ---

func parseNftSetNames(data []byte) ([]string, error) {
	var names []string
	gjson.GetBytes(data, "nftables.#.set.name").ForEach(func(_, v gjson.Result) bool {
		if v.Str != "" {
			names = append(names, v.Str)
		}
		return true
	})
	return names, nil
}

func parseNftSetJSON(data []byte) (string, []string, error) {
	sets := gjson.GetBytes(data, "nftables.#.set|0")
	if !sets.Exists() {
		return "", nil, fmt.Errorf("no set found in nft json output")
	}

	setType := sets.Get("type").String()
	elems := sets.Get("elem")
	if !elems.Exists() {
		return setType, nil, nil
	}

	var result []string
	for _, elem := range elems.Array() {
		s, err := parseNftElement(elem)
		if err != nil {
			return setType, result, err
		}
		result = append(result, s)
	}
	return setType, result, nil
}

func parseNftElement(v gjson.Result) (string, error) {
	if v.Type == gjson.String {
		return v.Str, nil
	}
	if prefix := v.Get("prefix"); prefix.Exists() {
		return fmt.Sprintf("%s/%d", prefix.Get("addr").String(), prefix.Get("len").Int()), nil
	}
	if r := v.Get("range"); r.Exists() {
		arr := r.Array()
		if len(arr) == 2 {
			return arr[0].String() + "-" + arr[1].String(), nil
		}
	}
	return "", fmt.Errorf("unrecognized nft element: %s", v.Raw)
}

// --- Production NftExecutor ---

// ExecNftRunner executes real nft commands.
type ExecNftRunner struct {
	timeout time.Duration
}

func NewExecNftRunner(timeout time.Duration) *ExecNftRunner {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &ExecNftRunner{timeout: timeout}
}

func (r *ExecNftRunner) Run(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "nft", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		cmdStr := "nft " + strings.Join(args, " ")
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return stdout.Bytes(), fmt.Errorf("command %q timed out after %s", cmdStr, r.timeout)
		}
		stderrStr := strings.TrimSpace(stderr.String())
		if stderrStr != "" {
			return stdout.Bytes(), fmt.Errorf("command %q: %w; stderr: %s", cmdStr, err, stderrStr)
		}
		return stdout.Bytes(), fmt.Errorf("command %q: %w", cmdStr, err)
	}
	return stdout.Bytes(), nil
}

// --- Production FileStore ---

// OSFileStore is the production FileStore using real filesystem operations.
type OSFileStore struct{}

func (OSFileStore) WriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	return os.WriteFile(path, data, perm)
}

func (OSFileStore) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (OSFileStore) RemoveFile(path string) error {
	return os.Remove(path)
}

// --- HTTP Fetcher (for chnroute) ---

// RemoteFetcher fetches data from a URL.
type RemoteFetcher interface {
	Fetch(url string) ([]byte, error)
}

// HTTPFetcher is the production RemoteFetcher.
type HTTPFetcher struct {
	Timeout time.Duration
}

func (f HTTPFetcher) Fetch(fetchURL string) ([]byte, error) {
	client := &http.Client{Timeout: f.timeout()}

	resp, err := client.Get(fetchURL)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", fetchURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("fetch %s: status %d", fetchURL, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response from %s: %w", fetchURL, err)
	}
	return body, nil
}

func (f HTTPFetcher) timeout() time.Duration {
	if f.Timeout <= 0 {
		return 30 * time.Second
	}
	return f.Timeout
}
