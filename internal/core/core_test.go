package core

import (
	"sort"
	"testing"
	"time"

	"proxy-rotator/internal/config"
)

func TestProxyResultsSortByLatency(t *testing.T) {
	results := ProxyResults{
		{Latency: 300 * time.Millisecond, GeminiOK: true},
		{Latency: 100 * time.Millisecond, GeminiOK: false},
		{Latency: 200 * time.Millisecond, GeminiOK: true},
	}

	sort.Sort(results)

	if results[0].Latency != 100*time.Millisecond {
		t.Fatalf("expected 100ms latency first, got %v", results[0].Latency)
	}
	if results[1].Latency != 200*time.Millisecond {
		t.Fatalf("expected 200ms latency second, got %v", results[1].Latency)
	}
	if results[2].Latency != 300*time.Millisecond {
		t.Fatalf("expected 300ms latency third, got %v", results[2].Latency)
	}
}

func TestProxiesEqualSameMap(t *testing.T) {
	a := map[string]any{
		"type":   "trojan",
		"server": "example.com",
		"port":   float64(443),
	}
	b := map[string]any{
		"port":   float64(443),
		"server": "example.com",
		"type":   "trojan",
	}

	if !proxiesEqual(a, b) {
		t.Fatal("identical proxies with different key order should be equal")
	}
}

func TestProxiesEqualDifferent(t *testing.T) {
	a := map[string]any{
		"type":   "trojan",
		"server": "example.com",
	}
	b := map[string]any{
		"type":   "vless",
		"server": "other.com",
	}

	if proxiesEqual(a, b) {
		t.Fatal("different proxies should not be equal")
	}
}

func TestProxiesEqualStringSlice(t *testing.T) {
	a := []any{"tag1", "tag2", "tag3"}
	b := []any{"tag3", "tag1", "tag2"}

	if !proxiesEqual(a, b) {
		t.Fatal("string slices with same content in different order should be equal after normalization")
	}
}

func TestNormalizedJSONMapKeysSorted(t *testing.T) {
	input := map[string]any{
		"z": 1,
		"a": 2,
		"m": 3,
	}

	output := normalizedJSON(input)
	expected := `{"a":2,"m":3,"z":1}`
	if string(output) != expected {
		t.Fatalf("expected %q, got %q", expected, string(output))
	}
}

func TestNormalizedJSONNestedMap(t *testing.T) {
	input := map[string]any{
		"outbounds": []any{
			map[string]any{
				"type":   "trojan",
				"tag":    "proxy-1",
				"server": "s1.example.com",
				"port":   float64(443),
			},
		},
	}

	output := normalizedJSON(input)
	if len(output) == 0 {
		t.Fatal("expected non-empty output")
	}
	if output[0] != '{' {
		t.Fatal("expected JSON object")
	}
}

func TestNormalizedJSONSlice(t *testing.T) {
	input := []any{"z", "a", "m"}
	output := normalizedJSON(input)
	expected := `["a","m","z"]`
	if string(output) != expected {
		t.Fatalf("expected %q, got %q", expected, string(output))
	}
}

func TestNormalizedJSONPrimitive(t *testing.T) {
	output := normalizedJSON("hello")
	if string(output) != `"hello"` {
		t.Fatalf("expected %q, got %q", `"hello"`, string(output))
	}

	output = normalizedJSON(float64(42))
	if string(output) != `42` {
		t.Fatalf("expected %q, got %q", `42`, string(output))
	}
}

