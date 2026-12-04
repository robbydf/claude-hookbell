package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/secrets"
	"github.com/robbydf/claude-hookbell/internal/state"
)

type report struct {
	w      io.Writer
	failed bool
}

func (r *report) ok(f string, a ...any)   { pf(r.w, "✓ "+f+"\n", a...) }
func (r *report) warn(f string, a ...any) { pf(r.w, "! "+f+"\n", a...) }
func (r *report) fail(f string, a ...any) { r.failed = true; pf(r.w, "✗ "+f+"\n", a...) }

func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	r := &report{w: stdout}
	cfg := doctorConfig(r)
	doctorCA(r, cfg)
	doctorChannels(r, cfg)
	doctorIdle(r, cfg)
	doctorHooks(r)
	logPath := cfg.General.LogFile
	if logPath == "" {
		logPath = logx.DefaultPath()
	}
	r.ok("log file: %s", logPath)
	r.ok("state dir: %s", state.Dir())
	if r.failed {
		return 1
	}
	return 0
}

func doctorConfig(r *report) config.Config {
	path := config.Path()
	cfg, err := config.Load()
	if err != nil {
		msg := cleanText(err)
		if !strings.Contains(msg, path) {
			msg = "config " + path + ": " + msg
		}
		r.fail("%s", msg)
		return config.Defaults()
	}
	if _, serr := os.Stat(path); serr != nil {
		r.warn("config %s does not exist; using defaults (run `hookbell init`)", path)
	} else {
		r.ok("config %s loads and validates", path)
	}
	return cfg
}

func doctorCA(r *report, cfg config.Config) {
	path, src, explicit := httpx.ResolveCABundle(cfg.General.CABundle, os.Getenv)
	if path == "" {
		r.ok("CA bundle: none (system trust store)")
		return
	}
	n, subjects, err := httpx.Describe(path)
	switch {
	case err != nil && !explicit:
		r.warn("CA bundle: %s (%s): %s; ignored, using the system trust store", path, src, cleanText(err))
	case err != nil:
		r.fail("CA bundle: %s (%s): %s", path, src, cleanText(err))
	case n == 0:
		r.fail("CA bundle: %s (%s): no certificates found", path, src)
	default:
		shown := subjects
		more := ""
		if len(shown) > 3 {
			more = fmt.Sprintf(" and %d more", len(shown)-3)
			shown = shown[:3]
		}
		r.ok("CA bundle: %s (%s, %d certs: %s%s)", path, src, n, strings.Join(shown, "; "), more)
	}
}

func doctorSecret(r *report, store *secrets.Store, key, label string) (string, bool) {
	v, src, err := store.Get(key)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			r.fail("%s: not set (run `hookbell init` or set %s)", label, secrets.EnvName(key))
		} else {
			r.fail("%s: %s", label, cleanText(err))
		}
		return "", false
	}
	r.ok("%s: present (%s) %s", label, src, secrets.Mask(v))
	return v, true
}

