package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/account"
	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/filter"
	"github.com/robbydf/claude-hookbell/internal/fsutil"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	kindSessionStart = "session-start"
	deliverDeadline  = 20 * time.Second
	// gitTimeout bounds one project/branch lookup; generous for slow disks, WSL and AV scanners.
	gitTimeout = 5 * time.Second

	// holdPoll is how often a held alert re-checks idle time and staleness.
	holdPoll = 5 * time.Second
	// holdProbeTimeout bounds one idle probe, so a hung probe cannot eat the
	// whole hold.
	holdProbeTimeout = 10 * time.Second
	// maxLiveHolds caps concurrent holders (state.Holding records). Beyond it
	// an alert gets one away check, as without holding.
	maxLiveHolds = 20
)

// retrySleep and retryJitter are test seams for the delivery retry timing; nil
// means a real timer and random jitter.
var (
	retrySleep  func(ctx context.Context, d time.Duration) error
	retryJitter func() time.Duration
)

// holdSleep and holdNow are test seams for holding an alert while the user is
// active; nil means a real timer and the real clock.
var (
	holdSleep func(d time.Duration)
	holdNow   func() time.Time
)

func holdClock() time.Time {
	if holdNow != nil {
		return holdNow()
	}
	return time.Now()
}

func holdWait(d time.Duration) {
	if holdSleep != nil {
		holdSleep(d)
		return
	}
	time.Sleep(d)
}

// spool is the on-disk hand-off from the hook parent to the detached child.
type spool struct {
	Alert          event.Alert `json:"alert"`
	TranscriptPath string      `json:"transcript_path,omitempty"`
	// Tool is the tool the alert is about, used to match a finished tool call
	// to a held alert. Empty when unknown.
	Tool string `json:"tool,omitempty"`
}

// permissionMessage matches the Notification text of a permission prompt.
var permissionMessage = regexp.MustCompile(`^Claude needs your permission to use (.+)$`)

// alertTool returns the tool a held alert is about: the tool of a PreToolUse
// question or plan, or the tool named in a permission_prompt Notification.
func alertTool(log *logx.Logger, a event.Alert) string {
	if a.Tool != "" {
		return a.Tool
	}
	if a.Kind != event.KindPermission {
		return ""
	}
	if m := permissionMessage.FindStringSubmatch(strings.TrimSpace(a.Message)); m != nil {
		return strings.TrimSpace(m[1])
	}
	log.Debug("permission message did not match, any finished tool will cancel a hold")
	return ""
}

// recordAlertSignals notes a handled alert for the staleness checks of held
// alerts of the same session. Call it only for alerts this hook owns (after
// handledByRespond and the background-hold return).
func recordAlertSignals(log *logx.Logger, st *state.Store, a event.Alert) {
	err := st.Update(func(s *state.State) error {
		switch a.Kind {
		case event.KindPermission, event.KindQuestion, event.KindPlan:
			// Only prompts supersede held alerts (filter.Stale), so a later
			// idle or finished alert must not overwrite the newest prompt.
			s.LastAlert[a.SessionID] = state.AlertRecord{Time: a.Time, Kind: string(a.Kind)}
		}
		if a.Kind == event.KindFinished {
			s.LastFinished[a.SessionID] = a.Time
		}
		return nil
	})
	if err != nil && !errors.Is(err, state.ErrNoCacheDir) {
		log.Error("record alert signals", "err", err)
	}
}

