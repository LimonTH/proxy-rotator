package log

import (
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// Level represents log severity.
type Level int

const (
	DEBUG Level = iota
	INFO
	WARN
	ERROR
	FATAL
)

func (l Level) String() string {
	switch l {
	case DEBUG:
		return "DEBUG"
	case INFO:
		return "INFO"
	case WARN:
		return "WARN"
	case ERROR:
		return "ERROR"
	case FATAL:
		return "FATAL"
	default:
		return "UNKNOWN"
	}
}

// Logger provides structured logging with levels and optional file output.
type Logger struct {
	mu      sync.Mutex
	level   Level
	writers []io.Writer
	tag     string
}

var defaultLogger = New(INFO, "[proxy-rotator]", os.Stderr)

// New creates a new Logger with the given level, tag, and output destinations.
func New(level Level, tag string, writers ...io.Writer) *Logger {
	return &Logger{
		level:   level,
		tag:     tag,
		writers: writers,
	}
}

// Setup flags for systemd compatibility (stderr + optional file).
func Setup(level string, logFile string) {
	var l Level
	switch strings.ToUpper(level) {
	case "DEBUG":
		l = DEBUG
	case "INFO":
		l = INFO
	case "WARN":
		l = WARN
	case "ERROR":
		l = ERROR
	default:
		l = INFO
		Warn("Unknown log level %q, defaulting to INFO", level)
	}

	writers := []io.Writer{os.Stderr} // systemd captures stderr
	if logFile != "" {
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err == nil {
			writers = append(writers, f)
		} else {
			Warn("Failed to open log file %s: %v", logFile, err)
		}
	}

	defaultLogger = New(l, "[proxy-rotator]", writers...)
}

func logf(level Level, format string, args ...interface{}) {
	defaultLogger.mu.Lock()
	defer defaultLogger.mu.Unlock()

	if level < defaultLogger.level {
		return
	}

	now := time.Now().Format(time.RFC3339)
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("%s %s %s %s\n", now, defaultLogger.tag, level.String(), msg)

	for _, w := range defaultLogger.writers {
		fmt.Fprint(w, line)
	}
}

// maxLogFileSize is the maximum size of a log file before rotation (10MB)
const maxLogFileSize = 10 * 1024 * 1024
const maxLogBackups = 3

// rotationMu protects log file rotation from concurrent access
var rotationMu sync.Mutex

// CheckLogRotation is called periodically to rotate log files.
// It is safe for concurrent use.
func CheckLogRotation() {
	rotationMu.Lock()
	defer rotationMu.Unlock()

	defaultLogger.mu.Lock()
	writers := make([]io.Writer, len(defaultLogger.writers))
	copy(writers, defaultLogger.writers)
	defaultLogger.mu.Unlock()

	for _, w := range writers {
		f, ok := w.(*os.File)
		if !ok || f == os.Stderr || f == os.Stdout {
			continue
		}
		rotateFile(f)
	}
}

// rotateFile checks the file size and rotates if needed.
// Must be called under rotationMu.
func rotateFile(f *os.File) {
	stat, err := f.Stat()
	if err != nil {
		return
	}
	if stat.Size() < maxLogFileSize {
		return
	}

	name := f.Name()
	f.Close()

	// Shift existing backups
	for i := maxLogBackups - 1; i >= 1; i-- {
		oldName := fmt.Sprintf("%s.%d", name, i)
		newName := fmt.Sprintf("%s.%d", name, i+1)
		os.Rename(oldName, newName)
	}
	os.Rename(name, name+".1")

	newFile, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}

	// Replace the writer under the logger's mutex
	defaultLogger.mu.Lock()
	for i, w := range defaultLogger.writers {
		if w == f {
			defaultLogger.writers[i] = newFile
			break
		}
	}
	defaultLogger.mu.Unlock()
}

func Debug(format string, args ...interface{}) { logf(DEBUG, format, args...) }
func Info(format string, args ...interface{})  { logf(INFO, format, args...) }
func Warn(format string, args ...interface{})  { logf(WARN, format, args...) }
func Error(format string, args ...interface{}) { logf(ERROR, format, args...) }

// Fatal logs and exits.
func Fatal(format string, args ...interface{}) {
	logf(FATAL, format, args...)
	os.Exit(1)
}

// SetOutput overrides the default writers (for testing).
func SetOutput(writers ...io.Writer) {
	defaultLogger.mu.Lock()
	defer defaultLogger.mu.Unlock()
	defaultLogger.writers = writers
}

// SuppressGoLog redirects the standard go log package to debug level
func SuppressGoLog() {
	log.SetOutput(goLogWriter{}) // nop
}

type goLogWriter struct{}

func (g goLogWriter) Write(p []byte) (int, error) {
	logf(DEBUG, "%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// LogWriter is an io.Writer that writes log lines through the default logger.
type LogWriter struct {
	tag   string
	level Level
	buf   []byte
}

// NewLogWriter creates a new io.Writer that logs each line at the specified level with a tag prefix.
// Useful for capturing subprocess output.
func NewLogWriter(tag string, levelStr string) *LogWriter {
	var l Level
	switch strings.ToUpper(levelStr) {
	case "DEBUG":
		l = DEBUG
	case "INFO":
		l = INFO
	case "WARN":
		l = WARN
	case "ERROR":
		l = ERROR
	default:
		l = DEBUG
	}
	return &LogWriter{
		tag:   tag,
		level: l,
		buf:   make([]byte, 0, 4096),
	}
}

func (w *LogWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)

	for {
		idx := bytesIndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := string(w.buf[:idx])
		w.buf = w.buf[idx+1:]
		logf(w.level, "[%s] %s", w.tag, line)
	}

	return len(p), nil
}

// bytesIndexByte is a simple bytes.IndexByte replacement to avoid importing bytes.
func bytesIndexByte(s []byte, c byte) int {
	for i, b := range s {
		if b == c {
			return i
		}
	}
	return -1
}
