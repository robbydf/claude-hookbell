// Package cli implements the hookbell command line.
//
// Test/debug environment variables (not part of the public interface):
//
//	HOOKBELL_NO_DETACH=1         deliver inline instead of re-exec'ing a detached child
//	HOOKBELL_DEBUG=1             write debug lines to the log file
//	HOOKBELL_SLACK_API_URL       override the Slack Web API base URL
//	HOOKBELL_TELEGRAM_API_URL    override the Telegram Bot API base URL
package cli

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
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
  install     add hookbell hooks to Claude Code's settings.json
  uninstall   remove hookbell hooks from settings.json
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

func slackOpts() []slack.Option {
	if u := os.Getenv("HOOKBELL_SLACK_API_URL"); u != "" {
		return []slack.Option{slack.WithBaseURL(u)}
	}
	return nil
}

func telegramOpts() []telegram.Option {
	if u := os.Getenv("HOOKBELL_TELEGRAM_API_URL"); u != "" {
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
