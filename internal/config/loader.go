package config

import (
	"fmt"
	"os"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the top-level configuration for proxy-rotator.
type Config struct {
	Source    SourceConfig    `toml:"source"`
	Ports     PortsConfig     `toml:"ports"`
	Limits    LimitsConfig    `toml:"limits"`
	Intervals IntervalsConfig `toml:"intervals"`
	Checks    ChecksConfig    `toml:"checks"`
}

// SourceConfig holds the proxy source and sing-box binary configuration.
// If SingBoxBinary is not set or "sing-box", the binary will be auto-downloaded
// if not found in PATH or alongside the executable.
type SourceConfig struct {
	URL           string `toml:"url"`
	SingBoxBinary string `toml:"sing_box_binary"`
}

type PortsConfig struct {
	Socks    int `toml:"socks"`
	HTTP     int `toml:"http"`
	TestBase int `toml:"test_base"`
}

type LimitsConfig struct {
	MaxWorkers   int `toml:"max_workers"`
	MaxLatencyMs int `toml:"max_latency_ms"`
	ReserveLimit int `toml:"reserve_limit"`
}

type IntervalsConfig struct {
	HealthCheck      string `toml:"health_check"`
	ProxyTestTimeout string `toml:"proxy_test_timeout"`
	HTTPTimeout      string `toml:"http_timeout"`

	// Parsed durations (populated after loading)
	HealthCheckDuration      time.Duration
	ProxyTestTimeoutDuration time.Duration
	HTTPTimeoutDuration      time.Duration
}

type ChecksConfig struct {
	MinBodySize int          `toml:"min_body_size"`
	CheckGemini bool         `toml:"check_gemini"`
	GeminiURL   string       `toml:"gemini_url"`
	URLs        []CheckEntry `toml:"urls"`
}

type CheckEntry struct {
	URL     string `toml:"url"`
	Keyword string `toml:"keyword"`
}

// DefaultConfig returns a configuration with sensbile defaults.
func DefaultConfig() *Config {
	return &Config{
		Source: SourceConfig{
			URL:           "https://gitverse.ru/api/repos/LimonTH/configs_SIS/raw/branch/master/global_singbox.json",
			SingBoxBinary: "sing-box",
		},
		Ports: PortsConfig{
			Socks:    2080,
			HTTP:     2081,
			TestBase: 7000,
		},
		Limits: LimitsConfig{
			MaxWorkers:   15,
			MaxLatencyMs: 150,
			ReserveLimit: 10,
		},
		Intervals: IntervalsConfig{
			HealthCheck:      "15s",
			ProxyTestTimeout: "20s",
			HTTPTimeout:      "10s",
		},
		Checks: ChecksConfig{
			MinBodySize: 500,
			CheckGemini: true,
			GeminiURL:   "https://gemini.google.com/?hl=en",
			URLs: []CheckEntry{
				{URL: "https://www.google.com", Keyword: "google"},
				{URL: "https://www.google.com/search?q=test", Keyword: "test"},
				{URL: "https://www.cloudflare.com", Keyword: "cloudflare"},
			},
		},
	}
}

// Load reads configuration from a TOML file, merging with defaults.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	_, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // no config file, use defaults
		}
		return nil, fmt.Errorf("stat config file: %w", err)
	}

	md, err := toml.DecodeFile(path, cfg)
	if err != nil {
		return nil, fmt.Errorf("decode config file: %w", err)
	}
	if len(md.Undecoded()) > 0 {
		fmt.Fprintf(os.Stderr, "⚠️  WARNING: unknown config keys: %v\n", md.Undecoded())
	}

	// Parse duration strings
	pairs := []struct {
		raw  string
		dst  *time.Duration
		name string
	}{
		{cfg.Intervals.HealthCheck, &cfg.Intervals.HealthCheckDuration, "intervals.health_check"},
		{cfg.Intervals.ProxyTestTimeout, &cfg.Intervals.ProxyTestTimeoutDuration, "intervals.proxy_test_timeout"},
		{cfg.Intervals.HTTPTimeout, &cfg.Intervals.HTTPTimeoutDuration, "intervals.http_timeout"},
	}
	for _, p := range pairs {
		du, err := time.ParseDuration(p.raw)
		if err != nil {
			return nil, fmt.Errorf("invalid duration %q for %s: %w", p.raw, p.name, err)
		}
		*p.dst = du
	}

	return cfg, nil
}
