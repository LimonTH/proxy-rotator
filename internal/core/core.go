package core

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"proxy-rotator/internal/checker"
	"proxy-rotator/internal/config"
	"proxy-rotator/internal/log"
	"proxy-rotator/internal/singbox"
	"proxy-rotator/internal/source"
)

type ProxyResult struct {
	Proxy    any
	Latency  time.Duration
	GeminiOK bool
}

type ProxyResults []ProxyResult

func (r ProxyResults) Len() int           { return len(r) }
func (r ProxyResults) Less(i, j int) bool { return r[i].Latency < r[j].Latency }
func (r ProxyResults) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }

type Rotator struct {
	cfg   *config.Config
	sbMgr *singbox.Manager
	chk   *checker.Checker
	fetch *source.Fetcher

	mu         sync.Mutex
	currentCmd *exec.Cmd
	activePool []ProxyResult
	isPoolFull bool

	isFilling  bool
	isScanning bool

	stopCh        chan struct{}
	stopOnce      sync.Once
	wg            sync.WaitGroup
	proxyFailedCh chan struct{}

	// Using atomic for thread-safe port distribution
	testPortCounter atomic.Int64

	// Flag: tunnel is currently starting (prevents false monitor signals)
	isStartingTunnel bool
}

func NewRotator(cfg *config.Config) *Rotator {
	return &Rotator{
		cfg:           cfg,
		sbMgr:         singbox.NewManager(cfg),
		chk:           checker.NewChecker(cfg),
		fetch:         source.NewFetcher(&cfg.Source),
		proxyFailedCh: make(chan struct{}, 100),
	}
}

func (r *Rotator) Run() {
	log.Info("Proxy Rotator started — SOCKS5 :%d / HTTP :%d",
		r.cfg.Ports.Socks, r.cfg.Ports.HTTP)
	log.Info("Pool size: %d | Max latency: %d ms | Workers: %d",
		r.cfg.Limits.ReserveLimit+1, r.cfg.Limits.MaxLatencyMs, r.cfg.Limits.MaxWorkers)

	r.stopCh = make(chan struct{})

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.monitor()
	}()

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.failHandler()
	}()

	r.findFirstProxy()

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.fillPool()
	}()

	<-r.stopCh
}

func (r *Rotator) Stop() {
	log.Info("Shutting down...")
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})

	r.mu.Lock()
	r.forceKillTunnel()
	r.mu.Unlock()

	r.wg.Wait()
	log.Info("Shutdown complete.")
}

// forceKillTunnel unconditionally kills the process. Must be called under r.mu.
func (r *Rotator) forceKillTunnel() {
	if r.currentCmd != nil && r.currentCmd.Process != nil {
		r.currentCmd.Process.Kill()
		r.currentCmd.Wait()
		r.currentCmd = nil
	}
}

// nextTestPort returns a unique test port using atomic for thread safety.
func (r *Rotator) nextTestPort() int {
	port := int(r.testPortCounter.Add(1)) + r.cfg.Ports.TestBase - 1
	// Protection against overflow on 32-bit systems
	if port < r.cfg.Ports.TestBase || port < 0 {
		r.testPortCounter.Store(int64(r.cfg.Ports.TestBase))
		port = r.cfg.Ports.TestBase
	}
	// Skip ports used by main inbounds
	for port == r.cfg.Ports.Socks || port == r.cfg.Ports.HTTP {
		port = int(r.testPortCounter.Add(1)) + r.cfg.Ports.TestBase - 1
	}
	return port
}

