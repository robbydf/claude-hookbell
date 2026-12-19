package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

var errInputEnded = errors.New("input ended")

type wizard struct {
	in  *bufio.Reader
	out io.Writer
}

func (w *wizard) line(prompt string) (string, error) {
	pf(w.out, "%s", prompt)
	s, err := w.in.ReadString('\n')
	if err != nil && s == "" {
		return "", errInputEnded
	}
	return strings.TrimSpace(s), nil
}

func (w *wizard) ask(prompt, def string) (string, error) {
	if def != "" {
		prompt += " [" + def + "]"
	}
	s, err := w.line(prompt + ": ")
	if err != nil {
		return "", err
	}
	if s == "" {
		return def, nil
	}
	return s, nil
}

// required keeps asking until a non-empty answer is given.
func (w *wizard) required(prompt string) (string, error) {
	for {
		s, err := w.ask(prompt, "")
		if err != nil || s != "" {
			return s, err
		}
		pf(w.out, "A value is required.\n")
	}
}

func (w *wizard) yesNo(prompt string, def bool) (bool, error) {
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	for {
		s, err := w.line(prompt + " " + hint + " ")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(s) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

// choice returns one of options (matched by full name or first letter).
func (w *wizard) choice(prompt string, options []string, def string) (string, error) {
	for {
		s, err := w.ask(prompt+" ("+strings.Join(options, "/")+")", def)
		if err != nil {
			return "", err
		}
		s = strings.ToLower(s)
		for _, o := range options {
			if s == o || (len(s) == 1 && s[0] == o[0]) {
				return o, nil
			}
		}
		pf(w.out, "Please choose one of: %s\n", strings.Join(options, ", "))
	}
}

func runInit(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	w := &wizard{in: bufio.NewReader(stdin), out: stdout}
	if err := w.run(); err != nil {
		if errors.Is(err, errInputEnded) {
			pf(stdout, "\nInput ended; setup not finished.\n")
		} else {
			pf(stdout, "✗ %s\n", cleanText(err))
		}
		return 1
	}
	return 0
}

func (w *wizard) run() error {
	path := config.Path()
	if _, err := os.Stat(path); err == nil {
		ok, err := w.yesNo(fmt.Sprintf("A config already exists at %s. Overwrite it?", path), false)
		if err != nil {
			return err
		}
		if !ok {
			pf(w.out, "Keeping the existing config.\n")
			return nil
		}
	}
	// Start from the file's own values, never the environment-merged ones, so
	// env overrides are not persisted into config.toml.
	cfg := config.LoadFileOnly(path)
	// What the wizard asks about must reflect only this run's answers: noise
	// restarts from the defaults, channels start disabled and per-channel
	// content-level overrides are cleared, so nothing from an older file
	// (such as a telegram "full" level) silently outlives the new choices.
	// Non-secret channel settings stay for convenience.
	cfg.Noise = config.Defaults().Noise
	// A channel that is set up again keeps its existing override (restored
	// below); channels left out lose it.
	prevSlackLevel, prevTelegramLevel := cfg.Channels.Slack.ContentLevel, cfg.Channels.Telegram.ContentLevel
	cfg.Channels.Slack.Enabled, cfg.Channels.Slack.ContentLevel = false, ""
	cfg.Channels.Telegram.Enabled, cfg.Channels.Telegram.ContentLevel = false, ""
	// Honour a configured CA bundle (file or env) for init's own client; use
	// a long client timeout because init long-polls Telegram. Individual
	// calls are bounded by contexts.
	probe, _ := config.Load()
	caCfg := cfg
	caCfg.General.CABundle = probe.General.CABundle
	caCfg.General.HTTPTimeout = config.Duration(40 * time.Second)
	hc, err := newHTTPClient(caCfg, func(m string) { pf(w.out, "! %s\n", m) })
	if err != nil {
		return fmt.Errorf("CA bundle: %w", err)
	}

	which, err := w.choice("Which channels do you want", []string{"slack", "telegram", "both"}, "slack")
	if err != nil {
		return err
	}
	store := secretStore()
	storeFailed := false
	save := func(key, value string) {
		if err := store.Set(key, value); err != nil {
			storeFailed = true
			how := "Export " + secrets.EnvName(key) + " in your shell profile"
			if runtime.GOOS == "windows" {
				how = "Set the user environment variable " + secrets.EnvName(key) + " (PowerShell: [Environment]::SetEnvironmentVariable('" + secrets.EnvName(key) + "', '...', 'User')) and restart Claude Code"
			}
			pf(w.out, "! Could not save to the keychain: %s\n  %s instead (the value was not written to disk).\n",
				cleanText(err), how)
			return
		}
		pf(w.out, "✓ Saved to the OS keychain (%s).\n", secrets.Mask(value))
	}

	if which == "slack" || which == "both" {
		if err := w.slack(&cfg, hc, save); err != nil {
			return err
		}
		w.keepLevel("slack", prevSlackLevel, &cfg.Channels.Slack.ContentLevel)
	}
	if which == "telegram" || which == "both" {
		if err := w.telegram(&cfg, hc, save); err != nil {
			return err
		}
		w.keepLevel("telegram", prevTelegramLevel, &cfg.Channels.Telegram.ContentLevel)
	}

	lvl, err := w.choice("Content level (minimal: no text, summary: message and tool, full: adds previews)",
		[]string{"minimal", "summary", "full"}, "summary")
	if err != nil {
		return err
	}
	cfg.General.ContentLevel = lvl
	if err := w.noise(&cfg); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := config.Write(path, cfg); err != nil {
		return err
	}
	pf(w.out, "✓ Wrote %s\n", path)
	if cfg.Replies.Enabled && cfg.Channels.Telegram.Enabled && cfg.LevelFor("telegram") != "full" {
		pf(w.out, "! Replies are enabled: approving from your phone needs content_level = \"full\" for Telegram (otherwise you only get Deny / Keep planning buttons). Set it under [channels.telegram] in %s.\n", path)
	}
	if cfg.SlackRepliesActive() && cfg.LevelFor("slack") != "full" {
		pf(w.out, "! Replies are enabled: approving from your phone needs content_level = \"full\" for Slack (otherwise you only get Deny / Keep planning buttons). Set it under [channels.slack] in %s.\n", path)
	}

	if ok, err := w.yesNo("Install the hooks into Claude Code's settings.json now?", false); err != nil {
		return err
	} else if ok {
		w.installHooks()
	}
	if ok, err := w.yesNo("Send a test alert now?", true); err != nil {
		return err
	} else if ok {
		if storeFailed {
			pf(w.out, "Skipping the test: export the HOOKBELL_* variable above, then run `hookbell test`.\n")
		} else if loaded, err := config.Load(); err != nil {
			pf(w.out, "✗ config: %s\n", cleanText(err))
		} else {
			sendTest(loaded, "", w.out)
		}
	}
	pf(w.out, "Done. Run `hookbell doctor` to verify everything.\n")
	return nil
}

// keepLevel restores a channel's previous content_level override when the
// channel is set up again, so pressing enter never drops it silently.
func (w *wizard) keepLevel(name, prev string, dst *string) {
	if prev == "" {
		return
	}
	*dst = prev
	pf(w.out, "Keeping channels.%s.content_level = %q from your existing config.\n", name, prev)
}

func (w *wizard) slack(cfg *config.Config, hc *http.Client, save func(key, value string)) error {
	cfg.Channels.Slack.Enabled = true
	mode, err := w.choice("Slack mode", []string{"bot", "webhook"}, "bot")
	if err != nil {
		return err
	}
	cfg.Channels.Slack.Mode = mode
	if mode == "webhook" {
		for {
			u, err := w.required("Slack incoming webhook URL (input is echoed)")
			if err != nil {
				return err
			}
			if !strings.HasPrefix(u, "https://hooks.slack.com/") {
				pf(w.out, "✗ That does not look like a Slack webhook (expected https://hooks.slack.com/...).\n")
				continue
			}
			save(secrets.KeySlackWebhookURL, u)
			return nil
		}
	}
	pf(w.out, "Slack bot token needs the chat:write scope (plus im:write to open a DM). Input is echoed.\n")
	var token string
	for {
		token, err = w.required("Slack bot token (xoxb-...)")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, team, _, aerr := slack.AuthTest(ctx, token, append(slackOpts(), slack.WithHTTPClient(hc))...)
		cancel()
		if aerr != nil {
			pf(w.out, "✗ Token check failed: %s\n", cleanText(aerr))
			continue
		}
		pf(w.out, "✓ Connected to workspace %q.\n", team)
		break
	}
	save(secrets.KeySlackBotToken, token)

	// Allowed users are re-asked below when replies are enabled; nothing from
	// an older file outlives this run's choices.
	cfg.Channels.Slack.AllowedUserIDs = nil
	target, err := w.choice("Send alerts to a DM with you, or a channel", []string{"dm", "channel"}, "dm")
	if err != nil {
		return err
	}
	if target == "channel" {
		var id string
		for {
			id, err = w.required("Channel ID (e.g. C0123456789; invite the bot to the channel first)")
			if err != nil {
				return err
			}
			if config.ValidSlackChannelID(id) {
				break
			}
			pf(w.out, "✗ %q is not a channel ID. Use the ID (C... or G...), not the name: open the channel, then Copy link or View channel details.\n", id)
		}
		cfg.Channels.Slack.Channel = id
		return w.slackReplies(cfg, hc, save, "")
	}
	for {
		member, err := w.required("Your Slack member ID (Profile > ... > Copy member ID, e.g. U0123456789)")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		id, derr := slack.OpenDM(ctx, token, member, append(slackOpts(), slack.WithHTTPClient(hc))...)
		cancel()
		if derr != nil {
			pf(w.out, "✗ Could not open a DM (the bot needs the im:write scope): %s\n", cleanText(derr))
			continue
		}
		cfg.Channels.Slack.Channel = id
		pf(w.out, "✓ DM channel %s.\n", id)
		return w.slackReplies(cfg, hc, save, member)
	}
}

// slackReplies offers phone replies via Slack: the app-level token for Socket
// Mode, and who may answer. member is the member ID of a DM ("" for a channel,
// where the allowed IDs are asked for).
func (w *wizard) slackReplies(cfg *config.Config, hc *http.Client, save func(key, value string), member string) error {
	ok, err := w.yesNo("Enable phone replies via Slack (answer permission prompts, questions and plans from Slack)?", false)
	if err != nil || !ok {
		return err
	}
	pf(w.out, "Replies use Socket Mode, which needs an app-level token. In your app at https://api.slack.com/apps:\n"+
		"  1. Settings > Socket Mode: enable it, and under Interactivity & Shortcuts turn Interactivity on (the manifest in https://github.com/robbydf/claude-hookbell/blob/main/docs/replies.md#slack-replies does both).\n"+
		"  2. Basic Information > App-Level Tokens > Generate Token, with the scope connections:write.\n"+
		"Input is echoed.\n")
	var tok string
	for {
		tok, err = w.ask("Slack app-level token (xapp-..., empty to skip replies)", "")
		if err != nil {
			return err
		}
		if tok == "" {
			pf(w.out, "Skipping Slack replies; alerts stay one-way.\n")
			return nil
		}
		if !strings.HasPrefix(tok, "xapp-") {
			pf(w.out, "✗ That is not an app-level token (it starts with xapp-). The xoxb- bot token does not work here.\n")
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, oerr := slack.NewAPI(tok, slackOptsWith(hc)...).OpenConnection(ctx)
		cancel()
		if oerr == nil {
			pf(w.out, "✓ Slack accepted the app-level token.\n")
			break
		}
		pf(w.out, "✗ Token check failed: %s\n", cleanText(oerr))
		if hint := slackOpenHint(oerr); hint != "" {
			pf(w.out, "  %s\n", hint)
		}
		again, err := w.yesNo("Save it anyway?", false)
		if err != nil {
			return err
		}
		if again {
			break
		}
	}
	save(secrets.KeySlackAppToken, tok)

	var ids config.UserIDs
	if member != "" {
		ids = config.UserIDs{member}
	} else {
		for len(ids) == 0 {
			line, err := w.required("Slack member IDs allowed to answer, comma-separated (Profile > ... > Copy member ID)")
			if err != nil {
				return err
			}
			for _, p := range strings.Split(line, ",") {
				if p = strings.TrimSpace(p); config.ValidSlackUserID(p) {
					ids = append(ids, p)
				} else if p != "" {
					pf(w.out, "✗ %q is not a member ID (U... or W...); ignored.\n", p)
				}
			}
		}
	}
	if member != "" && !config.ValidSlackUserID(member) {
		pf(w.out, "! %q does not look like a member ID (U... or W...): no one can answer until channels.slack.allowed_user_ids lists valid IDs.\n", member)
	}
	cfg.Channels.Slack.AllowedUserIDs = ids
	cfg.Replies.Enabled = true
	pf(w.out, "✓ Replies enabled; allowed to answer from Slack: %s.\n", strings.Join(ids, ", "))
	return nil
}

func (w *wizard) telegram(cfg *config.Config, hc *http.Client, save func(key, value string)) error {
	cfg.Channels.Telegram.Enabled = true
	var token, username string
	for {
		var err error
		token, err = w.required("Telegram bot token from @BotFather (input is echoed)")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		username, err = telegram.New(token, "", append(telegramOpts(), telegram.WithHTTPClient(hc))...).GetMe(ctx)
		cancel()
		if err != nil {
			pf(w.out, "✗ Token check failed: %s\n", cleanText(err))
			continue
		}
		break
	}
	pf(w.out, "✓ Bot is @%s.\n", username)
	save(secrets.KeyTelegramBotToken, token)

	n := telegram.New(token, "", append(telegramOpts(), telegram.WithHTTPClient(hc))...)
	pf(w.out, "Now open Telegram and send /start to @%s. Waiting up to %s...\n", username, telegramDiscoverTimeout)
	up, err := n.DiscoverChatID(context.Background(), telegramDiscoverTimeout)
	if err == nil {
		who := up.FirstName
		if up.Username != "" {
			who = "@" + up.Username + " / " + up.FirstName
		}
		pf(w.out, "Got a message from %s, chat %d.\n", who, up.ChatID)
		ok, err := w.yesNo("Use this chat?", true)
		if err != nil {
			return err
		}
		if ok {
			cfg.Channels.Telegram.ChatID = config.ChatID(fmt.Sprint(up.ChatID))
			return nil
		}
	} else {
		pf(w.out, "! %s\n", cleanText(err))
	}
	id, err := w.required("Enter your chat ID manually")
	if err != nil {
		return err
	}
	cfg.Channels.Telegram.ChatID = config.ChatID(id)
	return nil
}

func (w *wizard) noise(cfg *config.Config) error {
	n := &cfg.Noise
	pf(w.out, "Noise defaults: only alert when you are away (idle > %s), skip tasks shorter than %s, dedupe within %s, at most %s.\n",
		n.AwayIdleThreshold.D(), n.MinTaskDuration.D(), n.DedupeWindow.D(), n.RateLimit)
	keep, err := w.yesNo("Keep these defaults?", true)
	if err != nil || keep {
		return err
	}
	if n.OnlyWhenAway, err = w.yesNo("Only alert when you are away from the keyboard?", n.OnlyWhenAway); err != nil {
		return err
	}
	if n.OnlyWhenAway {
		if err := w.duration("Away idle threshold", &n.AwayIdleThreshold); err != nil {
			return err
		}
	}
	return w.duration("Minimum task duration for 'finished' alerts", &n.MinTaskDuration)
}

func (w *wizard) duration(prompt string, d *config.Duration) error {
	for {
		s, err := w.ask(prompt, d.D().String())
		if err != nil {
			return err
		}
		if err := d.UnmarshalText([]byte(s)); err != nil {
			pf(w.out, "Invalid duration (try 30s or 2m).\n")
			continue
		}
		return nil
	}
}

// Injectable for tests.
var (
	lookPathFn   = exec.LookPath
	executableFn = os.Executable
	statFn       = os.Stat
)

// chooseHookBinary picks the executable init's hook install should use and
// returns the args for runInstall. Order: (1) an explicit binary path already
// used by hookbell entries in settings (data), (2) the bare default when
// hookbell is on PATH, (3) the running executable's absolute path. skip is
// set (with a reason in note) when no usable binary exists.
func chooseHookBinary(data []byte, lookPath func(string) (string, error), executable func() (string, error)) (args []string, desc string, skip bool, note string) {
	var missing string
	for _, b := range install.Inspect(data).Binaries {
		if !strings.ContainsAny(b, `/\`) {
			continue
		}
		if fi, err := statFn(b); err != nil || fi.IsDir() {
			if missing == "" {
				missing = fmt.Sprintf("note: the binary %s used by your existing hooks does not exist; choosing another.", b)
			}
			continue
		}
		return []string{"--binary", b}, b, false, ""
	}
	if _, err := lookPath(install.DefaultBinary); err == nil {
		return nil, install.DefaultBinary + " (from PATH)", false, missing
	}
	exe, err := executable()
	if err != nil {
		return nil, "", true, joinNote(missing, "cannot determine the running executable: "+err.Error())
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if err := install.CheckBinaryName(exe); err != nil {
		return nil, "", true, joinNote(missing, fmt.Sprintf("%s is not on PATH and the running executable (%s) is not named hookbell: %v", install.DefaultBinary, exe, err))
	}
	return []string{"--binary", exe}, exe, false, missing
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

func (w *wizard) installHooks() {
	data, _ := os.ReadFile(install.SettingsPath())
	args, desc, skip, note := chooseHookBinary(data, lookPathFn, executableFn)
	if skip {
		pf(w.out, "Skipping the hook install: %s.\nRename or copy the binary to a file named hookbell, then run `hookbell install --binary /path/to/hookbell`.\n", note)
		return
	}
	if note != "" {
		pf(w.out, "%s\n", note)
	}
	pf(w.out, "Installing hooks that run: %s\n", desc)
	runInstall(args, w.out, w.out)
}