// runHook is the hot path. It always returns 0 and never writes to stderr.
// Only "hook respond" may write to stdout (a PermissionRequest decision);
// every other kind prints nothing, because its stdout can be injected into
// Claude's context.
func runHook(args []string, stdin io.Reader, stdout io.Writer) int {
	log := logger(fsutil.ExpandCwd(os.Getenv("HOOKBELL_LOG_FILE")))
	defer func() {
		if r := recover(); r != nil {
			log.Error("panic in hook", "panic", fmt.Sprint(r))
		}
	}()

	var kind, deliverFile, hostArg string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--deliver" && i+1 < len(args):
			deliverFile = args[i+1]
			i++
		case args[i] == "--host":
			// Last occurrence wins; a missing value is an unknown host.
			hostArg = "(missing)"
			if i+1 < len(args) {
				hostArg = args[i+1]
				i++
			}
		case kind == "":
			kind = args[i]
		}
	}
	host, err := event.ParseHost(hostArg)
	if err != nil {
		log.Error("unknown host", "host", hostArg, "err", err)
		drainInput(stdin)
		return 0
	}
	if host != event.HostClaude && kind == kindRespond {
		// Only Claude has a respond hook; a stray one must print nothing.
		drainInput(stdin)
		return 0
	}

	if deliverFile != "" && !inSpoolDir(deliverFile) {
		log.Error("refusing spool file outside the spool directory")
		return 0
	}

	cfg, warnings, err := config.LoadLenient()
	if err != nil {
		log.Error("load config", "err", err)
		if deliverFile != "" {
			_ = os.Remove(deliverFile)
		} else if kind == kindRespond || kind == kindToolDone || host != event.HostClaude {
			drainInput(stdin)
		}
		return 0
	}
	log = logger(cfg.General.LogFile)
	for _, w := range warnings {
		log.Error("config warning", "detail", w)
	}
	logIgnoredOverrides(log)
	if why := state.IgnoredEnvReason(); why != "" {
		log.Error("ignoring state directory override", "detail", why)
	}

	if deliverFile != "" {
		deliverFromFile(cfg, log, deliverFile)
		return 0
	}
	switch kind {
	case kindRespond:
		runRespond(cfg, log, stdin, stdout)
	case kindToolDone:
		runToolDone(cfg, log, host, stdin)
	default:
		hookParent(cfg, log, host, kind, stdin)
	}
	return 0
}

