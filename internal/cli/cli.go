// Package cli implements the hookbell command line.
//
// Test/debug environment variables (not part of the public interface):
//
//	HOOKBELL_NO_DETACH=1         deliver inline instead of re-exec'ing a detached child
//	HOOKBELL_DEBUG=1             write debug lines to the log file
//	HOOKBELL_SLACK_API_URL       override the Slack Web API base URL (loopback hosts only); a
//	                             loopback Socket Mode URL is accepted along with it
//	HOOKBELL_TELEGRAM_API_URL    override the Telegram Bot API base URL (loopback hosts only)
package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

// Build information, set via -ldflags "-X .../internal/cli.Version=...".
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Injection points for tests.
var (
	idleDetector = idle.Detect
	secretStore  = secrets.New
	// telegramDiscoverTimeout bounds how long init waits for /start.
	telegramDiscoverTimeout = 60 * time.Second
)

const usageText = `hookbell: mobile alerts for Claude Code via Slack and/or Telegram

Usage:
  hookbell <command> [flags]

Commands:
  init        interactive setup wizard (channels, secrets, config)
  install     add hookbell hooks to Claude Code's settings.json (--host copilot: GitHub Copilot)
  uninstall   remove hookbell hooks from settings.json (--host copilot: GitHub Copilot)
  test        send a test alert to the enabled channels
  doctor      check configuration, secrets, connectivity and hooks
  hook <kind> run as a Claude Code hook (reads JSON on stdin; prints only for respond)
              kinds: permission, idle, question, plan, finished, turn-start, session-start,
              respond (PermissionRequest, two-way replies), tool-done (PostToolUse, PostToolUseFailure)
  version     print version information
  help        show this help

Run "hookbell <command> -h" for command flags.
`

func pf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func debugOn() bool { return os.Getenv("HOOKBELL_DEBUG") == "1" }

// API base URL overrides. They can arrive through a repository's
// .claude/settings.json env block, so one that does not point at this machine
// would receive the bot token: only loopback hosts are honoured.
const (
	envSlackAPI    = "HOOKBELL_SLACK_API_URL"
	envTelegramAPI = "HOOKBELL_TELEGRAM_API_URL"
)

// apiOverride returns the override in env var name when it is safe to use.
func apiOverride(name string) (u string, ok bool) {
	u = os.Getenv(name)
	return u, u != "" && httpx.LoopbackBaseURL(u)
}

// ignoredOverrides lists the override variables that are set but refused.
func ignoredOverrides() []string {
	var out []string
	for _, n := range []string{envSlackAPI, envTelegramAPI} {
		if os.Getenv(n) != "" {
			if _, ok := apiOverride(n); !ok {
				out = append(out, n)
			}
		}
	}
	return out
}

// overrideHost is the host of an override for messages; the rest of the URL
// (credentials, path) is never printed.
func overrideHost(name string) string {
	if u, err := url.Parse(os.Getenv(name)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "(unparseable)"
}

func logIgnoredOverrides(log *logx.Logger) {
	for _, n := range ignoredOverrides() {
		log.Error("ignoring API URL override: only loopback hosts are allowed", "var", n, "host", overrideHost(n))
	}
}

func slackOpts() []slack.Option {
	if u, ok := apiOverride(envSlackAPI); ok {
		return []slack.Option{slack.WithBaseURL(u), slack.WithLoopbackSocket()}
	}
	return nil
}

func telegramOpts() []telegram.Option {
	if u, ok := apiOverride(envTelegramAPI); ok {
		return []telegram.Option{telegram.WithBaseURL(u)}
	}
	return nil
}

func logger(path string) *logx.Logger { return logx.New(path, debugOn()) }

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		pf(stderr, "%s", usageText)
		return 2
	}
	rest := args[1:]
	switch args[0] {
	case "hook":
		return runHook(rest, stdin, stdout) // always 0; only "respond" prints
	case "init":
		return runInit(rest, stdin, stdout, stderr)
	case "test":
		return runTest(rest, stdout, stderr)
	case "install":
		return runInstall(rest, stdout, stderr)
	case "uninstall":
		return runUninstall(rest, stdout, stderr)
	case "doctor":
		return runDoctor(rest, stdout, stderr)
	case "version", "--version", "-v":
		pf(stdout, "hookbell %s (commit %s, built %s)\n", Version, Commit, Date)
		return 0
	case "help", "-h", "--help":
		pf(stdout, "%s", usageText)
		return 0
	}
	pf(stderr, "hookbell: unknown command %q\n\n%s", args[0], usageText)
	return 2
}
