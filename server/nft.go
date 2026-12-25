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
	"sort"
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
	exec      NftExecutor
	files     FileStore
	mu        sync.Mutex
	templates *template.Template
	config    ProxyConfig
	statePath string
}

func NewNftManager(executor NftExecutor, files FileStore, proxyConfig ProxyConfig, statePath string) *NftManager {
	funcMap := template.FuncMap{
		"join": func(elems []string, sep string) string { return strings.Join(elems, sep) },
	}
	tmpl := template.Must(template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/*.tmpl"))

	return &NftManager{
		exec:      executor,
		files:     files,
		templates: tmpl,
		config:    proxyConfig,
		statePath: statePath,
	}
}

// --- Set Operations ---

// EnsureSetsExist makes sure every named set exists in inet fw4.
// It queries existing set names once with a terse listing (omitting elements) and
// applies all missing state-file restorations and set declarations in one loadBatch
// transaction.
func (m *NftManager) EnsureSetsExist(setNames []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(setNames) == 0 {
		return nil
	}

	existing := make(map[string]struct{})
	output, err := m.exec.Run("-t", "-j", "list", "sets", "table", "inet", "fw4")
	if err != nil {
		log.Printf("list existing nft sets failed (will create/restore): %v", err)
	} else {
		names, parseErr := parseNftSetNames(output)
		if parseErr == nil {
			for _, n := range names {
				existing[n] = struct{}{}
			}
		}
	}

	var missingBlocks []string
	var restoredNames []string
	var createdNames []string

	for _, name := range setNames {
		if _, ok := existing[name]; ok {
			log.Printf("nft set %s already exists", name)
			continue
		}
		// Prevent duplicate declarations if setNames contains duplicates.
		existing[name] = struct{}{}

		content, hasFile, err := m.readSetStateFile(name)
		if err != nil {
			return err
		}
		if hasFile {
			missingBlocks = append(missingBlocks, content)
			restoredNames = append(restoredNames, name)
			continue
		}
		missingBlocks = append(missingBlocks, setDeclaration(name))
		createdNames = append(createdNames, name)
	}

	if len(missingBlocks) == 0 {
		return nil
	}

	var batch strings.Builder
	batch.WriteString("table inet fw4 {\n")
	for _, block := range missingBlocks {
		batch.WriteString(block)
		if !strings.HasSuffix(block, "\n") {
			batch.WriteByte('\n')
		}
	}
	batch.WriteString("}\n")

	if err := m.loadBatch(batch.String()); err != nil {
		return fmt.Errorf("ensure sets exist: %w", err)
	}

	for _, name := range restoredNames {
		log.Printf("nft set %s restored from state file", name)
	}
	for _, name := range createdNames {
		log.Printf("creating nft set %s", name)
	}
	return nil
}

// setDeclaration is the nft file snippet for an empty set declaration.
// Address sets are interval sets so they accept prefixes and ranges; MAC sets hold single addresses.
func setDeclaration(name string) string {
	setType := setTypeOf(name)
	if setType == setTypeMAC {
		return fmt.Sprintf("set %s {\n    type %s\n}\n", name, setType)
	}
	return fmt.Sprintf("set %s {\n    type %s\n    flags interval\n    auto-merge\n}\n", name, setType)
}

// formatSetStateFile renders a set definition with sorted elements in the format
// expected by fw4 and EnsureSetsExist restoration.
func formatSetStateFile(name string, elems []string) string {
	decl := setDeclaration(name)
	if len(elems) == 0 {
		return decl
	}
	sorted := append([]string(nil), elems...)
	sort.Strings(sorted)

	var elemBlock strings.Builder
	elemBlock.WriteString("    elements = {\n")
	for i, e := range sorted {
		if i < len(sorted)-1 {
			fmt.Fprintf(&elemBlock, "        %s,\n", e)
		} else {
			fmt.Fprintf(&elemBlock, "        %s\n", e)
		}
	}
	elemBlock.WriteString("    }\n}\n")
	return strings.TrimSuffix(decl, "}\n") + elemBlock.String()
}

func (m *NftManager) readSetStateFile(name string) (string, bool, error) {
	path := filepath.Join(m.statePath, name+".nft")
	content, err := m.files.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read %s: %w", path, err)
	}
	if strings.TrimSpace(string(content)) == "" {
		return "", false, nil
	}
	return string(content), true, nil
}

// LoadSet replaces the content of a set with the given definition ("set name { ... }")
// in one transaction and writes the definition to its state file.
func (m *NftManager) LoadSet(name, definition string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	batch := fmt.Sprintf("table inet fw4 {\n%s}\nflush set inet fw4 %s\ntable inet fw4 {\n%s}\n",
		setDeclaration(name), name, definition)
	if err := m.loadBatch(batch); err != nil {
		return fmt.Errorf("load set %s: %w", name, err)
	}
	path := filepath.Join(m.statePath, name+".nft")
	if err := m.files.WriteFile(path, []byte(definition), 0644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// runBatchFile writes content to a temporary file and runs nft with flags followed by the path.
func (m *NftManager) runBatchFile(content string, flags ...string) ([]byte, error) {
	tmpFile, err := os.CreateTemp("", "tp-*.nft")
	if err != nil {
		return nil, fmt.Errorf("create temp nft file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.WriteString(content); err != nil {
		tmpFile.Close()
		return nil, fmt.Errorf("write temp nft file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, fmt.Errorf("close temp nft file: %w", err)
	}
	args := make([]string, 0, len(flags)+1)
	args = append(args, flags...)
	args = append(args, tmpPath)
	return m.exec.Run(args...)
}

// loadBatch runs "nft -f" on the given text; nft applies a file as one transaction.
func (m *NftManager) loadBatch(content string) error {
	_, err := m.runBatchFile(content, "-f")
	return err
}

// SetSnapshot holds the kernel type, elements, and any read error for a single nft set.
type SetSnapshot struct {
	Name  string
	Type  string
	Elems []string
	Err   error
}

// GetSet returns the type and elements of an nft set.
func (m *NftManager) GetSet(setName string) (string, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getSetJSON(setName)
}

// GetSets queries all requested managed sets in one batched "nft -j -f" invocation.
// If the batch fails (e.g. a set is missing from the kernel), it falls back to per-set
// reads so remaining sets still succeed and missing sets carry their individual error.
func (m *NftManager) GetSets(setNames []string) []SetSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getSets(setNames)
}

// GetStatusSnapshot queries all requested sets and both proxy hook chains in one
// batched "nft -j -f" invocation. If the batch fails, it falls back to getSets + proxyEnabled.
func (m *NftManager) GetStatusSnapshot(setNames []string) ([]SetSnapshot, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var batch strings.Builder
	for _, name := range setNames {
		fmt.Fprintf(&batch, "list set inet fw4 %s\n", name)
	}
	batch.WriteString("list chain inet fw4 mangle_prerouting\n")
	batch.WriteString("list chain inet fw4 mangle_output\n")

	output, err := m.runBatchFile(batch.String(), "-j", "-f")
	if err == nil {
		parsed, parseErr := parseNftSetsJSON(output)
		if parseErr == nil {
			snapshots := buildSetSnapshots(setNames, parsed)
			enabled := parseNftProxyEnabledJSON(output)
			return snapshots, enabled, nil
		}
	}

	snapshots := m.getSets(setNames)
	enabled, proxyErr := m.proxyEnabled()
	return snapshots, enabled, proxyErr
}

func (m *NftManager) getSets(setNames []string) []SetSnapshot {
	if len(setNames) == 0 {
		return nil
	}

	var batch strings.Builder
	for _, name := range setNames {
		fmt.Fprintf(&batch, "list set inet fw4 %s\n", name)
	}

	output, err := m.runBatchFile(batch.String(), "-j", "-f")
	if err == nil {
		parsed, parseErr := parseNftSetsJSON(output)
		if parseErr == nil {
			return buildSetSnapshots(setNames, parsed)
		}
	}

	results := make([]SetSnapshot, len(setNames))
	for i, name := range setNames {
		typ, elems, getErr := m.getSetJSON(name)
		results[i] = SetSnapshot{
			Name:  name,
			Type:  typ,
			Elems: elems,
			Err:   getErr,
		}
	}
	return results
}

func buildSetSnapshots(setNames []string, parsed map[string]SetSnapshot) []SetSnapshot {
	results := make([]SetSnapshot, len(setNames))
	for i, name := range setNames {
		if snap, ok := parsed[name]; ok {
			results[i] = snap
		} else {
			results[i] = SetSnapshot{
				Name: name,
				Err:  fmt.Errorf("set %s not found in nft output", name),
			}
		}
	}
	return results
}

// AddToSet adds an element to an nft set and persists to file.
func (m *NftManager) AddToSet(setName, data string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.exec.Run("add", "element", "inet", "fw4", setName, fmt.Sprintf("{%s}", data)); err != nil {
		return fmt.Errorf("add element to %s: %w", setName, err)
	}
	log.Printf("nft add element %s {%s}", setName, data)
	return m.syncSetToFile(setName)
}

// RemoveFromSet removes an element from an nft set and persists to file.
func (m *NftManager) RemoveFromSet(setName, data string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.exec.Run("delete", "element", "inet", "fw4", setName, fmt.Sprintf("{%s}", data)); err != nil {
		return fmt.Errorf("remove element from %s: %w", setName, err)
	}
	log.Printf("nft delete element %s {%s}", setName, data)
	return m.syncSetToFile(setName)
}

// SyncAllSets persists all managed sets to files using a single batched nft read.
func (m *NftManager) SyncAllSets(setNames []string) error {
	_, err := m.SyncSets(setNames)
	return err
}

// SyncSets reads all managed sets in one batched nft invocation, writes each set's
// .nft state file from that snapshot, and returns the snapshots for callers.
func (m *NftManager) SyncSets(setNames []string) ([]SetSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(setNames) == 0 {
		return nil, nil
	}

	snapshots := m.getSets(setNames)
	for _, snap := range snapshots {
		if snap.Err != nil {
			return nil, fmt.Errorf("list set %s: %w", snap.Name, snap.Err)
		}
	}

	for _, snap := range snapshots {
		content := formatSetStateFile(snap.Name, snap.Elems)
		targetPath := filepath.Join(m.statePath, snap.Name+".nft")
		if err := m.files.WriteFile(targetPath, []byte(content), 0644); err != nil {
			return nil, fmt.Errorf("sync set %s to %s: %w", snap.Name, targetPath, err)
		}
	}
	return snapshots, nil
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
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.proxyEnabled()
}

func (m *NftManager) proxyEnabled() (bool, error) {
	prerouting, err := m.exec.Run("list", "chain", "inet", "fw4", "mangle_prerouting")
	if err != nil {
		return false, fmt.Errorf("list mangle_prerouting: %w", err)
	}
	if strings.Contains(string(prerouting), "jump transparent_proxy") {
		return true, nil
	}
	output, err := m.exec.Run("list", "chain", "inet", "fw4", "mangle_output")
	if err != nil {
		return false, fmt.Errorf("list mangle_output: %w", err)
	}
	return strings.Contains(string(output), "jump transparent_proxy_mask"), nil
}

// EnableProxy loads transparent proxy rules and persists them.
func (m *NftManager) EnableProxy() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enableProxy()
}

// RefreshHooks re-renders the hook chains when the proxy is enabled. The hooks are
// only ever written by EnableProxy, so after an upgrade that changes the template
// they would stay as the previous version left them.
func (m *NftManager) RefreshHooks() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	enabled, err := m.proxyEnabled()
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	return m.enableProxy()
}

func (m *NftManager) enableProxy() error {
	partial, err := m.renderTransparent()
	if err != nil {
		return err
	}
	// Flush and reload in one transaction: on failure the hooks stay as they were.
	batch := fmt.Sprintf("flush chain inet fw4 mangle_prerouting\nflush chain inet fw4 mangle_output\ntable inet fw4 {\n%s}\n", partial)
	if err := m.loadBatch(batch); err != nil {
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
	m.mu.Lock()
	defer m.mu.Unlock()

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
	m.mu.Lock()
	defer m.mu.Unlock()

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

	targetPath := filepath.Join(m.statePath, "proxy.nft")
	loadErr := m.loadBatch(batch.String())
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
	setObj := gjson.GetBytes(data, "nftables.#.set|0")
	if !setObj.Exists() {
		return "", nil, fmt.Errorf("no set found in nft json output")
	}
	return parseNftSetObject(setObj)
}

func parseNftSetsJSON(data []byte) (map[string]SetSnapshot, error) {
	parsed := make(map[string]SetSnapshot)
	var firstErr error
	gjson.GetBytes(data, "nftables.#.set").ForEach(func(_, setObj gjson.Result) bool {
		name := setObj.Get("name").String()
		if name == "" {
			return true
		}
		setType, elems, err := parseNftSetObject(setObj)
		if err != nil {
			firstErr = fmt.Errorf("parse set %s: %w", name, err)
			return false
		}
		parsed[name] = SetSnapshot{
			Name:  name,
			Type:  setType,
			Elems: elems,
		}
		return true
	})
	if firstErr != nil {
		return nil, firstErr
	}
	return parsed, nil
}

func parseNftSetObject(setObj gjson.Result) (string, []string, error) {
	setType := setObj.Get("type").String()
	elems := setObj.Get("elem")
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

func parseNftProxyEnabledJSON(data []byte) bool {
	enabled := false
	gjson.GetBytes(data, "nftables.#.rule").ForEach(func(_, rule gjson.Result) bool {
		chain := rule.Get("chain").String()
		if chain != "mangle_prerouting" && chain != "mangle_output" {
			return true
		}
		for _, expr := range rule.Get("expr").Array() {
			target := expr.Get("jump.target").String()
			if chain == "mangle_prerouting" && strings.HasPrefix(target, "transparent_proxy") {
				enabled = true
				return false
			}
			if chain == "mangle_output" && target == "transparent_proxy_mask" {
				enabled = true
				return false
			}
		}
		return true
	})
	return enabled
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