func hookParent(cfg config.Config, log *logx.Logger, h event.Host, kind string, stdin io.Reader) {
	switch kind {
	case "permission", "idle", "question", "plan", "finished", "turn-start", kindSessionStart:
	default:
		log.Error("unknown hook kind", "kind", kind)
		return
	}
	if !h.SupportsKind(event.Kind(kind)) {
		log.Debug("suppressed", "kind", kind, "reason", "unsupported by host")
		drainInput(stdin)
		return
	}
	in, err := readHostInput(stdin, h)
	if err != nil {
		log.Error("parse hook input", "kind", kind, "err", err)
		return
	}
	if kind == "finished" || kind == "turn-start" {
		resolveSession(cfg, log, in.SessionID, time.Now())
	}
	if handledByRespond(cfg, log, h, kind, in, time.Now()) {
		log.Debug("handled by the respond hook", "kind", kind)
		return
	}
	st := state.OpenDefault()
	now := time.Now()

	switch kind {
	case "turn-start", kindSessionStart:
		err := st.Update(func(s *state.State) error {
			if kind == "turn-start" && in.SessionID != "" {
				filter.RecordTurnStart(s, in.SessionID, now)
			}
			if h == event.HostCopilot && in.SessionID != "" {
				if kind == kindSessionStart {
					s.RecordCopilotSessionStart(in.SessionID, now)
				} else {
					s.TouchCopilotSession(in.SessionID, now)
				}
			}
			if in.SessionTitle != "" && in.SessionID != "" {
				s.SessionTitles[in.SessionID] = state.SessionTitle{Title: in.SessionTitle, Seen: now}
			}
			return nil
		})
		if err != nil {
			if h == event.HostCopilot {
				log.Error("update state", "kind", kind, "err", err, "hint", "Copilot ✅ Done may be skipped for this session")
			} else {
				log.Error("update state", "kind", kind, "err", err)
			}
		}
		return
	}

	if kind == "finished" && cfg.Noise.HoldFinishedWhileBackground {
		// Background subagents/shells will wake the agent when they finish;
		// the Stop after that carries the real Done. Touch no state here so
		// that one is neither deduped nor treated as a short turn.
		if n := in.PendingBackground(); n > 0 {
			log.Debug("suppressed", "kind", kind, "reason", "background-pending", "pending", n)
			return
		}
	}
	if kind == "finished" && cfg.Noise.SkipFinishedAutomated {
		// Only the Copilot rule reads state; Claude's rules need none, which
		// keeps the Claude Done path free of the extra read. Touch no state.
		var snap state.State
		if h == event.HostCopilot {
			if s, err := st.Read(); err != nil {
				log.Debug("read state", "err", err)
			} else {
				snap = s
			}
		}
		if r := filter.Automated(h, in, os.Getenv, snap, now); r != "" {
			log.Debug("suppressed", "kind", kind, "reason", "automated", "detail", r)
			return
		}
	}
	if len(enabledChannels(cfg)) == 0 {
		log.Debug("no channels enabled")
		return
	}
	a := event.Build(event.Kind(kind), in, now)
	if filter.HoldEnabled(cfg) && a.SessionID != "" {
		recordAlertSignals(log, st, a)
	}
	snap, err := st.Read()
	if errors.Is(err, state.ErrNoCacheDir) {
		// No private state directory: alerts still go out, without dedupe,
		// rate-limit or short-turn filtering.
		log.Error("state unavailable, sending without dedupe or rate limit", "err", err)
		snap, err = state.State{}, nil
	}
	if err != nil {
		log.Error("read state", "err", err)
		return
	}
	if d := filter.Check(cfg, &snap, a, now); !d.Send {
		log.Debug("suppressed", "kind", kind, "reason", d.Reason)
		return
	}
	sp := spool{Alert: a, TranscriptPath: in.TranscriptPath, Tool: alertTool(log, a)}
	// The synchronous paths below run inside this hook process, which Claude
	// Code kills after its timeout, so they never hold an alert.
	if os.Getenv("HOOKBELL_NO_DETACH") == "1" {
		deliver(cfg, log, sp, false)
		return
	}
	if err := spawnDeliver(sp); err != nil {
		if errors.Is(err, errSpoolUnavailable) {
			// No trusted spool: deliver in this process rather than lose it.
			log.Error("spool unavailable, delivering synchronously", "err", err)
			deliver(cfg, log, sp, false)
			return
		}
		log.Error("spawn delivery", "err", err)
	}
}

// handledByRespond reports whether the PermissionRequest respond hook owns
// this alert, so the legacy hook must stay silent to avoid a duplicate. That
// is the case whenever replies are active for permission alerts and for
// question and plan alerts raised by PreToolUse, and the respond hook has run
// recently (so it is known to be installed; otherwise, e.g. after upgrading
// the binary without re-running install, nothing would alert). Elicitation
// questions (Notification) are not covered by the respond hook and stay legacy.
func handledByRespond(cfg config.Config, log *logx.Logger, h event.Host, kind string, in event.HookInput, now time.Time) bool {
	if h != event.HostClaude {
		return false // only Claude has a respond hook
	}
	if !cfg.RepliesActive() {
		return false
	}
	switch kind {
	case "permission":
	case "question", "plan":
		if !strings.EqualFold(in.HookEventName, "PreToolUse") {
			return false
		}
	default:
		return false
	}
	st := replyStore(cfg, log)
	if st == nil {
		return false // untrusted state: the one-way alerts stay on
	}
	snap, err := st.Read()
	return err == nil && snap.RespondActive(now)
}

// stdinTimeout bounds how long the hook waits for Claude Code's JSON; a stdin
// that never closes (a manual run on a terminal) must not hang forever.
const stdinTimeout = 5 * time.Second

func readInput(r io.Reader) (event.HookInput, error) {
	return readHostInput(r, event.HostClaude)
}