func doctorChannels(r *report, cfg config.Config) {
	names := enabledChannels(cfg)
	if len(names) == 0 {
		r.warn("no channels enabled; run `hookbell init`")
		return
	}
	store := secretStore()
	probeCfg := cfg
	probeCfg.General.HTTPTimeout = config.Duration(3 * time.Second)
	hc, herr := newHTTPClient(probeCfg, nil) // doctorCA already reported a broken inherited bundle
	if herr != nil {
		r.fail("HTTP client: %s", cleanText(herr))
	}
	if err := store.Available(); err != nil {
		r.warn("keychain unavailable: %s", cleanText(err))
	} else {
		r.ok("keychain available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, name := range names {
		switch name {
		case "slack":
			if cfg.Channels.Slack.Mode == "webhook" {
				if _, ok := doctorSecret(r, store, secrets.KeySlackWebhookURL, "slack webhook URL"); ok {
					r.ok("slack webhook: not testable without posting; run `hookbell test --channel slack`")
				}
				continue
			}
			tok, ok := doctorSecret(r, store, secrets.KeySlackBotToken, "slack bot token")
			if cfg.Channels.Slack.Channel == "" {
				r.fail("slack: channels.slack.channel is not set")
			}
			if ok && hc != nil {
				cctx, c := context.WithTimeout(ctx, 3*time.Second)
				_, team, err := slack.AuthTest(cctx, tok, append(slackOpts(), slack.WithHTTPClient(hc))...)
				c()
				if err != nil {
					r.fail("slack auth.test: %s", cleanText(err))
				} else {
					r.ok("slack connected (workspace %s)", team)
				}
			}
		case "telegram":
			tok, ok := doctorSecret(r, store, secrets.KeyTelegramBotToken, "telegram bot token")
			if cfg.Channels.Telegram.ChatID == "" {
				r.fail("telegram: channels.telegram.chat_id is not set")
			}
			if ok && hc != nil {
				cctx, c := context.WithTimeout(ctx, 3*time.Second)
				user, err := telegram.New(tok, string(cfg.Channels.Telegram.ChatID), append(telegramOpts(), telegram.WithHTTPClient(hc))...).GetMe(cctx)
				c()
				if err != nil {
					r.fail("telegram getMe: %s", cleanText(err))
				} else {
					r.ok("telegram connected (@%s)", user)
				}
			}
		}
	}
}

// idleWhy renders the detector error as a suffix, omitting the generic
// sentinel so "unavailable" is not repeated.
func idleWhy(err error) string {
	if errors.Is(err, idle.ErrUnavailable) {
		return ""
	}
	return " (" + cleanText(err) + ")"
}

func doctorIdle(r *report, cfg config.Config) {
	d := idleDetector()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := d.Idle(ctx)
	n := cfg.Noise
	switch {
	case err != nil && n.OnlyWhenAway:
		r.warn("idle detection: unavailable on this system%s; only_when_away fails open: alerts are always sent", idleWhy(err))
	case err != nil:
		r.warn("idle detection: unavailable on this system%s; only_when_away is off, so this does not matter", idleWhy(err))
	default:
		r.ok("idle detection (%s): idle for %s; only_when_away=%v, threshold %s", d.Method(), got.Round(time.Second), n.OnlyWhenAway, n.AwayIdleThreshold.D())
	}
}

func doctorHooks(r *report) {
	if p, err := exec.LookPath("hookbell"); err != nil {
		r.warn("`hookbell` is not on PATH (fine only if hooks were installed with --binary)")
	} else {
		r.ok("binary on PATH: %s", p)
	}
	path := install.SettingsPath()
	data, err := os.ReadFile(path)
	if err != nil {
		r.warn("cannot read %s: hooks not installed (run `hookbell install`)", path)
	} else {
		st := install.Inspect(data)
		for _, b := range st.Binaries {
			checkInstalledBinary(r, b)
		}
		switch {
		case len(st.InstalledEntries) > 0 && len(st.Missing) == 0:
			r.ok("hooks installed in %s (%d entries)", path, len(st.InstalledEntries))
		case len(st.InstalledEntries) > 0:
			r.warn("hooks partially installed in %s: %d present, %d missing (re-run `hookbell install`)", path, len(st.InstalledEntries), len(st.Missing))
		case st.PluginEnabled:
			r.ok("no hooks in %s (plugin is used instead)", path)
		default:
			r.warn("no hookbell hooks in %s (run `hookbell install` or enable the plugin)", path)
		}
		if st.PluginEnabled {
			r.ok("hookbell plugin enabled")
		}
		if st.PluginEnabled && len(st.InstalledEntries) > 0 {
			r.warn("both the plugin and settings.json hooks are active: alerts may be duplicated (dedupe hides most; remove one)")
		}
		if st.DisableAllHooks {
			r.fail("disableAllHooks is true in %s: no hooks will run", path)
		}
	}
	for _, mp := range install.ManagedSettingsPaths() {
		md, err := os.ReadFile(mp)
		if err != nil {
			continue
		}
		only, dis := install.InspectManaged(md)
		if dis {
			r.fail("managed settings %s set disableAllHooks: hookbell hooks will not fire", mp)
		}
		if only {
			r.fail("managed settings %s set allowManagedHooksOnly: hooks from settings.json and plugins will not fire unless the plugin is force-enabled by managed settings", mp)
		}
	}
}

// checkInstalledBinary verifies one installed hook executable. Claude Code runs
// hook commands through a shell, so a leading ~ and environment variables are
// expanded here first. Anything that still is not a definite absolute path
// cannot be verified from doctor's own working directory and only warns.
func checkInstalledBinary(r *report, b string) {
	if !strings.ContainsAny(b, `/\`) {
		if _, err := exec.LookPath(b); err != nil {
			r.fail("installed hook binary %q is not on PATH", b)
		}
		return
	}
	p, ok := expandHookPath(b)
	if !ok || !filepath.IsAbs(p) {
		r.warn("installed hook binary %s: cannot verify (relative to Claude Code's working directory or contains unexpanded variables)", b)
		return
	}
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		r.fail("installed hook binary %s does not exist (re-run `hookbell install --binary /path/to/hookbell`)", b)
	}
}

// expandHookPath expands a leading ~ or ~/ and $VAR, ${VAR} (and %VAR% on
// Windows). ok is false if a variable is unset or a syntax is left unexpanded.
func expandHookPath(p string) (string, bool) {
	ok := true
	if p == "~" || strings.HasPrefix(p, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return p, false
		}
		p = home + p[1:]
	}
	p = os.Expand(p, func(name string) string {
		v, set := os.LookupEnv(name)
		if !set || v == "" {
			ok = false
		}
		return v
	})
	if runtime.GOOS == "windows" {
		for {
			i := strings.Index(p, "%")
			if i < 0 {
				break
			}
			j := strings.Index(p[i+1:], "%")
			if j < 0 {
				break
			}
			name := p[i+1 : i+1+j]
			v, set := os.LookupEnv(name)
			if !set || v == "" {
				ok = false
				break
			}
			p = p[:i] + v + p[i+2+j:]
		}
		if strings.Contains(p, "%") {
			ok = false
		}
	}
	if strings.Contains(p, "$") {
		ok = false
	}
	return p, ok
}
