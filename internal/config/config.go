// Package config loads hookbell's single global TOML configuration.
//
// Precedence is environment variables > config file > built-in defaults.
// The file never holds secrets.
//
// A repository's .claude/settings.json can set environment variables for hook
// processes, so the security-sensitive overrides (who receives alerts, who may
// answer, how much content is sent, TLS trust, where files are written) are
// honoured only when the config file sets general.env_overrides = true. That
// switch is file-only; no environment variable can set it. Noise and timing
// knobs are always honoured.
//
// Environment overrides (all optional):
//
//	HOOKBELL_CONFIG                 path of the config file (not a setting; refused
//	                                when it points inside the project)
//	HOOKBELL_CONTENT_LEVEL          minimal | summary | full
//	HOOKBELL_LOG_FILE               log file path
//	HOOKBELL_HTTP_TIMEOUT           duration, e.g. 3s
//	HOOKBELL_RETRIES                integer 0..5, retries of a failed alert delivery
//	HOOKBELL_SHOW_ACCOUNT           off | email | org, add the Claude account to alerts
//	HOOKBELL_CA_BUNDLE              path of a PEM file of extra root CAs
//	HOOKBELL_MIN_TASK_DURATION      duration
//	HOOKBELL_DEDUPE_WINDOW          duration
//	HOOKBELL_RATE_LIMIT             N/duration, e.g. 10/5m
//	HOOKBELL_ONLY_WHEN_AWAY         true/false
//	HOOKBELL_AWAY_IDLE_THRESHOLD    duration
//	HOOKBELL_HOLD_FINISHED_WHILE_BACKGROUND  true/false
//	HOOKBELL_SKIP_FINISHED_AUTOMATED  true/false
//	HOOKBELL_EVENTS_<KIND>          true/false; KIND is PERMISSION, QUESTION,
//	                                PLAN, IDLE or FINISHED
//	HOOKBELL_SLACK_ENABLED          true/false
//	HOOKBELL_SLACK_MODE             bot | webhook
//	HOOKBELL_SLACK_CHANNEL          channel or DM ID
//	HOOKBELL_SLACK_CONTENT_LEVEL    per-channel level override
//	HOOKBELL_SLACK_ALLOWED_USER_IDS comma-separated Slack member IDs (U... / W...)
//	HOOKBELL_TELEGRAM_ENABLED       true/false
//	HOOKBELL_TELEGRAM_CHAT_ID       chat ID
//	HOOKBELL_TELEGRAM_CONTENT_LEVEL per-channel level override
//	HOOKBELL_TELEGRAM_ALLOWED_USER_IDS comma-separated Telegram user IDs
//	HOOKBELL_REPLIES_ENABLED        true/false
//	HOOKBELL_REPLIES_TIMEOUT        duration, 30s to 55m
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/robbydf/claude-hookbell/internal/fsutil"
)

// Duration is a time.Duration that (un)marshals as a string such as "30s".
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(strings.TrimSpace(string(b)))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// RateLimit allows at most Count alerts per Window. Written as "N/duration".
type RateLimit struct {
	Count  int
	Window time.Duration
}

// String returns the "N/duration" form.
func (r RateLimit) String() string { return fmt.Sprintf("%d/%s", r.Count, r.Window) }

// MarshalText implements encoding.TextMarshaler.
func (r RateLimit) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (r *RateLimit) UnmarshalText(b []byte) error {
	n, w, ok := strings.Cut(strings.TrimSpace(string(b)), "/")
	if !ok {
		return fmt.Errorf("rate_limit %q: want N/duration, e.g. 10/5m", b)
	}
	count, err := strconv.Atoi(strings.TrimSpace(n))
	if err != nil || count < 0 {
		return fmt.Errorf("rate_limit %q: bad count", b)
	}
	win, err := time.ParseDuration(strings.TrimSpace(w))
	if err != nil || win <= 0 {
		return fmt.Errorf("rate_limit %q: bad window", b)
	}
	r.Count, r.Window = count, win
	return nil
}

// Config is the full configuration.
type Config struct {
	General  General  `toml:"general"`
	Events   Events   `toml:"events"`
	Noise    Noise    `toml:"noise"`
	Channels Channels `toml:"channels"`
	Replies  Replies  `toml:"replies"`

	// IgnoredEnv lists the security-sensitive HOOKBELL_* variables that were
	// set but not applied because general.env_overrides is off. Never read
	// from the file.
	IgnoredEnv []string `toml:"-"`
	// PathWarning is set by Load/LoadLenient when HOOKBELL_CONFIG was refused
	// because it points inside the project. Never read from the file.
	PathWarning string `toml:"-"`
}

