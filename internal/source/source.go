package source

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"proxy-rotator/internal/config"
	"proxy-rotator/internal/log"
)

// Fetcher loads proxy outbound configurations from a remote source.
type Fetcher struct {
	url    string
	client *http.Client
}

// SingBoxConfig is the top-level sing-box configuration structure.
type SingBoxConfig struct {
	Outbounds []any `json:"outbounds"`
}

// NewFetcher creates a new Fetcher with a limited redirect policy.
func NewFetcher(cfg *config.SourceConfig) *Fetcher {
	return &Fetcher{
		url: cfg.URL,
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return fmt.Errorf("too many redirects")
				}
				return nil
			},
		},
	}
}

// proxyTypes is the set of outbound types that are actual proxies.
var proxyTypes = map[string]bool{
	"shadowsocks": true,
	"vmess":       true,
	"trojan":      true,
	"vless":       true,
	"hysteria":    true,
	"hysteria2":   true,
	"tuic":        true,
	"wireguard":   true,
	"dns":         false,
	"direct":      false,
	"block":       false,
	"selector":    false,
	"urltest":     false,
	"myprovider":  false,
}

// isProxyOutbound checks if an outbound is a proxy (not direct/block/dns).
func isProxyOutbound(ob any) bool {
	obMap, ok := ob.(map[string]any)
	if !ok {
		return false
	}
	t, has := obMap["type"]
	if !has {
		return false
	}
	typeStr, ok := t.(string)
	if !ok {
		return false
	}
	return proxyTypes[typeStr]
}

// FetchOutbounds downloads and parses the proxy outbound list.
// Returns only outbounds that are actual proxies (filters out direct, block, dns, etc.).
func (f *Fetcher) FetchOutbounds() ([]any, error) {
	resp, err := f.client.Get(f.url)
	if err != nil {
		return nil, fmt.Errorf("fetch source: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("source returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	var sbcfg SingBoxConfig
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&sbcfg); err != nil {
		return nil, fmt.Errorf("decode source JSON: %w", err)
	}

	log.Debug("Fetched %d outbounds from source", len(sbcfg.Outbounds))

	var proxies []any
	typeCount := make(map[string]int)
	const maxLogTypes = 3000

	for i, ob := range sbcfg.Outbounds {
		obMap, ok := ob.(map[string]any)
		if !ok {
			continue
		}
		t, has := obMap["type"]
		if !has {
			continue
		}
		typeStr, ok := t.(string)
		if !ok {
			continue
		}

		if i < maxLogTypes {
			typeCount[typeStr]++
		}

		if isProxyOutbound(ob) {
			proxies = append(proxies, ob)
		}
	}

	for t, c := range typeCount {
		log.Debug("  outbound type %q: %d шт", t, c)
	}

	log.Debug("Filtered %d proxy outbounds from %d total", len(proxies), len(sbcfg.Outbounds))

	showCount := 5
	if len(proxies) < showCount {
		showCount = len(proxies)
	}
	for i := 0; i < showCount; i++ {
		jsonBytes, _ := json.MarshalIndent(proxies[i], "", "  ")
		log.Debug("  proxy[%d]: %s", i, string(jsonBytes))
	}

	return proxies, nil
}
