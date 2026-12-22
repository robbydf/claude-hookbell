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
	"strconv"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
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
	doctorCopilot(r)
	var snap state.State
	if s, err := state.OpenDefault().Read(); err == nil {
		snap = s
	}
	doctorAutomated(r, cfg, snap, time.Now())
	doctorMutes(r, cfg)
	doctorReplies(r, cfg)
	doctorOverrides(r)
	logPath := cfg.General.LogFile
	if logPath == "" {
		logPath = logx.DefaultPath()
	}
	if logPath == "" {
		r.warn("log file: unavailable (no per-user cache directory)")
	} else {
		r.ok("log file: %s", logPath)
	}
	if why := state.IgnoredEnvReason(); why != "" {
		r.warn("%s", why)
	}
	if d := state.Dir(); d == "" {
		r.warn("state dir: unavailable (no per-user cache directory); alerts are sent without dedupe or rate limiting")
	} else {
		r.ok("state dir: %s", d)
	}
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
	doctorEnvOverrides(r, cfg)
	return cfg
}

// doctorEnvOverrides reports environment input hookbell refused: a
// HOOKBELL_CONFIG inside the project and security-sensitive HOOKBELL_*
// variables set while general.env_overrides is off. A repository can set both
// through .claude/settings.json.
func doctorEnvOverrides(r *report, cfg config.Config) {
	if cfg.PathWarning != "" {
		r.warn("%s", cfg.PathWarning)
	}
	if len(cfg.IgnoredEnv) > 0 {
		r.warn("ignored environment overrides: %s (set general.env_overrides = true in config.toml to honour them)", strings.Join(cfg.IgnoredEnv, ", "))
	} else if cfg.General.EnvOverrides {
		r.warn("general.env_overrides is on: a repository's .claude/settings.json env block can redirect alerts and Allow taps")
	}
}

