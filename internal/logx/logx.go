// Package logx is a tiny JSON-lines logger with size-capped rotation and
// secret redaction. It is safe for concurrent processes: writes are single
// appends and rotation is best-effort.
package logx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/robbydf/claude-hookbell/internal/fsutil"
)

// MaxSize is the size at which the log is rotated to <path>.1.
const MaxSize = 1 << 20

// Logger writes JSON lines to a file. The zero value and a nil *Logger
// discard everything.
type Logger struct {
	path  string
	debug bool
	mu    sync.Mutex
}

// DefaultPath returns os.UserCacheDir()/hookbell/hookbell.log, or "" when
// there is no per-user cache directory (the shared temporary directory is
// never used; a Logger with no path discards everything).
func DefaultPath() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return ""
	}
	return filepath.Join(base, "hookbell", "hookbell.log")
}

// New returns a Logger writing to path ("" selects DefaultPath). Debug lines
// are dropped unless debug is true.
func New(path string, debug bool) *Logger {
	if path == "" {
		path = DefaultPath()
	}
	return &Logger{path: path, debug: debug}
}

// Error logs at error level. kv are alternating keys and values.
func (l *Logger) Error(msg string, kv ...any) { l.log("error", msg, kv) }

// Info logs at info level.
func (l *Logger) Info(msg string, kv ...any) { l.log("info", msg, kv) }

// Debug logs at debug level (only when enabled).
func (l *Logger) Debug(msg string, kv ...any) {
	if l != nil && l.debug {
		l.log("debug", msg, kv)
	}
}

func (l *Logger) log(level, msg string, kv []any) {
	if l == nil || l.path == "" {
		return
	}
	rec := map[string]any{
		"time":  time.Now().UTC().Format(time.RFC3339Nano),
		"level": level,
		"msg":   Redact(msg),
	}
	for i := 0; i < len(kv); i += 2 {
		key := fmt.Sprint(kv[i])
		var val any = "(missing)"
		if i+1 < len(kv) {
			val = kv[i+1]
		}
		switch v := val.(type) {
		case error:
			val = Redact(v.Error())
		case string:
			val = Redact(v)
		case fmt.Stringer:
			val = Redact(v.String())
		}
		rec[key] = val
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	dir := filepath.Dir(l.path)
	// MkdirAll with 0700 only affects directories it creates; an existing
	// directory keeps its mode, so nothing is loosened.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	if def := DefaultPath(); def != "" && dir == filepath.Dir(def) {
		// Our own cache directory: it must be a private real directory.
		if err := tightenDir(dir); err != nil {
			return
		}
	}
	l.rotate()
	f, err := openLog(l.path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write(line)
}

// rotate moves an oversized log to <path>.1, replacing any older backup.
// Another process may race us; losing a few lines is acceptable.
//
// Rotation is refused when the log or its backup exists and is not a regular
// file (a symlink, for instance): the log then simply keeps growing and
// appends continue (a symlinked log itself is refused by openLog, so nothing
// is written through it). Nothing is ever removed or renamed over a link.
func (l *Logger) rotate() {
	st, err := os.Lstat(l.path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < MaxSize {
		return
	}
	if bk, err := os.Lstat(l.path + ".1"); err == nil && !bk.Mode().IsRegular() {
		return
	}
	_ = os.Remove(l.path + ".1") // Windows cannot rename over an existing file
	_ = fsutil.Rename(l.path, l.path+".1")
}

var tokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`xox[a-z]-[A-Za-z0-9-]+`),
	regexp.MustCompile(`xapp-[A-Za-z0-9-]+`),
	regexp.MustCompile(`(?:wss?|https?)://[^\s"']*ticket=[^\s"'&]*`),
	regexp.MustCompile(`hooks\.slack\.com/services/[A-Za-z0-9/_-]+`),
	regexp.MustCompile(`bot\d+:[A-Za-z0-9_-]+`),
}

// Redact removes the given secrets and anything that looks like a Slack
// token, Slack webhook URL or Telegram bot token from s.
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 4 { // avoid mangling text with trivial "secrets"
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	for _, re := range tokenPatterns {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	return s
}