// startActiveTunnel starts the tunnel. Must NOT be called under r.mu!
func (r *Rotator) startActiveTunnel(proxy any) bool {
	log.Info("startActiveTunnel: starting sing-box for proxy")

	r.mu.Lock()
	r.isStartingTunnel = true
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.isStartingTunnel = false
		r.mu.Unlock()
	}()

	for _, port := range []int{r.cfg.Ports.Socks, r.cfg.Ports.HTTP} {
		killPortProcess(port)
	}

	log.Debug("Waiting for ports %d,%d to be free...", r.cfg.Ports.Socks, r.cfg.Ports.HTTP)
	if !r.waitPortFree(r.cfg.Ports.Socks, 5*time.Second) || !r.waitPortFree(r.cfg.Ports.HTTP, 5*time.Second) {
		log.Error("Ports still not free after 5s, giving up")
		return false
	}

	r.sbMgr.StartFinalTunnel(proxy, &r.currentCmd)
	if r.currentCmd == nil {
		log.Error("startActiveTunnel: sing-box process did not start")
		return false
	}

	log.Info("Waiting for port %d (timeout: 10s)...", r.cfg.Ports.Socks)
	if !r.waitForPort(r.cfg.Ports.Socks, 10*time.Second) {
		log.Error("Port %d not available after 10s", r.cfg.Ports.Socks)
		r.forceKillTunnel()
		return false
	}

	log.Info("Tunnel is LIVE on SOCKS5 :%d", r.cfg.Ports.Socks)
	return true
}

func (r *Rotator) waitPortFree(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-r.stopCh:
			return false
		default:
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		ln.Close()
		return true
	}
	return false
}

// killPortProcess kills the process listening on the given port.
func killPortProcess(port int) {
	portStr := strconv.Itoa(port)
	switch runtime.GOOS {
	case "windows":
		killPortProcessWindows(portStr)
	default:
		killPortProcessUnix(portStr)
	}
}

func killPortProcessUnix(portStr string) {
	if _, err := strconv.Atoi(portStr); err != nil {
		log.Warn("killPortProcessUnix: invalid port string %q", portStr)
		return
	}

	fuserPaths := []string{"/usr/bin/fuser", "/bin/fuser", "/usr/sbin/fuser"}
	for _, fp := range fuserPaths {
		if exec.Command(fp, "-k", portStr+"/tcp").Run() == nil {
			return
		}
	}

	lsofPaths := []string{"/usr/bin/lsof", "/bin/lsof", "/usr/sbin/lsof", "/opt/homebrew/bin/lsof"}
	for _, lp := range lsofPaths {
		out, err := exec.Command(lp, "-ti", fmt.Sprintf(":%s", portStr)).Output()
		if err != nil {
			continue
		}
		pids := strings.Fields(string(out))
		for _, pid := range pids {
			killByPID(pid)
		}
		if len(pids) > 0 {
			return
		}
	}

	out, err := exec.Command("ss", "-tlnp", fmt.Sprintf("sport = :%s", portStr)).Output()
	if err == nil {
		lines := strings.Split(string(out), "\n")
		for _, line := range lines {
			if strings.Contains(line, "users:((") {
				pidStart := strings.Index(line, "pid=")
				if pidStart >= 0 {
					pidEnd := strings.Index(line[pidStart:], ",")
					if pidEnd < 0 {
						pidEnd = strings.Index(line[pidStart:], ")")
					}
					if pidEnd > 0 {
						pid := line[pidStart+4 : pidStart+pidEnd]
						if _, err := strconv.Atoi(pid); err == nil {
							exec.Command("kill", "-9", pid).Run()
							return
						}
					}
				}
			}
		}
	}
}

func killByPID(pidStr string) {
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		log.Warn("killByPID: invalid PID %q", pidStr)
		return
	}
	exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
}

func killPortProcessWindows(portStr string) {
	cmd := exec.Command("cmd", "/c", fmt.Sprintf("netstat -ano | findstr :%s", portStr))
	out, err := cmd.Output()
	if err != nil {
		return
	}

	lines := strings.Split(string(out), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 5 {
			pid := fields[len(fields)-1]
			if pid != "0" {
				exec.Command("taskkill", "/F", "/PID", pid).Run()
			}
		}
	}
}

