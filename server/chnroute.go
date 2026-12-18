package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/bits"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const chnRouteURL = "https://ftp.apnic.net/stats/apnic/delegated-apnic-latest"

// chnRouteSets are the two sets ChnRouteManager owns, one per address family.
var chnRouteSets = []string{"chnroute", "chnroute6"}

// SetLoader replaces a set's content in the kernel and in its state file.
type SetLoader func(name, definition string) error

// ChnRouteManager handles downloading and refreshing the China IP route tables.
type ChnRouteManager struct {
	fetcher   RemoteFetcher
	files     FileStore
	statePath string
	config    ChnRouteConfig
	load      SetLoader

	mu sync.Mutex // one refresh at a time (periodic timer and API can overlap)
}

// NewChnRouteManager builds a manager. load may be nil, in which case a refresh only
// writes the state files and takes effect on the next fw4 reload.
func NewChnRouteManager(fetcher RemoteFetcher, files FileStore, statePath string, config ChnRouteConfig, load SetLoader) *ChnRouteManager {
	return &ChnRouteManager{
		fetcher:   fetcher,
		files:     files,
		statePath: statePath,
		config:    config,
		load:      load,
	}
}

// EnsureExists makes sure both state files exist and fetches the data when either
// family has none yet. A missing file is first written as an empty set: proxy.nft
// references both sets, and on a cold start fw4 fails to load when a referenced
// set has no file.
func (m *ChnRouteManager) EnsureExists() error {
	needFetch := false
	for _, name := range chnRouteSets {
		content, err := m.files.ReadFile(m.path(name))
		switch {
		case err == nil && strings.Contains(string(content), "elements"):
			continue
		case err == nil || errors.Is(err, os.ErrNotExist):
			needFetch = true
		default:
			return fmt.Errorf("read %s: %w", m.path(name), err)
		}
		if err != nil {
			if werr := m.files.WriteFile(m.path(name), []byte(renderIPSet(name, nil)), 0644); werr != nil {
				return fmt.Errorf("write %s: %w", m.path(name), werr)
			}
		}
	}
	if !needFetch {
		log.Printf("chnroute files exist, skipping initial fetch")
		return nil
	}
	log.Printf("chnroute data missing, fetching from APNIC...")
	return m.Refresh()
}

// Refresh fetches the latest APNIC data and replaces both sets. A family the data
// has no entries for keeps what it had.
func (m *ChnRouteManager) Refresh() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, err := m.fetcher.Fetch(chnRouteURL)
	if err != nil {
		return fmt.Errorf("fetch China IPs: %w", err)
	}
	v4, v6 := parseChinaPrefixes(data)
	if len(v4) == 0 && len(v6) == 0 {
		return errors.New("fetch China IPs: no CN entries in APNIC data")
	}

	for name, prefixes := range map[string][]string{"chnroute": v4, "chnroute6": v6} {
		if len(prefixes) == 0 {
			log.Printf("%s: no entries in APNIC data, keeping current set", name)
			continue
		}
		definition := renderIPSet(name, prefixes)
		if m.load != nil {
			if err := m.load(name, definition); err != nil {
				return err
			}
		} else if err := m.files.WriteFile(m.path(name), []byte(definition), 0644); err != nil {
			return fmt.Errorf("write %s: %w", m.path(name), err)
		}
		log.Printf("%s updated with %d entries", name, len(prefixes))
	}
	return nil
}

// StartPeriodicRefresh runs a background goroutine that refreshes chnroute periodically.
func (m *ChnRouteManager) StartPeriodicRefresh(ctx context.Context) {
	if !m.config.AutoRefresh {
		return
	}
	interval := parseDuration(m.config.RefreshInterval, 168*time.Hour)

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.Refresh(); err != nil {
					log.Printf("chnroute periodic refresh failed: %v", err)
				}
			}
		}
	}()
}

func (m *ChnRouteManager) path(name string) string {
	return filepath.Join(m.statePath, name+".nft")
}

// parseChinaPrefixes extracts the CN allocations from APNIC's delegated file.
// Lines look like "apnic|CN|ipv4|1.0.1.0|256|20110414|allocated" (address count)
// and "apnic|CN|ipv6|2001:250::|35|20000426|allocated" (prefix length).
// Anything that does not parse as a prefix is dropped, never copied into nft text.
func parseChinaPrefixes(data []byte) (v4, v6 []string) {
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 6 || parts[1] != "CN" {
			continue
		}
		switch parts[2] {
		case "ipv4":
			count, err := strconv.ParseUint(parts[4], 10, 32)
			if err != nil || count == 0 {
				continue
			}
			mask := 32 - (bits.Len64(count) - 1)
			if p, ok := parsePrefix(parts[3], mask, true); ok {
				v4 = append(v4, p)
			}
		case "ipv6":
			length, err := strconv.Atoi(parts[4])
			if err != nil {
				continue
			}
			if p, ok := parsePrefix(parts[3], length, false); ok {
				v6 = append(v6, p)
			}
		}
	}
	return v4, v6
}

func parsePrefix(addr string, length int, wantV4 bool) (string, bool) {
	a, err := netip.ParseAddr(addr)
	if err != nil || a.Is4() != wantV4 || a.Zone() != "" {
		return "", false
	}
	p, err := a.Prefix(length)
	if err != nil {
		return "", false
	}
	return p.String(), true
}

func renderIPSet(name string, prefixes []string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "set %s {\n", name)
	fmt.Fprintf(&sb, "    type %s\n", setTypeOf(name))
	sb.WriteString("    flags interval\n")
	sb.WriteString("    auto-merge\n")
	if len(prefixes) > 0 {
		sb.WriteString("    elements = {\n")
		for i, p := range prefixes {
			if i < len(prefixes)-1 {
				fmt.Fprintf(&sb, "        %s,\n", p)
			} else {
				fmt.Fprintf(&sb, "        %s\n", p)
			}
		}
		sb.WriteString("    }\n")
	}
	sb.WriteString("}\n")
	return sb.String()
}

// resolveCHNRouteFixturePath checks env vars for test fixture paths.
func resolveCHNRouteFixturePath() string {
	if p := strings.TrimSpace(os.Getenv("TP_CHNROUTE_FIXTURE_PATH")); p != "" {
		return p
	}
	return strings.TrimSpace(os.Getenv("TP_REFRESH_ROUTE_FIXTURE"))
}