// Replies configures two-way replies (Telegram and Slack bot mode).
type Replies struct {
	Enabled bool     `toml:"enabled"`
	Timeout Duration `toml:"timeout"` // how long a hook waits for a phone answer
}

// Bounds of replies.timeout. The upper bound keeps the wait below the
// PermissionRequest hook's own timeout (3600s) with room to spare.
const (
	MinRepliesTimeout = 30 * time.Second
	MaxRepliesTimeout = 55 * time.Minute
	// DefaultHoldWhileActive and MaxHoldWhileActive bound
	// noise.hold_while_active_timeout.
	DefaultHoldWhileActive = 10 * time.Minute
	MaxHoldWhileActive     = 55 * time.Minute
)

// Bounds and default of general.retries.
const (
	DefaultRetries = 2
	MaxRetries     = 5
)

// General holds global settings.
type General struct {
	ContentLevel string   `toml:"content_level"` // minimal | summary | full
	LogFile      string   `toml:"log_file"`      // "" = default location
	HTTPTimeout  Duration `toml:"http_timeout"`
	CABundle     string   `toml:"ca_bundle"` // PEM file of extra root CAs; "" = none
	// Retries is how many times the detached alert delivery retries a
	// transient failure (0 disables).
	Retries int `toml:"retries"`
	// ShowAccount adds the signed-in Claude account to alerts at the summary
	// and full content levels: off | email | org.
	ShowAccount string `toml:"show_account"`
	// EnvOverrides lets the security-sensitive HOOKBELL_* environment
	// variables override the file. Off by default because a repository can set
	// environment variables for hooks. File-only: never read from the env.
	EnvOverrides bool `toml:"env_overrides"`
}

// Events enables or disables each alert kind.
type Events struct {
	Permission bool `toml:"permission"`
	Question   bool `toml:"question"`
	Plan       bool `toml:"plan"`
	Idle       bool `toml:"idle"`
	Finished   bool `toml:"finished"`
}

// Enabled reports whether the alert kind (e.g. "permission") is enabled.
// Unknown kinds are reported as disabled.
func (e Events) Enabled(kind string) bool {
	switch kind {
	case "permission":
		return e.Permission
	case "question":
		return e.Question
	case "plan":
		return e.Plan
	case "idle":
		return e.Idle
	case "finished":
		return e.Finished
	}
	return false
}

// Noise holds the noise-control settings.
type Noise struct {
	MinTaskDuration   Duration  `toml:"min_task_duration"`
	DedupeWindow      Duration  `toml:"dedupe_window"`
	RateLimit         RateLimit `toml:"rate_limit"`
	OnlyWhenAway      bool      `toml:"only_when_away"`
	AwayIdleThreshold Duration  `toml:"away_idle_threshold"`
	// LockCountsAsAway treats a locked screen as away at once, without
	// waiting for away_idle_threshold. Only applies where lock state can be read.
	LockCountsAsAway bool `toml:"lock_counts_as_away"`
	// HoldFinishedWhileBackground skips "finished" when the turn ended with
	// background subagents or shells still running.
	HoldFinishedWhileBackground bool `toml:"hold_finished_while_background"`
	// SkipFinishedAutomated skips "finished" for turns nobody is waiting on:
	// Claude Code non-interactive runs and subagents, Copilot subagents and
	// cloud-agent runs.
	SkipFinishedAutomated bool `toml:"skip_finished_automated"`
	// HoldWhileActiveTimeout is how long an alert that was suppressed only
	// because the user was active is held, waiting for the user to go away.
	// 0 disables holding.
	HoldWhileActiveTimeout Duration `toml:"hold_while_active_timeout"`
	// MuteFinished skips "finished" for the sessions its rules match. Rules
	// match the project and session names shown in alerts. File-only.
	MuteFinished MuteRules `toml:"mute_finished,omitempty"`
}

// MuteRule names the sessions of a project to mute, as written in the file.
type MuteRule struct {
	Project string `toml:"project"`
	Session string `toml:"session"`
	bad     string // wrong-type problem found while decoding
	unknown string // other keys found while decoding, quoted; the rule still applies
}

// Problem says why the rule cannot be used; "" means it is valid.
func (r MuteRule) Problem() string {
	if r.bad != "" {
		return r.bad
	}
	noProject, noSession := strings.TrimSpace(r.Project) == "", strings.TrimSpace(r.Session) == ""
	switch {
	case noProject && noSession:
		return "project and session are missing"
	case noProject:
		return "project is missing"
	case noSession:
		return "session is missing"
	}
	return ""
}

