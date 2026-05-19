package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"proxy-rotator/internal/config"
	"proxy-rotator/internal/core"
	"proxy-rotator/internal/log"
)

func main() {
	var (
		configPath  = flag.String("config", "config.toml", "Path to configuration file")
		logLevel    = flag.String("log-level", "INFO", "Log level: DEBUG, INFO, WARN, ERROR")
		logFile     = flag.String("log-file", "", "Log file path (empty = stderr only)")
		showVersion = flag.Bool("version", false, "Show version and exit")
	)
	flag.Parse()

	if *showVersion {
		printVersion()
		return
	}

	// Setup logging (writes to stderr for systemd compatibility)
	log.Setup(*logLevel, *logFile)
	log.SuppressGoLog()

	// Load configuration
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatal("Failed to load config: %v", err)
	}

	log.Info("Starting proxy-rotator v%s", version)

	// Single-instance lock using PID file
	lockPath := filepath.Join(os.TempDir(), "proxy-rotator.lock")
	if err := acquireLock(lockPath); err != nil {
		log.Fatal("Another instance is already running (lock file: %s): %v", lockPath, err)
	}
	defer os.Remove(lockPath)

	// Create and start the rotator
	rotator := core.NewRotator(cfg)

	// Handle graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go func() {
		sig := <-sigCh
		log.Info("Received signal: %v", sig)
		signal.Stop(sigCh) // Prevent duplicate signals
		rotator.Stop()
		cleanupTempFiles()
		os.Exit(0)
	}()

	// Blocking run (returns when rotator.Stop() closes stopCh)
	rotator.Run()

	// If Run() returned on its own (not via signal) — clean up and exit
	cleanupTempFiles()
	log.Info("Exiting")
}

var (
	version = "1.0.0"
	commit  = "unknown"
)

func printVersion() {
	log.Info("proxy-rotator v%s (commit: %s)", version, commit)
}

// acquireLock creates a PID lock file.
// If the lock file exists and the process listed in it is still alive, returns an error.
// If the process is dead, the lock file is overwritten.
func acquireLock(lockPath string) error {
	// Try to create the lock file exclusively
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err == nil {
		// Lock acquired successfully
		fmt.Fprintf(lockFile, "%d\n", os.Getpid())
		lockFile.Close()
		return nil
	}

	if !os.IsExist(err) {
		return fmt.Errorf("create lock file: %w", err)
	}

	// Lock file exists — check if the process is still alive
	data, readErr := os.ReadFile(lockPath)
	if readErr == nil {
		pidStr := strings.TrimSpace(string(data))
		if pidStr != "" {
			pid, pidErr := strconv.Atoi(pidStr)
			if pidErr == nil && processExists(pid) {
				return fmt.Errorf("process %d is still running", pid)
			}
			if pidErr == nil {
				log.Warn("Removing stale lock file (process %d is dead)", pid)
			}
		}
	}

	// Remove stale lock and create new one
	os.Remove(lockPath)
	lockFile, err = os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("recreate lock file: %w", err)
	}
	fmt.Fprintf(lockFile, "%d\n", os.Getpid())
	lockFile.Close()
	return nil
}

// processExists checks if a process with the given PID is running.
// Cross-platform: uses /proc on Linux, os.FindProcess on others (Windows, macOS).
func processExists(pid int) bool {
	if runtime.GOOS == "windows" {
		// On Windows, os.FindProcess always returns a valid object even if process is dead.
		// The only reliable way is to try to open the process. We use a best-effort approach:
		// if FindProcess succeeds and the process handle can be used, assume it exists.
		proc, err := os.FindProcess(pid)
		if err != nil {
			return false
		}
		proc.Release()
		return true
	}

	// Linux/macOS: check /proc filesystem
	_, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	return err == nil
}

// cleanupTempFiles removes temporary files from previous runs:
// test_*.json from the working directory.
// final_config.json is NOT removed — it may be in use by a running sing-box process.
// It limits itself to CWD to avoid accidentally deleting foreign files.
func cleanupTempFiles() {
	cwd, err := os.Getwd()
	if err != nil {
		log.Warn("Cannot get CWD for cleanup: %v", err)
		return
	}

	// Check that CWD is a reasonable directory (not root, not system directory, etc.)
	// Windows system roots: C:\, D:\, etc.  Linux: /, /tmp, /var/tmp
	if isDangerousCleanupDir(cwd) {
		log.Warn("Skipping cleanup in dangerous directory: %s", cwd)
		return
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".json") {
			log.Debug("Cleaned up temp file: %s", name)
			os.Remove(name)
		}
	}
}

// isDangerousCleanupDir checks if a directory is too dangerous to clean up temp files from.
func isDangerousCleanupDir(dir string) bool {
	// Linux dangerous directories
	if dir == "/" || dir == "/tmp" || dir == "/var/tmp" {
		return true
	}

	// Windows dangerous directories — system roots and temp
	if runtime.GOOS == "windows" {
		// C:\ D:\ etc.
		if len(dir) >= 2 && dir[1] == ':' && (dir[2] == '/' || dir[2] == '\\') {
			// Just a drive root like C:\
			if len(dir) == 3 {
				return true
			}
		}
		// Windows temp directories
		winTemp := []string{`C:\Windows\Temp`, `C:\Windows`, `C:\`}
		for _, d := range winTemp {
			if strings.EqualFold(dir, d) {
				return true
			}
		}
	}

	return false
}