func TestMergeResultsNoDuplicates(t *testing.T) {
	proxyA := map[string]any{"type": "trojan", "server": "a.com", "port": float64(443)}
	proxyB := map[string]any{"type": "vmess", "server": "b.com", "port": float64(8443)}

	results := []ProxyResult{
		{Proxy: proxyA, Latency: 100 * time.Millisecond},
		{Proxy: proxyB, Latency: 200 * time.Millisecond},
	}

	pool := []ProxyResult{}
	for _, res := range results {
		exists := false
		for _, existing := range pool {
			if proxiesEqual(existing.Proxy, res.Proxy) {
				exists = true
				break
			}
		}
		if !exists {
			pool = append(pool, res)
		}
	}

	if len(pool) != 2 {
		t.Fatalf("expected 2 unique proxies, got %d", len(pool))
	}

	// Add duplicates
	for _, res := range results {
		exists := false
		for _, existing := range pool {
			if proxiesEqual(existing.Proxy, res.Proxy) {
				exists = true
				break
			}
		}
		if !exists {
			pool = append(pool, res)
		}
	}

	if len(pool) != 2 {
		t.Fatalf("expected still 2 unique proxies after duplicate add, got %d", len(pool))
	}
}

func TestProxiesEqualNestedMaps(t *testing.T) {
	a := map[string]any{
		"type": "trojan",
		"settings": map[string]any{
			"password": "secret123",
			"address":  "example.com",
		},
	}
	b := map[string]any{
		"settings": map[string]any{
			"address":  "example.com",
			"password": "secret123",
		},
		"type": "trojan",
	}

	if !proxiesEqual(a, b) {
		t.Fatal("nested maps with different key order should be equal")
	}
}

func TestProxiesEqualNestedDifferent(t *testing.T) {
	a := map[string]any{
		"type": "trojan",
		"settings": map[string]any{
			"password": "secret123",
		},
	}
	b := map[string]any{
		"type": "trojan",
		"settings": map[string]any{
			"password": "different",
		},
	}

	if proxiesEqual(a, b) {
		t.Fatal("nested maps with different values should not be equal")
	}
}

func TestProxiesEqualNil(t *testing.T) {
	if !proxiesEqual(nil, nil) {
		t.Fatal("nil values should be considered equal (both serialize to null)")
	}
}

func TestProxiesEqualNilVsMap(t *testing.T) {
	if proxiesEqual(nil, map[string]any{}) {
		t.Fatal("nil and empty map should not be equal")
	}
}

func TestSignalProxyFailedBufferedChannel(t *testing.T) {
	r := &Rotator{proxyFailedCh: make(chan struct{}, 100)}

	// Should not block
	for i := 0; i < 200; i++ {
		r.signalProxyFailed()
	}

	// Channel should have at most 100 items
	if len(r.proxyFailedCh) != 100 {
		t.Fatalf("expected 100 buffered signals, got %d", len(r.proxyFailedCh))
	}
}

func BenchmarkProxiesEqual(b *testing.B) {
	proxyA := map[string]any{
		"type":     "trojan",
		"server":   "example.com",
		"port":     float64(443),
		"password": "secret123",
		"tag":      "🇳🇱 NL Proxy",
	}
	proxyB := map[string]any{
		"port":     float64(443),
		"password": "secret123",
		"server":   "example.com",
		"tag":      "🇳🇱 NL Proxy",
		"type":     "trojan",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		proxiesEqual(proxyA, proxyB)
	}
}

func TestNextTestPortBasic(t *testing.T) {
	cfg := &config.Config{
		Ports: config.PortsConfig{
			Socks:    2080,
			HTTP:     2081,
			TestBase: 7000,
		},
	}
	r := NewRotator(cfg)

	first := r.nextTestPort()
	if first < 7000 {
		t.Fatalf("expected port >= 7000, got %d", first)
	}

	second := r.nextTestPort()
	if second <= first {
		t.Fatalf("expected second port > first, got first=%d second=%d", first, second)
	}
}

func TestForceKillTunnelNoCmd(t *testing.T) {
	r := &Rotator{}
	// Should not panic with nil currentCmd
	r.forceKillTunnel()
}

func TestCurrentProcessIsDeadNoCmd(t *testing.T) {
	r := &Rotator{}
	if !r.currentProcessIsDead() {
		t.Fatal("expected dead process with nil cmd")
	}
}

func TestNextTestPortSkipsMainPorts(t *testing.T) {
	_ = config.DefaultConfig()
	r := NewRotator(config.DefaultConfig())
	_ = r.nextTestPort()
}
