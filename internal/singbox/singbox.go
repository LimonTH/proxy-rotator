package singbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"proxy-rotator/internal/config"
	"proxy-rotator/internal/download"
	"proxy-rotator/internal/log"
)

// Manager wraps sing-box process management and proxy testing.
type Manager struct {
	config     *config.Config
	binaryPath string
}

// NewManager creates a new sing-box manager.
// It automatically ensures the sing-box binary is available (downloads if needed).
func NewManager(cfg *config.Config) *Manager {
	m := &Manager{config: cfg}

	binPath := cfg.Source.SingBoxBinary
	resolvedPath, err := download.EnsureBinary(binPath)
	if err == nil {
		m.binaryPath = resolvedPath
		log.Debug("Using sing-box binary: %s", m.binaryPath)
		return m
	}

	log.Warn("Failed to ensure sing-box binary: %v (will try to find in PATH)", err)

	// Try to find sing-box in PATH
	if lp, lookErr := exec.LookPath("sing-box"); lookErr == nil {
		m.binaryPath = lp
		log.Debug("Found sing-box in PATH: %s", m.binaryPath)
		return m
	}

	// Try relative path (CWD or alongside the executable)
	if _, statErr := os.Stat("sing-box"); statErr == nil {
		absPath, _ := filepath.Abs("sing-box")
		m.binaryPath = absPath
		log.Debug("Found sing-box in current directory: %s", m.binaryPath)
		return m
	}

	// Try alongside the executable
	execPath, execErr := os.Executable()
	if execErr == nil {
		sidePath := filepath.Join(filepath.Dir(execPath), "sing-box")
		if _, statErr := os.Stat(sidePath); statErr == nil {
			m.binaryPath = sidePath
			log.Debug("Found sing-box alongside executable: %s", m.binaryPath)
			return m
		}
	}

	// Last resort: keep the configured name and hope it's in PATH at runtime
	log.Warn("sing-box not found anywhere, will rely on PATH: %q", binPath)
	m.binaryPath = binPath
	return m
}

// IsPortOpen checks if a TCP port is available on localhost.
func (m *Manager) IsPortOpen(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// runSingBox запускает sing-box, захватывает его stdout/stderr и выводит через наш логгер.
func (m *Manager) runSingBox(args []string, timeout time.Duration) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer, func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	cmd := exec.CommandContext(ctx, m.binaryPath, args...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, nil, nil, fmt.Errorf("start sing-box: %w", err)
	}

	cleanup := func() {
		killProcess(cmd)
		cancel()
	}

	return cmd, &stdout, &stderr, cleanup, nil
}

// logSingBoxOutput выводит захваченный stdout/stderr от sing-box в наш логгер.
func logSingBoxOutput(tag string, stdout, stderr *bytes.Buffer) {
	if stdout.Len() > 0 {
		lines := strings.TrimRight(stdout.String(), "\n")
		for _, line := range strings.Split(lines, "\n") {
			log.Debug("[sing-box %s stdout] %s", tag, line)
		}
	}
	if stderr.Len() > 0 {
		lines := strings.TrimRight(stderr.String(), "\n")
		for _, line := range strings.Split(lines, "\n") {
			log.Debug("[sing-box %s stderr] %s", tag, line)
		}
	}
}

// cleanupOldTestFiles removes stale test_*.json files left from previous runs.
func cleanupOldTestFiles() {
	entries, err := os.ReadDir(".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".json") {
			if err := os.Remove(name); err == nil {
				log.Debug("Cleaned up stale test file: %s", name)
			}
		}
	}
}

// StartTestInstance launches a sing-box instance with the given proxy on a temporary port.
func (m *Manager) StartTestInstance(proxy interface{}, port int) (func(), error) {
	if !m.IsPortOpen(port) {
		return nil, fmt.Errorf("port %d is not available", port)
	}

	// Clean up stale test files before creating a new one
	cleanupOldTestFiles()

	tmpFile := fmt.Sprintf("test_%d.json", port)
	testConfig := buildConfig(proxy, port, port)
	testConfig["log"] = map[string]interface{}{"level": "error"}

	data, err := json.Marshal(testConfig)
	if err != nil {
		return nil, fmt.Errorf("marshal test config: %w", err)
	}
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		return nil, fmt.Errorf("write test config: %w", err)
	}

	log.Debug("Starting test sing-box on port %d (config: %s)", port, tmpFile)
	log.Debug("Test config outbound: %s", string(data))

	_, stdout, stderr, cleanup, err := m.runSingBox(
		[]string{"run", "-c", tmpFile},
		m.config.Intervals.ProxyTestTimeoutDuration,
	)
	if err != nil {
		os.Remove(tmpFile)
		return nil, fmt.Errorf("start sing-box test instance: %w", err)
	}

	origCleanup := cleanup
	cleanup = func() {
		origCleanup()
		os.Remove(tmpFile)
		logSingBoxOutput(fmt.Sprintf("test-%d", port), stdout, stderr)
	}

	return cleanup, nil
}

