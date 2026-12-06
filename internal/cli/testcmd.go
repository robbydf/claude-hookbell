package cli

import (
	"context"
	"flag"
	"io"
	"os"
	"time"

	"github.com/robbydf/claude-hookbell/internal/account"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
)

func runTest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	only := fs.String("channel", "", "send only to this channel (slack or telegram)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		pf(stdout, "✗ config: %s\n", cleanText(err))
		return 1
	}
	return sendTest(cfg, *only, stdout)
}

// sendTest sends a synthetic alert, bypassing every filter.
func sendTest(cfg config.Config, only string, stdout io.Writer) int {
	var names []string
	switch only {
	case "":
		names = enabledChannels(cfg)
	case "slack", "telegram":
		names = []string{only}
	default:
		pf(stdout, "✗ unknown channel %q (want slack or telegram)\n", only)
		return 1
	}
	if len(names) == 0 {
		pf(stdout, "✗ no channels enabled; run `hookbell init`\n")
		return 1
	}
	hc, err := newHTTPClient(cfg, func(m string) { pf(stdout, "! %s\n", m) })
	if err != nil {
		pf(stdout, "✗ CA bundle: %s\n", cleanText(err))
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cwd, _ := os.Getwd()
	project, branch := event.ProjectAndBranch(ctx, cwd)
	a := event.Alert{
		Kind: "test", Project: project, Branch: branch,
		Message: "This is a test alert from hookbell.", Tool: "Bash", Preview: "echo hello",
		Time: time.Now(),
	}
	if mode := cfg.General.ShowAccount; mode != "off" {
		if a.Account = account.For(mode); a.Account == "" {
			pf(stdout, "! show_account = %q but no account was found in %s (API-key login, or wrong CLAUDE_CONFIG_DIR?)\n", mode, account.Path())
		} else {
			pf(stdout, "✓ account shown in alerts: %s\n", a.Account)
		}
	}
	failed := false
	for _, r := range sendAll(ctx, cfg, a, names, hc) {
		if r.Err != nil {
			failed = true
			pf(stdout, "✗ %s: %s\n", r.Name, cleanText(r.Err))
		} else {
			pf(stdout, "✓ %s: test alert sent\n", r.Name)
		}
	}
	if failed {
		return 1
	}
	return 0
}
