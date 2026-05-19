package checker

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"proxy-rotator/internal/config"
	"proxy-rotator/internal/log"
)

// Result represents a proxy validation result.
type Result struct {
	Working  bool
	Latency  time.Duration
	GeminiOK bool
}

// Checker validates proxies by testing connectivity and latency.
type Checker struct {
	config *config.Config
}

// NewChecker creates a new Checker.
func NewChecker(cfg *config.Config) *Checker {
	return &Checker{config: cfg}
}

// TestProxy runs the validation suite.
func (c *Checker) TestProxy(client *http.Client) Result {
	cfLatency := c.checkCloudflare(client)

	connResult := c.checkConnectivity(client)
	if !connResult.Working {
		return Result{Working: false}
	}

	geminiOK := true
	if c.config.Checks.CheckGemini {
		geminiOK = c.checkGemini(client)
		if !geminiOK {
			log.Debug("  ✗ Gemini check failed — proxy rejected")
			return Result{Working: false}
		}
	}

	var final time.Duration
	if cfLatency > connResult.Latency {
		final = cfLatency
	} else {
		final = connResult.Latency
	}

	if final.Milliseconds() > int64(c.config.Limits.MaxLatencyMs) {
		log.Debug("  ✗ Final latency %d ms > %d ms limit",
			final.Milliseconds(), c.config.Limits.MaxLatencyMs)
		return Result{Working: false}
	}

	log.Debug("  ✓ Proxy OK (%d ms, Gemini ✓)", final.Milliseconds())
	return Result{Working: true, Latency: final, GeminiOK: true}
}

func (c *Checker) checkCloudflare(client *http.Client) time.Duration {
	start := time.Now()
	resp, err := client.Get("https://cp.cloudflare.com/generate_204")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 204 {
		return 0
	}
	return time.Since(start)
}

func (c *Checker) checkConnectivity(client *http.Client) Result {
	var totalLatency time.Duration
	var successes int

	for _, entry := range c.config.Checks.URLs {
		start := time.Now()
		resp, err := client.Get(entry.URL)
		if err != nil {
			continue
		}

		latency := time.Since(start)

		if resp.StatusCode > 399 {
			resp.Body.Close()
			continue
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			continue
		}

		if len(body) < c.config.Checks.MinBodySize {
			continue
		}

		if !strings.Contains(strings.ToLower(string(body)), entry.Keyword) {
			continue
		}

		totalLatency += latency
		successes++
	}

	if successes == 0 {
		return Result{Working: false, Latency: 0}
	}

	avgLatency := totalLatency / time.Duration(successes)

	if avgLatency.Milliseconds() > int64(c.config.Limits.MaxLatencyMs) {
		return Result{Working: false}
	}

	return Result{Working: true, Latency: avgLatency}
}

func (c *Checker) checkGemini(client *http.Client) bool {
	resp, err := client.Get(c.config.Checks.GeminiURL)
	if err != nil {
		log.Debug("    Gemini request failed: %v", err)
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode > 399 {
		log.Debug("    Gemini returned status %d", resp.StatusCode)
		return false
	}

	body, _ := io.ReadAll(resp.Body)
	bodyStr := string(body)

	blockedKeywords := []string{
		"isn\u2019t currently supported",
		"isn't currently supported",
		"not currently supported in your country",
		"currently unavailable in your country",
		"not available in your country",
		"Supercharge your creativity",
		"Gemini is not available",
	}
	for _, kw := range blockedKeywords {
		if strings.Contains(bodyStr, kw) {
			log.Debug("    Gemini blocked: found %q in response", kw)
			return false
		}
	}

	okKeywords := []string{"Google AI", "chat", "textarea", "send"}
	foundOk := false
	for _, kw := range okKeywords {
		if strings.Contains(bodyStr, kw) {
			foundOk = true
			break
		}
	}

	if !foundOk {
		log.Debug("    Gemini response doesn't look like real Gemini page (len=%d, starts with: %s)",
			len(bodyStr), truncateString(bodyStr, 100))
		return false
	}

	return true
}

// truncateString returns a prefix of s with at most maxLen characters.
func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// RunMonitorHealth performs a lightweight health check on the active proxy.
func (c *Checker) RunMonitorHealth(client *http.Client) (time.Duration, bool, string) {
	start := time.Now()
	resp, err := client.Get("https://cp.cloudflare.com/generate_204")
	if err != nil {
		return 0, false, fmt.Sprintf("request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		return 0, false, fmt.Sprintf("status %d", resp.StatusCode)
	}
	latency := time.Since(start)
	return latency, true, ""
}

// RunMonitorHealthDirect checks port health without depending on external resource latency.
func (c *Checker) RunMonitorHealthDirect(address string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", address, timeout)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}