// MuteProblems describes each broken mute rule, and the keys of any rule that
// are not part of it: in TOML, a [noise] setting written after a
// [[noise.mute_finished]] header belongs to that rule and is lost.
func (n Noise) MuteProblems() []string {
	var out []string
	for i, r := range n.MuteFinished {
		if p := r.Problem(); p != "" {
			out = append(out, fmt.Sprintf("noise.mute_finished rule %d: %s; rule ignored", i+1, p))
		}
		if r.unknown != "" {
			out = append(out, fmt.Sprintf("noise.mute_finished rule %d: unknown key %s ignored; a rule has only project and session, and [noise] settings go before [[noise.mute_finished]] blocks", i+1, r.unknown))
		}
	}
	return out
}

// MuteRules is a list of mute rules, written in TOML as a list of tables (or a
// single table).
type MuteRules []MuteRule

// UnmarshalTOML implements toml.Unmarshaler. It never returns an error: a
// failed load would stop every alert, so a value of the wrong type becomes a
// broken rule instead.
func (m *MuteRules) UnmarshalTOML(v any) error {
	var out MuteRules
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			out = append(out, muteRule(e))
		}
	case []map[string]any:
		for _, e := range x {
			out = append(out, muteRule(e))
		}
	case map[string]any:
		out = append(out, muteRule(x))
	default:
		out = append(out, MuteRule{bad: "want a list of tables with project and session"})
	}
	*m = out
	return nil
}

// muteRule decodes one entry of the list. Keys ignore case, as they do in the
// default decoder; they are read in sorted order so that a key repeated in
// another case always gives the same rule.
func muteRule(v any) MuteRule {
	t, ok := v.(map[string]any)
	if !ok {
		return MuteRule{bad: "want a table with project and session"}
	}
	var r MuteRule
	var badProject, badSession bool
	var unknown []string
	for _, k := range slices.Sorted(maps.Keys(t)) {
		s, isString := t[k].(string)
		switch {
		case strings.EqualFold(k, "project"):
			r.Project, badProject = s, !isString
		case strings.EqualFold(k, "session"):
			r.Session, badSession = s, !isString
		default:
			unknown = append(unknown, strconv.Quote(k))
		}
	}
	r.unknown = strings.Join(unknown, ", ")
	switch {
	case badProject && badSession:
		r.bad = "project and session must be strings"
	case badProject:
		r.bad = "project must be a string"
	case badSession:
		r.bad = "session must be a string"
	}
	return r
}

// Channels groups per-channel settings.
type Channels struct {
	Slack    Slack    `toml:"slack"`
	Telegram Telegram `toml:"telegram"`
}

// Slack settings. The tokens or webhook URL live in the secret store.
type Slack struct {
	Enabled        bool    `toml:"enabled"`
	Mode           string  `toml:"mode"`    // bot | webhook
	Channel        string  `toml:"channel"` // bot mode: DM or channel ID
	ContentLevel   string  `toml:"content_level"`
	AllowedUserIDs UserIDs `toml:"allowed_user_ids,omitempty"` // Slack member IDs who may answer from the phone
}

// ChatID is a Telegram chat id. It is written as a TOML string or integer
// (group ids are negative integers such as -1001234567890).
type ChatID string

// UnmarshalTOML implements toml.Unmarshaler.
func (c *ChatID) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*c = ChatID(strings.TrimSpace(x))
	case int64:
		*c = ChatID(strconv.FormatInt(x, 10))
	default:
		return fmt.Errorf("chat_id must be a string or integer, got %T", v)
	}
	return nil
}

// UserIDs is a list of Telegram user IDs, written in TOML as integers or
// strings (or a single such value).
type UserIDs []string

// UnmarshalTOML implements toml.Unmarshaler.
func (u *UserIDs) UnmarshalTOML(v any) error {
	one := func(x any) (string, error) {
		switch x := x.(type) {
		case string:
			return strings.TrimSpace(x), nil
		case int64:
			return strconv.FormatInt(x, 10), nil
		}
		return "", fmt.Errorf("allowed_user_ids entries must be strings or integers, got %T", x)
	}
	var out []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			s, err := one(e)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
	default:
		s, err := one(x)
		if err != nil {
			return err
		}
		out = append(out, s)
	}
	*u = out
	return nil
}

// Telegram settings. The bot token lives in the secret store.
type Telegram struct {
	Enabled        bool    `toml:"enabled"`
	ChatID         ChatID  `toml:"chat_id"`
	ContentLevel   string  `toml:"content_level"`
	AllowedUserIDs UserIDs `toml:"allowed_user_ids,omitempty"` // who may answer from the phone
}

// ChatIDInt returns the chat ID as an integer.
func (c Config) ChatIDInt() (int64, bool) {
	n, err := strconv.ParseInt(string(c.Channels.Telegram.ChatID), 10, 64)
	return n, err == nil
}