// findFirstProxy synchronously searches for the first working proxy with retry logic.
func (r *Rotator) findFirstProxy() {
	r.mu.Lock()
	if r.currentCmd != nil {
		r.mu.Unlock()
		log.Info("Tunnel already running, skipping initial scan")
		return
	}
	r.mu.Unlock()

	const maxRetries = 3
	const retryDelay = 5 * time.Second

	for retry := 0; retry < maxRetries; retry++ {
		select {
		case <-r.stopCh:
			return
		default:
		}

		log.Info("Fetching outbounds for initial proxy (attempt %d/%d)...", retry+1, maxRetries)

		outbounds, err := r.fetch.FetchOutbounds()
		if err != nil {
			log.Error("Failed to fetch outbounds: %v", err)
			if retry < maxRetries-1 {
				time.Sleep(retryDelay)
				continue
			}
			log.Error("Max retries reached, cannot find initial proxy")
			return
		}

		if len(outbounds) == 0 {
			log.Warn("No outbounds fetched, retrying...")
			time.Sleep(retryDelay)
			continue
		}

		// Shuffle
		for i := len(outbounds) - 1; i > 0; i-- {
			j := rand.Intn(i + 1)
			outbounds[i], outbounds[j] = outbounds[j], outbounds[i]
		}

		log.Info("Fetched %d outbounds, scanning for first working proxy...", len(outbounds))

		if r.scanForWorkingProxy(outbounds) {
			return
		}

		log.Warn("No working proxy found in attempt %d/%d, retrying...", retry+1, maxRetries)
		time.Sleep(retryDelay)
	}

	log.Error("Could not find any working proxy after %d attempts", maxRetries)
}