// buildConfig creates a complete sing-box configuration with safe defaults.
func buildConfig(proxy interface{}, socksPort, httpPort int) map[string]interface{} {
	inbounds := []map[string]interface{}{
		{
			"type":        "socks",
			"tag":         fmt.Sprintf("in-socks-%d", socksPort),
			"listen":      "127.0.0.1",
			"listen_port": socksPort,
		},
	}

	// Если httpPort отличается — добавляем HTTP inbound
	if httpPort != socksPort {
		inbounds = append(inbounds, map[string]interface{}{
			"type":        "http",
			"tag":         fmt.Sprintf("in-http-%d", httpPort),
			"listen":      "127.0.0.1",
			"listen_port": httpPort,
		})
	}

	return map[string]interface{}{
		"inbounds": inbounds,
		"outbounds": []interface{}{
			proxy,
			map[string]interface{}{"type": "direct", "tag": "direct"},
		},
		// Явное отключение DNS и Route, чтобы sing-box не искал geoip.db и geosite.db
		"dns":   nil,
		"route": nil,
	}
}

// StartFinalTunnel starts the persistent sing-box tunnel with the given proxy.
// Конфиг-файл создаётся в CWD с абсолютным путём, чтобы sing-box гарантированно
// нашёл его, независимо от PrivateTmp в systemd или расположения бинарника.
func (m *Manager) StartFinalTunnel(proxy interface{}, currentCmd **exec.Cmd) {
	if *currentCmd != nil {
		m.cleanupProcess(*currentCmd)
		*currentCmd = nil
	}

	configData := buildConfig(proxy, m.config.Ports.Socks, m.config.Ports.HTTP)
	configData["log"] = map[string]interface{}{"level": "debug"}

	data, err := json.MarshalIndent(configData, "", "  ")
	if err != nil {
		log.Error("Failed to marshal tunnel config: %v", err)
		return
	}
	log.Debug("Final tunnel config:\n%s", string(data))

	// Получаем CWD и строим абсолютный путь для конфига
	cwd, err := os.Getwd()
	if err != nil {
		log.Error("Cannot get CWD: %v", err)
		return
	}
	configPath := filepath.Join(cwd, "final_config.json")
	log.Debug("Writing tunnel config to: %s", configPath)

	if err := os.WriteFile(configPath, data, 0600); err != nil {
		log.Error("Failed to write config file %s: %v", configPath, err)
		return
	}

	// Проверяем, что файл реально существует перед стартом sing-box
	if _, statErr := os.Stat(configPath); statErr != nil {
		log.Error("Config file %s does not exist after write: %v", configPath, statErr)
		return
	}

	log.Info("Starting final sing-box tunnel on SOCKS5 :%d / HTTP :%d",
		m.config.Ports.Socks, m.config.Ports.HTTP)

	log.Debug("Executing: %s -D %s run -c final_config.json", m.binaryPath, cwd)
	// Используем -D для явного указания рабочей директории sing-box,
	// и -c с именем файла (не путём), чтобы sing-box сам нашёл его в своей рабочей директории.
	// Это гарантирует, что sing-box не потеряет файл при перечитывании конфига.
	cmd := exec.Command(m.binaryPath, "-D", cwd, "run", "-c", "final_config.json")
	cmd.Dir = cwd

	// Захватываем stdout/stderr в буферы и одновременно пишем в наш логгер
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = io.MultiWriter(&stdoutBuf, log.NewLogWriter("sing-box", "info"))
	cmd.Stderr = io.MultiWriter(&stderrBuf, log.NewLogWriter("sing-box", "error"))

	if err := cmd.Start(); err != nil {
		log.Error("Failed to start sing-box tunnel: %v (binary: %s)", err, m.binaryPath)
		os.Remove(configPath)
		return
	}

	log.Debug("Sing-box tunnel process started, PID: %d", cmd.Process.Pid)

	// В фоне ждём завершения и логируем вывод
	go func() {
		waitErr := cmd.Wait()
		log.Info("Sing-box tunnel process (PID %d) exited", cmd.Process.Pid)
		if waitErr != nil {
			log.Warn("  exit error: %v", waitErr)
		}
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			log.Warn("  exit code: %d", exitErr.ExitCode())
		}
		if stdoutBuf.Len() > 0 {
			log.Debug("[sing-box tunnel stdout after exit]\n%s", stdoutBuf.String())
		}
		if stderrBuf.Len() > 0 {
			log.Debug("[sing-box tunnel stderr after exit]\n%s", stderrBuf.String())
		}
	}()

	*currentCmd = cmd
	log.Info("Tunnel started on SOCKS5 127.0.0.1:%d / HTTP 127.0.0.1:%d (PID %d)",
		m.config.Ports.Socks, m.config.Ports.HTTP, cmd.Process.Pid)
}

// NewHTTPClient creates a new HTTP client that routes through a SOCKS5 proxy.
func (m *Manager) NewHTTPClient(socksPort int) *http.Client {
	proxyURL, _ := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", socksPort))
	return &http.Client{
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			DisableKeepAlives: true,
		},
		Timeout: m.config.Intervals.HTTPTimeoutDuration,
	}
}

// ActiveHTTPClient creates a client for the active tunnel.
func (m *Manager) ActiveHTTPClient() *http.Client {
	return m.NewHTTPClient(m.config.Ports.Socks)
}

func (m *Manager) cleanupProcess(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		killProcess(cmd)
	}
}

// killProcess terminates a process gracefully (SIGTERM on Unix, Kill on Windows).
// Безопасен для многократного вызова — использует sync.Once внутри.
func killProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}

	if runtime.GOOS == "windows" {
		cmd.Process.Kill()
		cmd.Wait()
		return
	}

	cmd.Process.Signal(syscall.SIGTERM)

	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cmd.Process.Kill()
		cmd.Wait()
	}
}