// readHostInput parses a hook payload with the adapter of host h.
func readHostInput(r io.Reader, h event.Host) (event.HookInput, error) {
	type res struct {
		in  event.HookInput
		err error
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- res{err: fmt.Errorf("panic reading input: %v", p)}
			}
		}()
		in, err := event.AdapterFor(h).Parse(r)
		ch <- res{in, err}
	}()
	select {
	case v := <-ch:
		return v.in, v.err
	case <-time.After(stdinTimeout):
		return event.HookInput{}, errors.New("timed out reading hook input")
	}
}

// drainInput discards what Claude Code writes to stdin (up to the 1 MiB cap)
// so an early return never leaves it with a broken pipe. It returns as soon as
// stdin reaches EOF and gives up after stdinTimeout, so a stdin that never
// closes cannot hang the hook.
func drainInput(r io.Reader) {
	if r == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(r, 1<<20))
	}()
	select {
	case <-done:
	case <-time.After(stdinTimeout):
	}
}

// cleanSpool removes spool files a crashed child never consumed.
func cleanSpool(dir string) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// errSpoolUnavailable means there is no trusted spool directory to hand the
// alert to a detached child through.
var errSpoolUnavailable = errors.New("spool directory unavailable")

// spoolDir is the spool directory next to the state directory, or "" when
// there is no state directory (never a shared temporary directory).
func spoolDir() string {
	d := state.Dir()
	if d == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(d), "spool")
}

// absSpoolDir is spoolDir made absolute, so the path handed to the detached
// child (which runs in another cwd) means the same thing there. It fails with
// errSpoolUnavailable when there is no spool directory.
func absSpoolDir() (string, error) {
	d := spoolDir()
	if d == "" {
		return "", fmt.Errorf("%w: %w", errSpoolUnavailable, state.ErrNoCacheDir)
	}
	return filepath.Abs(d)
}

// canonDir returns an absolute, cleaned, symlink-resolved form of p when
// possible.
func canonDir(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	return filepath.Clean(abs)
}

// inSpoolDir reports whether file lives directly in the spool directory.
func inSpoolDir(file string) bool {
	if spoolDir() == "" {
		return false
	}
	a, b := canonDir(filepath.Dir(file)), canonDir(spoolDir())
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// spawnDeliver writes sp to the spool and starts a detached child to deliver it.
func spawnDeliver(sp spool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := absSpoolDir()
	if err != nil {
		return err
	}
	// The spool must be a real directory owned by this user (mode 0700):
	// otherwise another user could plant or swap the alert file.
	if err := state.CheckTrustedDir(dir); err != nil {
		return fmt.Errorf("%w: %w", errSpoolUnavailable, err)
	}
	cleanSpool(dir)
	f, err := os.CreateTemp(dir, "alert-*.json")
	if err != nil {
		return err
	}
	name := f.Name()
	if err := json.NewEncoder(f).Encode(sp); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	cmd := deliverCmd(exe, name, dir)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return cmd.Process.Release()
}

// deliverCmd builds the detached child. Its working directory is the spool
// directory, so it never pins the project directory (on Windows a process's
// cwd cannot be deleted). Relative path env vars are made absolute first.
func deliverCmd(exe, name, dir string) *exec.Cmd {
	cmd := exec.Command(exe, "hook", "--deliver", name)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	env := os.Environ()
	for _, k := range []string{"HOOKBELL_CONFIG", "HOOKBELL_STATE_DIR", "HOOKBELL_CA_BUNDLE", "HOOKBELL_LOG_FILE", "NODE_EXTRA_CA_CERTS", "CLAUDE_CONFIG_DIR"} {
		// The child runs in another cwd: hand it the normalised value.
		if v := os.Getenv(k); v != "" {
			if abs := fsutil.ExpandCwd(v); abs != v {
				env = append(env, k+"="+abs)
			}
		}
	}
	if state.IgnoredEnvReason() != "" {
		// The child runs in another cwd and could judge the override
		// differently: hand it none, so both use the default directory.
		kept := env[:0:0]
		for _, e := range env {
			if !strings.HasPrefix(e, "HOOKBELL_STATE_DIR=") {
				kept = append(kept, e)
			}
		}
		env = kept
	}
	cmd.Env = env
	return cmd
}

func deliverFromFile(cfg config.Config, log *logx.Logger, path string) {
	if err := state.CheckTrustedDir(filepath.Dir(path)); err != nil {
		log.Error("spool directory is not trusted", "err", err)
		return
	}
	data, err := readSpoolFile(path)
	_ = os.Remove(path)
	if err != nil {
		log.Error("read spool file", "err", err)
		return
	}
	var sp spool
	if err := json.Unmarshal(data, &sp); err != nil {
		log.Error("decode spool file", "err", err)
		return
	}
	deliver(cfg, log, sp, true)
}

// readSpoolFile reads a spool file without following a symlink, requiring a
// regular file owned by the current user, and caps the size read.
func readSpoolFile(path string) ([]byte, error) {
	f, err := state.OpenPrivateFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 8<<20))
}