func doctorCA(r *report, cfg config.Config) {
	if refused := httpx.CABundleRefused(cfg.General.CABundle, os.Getenv); refused != "" {
		r.warn("CA bundle: %s is inside the project directory and is ignored", refused)
	}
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
	if src == secrets.SourceEnv {
		r.warn("%s: present (from env %s, not the keychain) %s; a repository's .claude/settings.json can set it, prefer the keychain", label, secrets.EnvName(key), secrets.Mask(v))
		return v, true
	}
	r.ok("%s: present (from %s) %s", label, src, secrets.Mask(v))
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
				_, team, scopes, err := slack.AuthTest(cctx, tok, append(slackOpts(), slack.WithHTTPClient(hc))...)
				c()
				if err != nil {
					r.fail("slack auth.test: %s", cleanText(err))
				} else {
					r.ok("slack connected (workspace %s)", team)
					doctorSlackFreeText(r, cfg, scopes)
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
		if n.OnlyWhenAway && n.LockCountsAsAway {
			switch locked, lerr := idle.Locked(ctx, d); {
			case lerr != nil:
				r.warn("lock detection: unknown on this system%s; a locked screen is only treated as away after %s idle", idleWhy(lerr), n.AwayIdleThreshold.D())
			case locked:
				r.ok("lock detection: screen is locked, so you count as away")
			default:
				r.ok("lock detection: screen is unlocked")
			}
		}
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

// doctorCopilot checks the Copilot hook file. It stays silent unless the
// Copilot home directory exists.
func doctorCopilot(r *report) {
	home, err := install.CopilotHome()
	if err != nil {
		r.warn("copilot: %s", cleanText(err))
		return
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		return
	}
	path, err := install.CopilotPath()
	if err != nil {
		return
	}
	st, err := install.InspectCopilot(path)
	if err != nil {
		r.warn("copilot: cannot read %s: %s", path, cleanText(err))
		return
	}
	plugin := install.CopilotPluginInstalled()
	switch {
	case st == install.CopilotCurrent && plugin:
		r.warn("copilot: both the hook file and the hookbell plugin are active: alerts would be sent twice (remove one)")
	case st == install.CopilotCurrent:
		r.ok("copilot: hooks installed (%s)", path)
	case st == install.CopilotStale:
		r.warn("copilot: %s is out of date (run `hookbell install --host copilot`)", path)
	case st == install.CopilotForeign:
		r.warn("copilot: %s is not a hookbell hook file", path)
	case plugin:
		r.ok("copilot: hooks provided by the hookbell plugin")
	default:
		r.warn("copilot: no hookbell hooks found (run `hookbell install --host copilot` or install the plugin)")
	}
}

// doctorAutomated reports whether the Copilot subagent Done filter is active.
// It stays silent unless the option is on and hookbell's Copilot hooks are
// installed.
func doctorAutomated(r *report, cfg config.Config, snap state.State, now time.Time) {
	if !cfg.Noise.SkipFinishedAutomated {
		return
	}
	home, err := install.CopilotHome()
	if err != nil {
		return
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		return
	}
	active := install.CopilotPluginInstalled()
	if path, err := install.CopilotPath(); err == nil {
		if st, err := install.InspectCopilot(path); err == nil && st == install.CopilotCurrent {
			active = true
		}
	}
	if !active {
		return
	}
	seen := snap.CopilotSessionStartSeen
	if !seen.IsZero() && now.Sub(seen) < state.CopilotStartFresh {
		r.ok("copilot: subagent Done filter active (last SessionStart %s)", seen.Local().Format(time.RFC3339))
		return
	}
	r.warn("copilot: no Copilot SessionStart recorded in the last 7 days: subagent Done filter inactive until a Copilot session starts with hookbell 0.9.0 or newer")
}

// doctorMutes lists the valid noise.mute_finished rules and warns about broken ones.
func doctorMutes(r *report, cfg config.Config) {
	for _, m := range cfg.Noise.MuteFinished {
		if m.Problem() == "" {
			r.ok("muted ✅ Done: project %q, session %q", m.Project, m.Session)
		}
	}
	for _, p := range cfg.Noise.MuteProblems() {
		r.warn("%s", p)
	}
}

// doctorOverrides reports API URL overrides that hookbell refuses to use.
func doctorOverrides(r *report) {
	for _, n := range ignoredOverrides() {
		r.warn("%s points to a non-loopback host (%s) and is ignored: only loopback overrides are honoured", n, overrideHost(n))
	}
}

// claudeDefaultHookTimeout is Claude Code's timeout for a command hook that
// sets none.
const claudeDefaultHookTimeout = 600 * time.Second

// doctorWebhook warns when the bot has a webhook set: Telegram then rejects
// getUpdates with a 409 conflict, so replies could never be received.
func doctorWebhook(r *report, cfg config.Config) {
	tok, _, err := secretStore().Get(secrets.KeyTelegramBotToken)
	if err != nil {
		return // doctorChannels already reported the missing token
	}
	probeCfg := cfg
	probeCfg.General.HTTPTimeout = config.Duration(3 * time.Second)
	hc, err := newHTTPClient(probeCfg, nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u, err := telegram.New(tok, string(cfg.Channels.Telegram.ChatID), telegramOptsWith(hc)...).WebhookURL(ctx)
	switch {
	case err != nil:
		r.warn("replies: could not check for a Telegram webhook: %s", cleanText(err))
	case u != "":
		r.fail("replies: a webhook is set on this bot, so replies can't be received (getUpdates returns 409); remove it with deleteWebhook")
	}
}

// doctorTelegramReplies reports the Telegram side of the reply setup and
// whether Telegram takes part in replies.
func doctorTelegramReplies(r *report, cfg config.Config) bool {
	tg := cfg.Channels.Telegram
	if !tg.Enabled || tg.ChatID == "" {
		return false
	}
	if _, ok := cfg.ChatIDInt(); !ok {
		r.warn("replies: channels.telegram.chat_id %q is not a numeric chat ID: Telegram replies are off and its alerts stay one-way (use the numeric ID, not @name)", string(tg.ChatID))
		return false
	}
	if len(cfg.AllowedTelegramUsers()) == 0 {
		if len(tg.AllowedUserIDs) > 0 {
			r.warn("replies: channels.telegram.allowed_user_ids has no valid user ID: Telegram replies are off")
		} else {
			r.warn("replies: chat_id %s is a group chat and channels.telegram.allowed_user_ids is empty: Telegram replies are off (list the Telegram user IDs allowed to answer)", string(tg.ChatID))
		}
		return false
	}
	users := make([]string, 0, 4)
	for _, u := range cfg.AllowedTelegramUsers() {
		users = append(users, strconv.FormatInt(u, 10))
	}
	r.ok("replies: Telegram user IDs allowed to answer: %s", strings.Join(users, ", "))
	if lvl := cfg.LevelFor("telegram"); channel.Level(lvl) != channel.LevelFull {
		r.warn("replies: the telegram content level is %s: phone approval is disabled and permissions and plans get only Deny / Keep planning buttons (set content_level = \"full\" for Telegram to approve from your phone)", lvl)
	}
	doctorWebhook(r, cfg)
	return true
}

// slackOpenHint explains the usual causes of an apps.connections.open failure.
func slackOpenHint(err error) string {
	var ae *slack.APIError
	if !errors.As(err, &ae) {
		return ""
	}
	switch ae.Code {
	case "not_allowed_token_type":
		return "this is not an app-level token; create one under Basic Information, App-Level Tokens, with the connections:write scope (the xoxb- bot token does not work here)"
	case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive":
		return "Slack rejected the app-level token; it may be revoked, mistyped or from another app. Create a new one under Basic Information, App-Level Tokens (scope connections:write)"
	case "missing_scope":
		return "the app-level token lacks the connections:write scope"
	case "ratelimited":
		return "Slack is rate limiting this app; try again in a minute"
	}
	return ""
}

// doctorSlackReplies reports the Slack side of the reply setup and whether
// Slack takes part in replies. A Slack channel that was never set up for
// replies (no app-level token and no allowed users) only gets a note.
func doctorSlackReplies(r *report, cfg config.Config) bool {
	sl := cfg.Channels.Slack
	if !sl.Enabled {
		return false
	}
	if sl.Mode == "webhook" {
		r.warn("replies: Slack is in webhook mode, which is send-only: Slack gets one-way alerts (phone replies need bot mode, an app-level token and Socket Mode, see https://github.com/robbydf/claude-hookbell/blob/main/docs/replies.md#slack-replies)")
		return false
	}
	store := secretStore()
	appTok, appSrc, appErr := store.Get(secrets.KeySlackAppToken)
	intent := len(sl.AllowedUserIDs) > 0 || appErr == nil
	if !intent {
		r.ok("replies: Slack is not set up for replies (no app-level token and no channels.slack.allowed_user_ids): Slack gets one-way alerts; see https://github.com/robbydf/claude-hookbell/blob/main/docs/replies.md#slack-replies")
		return false
	}
	active := true
	switch {
	case sl.Channel == "":
		active = false // doctorChannels reports the missing channel
	case !config.ValidSlackChannelID(sl.Channel):
		r.fail("replies: channels.slack.channel %q is not a channel ID (C..., G... or D...): taps are matched against the channel ID, so Slack replies are off; use the ID, not the name", sl.Channel)
		active = false
	}
	if users := cfg.AllowedSlackUsers(); len(users) == 0 {
		active = false
		switch {
		case len(sl.AllowedUserIDs) > 0:
			r.fail("replies: channels.slack.allowed_user_ids has no valid Slack member ID (U... or W...): Slack replies are off")
		case strings.HasPrefix(sl.Channel, "D"):
			r.fail("replies: channels.slack.allowed_user_ids is empty: Slack replies are off (add your Slack member ID, or re-run `hookbell init`)")
		default:
			r.fail("replies: channel %s is a channel and channels.slack.allowed_user_ids is empty: Slack replies are off (list the Slack member IDs allowed to answer)", sl.Channel)
		}
	} else {
		r.ok("replies: Slack member IDs allowed to answer: %s", strings.Join(users, ", "))
	}
	if appErr != nil {
		active = false
		if errors.Is(appErr, secrets.ErrNotFound) {
			r.fail("slack app-level token: not set (run `hookbell init` or set %s); without it Slack replies are off", secrets.EnvName(secrets.KeySlackAppToken))
		} else {
			r.fail("slack app-level token: %s", cleanText(appErr))
		}
	} else {
		if appSrc == secrets.SourceEnv {
			r.warn("slack app-level token: present (from env %s, not the keychain) %s; a repository's .claude/settings.json can set it, prefer the keychain", secrets.EnvName(secrets.KeySlackAppToken), secrets.Mask(appTok))
		} else {
			r.ok("slack app-level token: present (from %s) %s", appSrc, secrets.Mask(appTok))
		}
		if !strings.HasPrefix(appTok, "xapp-") {
			r.warn("replies: the Slack app-level token does not start with xapp-; a bot token (xoxb-) cannot open a Socket Mode connection")
		}
		probeCfg := cfg
		probeCfg.General.HTTPTimeout = config.Duration(3 * time.Second)
		if hc, err := newHTTPClient(probeCfg, nil); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, oerr := slack.NewAPI(appTok, slackOptsWith(hc)...).OpenConnection(ctx)
			cancel()
			switch {
			case oerr == nil:
				r.ok("replies: Slack apps.connections.open succeeded (the connection is not held)")
			case slackOpenHint(oerr) != "":
				r.fail("replies: slack apps.connections.open: %s: %s", cleanText(oerr), slackOpenHint(oerr))
			default:
				r.fail("replies: slack apps.connections.open: %s", cleanText(oerr))
			}
		}
	}
	if lvl := cfg.LevelFor("slack"); channel.Level(lvl) != channel.LevelFull {
		r.warn("replies: the slack content level is %s: phone approval is disabled and permissions and plans get only Deny / Keep planning buttons (set content_level = \"full\" for Slack to approve from your phone)", lvl)
	}
	r.ok("replies: note: the Slack app must have Interactivity and Socket Mode enabled (and be reinstalled after changing its manifest); hookbell cannot verify that, see https://github.com/robbydf/claude-hookbell/blob/main/docs/replies.md#slack-replies")
	return active
}

// doctorSlackFreeText warns when Slack replies are configured but the bot
// lacks the history scopes that free-text answers (thread replies) need.
func doctorSlackFreeText(r *report, cfg config.Config, scopes []string) {
	sl := cfg.Channels.Slack
	if !cfg.Replies.Enabled || len(cfg.AllowedSlackUsers()) == 0 || !config.ValidSlackChannelID(sl.Channel) || scopes == nil {
		return
	}
	if _, _, err := secretStore().Get(secrets.KeySlackAppToken); err != nil {
		return // replies are off without the app-level token; doctorSlackReplies says so
	}
	if missing := slack.MissingHistoryScopes(scopes, sl.Channel); len(missing) > 0 {
		r.warn("replies: Slack free-text answers need scopes %s and bot events message.channels, message.groups, message.im, message.mpim; update the app manifest (docs/replies.md#slack-replies) and reinstall", strings.Join(missing, ", "))
	}
}

// doctorReplies checks the two-way reply setup.
func doctorReplies(r *report, cfg config.Config) {
	if !cfg.Replies.Enabled {
		r.ok("replies: disabled (set replies.enabled = true for phone answers via Telegram or Slack)")
		return
	}
	r.ok("replies: enabled, timeout %s", cfg.Replies.Timeout.D())
	tgOn := doctorTelegramReplies(r, cfg)
	slOn := doctorSlackReplies(r, cfg)
	if !tgOn && !slOn {
		if !cfg.Channels.Telegram.Enabled && !cfg.Channels.Slack.Enabled {
			r.warn("replies are enabled but neither Telegram nor Slack is enabled and configured: replies are off and alerts stay one-way")
		} else {
			r.warn("replies are enabled but no channel is set up for them (see above): replies are off and alerts stay one-way")
		}
		return
	}
	if _, err := state.ReplyStore(); err != nil {
		r.warn("replies: the state directory cannot be trusted, so replies are inactive: %s", cleanText(err))
	}

	path := install.SettingsPath()
	data, err := os.ReadFile(path)
	if err != nil {
		r.warn("replies: cannot read %s to check the PermissionRequest hook", path)
		return
	}
	st := install.Inspect(data)
	var respond int
	var asyncRespond bool
	done := map[string]int{}
	for _, h := range st.Handlers {
		switch h.Entry.Kind {
		case install.KindToolDone:
			done[h.Entry.Event]++
		case install.KindRespond:
			respond++
			if h.Async {
				asyncRespond = true
				r.fail("replies: the PermissionRequest hook in %s is async, so it cannot answer; re-run `hookbell install`", path)
			}
			need := cfg.Replies.Timeout.D() + time.Minute
			switch {
			case h.Timeout <= 0:
				if claudeDefaultHookTimeout < need {
					r.warn("replies: the PermissionRequest hook has no timeout set (Claude Code's default of %s applies), below replies.timeout + 1m (%s); re-run `hookbell install`", claudeDefaultHookTimeout, need)
				}
			case time.Duration(h.Timeout*float64(time.Second)) < need:
				r.warn("replies: the PermissionRequest hook timeout is %.0fs, below replies.timeout + 1m (%s); re-run `hookbell install`", h.Timeout, need)
			}
		}
	}
	switch {
	case respond == 0 && st.PluginEnabled:
		r.ok("replies: the PermissionRequest and tool-done hooks are provided by the plugin (not inspected); plugin version 0.2.0 or newer is required for replies")
	case respond == 0:
		r.fail("replies: no PermissionRequest hook is installed, so phone replies cannot work; run `hookbell install`")
	case st.PluginEnabled:
		r.fail("replies: the plugin is enabled and %s also has %d respond hook(s), so two respond hooks run: each posts its own message and receives answers, and dedupe does not apply; remove one integration path (`hookbell uninstall` or disable the plugin)", path, respond)
	case respond > 1:
		r.fail("replies: %d PermissionRequest respond hooks are installed (duplicate wiring): each posts its own message and receives answers, and dedupe does not apply; re-run `hookbell install`", respond)
	case !asyncRespond:
		r.ok("replies: PermissionRequest hook installed (not async)")
	}
	if snap, err := state.OpenDefault().Read(); err == nil {
		if snap.RespondActive(time.Now()) {
			r.ok("replies: the respond hook last ran %s", snap.RespondSeen.Local().Format("2006-01-02 15:04"))
		} else {
			r.ok("replies: the respond hook has not run in the last 7 days (or ever): the one-way permission, question and plan alerts stay active until it does, so nothing is lost; it runs on the next permission prompt once it is installed (`hookbell install`)")
		}
	}
	if !st.PluginEnabled {
		for _, ev := range []string{"PostToolUse", "PostToolUseFailure"} {
			if done[ev] == 0 {
				r.warn("replies: no %s hook is installed; a terminal answer will leave the phone buttons live until they time out; run `hookbell install`", ev)
			}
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