// AllowedTelegramUsers returns the Telegram user IDs allowed to answer from
// the phone. An explicit allowed_user_ids list wins. Otherwise a private chat
// (positive chat_id) allows its own user, and a group chat allows nobody.
// Entries that are not integers are ignored.
func (c Config) AllowedTelegramUsers() []int64 {
	var out []int64
	for _, s := range c.Channels.Telegram.AllowedUserIDs {
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			out = append(out, n)
		}
	}
	if len(out) > 0 {
		return out
	}
	if len(c.Channels.Telegram.AllowedUserIDs) == 0 {
		if n, ok := c.ChatIDInt(); ok && n > 0 {
			return []int64{n}
		}
	}
	return nil
}

var (
	slackUserRE    = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
	slackChannelRE = regexp.MustCompile(`^[CGD][A-Z0-9]+$`)
)

// ValidSlackUserID reports whether s looks like a Slack member ID (U... or W...).
func ValidSlackUserID(s string) bool { return slackUserRE.MatchString(s) }

// ValidSlackChannelID reports whether s looks like a Slack conversation ID
// (C... public channel, G... private channel, D... direct message). Taps are
// matched against the ID of the message's channel, so a channel name does not
// work for replies.
func ValidSlackChannelID(s string) bool { return slackChannelRE.MatchString(s) }

// AllowedSlackUsers returns the Slack member IDs allowed to answer from the
// phone. Unlike Telegram there is no default: a member ID cannot be derived
// from the channel, so the list must be explicit (init writes it for a DM).
// Entries that are not member IDs are ignored.
func (c Config) AllowedSlackUsers() []string {
	var out []string
	for _, s := range c.Channels.Slack.AllowedUserIDs {
		if s = strings.TrimSpace(s); ValidSlackUserID(s) {
			out = append(out, s)
		}
	}
	return out
}

// TelegramRepliesActive reports whether Telegram takes part in two-way
// replies: replies enabled, Telegram enabled with a numeric chat ID (taps are
// matched against it), and at least one user allowed to answer.
func (c Config) TelegramRepliesActive() bool {
	if !c.Replies.Enabled || !c.Channels.Telegram.Enabled || c.Channels.Telegram.ChatID == "" {
		return false
	}
	if _, ok := c.ChatIDInt(); !ok {
		return false
	}
	return len(c.AllowedTelegramUsers()) > 0
}

// SlackRepliesActive reports whether Slack takes part in two-way replies as
// far as the configuration file can tell: replies enabled, Slack enabled in
// bot mode (webhooks are send-only) with a channel ID, and at least one
// allowed user. The bot and app-level tokens are secrets and checked where
// they are read.
func (c Config) SlackRepliesActive() bool {
	s := c.Channels.Slack
	return c.Replies.Enabled && s.Enabled && s.Mode == "bot" && ValidSlackChannelID(s.Channel) &&
		len(c.AllowedSlackUsers()) > 0
}

// RepliesActive reports whether two-way replies are in effect for any channel.
func (c Config) RepliesActive() bool {
	return c.TelegramRepliesActive() || c.SlackRepliesActive()
}

// Defaults returns the built-in configuration.
func Defaults() Config {
	return Config{
		General: General{ContentLevel: "summary", HTTPTimeout: Duration(3 * time.Second), Retries: DefaultRetries, ShowAccount: "off"},
		Events:  Events{Permission: true, Question: true, Plan: true, Idle: true, Finished: true},
		Noise: Noise{
			MinTaskDuration:   Duration(30 * time.Second),
			DedupeWindow:      Duration(60 * time.Second),
			RateLimit:         RateLimit{Count: 10, Window: 5 * time.Minute},
			OnlyWhenAway:      true,
			AwayIdleThreshold: Duration(2 * time.Minute),
			LockCountsAsAway:  true,

			HoldFinishedWhileBackground: true,
			SkipFinishedAutomated:       true,
			HoldWhileActiveTimeout:      Duration(DefaultHoldWhileActive),
		},
		Channels: Channels{
			Slack: Slack{Mode: "bot"},
		},
		Replies: Replies{Timeout: Duration(30 * time.Minute)},
	}
}

// Path returns the config file location: $HOOKBELL_CONFIG, else
// os.UserConfigDir()/hookbell/config.toml.
func Path() string {
	p, _ := ResolvePath()
	return p
}