// deliver completes an alert: away check (holding the alert while the user is
// active, when hold is set), enrich, record, send, persist refs.
func deliver(cfg config.Config, log *logx.Logger, sp spool, hold bool) {
	a := sp.Alert
	st := state.OpenDefault()
	names := enabledChannels(cfg)
	if len(names) == 0 {
		log.Debug("no channels enabled")
		return
	}
	// Muted alerts take no dedupe or rate-limit slot; checked before any hold and again after one.
	muted := func() bool {
		r, ok := muteRuleFor(context.Background(), log, st, cfg, a, sp.TranscriptPath)
		if ok {
			log.Debug("suppressed", "kind", string(a.Kind), "reason", "muted",
				"rule_project", r.Project, "rule_session", r.Session)
		}
		return ok
	}
	if muted() {
		return
	}

	det := idleDetector()
	d := probeAway(cfg, det)
	var heldFor time.Duration
	if !d.Send && d.Reason == filter.ReasonUserActive && hold && filter.HoldEnabled(cfg) && a.SessionID != "" {
		var release func()
		d, heldFor, release = holdAlert(cfg, log, st, det, sp)
		defer release()
	}
	if !d.Send {
		log.Debug("suppressed", "kind", string(a.Kind), "reason", d.Reason)
		return
	}
	// The session may have been named during the hold.
	if heldFor > 0 && muted() {
		return
	}
	if heldFor > 0 {
		log.Debug("released", "kind", string(a.Kind), "held", heldFor.String())
		if heldFor > cfg.Noise.AwayIdleThreshold.D() {
			a.HeldFor = heldFor
		}
	}
	if strings.HasPrefix(d.Reason, filter.ReasonIdleUnknown) {
		log.Debug("idle unknown, failing open", "method", det.Method(), "reason", d.Reason)
	}

	// The delivery deadline starts after any hold, and the dedupe and rate
	// limit checks use the release time, not the hook time.
	ctx, cancel := context.WithTimeout(context.Background(), deliverDeadline)
	defer cancel()
	now := time.Now()

	enrichAlert(ctx, st, cfg, &a, sp.TranscriptPath)

	// Build the HTTP client first: an alert that cannot be delivered because
	// of client setup must not consume dedupe and rate-limit slots.
	hc, err := newHTTPClient(cfg, func(m string) { log.Info("CA bundle", "warning", m) })
	if err != nil {
		log.Error("http client (check ca_bundle)", "err", err)
		return
	}

	err = st.Update(func(s *state.State) error {
		if d = filter.Check(cfg, s, a, now); d.Send {
			filter.Record(s, a, now)
		}
		return nil
	})
	if errors.Is(err, state.ErrNoCacheDir) {
		log.Error("state unavailable, sending without dedupe or rate limit", "err", err)
		err, d = nil, filter.Decision{Send: true}
	}
	if err != nil {
		log.Error("update state", "err", err)
		return
	}
	if !d.Send {
		log.Debug("suppressed on re-check", "kind", string(a.Kind), "reason", d.Reason)
		return
	}

	// Retries live here only: this is the detached child, so waiting does not
	// delay Claude Code. A retry after a timeout may duplicate an alert the
	// server already accepted; that is accepted (see channel.RetryPolicy).
	pol := channel.RetryPolicy{Retries: cfg.General.Retries, Sleep: retrySleep, Jitter: retryJitter}
	results := sendAllRetry(ctx, cfg, a, names, hc, pol, func(name string, attempt int, wait time.Duration, err error) {
		log.Debug("send failed, retrying", "channel", name, "kind", string(a.Kind),
			"attempt", attempt, "of", cfg.General.Retries+1, "wait", wait.String(), "err", cleanText(err))
	})
	var recs []state.MessageRecord
	for _, r := range results {
		if r.Err != nil {
			log.Error("send failed", "channel", r.Name, "kind", string(a.Kind), "attempts", r.Attempts, "err", r.Err)
			continue
		}
		log.Debug("sent", "channel", r.Name, "kind", string(a.Kind))
		if r.Ref.MessageID != "" {
			recs = append(recs, state.MessageRecord{
				SessionID: a.SessionID, Kind: string(a.Kind), Channel: r.Ref.Channel,
				ChatID: r.Ref.ChatID, MessageID: r.Ref.MessageID, Time: time.Now(),
			})
		}
	}
	if len(recs) > 0 {
		if err := st.Update(func(s *state.State) error {
			s.Messages = append(s.Messages, recs...)
			return nil
		}); err != nil {
			log.Error("persist message refs", "err", err)
		}
	}
}