// scanForWorkingProxy scans outbounds and starts a tunnel on the first working proxy.
// Returns true if the tunnel was successfully started.
func (r *Rotator) scanForWorkingProxy(outbounds []any) bool {
	type proxyTestResult struct {
		proxy any
		res   *ProxyResult
	}
	results := make(chan proxyTestResult, 100)
	stopScan := make(chan struct{}, 1)

	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readerDone := make(chan struct{})
	go func() {
		defer func() {
			close(readerDone)
			close(stopScan)
		}()

		for {
			select {
			case res, ok := <-results:
				if !ok {
					return
				}

				r.mu.Lock()
				tunnelExists := r.currentCmd != nil
				r.mu.Unlock()
				if tunnelExists {
					r.mu.Lock()
					r.activePool = append(r.activePool, *res.res)
					r.mu.Unlock()
					return
				}

				log.Info("FOUND WORKING PROXY (latency: %d ms), STARTING TUNNEL NOW!", res.res.Latency.Milliseconds())
				tunnelOK := r.startActiveTunnel(res.proxy)
				if tunnelOK {
					r.mu.Lock()
					r.activePool = append(r.activePool, *res.res)
					r.mu.Unlock()
					log.Info("TUNNEL IS LIVE on SOCKS5 :%d — SCAN STOPPED", r.cfg.Ports.Socks)
					return
				}
				log.Warn("Proxy passed tests but tunnel failed, trying next...")

			case <-r.stopCh:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	sem := make(chan struct{}, r.cfg.Limits.MaxWorkers)

loop:
	for _, proxy := range outbounds {
		select {
		case <-stopScan:
			break loop
		case <-r.stopCh:
			break loop
		default:
		}

		port := r.nextTestPort()
		sem <- struct{}{}
		wg.Add(1)
		go func(p any, pport int) {
			defer func() { <-sem; wg.Done() }()
			select {
			case <-stopScan:
				return
			case <-r.stopCh:
				return
			default:
			}

			res := r.testSingle(p, pport)
			if res != nil {
				select {
				case results <- proxyTestResult{proxy: p, res: res}:
				case <-stopScan:
				case <-r.stopCh:
				case <-ctx.Done():
				}
			}
		}(proxy, port)
	}

	wg.Wait()
	close(results)
	<-readerDone

	r.mu.Lock()
	tunnelUp := r.currentCmd != nil
	r.mu.Unlock()
	return tunnelUp
}

func (r *Rotator) fillPool() {
	r.mu.Lock()
	if r.isPoolFull || r.isFilling {
		r.mu.Unlock()
		return
	}
	r.isFilling = true
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.isFilling = false
		r.mu.Unlock()
	}()

	for {
		select {
		case <-r.stopCh:
			return
		default:
		}

		r.mu.Lock()
		poolTarget := r.cfg.Limits.ReserveLimit + 1
		needed := poolTarget - len(r.activePool)
		if needed <= 0 {
			r.isPoolFull = true
			r.mu.Unlock()
			log.Info("Pool is full (%d proxies)", poolTarget)
			return
		}
		r.mu.Unlock()

		log.Info("Need %d more proxies for pool, scanning...", needed)

		outbounds, err := r.fetch.FetchOutbounds()
		if err != nil {
			log.Error("Fill pool fetch failed: %v", err)
			if r.currentProcessIsDead() {
				return
			}
			time.Sleep(5 * time.Second)
			continue
		}

		if len(outbounds) == 0 {
			log.Warn("No outbounds fetched, retrying...")
			time.Sleep(3 * time.Second)
			continue
		}

		newResults := r.testAll(outbounds)

		r.mu.Lock()
		r.mergeResults(newResults)
		poolTarget = r.cfg.Limits.ReserveLimit + 1
		needed = poolTarget - len(r.activePool)
		if needed <= 0 {
			r.isPoolFull = true
			r.mu.Unlock()
			log.Info("Pool is full (%d proxies)", poolTarget)
			return
		}

		if len(r.activePool) >= 1 {
			log.Info("Pool has %d/%d proxies, fills on failures", len(r.activePool), poolTarget)
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()

		time.Sleep(3 * time.Second)
	}
}

// currentProcessIsDead checks if the tunnel process is alive.
func (r *Rotator) currentProcessIsDead() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentCmd == nil || r.currentCmd.Process == nil
}

func (r *Rotator) mergeResults(results []ProxyResult) {
	for _, res := range results {
		exists := false
		for _, existing := range r.activePool {
			if proxiesEqual(existing.Proxy, res.Proxy) {
				exists = true
				break
			}
		}
		if !exists {
			r.activePool = append(r.activePool, res)
		}
	}
	sort.Sort(ProxyResults(r.activePool))
	maxPool := r.cfg.Limits.ReserveLimit + 1
	if len(r.activePool) > maxPool {
		r.activePool = r.activePool[:maxPool]
	}
}

func (r *Rotator) testAll(outbounds []any) []ProxyResult {
	var wg sync.WaitGroup
	sem := make(chan struct{}, r.cfg.Limits.MaxWorkers)
	resultsCh := make(chan ProxyResult, len(outbounds))

	for _, proxy := range outbounds {
		select {
		case <-r.stopCh:
			goto waitAndCollect
		default:
		}

		wg.Add(1)
		sem <- struct{}{}
		port := r.nextTestPort()
		go func(p any, pport int) {
			defer wg.Done()
			defer func() { <-sem }()
			select {
			case <-r.stopCh:
				return
			default:
			}
			res := r.testSingle(p, pport)
			if res != nil {
				resultsCh <- *res
			}
		}(proxy, port)
	}

waitAndCollect:
	wg.Wait()
	close(resultsCh)

	var results []ProxyResult
	for res := range resultsCh {
		results = append(results, res)
	}
	sort.Sort(ProxyResults(results))
	return results
}

func (r *Rotator) testSingle(proxy any, port int) *ProxyResult {
	select {
	case <-r.stopCh:
		return nil
	default:
	}

	cleanup, err := r.sbMgr.StartTestInstance(proxy, port)
	if err != nil {
		return nil
	}
	defer cleanup()

	done := make(chan bool, 1)
	go func() {
		ok := r.waitForPort(port, r.cfg.Intervals.ProxyTestTimeoutDuration)
		select {
		case done <- ok:
		case <-r.stopCh:
		}
	}()

	select {
	case ok := <-done:
		if !ok {
			return nil
		}
	case <-r.stopCh:
		return nil
	}

	client := r.sbMgr.NewHTTPClient(port)
	res := r.chk.TestProxy(client)
	if !res.Working {
		return nil
	}
	return &ProxyResult{Proxy: proxy, Latency: res.Latency, GeminiOK: res.GeminiOK}
}

func (r *Rotator) waitForPort(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-r.stopCh:
			return false
		default:
		}
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (r *Rotator) monitor() {
	ticker := time.NewTicker(r.cfg.Intervals.HealthCheckDuration)
	defer ticker.Stop()

	checkInProgress := false

	for {
		select {
		case <-ticker.C:
			if checkInProgress {
				log.Debug("Monitor: previous health check still in progress, skipping")
				continue
			}

			r.mu.Lock()
			cmd := r.currentCmd
			starting := r.isStartingTunnel
			r.mu.Unlock()

			if starting {
				log.Debug("Monitor: tunnel is starting, skipping check")
				continue
			}

			if cmd == nil {
				log.Warn("Monitor: no active tunnel, signalling proxy failed")
				r.signalProxyFailed()
				continue
			}

			checkInProgress = true

			r.mu.Lock()
			procAlive := r.currentCmd != nil && r.currentCmd.Process != nil
			r.mu.Unlock()
			if !procAlive {
				log.Warn("Monitor: sing-box process died, signalling proxy failed")
				checkInProgress = false
				r.signalProxyFailed()
				continue
			}

			// LEVEL 1: TCP ping to SOCKS5 port
			addr := fmt.Sprintf("127.0.0.1:%d", r.cfg.Ports.Socks)
			if !r.chk.RunMonitorHealthDirect(addr, 2*time.Second) {
				log.Warn("Monitor: TCP port %d not responding, proxy is dead", r.cfg.Ports.Socks)
				checkInProgress = false
				r.signalProxyFailed()
				continue
			}

			// LEVEL 2: HTTP health check through the proxy
			client := r.sbMgr.ActiveHTTPClient()
			latency, ok, reason := r.chk.RunMonitorHealth(client)
			if !ok {
				log.Debug("Monitor: HTTP health check failed (%s), but TCP port is alive — proxy is working, skipping", reason)
			} else {
				if latency.Milliseconds() > int64(r.cfg.Limits.MaxLatencyMs) {
					log.Warn("Monitor: proxy too slow (%d ms > %d ms limit), switching...",
						latency.Milliseconds(), r.cfg.Limits.MaxLatencyMs)
					checkInProgress = false
					r.signalProxyFailed()
					continue
				}
				log.Debug("Monitor: proxy OK (latency: %d ms)", latency.Milliseconds())
			}

			checkInProgress = false

			r.mu.Lock()
			needFill := !r.isPoolFull && !r.isFilling && len(r.activePool) < r.cfg.Limits.ReserveLimit
			r.mu.Unlock()
			if needFill {
				go r.fillPool()
			}

		case <-r.stopCh:
			return
		}
	}
}

func (r *Rotator) failHandler() {
	for {
		select {
		case <-r.proxyFailedCh:
			r.handleFail()
		case <-r.stopCh:
			return
		}
	}
}

// handleFail handles active proxy failure.
// Takes a pool snapshot under mutex, then executes expensive operations (startActiveTunnel) without it.
func (r *Rotator) handleFail() {
	r.mu.Lock()

	if len(r.activePool) == 0 {
		log.Warn("Pool empty, restarting full scan...")
		r.currentCmd = nil
		r.isPoolFull = false
		r.mu.Unlock()
		r.findFirstProxy()
		return
	}

	poolSnapshot := make([]ProxyResult, len(r.activePool))
	copy(poolSnapshot, r.activePool)

	if len(poolSnapshot) >= 2 {
		log.Warn("De-prioritizing failed proxy (latency: %d ms, gemini: %v), trying next from pool...",
			poolSnapshot[0].Latency.Milliseconds(), poolSnapshot[0].GeminiOK)
		failed := poolSnapshot[0]
		poolSnapshot = append(poolSnapshot[1:], failed)
	} else {
		log.Warn("Only one proxy in pool, will retry with it (latency: %d ms, gemini: %v)",
			poolSnapshot[0].Latency.Milliseconds(), poolSnapshot[0].GeminiOK)
	}

	r.mu.Unlock()

	for i := 0; i < len(poolSnapshot); i++ {
		best := poolSnapshot[i]

		select {
		case <-r.stopCh:
			return
		default:
		}

		log.Warn("Trying pool proxy (latency: %d ms, gemini: %v)...", best.Latency.Milliseconds(), best.GeminiOK)

		ok := r.startActiveTunnel(best.Proxy)
		if ok {
			log.Info("Pool proxy switched successfully")
			r.mu.Lock()
			deduped := []ProxyResult{best}
			for _, p := range poolSnapshot {
				if !proxiesEqual(p.Proxy, best.Proxy) {
					deduped = append(deduped, p)
				}
			}
			r.activePool = deduped
			r.mu.Unlock()

			go r.fillPool()
			return
		}

		log.Warn("Pool proxy failed to start, trying next...")
	}

	log.Warn("All proxies in pool failed, cleaning pool and rescanning...")
	r.mu.Lock()
	r.activePool = nil
	r.currentCmd = nil
	r.isPoolFull = false
	r.mu.Unlock()

	r.findFirstProxy()
}

func (r *Rotator) signalProxyFailed() {
	select {
	case r.proxyFailedCh <- struct{}{}:
	default:
	}
}

// proxiesEqual compares two proxies by normalized JSON.
func proxiesEqual(a, b any) bool {
	aBytes := normalizedJSON(a)
	bBytes := normalizedJSON(b)
	return string(aBytes) == string(bBytes)
}

// normalizedJSON returns JSON with sorted keys for deterministic comparison.
func normalizedJSON(v any) []byte {
	switch m := v.(type) {
	case map[string]any:
		return normalizedMapJSON(m)
	case []any:
		sorted := normalizedSliceJSON(m)
		b, _ := json.Marshal(sorted)
		return b
	default:
		b, _ := json.Marshal(v)
		return b
	}
}

// normalizedMapJSON recursively sorts map keys.
func normalizedMapJSON(m map[string]any) []byte {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sorted := make(map[string]any, len(m))
	for _, k := range keys {
		val := m[k]
		switch typed := val.(type) {
		case map[string]any:
			sorted[k] = json.RawMessage(normalizedMapJSON(typed))
		case []any:
			sorted[k] = normalizedSliceJSON(typed)
		default:
			sorted[k] = val
		}
	}

	b, _ := json.Marshal(sorted)
	return b
}

// normalizedSliceJSON recursively normalizes a slice.
func normalizedSliceJSON(s []any) []any {
	result := make([]any, len(s))
	for i, item := range s {
		switch typed := item.(type) {
		case map[string]any:
			result[i] = json.RawMessage(normalizedMapJSON(typed))
		case []any:
			result[i] = normalizedSliceJSON(typed)
		default:
			result[i] = item
		}
	}
	allStrings := true
	for _, item := range result {
		if _, ok := item.(string); !ok {
			allStrings = false
			break
		}
	}
	if allStrings && len(result) > 1 {
		strSlice := make([]string, len(result))
		for i, item := range result {
			strSlice[i] = item.(string)
		}
		sort.Strings(strSlice)
		for i, s := range strSlice {
			result[i] = s
		}
	}
	return result
}