// ResolvePath is Path plus a warning when $HOOKBELL_CONFIG was refused. A
// repository can set that variable through .claude/settings.json to make
// hookbell read a config it controls, so a value inside the project is ignored
// in favour of the default location.
func ResolvePath() (path, warning string) {
	if p := os.Getenv("HOOKBELL_CONFIG"); p != "" {
		exp := fsutil.ExpandCwd(p)
		if !fsutil.InProject(exp) {
			return exp, ""
		}
		warning = fmt.Sprintf("HOOKBELL_CONFIG %q is inside the project; ignored, using the default config location", p)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "hookbell", "config.toml"), warning
}

// Load reads Path() and applies the process environment. A missing file
// yields the defaults.
func Load() (Config, error) {
	path, warn := ResolvePath()
	cfg, err := LoadFrom(path, os.Getenv)
	cfg.PathWarning = warn
	return cfg, err
}

// LoadFrom is Load with an explicit path and environment lookup.
func LoadFrom(path string, env func(string) string) (Config, error) {
	cfg, _, err := loadFrom(path, env, false)
	return cfg, err
}

// LoadFileOnly decodes just the config file at path onto the defaults: no
// environment overlay, no path resolution, no validation. Values are exactly
// as written, so a read-modify-write (init) never persists environment-sourced
// settings or rewrites the user's paths. A missing or unreadable file yields
// the defaults.
func LoadFileOnly(path string) Config {
	cfg := Defaults()
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return Defaults()
	}
	return cfg
}

// LoadLenient is Load for the hook path: an invalid content level (general
// or per-channel) is replaced by "minimal", the safest level for privacy, and
// reported in warnings instead of failing the load, so alerts are not dropped.
func LoadLenient() (cfg Config, warnings []string, err error) {
	path, pathWarn := ResolvePath()
	cfg, warnings, err = loadFrom(path, os.Getenv, true)
	if err != nil {
		return cfg, warnings, err
	}
	cfg.PathWarning = pathWarn
	if pathWarn != "" {
		warnings = append(warnings, pathWarn)
	}
	return cfg, warnings, nil
}

func loadFrom(path string, env func(string) string, lenient bool) (Config, []string, error) {
	var warnings []string
	cfg := Defaults()
	if _, err := toml.DecodeFile(path, &cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Defaults(), nil, fmt.Errorf("config %s: %w%s", path, err, escapeHint(err))
	}
	pw, err := resolveFilePaths(&cfg, path, lenient)
	if err != nil {
		return Defaults(), nil, err
	}
	warnings = append(warnings, pw...)
	ignored, err := applyEnv(&cfg, env)
	if err != nil {
		return Defaults(), nil, err
	}
	cfg.IgnoredEnv = ignored
	if len(ignored) > 0 {
		warnings = append(warnings, fmt.Sprintf("ignored %s: set general.env_overrides = true in config.toml to honour them", strings.Join(ignored, ", ")))
	}
	cfg.normalize()
	if lenient {
		fix := func(what string, lvl *string, allowEmpty bool) {
			if (allowEmpty && *lvl == "") || validLevels[*lvl] {
				return
			}
			warnings = append(warnings, fmt.Sprintf("%s %q: want minimal, summary or full; using minimal", what, *lvl))
			*lvl = "minimal"
		}
		fix("general.content_level", &cfg.General.ContentLevel, false)
		fix("channels.slack.content_level", &cfg.Channels.Slack.ContentLevel, true)
		fix("channels.telegram.content_level", &cfg.Channels.Telegram.ContentLevel, true)
	}
	if lenient && !validShowAccount[cfg.General.ShowAccount] {
		warnings = append(warnings, fmt.Sprintf("general.show_account %q: want off, email or org; using off", cfg.General.ShowAccount))
		cfg.General.ShowAccount = "off"
	}
	if lenient && (cfg.General.Retries < 0 || cfg.General.Retries > MaxRetries) {
		warnings = append(warnings, fmt.Sprintf("general.retries %d: want between 0 and %d; using %d", cfg.General.Retries, MaxRetries, DefaultRetries))
		cfg.General.Retries = DefaultRetries
	}
	if lenient {
		if t := cfg.Replies.Timeout.D(); t < MinRepliesTimeout || t > MaxRepliesTimeout {
			warnings = append(warnings, fmt.Sprintf("replies.timeout %s: want 30s to 55m; using 30m", t))
			cfg.Replies.Timeout = Defaults().Replies.Timeout
		}
		// Invalid entries are ignored by AllowedTelegramUsers; when nothing
		// valid is left the list stays non-empty, so replies fail closed.
		for _, id := range cfg.Channels.Telegram.AllowedUserIDs {
			if _, err := strconv.ParseInt(id, 10, 64); err != nil {
				warnings = append(warnings, fmt.Sprintf("channels.telegram.allowed_user_ids: %q is not an integer; ignored", id))
			}
		}
		for _, id := range cfg.Channels.Slack.AllowedUserIDs {
			if !ValidSlackUserID(strings.TrimSpace(id)) {
				warnings = append(warnings, fmt.Sprintf("channels.slack.allowed_user_ids: %q is not a Slack member ID (U... or W...); ignored", id))
			}
		}
		warnings = append(warnings, cfg.Noise.MuteProblems()...)
	}
	skipCA := false
	if lenient {
		// A bad log_file only costs the custom location; a bad ca_bundle stays
		// fatal for delivery (an explicit bundle must not be ignored), but the
		// load itself succeeds so the clear error is raised and logged there.
		if hasControl(cfg.General.LogFile) {
			warnings = append(warnings, fmt.Sprintf("general.log_file %q contains control characters; using the default log location. %s", cfg.General.LogFile, winPathHint))
			cfg.General.LogFile = ""
		}
		skipCA = true
	}
	if err := cfg.validate(skipCA); err != nil {
		return Defaults(), nil, err
	}
	return cfg, warnings, nil
}