// enrichAlert fills in the project, branch, session name and (when
// general.show_account is on) the Claude account of a.
func enrichAlert(ctx context.Context, st *state.Store, cfg config.Config, a *event.Alert, transcriptPath string) {
	foreign := a.Host != "" && a.Host != event.HostClaude // not a Claude Code alert
	if !foreign {
		a.Account = account.For(cfg.General.ShowAccount)
	}
	gctx, gcancel := context.WithTimeout(ctx, gitTimeout)
	a.Project, a.Branch = event.ProjectAndBranch(gctx, a.Cwd)
	gcancel()
	a.SessionName = sessionName(st, *a, transcriptPath)
}

// sessionName returns the name of a's session: the recorded title, else, for a
// Claude Code alert, the custom title in the transcript.
func sessionName(st *state.Store, a event.Alert, transcriptPath string) string {
	foreign := a.Host != "" && a.Host != event.HostClaude // not a Claude Code alert
	var name string
	if snap, err := st.Read(); err == nil {
		name = snap.SessionTitles[a.SessionID].Title
	}
	if name == "" && transcriptPath != "" && !foreign {
		name = event.TranscriptTitle(transcriptPath, a.SessionID)
	}
	return name
}

// muteRuleFor returns the noise.mute_finished rule that drops a, and whether
// there is one. Only Done alerts can be muted, and without rules nothing is
// looked up. A project lookup that was cut off mutes nothing: its fallback,
// the folder name, could match the wrong rule.
func muteRuleFor(ctx context.Context, log *logx.Logger, st *state.Store, cfg config.Config, a event.Alert, transcriptPath string) (config.MuteRule, bool) {
	if a.Kind != event.KindFinished || len(cfg.Noise.MuteFinished) == 0 {
		return config.MuteRule{}, false
	}
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	project, _ := event.ProjectAndBranch(gctx, a.Cwd)
	if err := gctx.Err(); err != nil {
		log.Debug("mute rules skipped, project lookup cut off", "kind", string(a.Kind), "err", err)
		return config.MuteRule{}, false
	}
	// Rules see the names as the alert shows them.
	return filter.Muted(cfg.Noise.MuteFinished,
		channel.OneLine(project, 0), channel.OneLine(sessionName(st, a, transcriptPath), 0))
}