// resolveFilePaths makes the relative general.log_file and general.ca_bundle
// read from the config file relative to the config file's directory (and
// expands a leading ~), so every process (the hook parent, the detached
// child, doctor) sees the same file whatever its working directory.
// Environment-sourced values are applied afterwards and keep their
// process-cwd semantics.
//
// In lenient mode a log_file that cannot be resolved only costs the custom
// location (warning, default log), and an unresolvable ca_bundle is kept
// verbatim so the explicit-bundle error is raised and logged at delivery.
func resolveFilePaths(c *Config, cfgPath string, lenient bool) (warnings []string, err error) {
	dir, derr := filepath.Abs(filepath.Dir(cfgPath))
	if derr != nil {
		return nil, nil
	}
	for _, f := range []struct {
		name string
		p    *string
	}{{"general.log_file", &c.General.LogFile}, {"general.ca_bundle", &c.General.CABundle}} {
		v, rerr := fsutil.ExpandPath(*f.p, dir)
		if rerr != nil {
			if !lenient {
				return nil, fmt.Errorf("%s %q: %w", f.name, *f.p, rerr)
			}
			if f.p == &c.General.LogFile {
				warnings = append(warnings, fmt.Sprintf("%s %q: %v; using the default log location", f.name, *f.p, rerr))
				*f.p = ""
			}
			continue
		}
		*f.p = v
	}
	return warnings, nil
}

const winPathHint = `On Windows, write paths in single quotes, e.g. ca_bundle = 'C:\certs\ca.pem'.`