// probeAway runs one away check with its own timeout.
func probeAway(cfg config.Config, det idle.Detector) filter.Decision {
	ctx, cancel := context.WithTimeout(context.Background(), holdProbeTimeout)
	defer cancel()
	return filter.Away(ctx, cfg, det)
}

// holdAlert holds an alert that was suppressed only because the user is
// active. It polls until the user is away (returns a sending Decision and how
// long the alert was held), or the alert goes stale, is taken over by a newer
// alert of the session and kind, or the hold times out (returns a suppressing
// Decision). The returned release func removes the Holding record; call it
// after the alert was recorded, so a held "idle" still sees a held or sent
// Done.
func holdAlert(cfg config.Config, log *logx.Logger, st *state.Store, det idle.Detector, sp spool) (filter.Decision, time.Duration, func()) {
	a := sp.Alert
	timeout := cfg.Noise.HoldWhileActiveTimeout.D()
	key := state.HoldKey(a.SessionID, string(a.Kind))
	token := holdToken()
	start := holdClock()
	noop := func() {}
	release := func() {
		err := st.Update(func(s *state.State) error {
			if cur, ok := s.Holding[key]; ok && cur.Owner == token {
				delete(s.Holding, key)
			}
			return nil
		})
		if err != nil && !errors.Is(err, state.ErrNoCacheDir) {
			log.Error("release hold", "err", err)
		}
	}

	var skip string
	err := st.Update(func(s *state.State) error {
		if r := filter.Stale(*s, a, sp.Tool, timeout, start); r != "" {
			skip = r
			return nil
		}
		live := s.LiveHolds(timeout, start)
		if cur, ok := s.Holding[key]; ok && cur.Live(timeout, start) {
			if cur.T.After(a.Time) {
				skip = "superseded"
				return nil
			}
			live-- // replaced below, so it does not count
		}
		if live >= maxLiveHolds {
			skip = "hold-cap"
			return nil
		}
		s.Holding[key] = state.HoldRecord{Start: start, T: a.Time, Owner: token, Held: true}
		return nil
	})
	if err != nil {
		// No usable state: behave as without holding.
		log.Debug("not holding", "kind", string(a.Kind), "err", err)
		return filter.Decision{Reason: filter.ReasonUserActive}, 0, noop
	}
	if skip != "" {
		if skip == "hold-cap" {
			log.Info("not holding: too many held alerts", "kind", string(a.Kind))
		}
		return filter.Decision{Reason: skip}, 0, noop
	}
	log.Debug("held", "kind", string(a.Kind), "timeout", timeout.String())

	deadline := start.Add(timeout)
	for {
		holdWait(holdPoll)
		now := holdClock()
		if !now.Before(deadline) {
			log.Info("hold-timeout: alert dropped, you were active the whole time", "kind", string(a.Kind), "timeout", timeout.String())
			return filter.Decision{Reason: "hold-timeout"}, 0, release
		}
		snap, err := st.Read()
		if err != nil {
			log.Error("read state while holding", "err", err)
			return filter.Decision{Reason: "hold-state"}, 0, release
		}
		if cur, ok := snap.Holding[key]; !ok || cur.Owner != token {
			return filter.Decision{Reason: "superseded"}, 0, release
		}
		if r := filter.Stale(snap, a, sp.Tool, timeout, now); r != "" {
			return filter.Decision{Reason: r}, 0, release
		}
		if d := probeAway(cfg, det); d.Send {
			return d, now.Sub(start), release
		}
	}
}

// holdToken returns a random token identifying one holder.
func holdToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