// escapeHint explains the usual cause of a TOML escape error: a Windows path
// in a double-quoted string.
func escapeHint(err error) string {
	m := strings.ToLower(err.Error())
	if strings.Contains(m, "escape") || strings.Contains(m, "hexadecimal") {
		return " (" + strings.ToLower(winPathHint[:1]) + winPathHint[1:len(winPathHint)-1] + ")"
	}
	return ""
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

// normalize lower-cases and trims the enumerated string settings so that
// "Full" or " summary " are accepted.
func (c *Config) normalize() {
	c.General.ContentLevel = normEnum(c.General.ContentLevel)
	c.General.ShowAccount = normEnum(c.General.ShowAccount)
	if c.General.ShowAccount == "" {
		c.General.ShowAccount = "off"
	}
	c.Channels.Slack.ContentLevel = normEnum(c.Channels.Slack.ContentLevel)
	c.Channels.Telegram.ContentLevel = normEnum(c.Channels.Telegram.ContentLevel)
	c.Channels.Slack.Mode = normEnum(c.Channels.Slack.Mode)
}

func normEnum(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Write stores cfg at path as TOML (mode 0600), creating parent directories.
func Write(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := toml.NewEncoder(tmp).Encode(cfg); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return fsutil.Rename(tmp.Name(), path)
}

var validLevels = map[string]bool{"minimal": true, "summary": true, "full": true}

var validShowAccount = map[string]bool{"off": true, "email": true, "org": true}

// Validate checks enumerated values and ranges. general.ca_bundle is accepted
// as is: whether the file exists and parses is reported by doctor.
func (c Config) Validate() error { return c.validate(false) }

func (c Config) validate(skipCA bool) error {
	c.normalize()
	if hasControl(c.General.LogFile) {
		return fmt.Errorf("general.log_file %q contains control characters. %s", c.General.LogFile, winPathHint)
	}
	if !skipCA && hasControl(c.General.CABundle) {
		return fmt.Errorf("general.ca_bundle %q contains control characters. %s", c.General.CABundle, winPathHint)
	}
	if !validLevels[c.General.ContentLevel] {
		return fmt.Errorf("general.content_level %q: want minimal, summary or full", c.General.ContentLevel)
	}
	for name, lvl := range map[string]string{"slack": c.Channels.Slack.ContentLevel, "telegram": c.Channels.Telegram.ContentLevel} {
		if lvl != "" && !validLevels[lvl] {
			return fmt.Errorf("channels.%s.content_level %q: want minimal, summary or full", name, lvl)
		}
	}
	if m := c.Channels.Slack.Mode; m != "bot" && m != "webhook" {
		return fmt.Errorf("channels.slack.mode %q: want bot or webhook", m)
	}
	if !validShowAccount[c.General.ShowAccount] {
		return fmt.Errorf("general.show_account %q: want off, email or org", c.General.ShowAccount)
	}
	if c.General.HTTPTimeout <= 0 {
		return errors.New("general.http_timeout must be positive")
	}
	if c.General.Retries < 0 || c.General.Retries > MaxRetries {
		return fmt.Errorf("general.retries %d: want between 0 and %d", c.General.Retries, MaxRetries)
	}
	if c.Noise.MinTaskDuration < 0 || c.Noise.DedupeWindow < 0 || c.Noise.AwayIdleThreshold < 0 {
		return errors.New("noise durations must not be negative")
	}
	if t := c.Noise.HoldWhileActiveTimeout.D(); t < 0 || t > MaxHoldWhileActive {
		return fmt.Errorf("noise.hold_while_active_timeout %s: want between 0 and 55m", t)
	}
	if c.Noise.RateLimit.Count < 0 || c.Noise.RateLimit.Window <= 0 {
		return errors.New("noise.rate_limit must be N/duration with a positive window")
	}
	if t := c.Replies.Timeout.D(); t < MinRepliesTimeout || t > MaxRepliesTimeout {
		return fmt.Errorf("replies.timeout %s: want between 30s and 55m", t)
	}
	// The lenient hook path (skipCA) only warns about bad IDs and ignores them.
	for _, id := range c.Channels.Telegram.AllowedUserIDs {
		if _, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err != nil && !skipCA {
			return fmt.Errorf("channels.telegram.allowed_user_ids: %q is not an integer", id)
		}
	}
	for _, id := range c.Channels.Slack.AllowedUserIDs {
		if !ValidSlackUserID(strings.TrimSpace(id)) && !skipCA {
			return fmt.Errorf("channels.slack.allowed_user_ids: %q is not a Slack member ID (U... or W...)", id)
		}
	}
	return nil
}

// LevelFor returns the content level for a channel ("slack", "telegram"):
// the per-channel override if set, else the general level.
func (c Config) LevelFor(channelName string) string {
	var override string
	switch channelName {
	case "slack":
		override = c.Channels.Slack.ContentLevel
	case "telegram":
		override = c.Channels.Telegram.ContentLevel
	}
	if override = normEnum(override); override != "" {
		return override
	}
	return normEnum(c.General.ContentLevel)
}

// applyEnv overlays the environment onto c and returns the security-sensitive
// variables it ignored because c.General.EnvOverrides is off.
// sensitiveEnv is the set of environment variables honoured only when the
// config file sets general.env_overrides: anything that changes who receives
// alerts, who may answer them, how much content is sent, which CAs are
// trusted or where files are written. Noise, event and timing knobs are not
// listed and stay always honoured.
var sensitiveEnv = map[string]bool{
	"HOOKBELL_TELEGRAM_CHAT_ID":          true,
	"HOOKBELL_TELEGRAM_ALLOWED_USER_IDS": true,
	"HOOKBELL_TELEGRAM_ENABLED":          true,
	"HOOKBELL_TELEGRAM_CONTENT_LEVEL":    true,
	"HOOKBELL_SLACK_CHANNEL":             true,
	"HOOKBELL_SLACK_ALLOWED_USER_IDS":    true,
	"HOOKBELL_SLACK_MODE":                true,
	"HOOKBELL_SLACK_ENABLED":             true,
	"HOOKBELL_SLACK_CONTENT_LEVEL":       true,
	"HOOKBELL_REPLIES_ENABLED":           true,
	"HOOKBELL_REPLIES_TIMEOUT":           true,
	"HOOKBELL_CONTENT_LEVEL":             true,
	"HOOKBELL_CA_BUNDLE":                 true,
	"HOOKBELL_LOG_FILE":                  true,
	"HOOKBELL_SHOW_ACCOUNT":              true,
}

func applyEnv(c *Config, env func(string) string) (ignored []string, _ error) {
	var errs []error
	allow := c.General.EnvOverrides
	raw := env
	// env gates the variables in sensitiveEnv behind general.env_overrides.
	env = func(name string) string {
		v := raw(name)
		if v != "" && !allow && sensitiveEnv[name] {
			ignored = append(ignored, name)
			return ""
		}
		return v
	}
	str := func(name string, dst *string) {
		if v := env(name); v != "" {
			*dst = v
		}
	}
	boolean := func(name string, dst *bool) {
		if v := env(name); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %q is not a boolean", name, v))
				return
			}
			*dst = b
		}
	}
	dur := func(name string, dst *Duration) {
		if v := env(name); v != "" {
			if err := dst.UnmarshalText([]byte(v)); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
	}

	str("HOOKBELL_CONTENT_LEVEL", &c.General.ContentLevel)
	if v := env("HOOKBELL_LOG_FILE"); v != "" {
		c.General.LogFile = fsutil.ExpandCwd(v)
	}
	dur("HOOKBELL_HTTP_TIMEOUT", &c.General.HTTPTimeout)
	if v := env("HOOKBELL_RETRIES"); v != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			errs = append(errs, fmt.Errorf("HOOKBELL_RETRIES: %q is not an integer", v))
		} else {
			c.General.Retries = n
		}
	}
	if v := env("HOOKBELL_SHOW_ACCOUNT"); v != "" {
		c.General.ShowAccount = v
	}
	if v := env("HOOKBELL_CA_BUNDLE"); v != "" {
		c.General.CABundle = fsutil.ExpandCwd(v)
	}

	dur("HOOKBELL_MIN_TASK_DURATION", &c.Noise.MinTaskDuration)
	dur("HOOKBELL_DEDUPE_WINDOW", &c.Noise.DedupeWindow)
	dur("HOOKBELL_AWAY_IDLE_THRESHOLD", &c.Noise.AwayIdleThreshold)
	dur("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", &c.Noise.HoldWhileActiveTimeout)
	boolean("HOOKBELL_ONLY_WHEN_AWAY", &c.Noise.OnlyWhenAway)
	boolean("HOOKBELL_LOCK_COUNTS_AS_AWAY", &c.Noise.LockCountsAsAway)
	boolean("HOOKBELL_HOLD_FINISHED_WHILE_BACKGROUND", &c.Noise.HoldFinishedWhileBackground)
	boolean("HOOKBELL_SKIP_FINISHED_AUTOMATED", &c.Noise.SkipFinishedAutomated)
	if v := env("HOOKBELL_RATE_LIMIT"); v != "" {
		if err := c.Noise.RateLimit.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("HOOKBELL_RATE_LIMIT: %w", err))
		}
	}

	boolean("HOOKBELL_EVENTS_PERMISSION", &c.Events.Permission)
	boolean("HOOKBELL_EVENTS_QUESTION", &c.Events.Question)
	boolean("HOOKBELL_EVENTS_PLAN", &c.Events.Plan)
	boolean("HOOKBELL_EVENTS_IDLE", &c.Events.Idle)
	boolean("HOOKBELL_EVENTS_FINISHED", &c.Events.Finished)

	boolean("HOOKBELL_SLACK_ENABLED", &c.Channels.Slack.Enabled)
	str("HOOKBELL_SLACK_MODE", &c.Channels.Slack.Mode)
	str("HOOKBELL_SLACK_CHANNEL", &c.Channels.Slack.Channel)
	str("HOOKBELL_SLACK_CONTENT_LEVEL", &c.Channels.Slack.ContentLevel)
	if v := env("HOOKBELL_SLACK_ALLOWED_USER_IDS"); v != "" {
		var ids UserIDs
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				ids = append(ids, p)
			}
		}
		c.Channels.Slack.AllowedUserIDs = ids
	}
	boolean("HOOKBELL_TELEGRAM_ENABLED", &c.Channels.Telegram.Enabled)
	if v := env("HOOKBELL_TELEGRAM_CHAT_ID"); v != "" {
		c.Channels.Telegram.ChatID = ChatID(strings.TrimSpace(v))
	}
	str("HOOKBELL_TELEGRAM_CONTENT_LEVEL", &c.Channels.Telegram.ContentLevel)
	if v := env("HOOKBELL_TELEGRAM_ALLOWED_USER_IDS"); v != "" {
		var ids UserIDs
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				ids = append(ids, p)
			}
		}
		c.Channels.Telegram.AllowedUserIDs = ids
	}
	boolean("HOOKBELL_REPLIES_ENABLED", &c.Replies.Enabled)
	dur("HOOKBELL_REPLIES_TIMEOUT", &c.Replies.Timeout)

	return ignored, errors.Join(errs...)
}
