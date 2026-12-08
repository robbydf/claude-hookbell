package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// holdEnv drives the hold loop with a fake clock: every poll advances it by
// the requested duration and calls onTick(n) with the 1-based poll number.
type holdEnv struct {
	t      *testing.T
	f      *fakes
	clock  time.Time
	sleeps int
	onTick func(n int)
	// activeFor is how many idle probes report an active user before the user
	// is away (probe 1 is the one before holding starts).
	activeFor int
	probes    int
}

type scriptIdle struct{ e *holdEnv }

func (s scriptIdle) Method() string { return "script" }
func (s scriptIdle) Idle(context.Context) (time.Duration, error) {
	s.e.probes++
	if s.e.probes <= s.e.activeFor {
		return time.Second, nil
	}
	return time.Hour, nil
}

func newHoldEnv(t *testing.T, activeFor int) *holdEnv { return newHoldEnvX(t, activeFor, "") }

func newHoldEnvX(t *testing.T, activeFor int, extra string) *holdEnv {
	t.Helper()
	f := setup(t, extra)
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	t.Setenv("HOOKBELL_AWAY_IDLE_THRESHOLD", "5s")
	e := &holdEnv{t: t, f: f, clock: time.Now(), activeFor: activeFor}
	holdNow = func() time.Time { return e.clock }
	holdSleep = func(d time.Duration) {
		e.sleeps++
		e.clock = e.clock.Add(d)
		if e.onTick != nil {
			e.onTick(e.sleeps)
		}
	}
	old := idleDetector
	idleDetector = func() idle.Detector { return scriptIdle{e} }
	t.Cleanup(func() { holdNow, holdSleep, idleDetector = nil, nil, old })
	return e
}

func (e *holdEnv) alert(kind event.Kind, tool string) spool {
	return spool{
		Alert: event.Alert{Kind: kind, SessionID: "s1", Project: "proj", Message: "Claude has a question", Time: e.clock},
		Tool:  tool,
	}
}

func (e *holdEnv) deliver(sp spool, hold bool) {
	e.t.Helper()
	cfg, _, err := config.LoadLenient()
	if err != nil {
		e.t.Fatal(err)
	}
	deliver(cfg, logger(""), sp, hold)
}

func (e *holdEnv) read() state.State {
	e.t.Helper()
	st, err := state.OpenDefault().Read()
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *holdEnv) update(fn func(*state.State)) {
	e.t.Helper()
	if err := state.OpenDefault().Update(func(s *state.State) error { fn(s); return nil }); err != nil {
		e.t.Fatal(err)
	}
}

func TestHoldReleasesWhenUserGoesAway(t *testing.T) {
	e := newHoldEnv(t, 4) // probe 1 + three polls active, then away
	held := false
	e.onTick = func(n int) {
		if st := e.read(); st.Holding["s1|question"].Held {
			held = true
		}
	}
	e.deliver(e.alert(event.KindQuestion, "AskUserQuestion"), true)
	if !held {
		t.Error("no Holding record while held")
	}
	if e.sleeps != 4 {
		t.Errorf("polls = %d, want 4", e.sleeps)
	}
	if len(e.f.slack) != 1 || len(e.f.tg) != 1 {
		t.Fatalf("slack=%d tg=%d", len(e.f.slack), len(e.f.tg))
	}
	if !strings.Contains(e.f.slack[0], "Held: 20s") {
		t.Errorf("held age missing: %s", e.f.slack[0])
	}
	st := e.read()
	if len(st.Holding) != 0 {
		t.Errorf("Holding not released: %+v", st.Holding)
	}
	if _, ok := st.Dedupe["s1|question"]; !ok || len(st.Sends) != 1 {
		t.Errorf("dedupe/rate not recorded once: %+v %+v", st.Dedupe, st.Sends)
	}
}

func TestHoldNotUsedWhenDisabledOrSynchronous(t *testing.T) {
	e := newHoldEnv(t, 100)
	e.deliver(e.alert(event.KindQuestion, ""), false) // synchronous fallback
	if e.sleeps != 0 || len(e.f.slack) != 0 {
		t.Errorf("hold=false must not hold: sleeps=%d slack=%d", e.sleeps, len(e.f.slack))
	}
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "0")
	e.deliver(e.alert(event.KindQuestion, ""), true)
	if e.sleeps != 0 || len(e.f.slack) != 0 {
		t.Errorf("timeout 0 must not hold: sleeps=%d slack=%d", e.sleeps, len(e.f.slack))
	}
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "10m")
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "false")
	e.deliver(e.alert(event.KindQuestion, ""), true) // not gated by away at all: sends
	if len(e.f.slack) != 1 {
		t.Errorf("only_when_away=false should send, got %d", len(e.f.slack))
	}
}

func TestHoldTimeoutDropsAlert(t *testing.T) {
	e := newHoldEnv(t, 1000)
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "30s")
	e.deliver(e.alert(event.KindPermission, "Bash"), true)
	if len(e.f.slack) != 0 {
		t.Error("sent after timeout")
	}
	if e.sleeps != 6 {
		t.Errorf("polls = %d, want 6", e.sleeps)
	}
	st := e.read()
	if len(st.Holding) != 0 || len(st.Dedupe) != 0 || len(st.Sends) != 0 {
		t.Errorf("state left behind: %+v", st)
	}
}

func TestHoldStaleSignals(t *testing.T) {
	cases := []struct {
		name string
		kind event.Kind
		tool string
		sig  func(s *state.State, now time.Time)
		want bool // delivered anyway
	}{
		{"new prompt", event.KindQuestion, "AskUserQuestion", func(s *state.State, now time.Time) { s.TurnStarts["s1"] = now }, false},
		{"turn finished", event.KindPermission, "Bash", func(s *state.State, now time.Time) { s.LastFinished["s1"] = now }, false},
		{"newer prompt of another kind", event.KindPermission, "Bash", func(s *state.State, now time.Time) {
			s.LastAlert["s1"] = state.AlertRecord{Time: now, Kind: "question"}
		}, false},
		{"newer alert of the same kind is takeover, not staleness", event.KindPermission, "Bash", func(s *state.State, now time.Time) {
			s.LastAlert["s1"] = state.AlertRecord{Time: now, Kind: "permission"}
		}, true},
		{"matching tool finished", event.KindPermission, "Bash", func(s *state.State, now time.Time) { s.AddToolDone("s1", "Bash", now) }, false},
		{"parallel other tool finished", event.KindPermission, "Bash", func(s *state.State, now time.Time) { s.AddToolDone("s1", "Read", now) }, true},
		{"unknown tool: any tool finished", event.KindPermission, "", func(s *state.State, now time.Time) { s.AddToolDone("s1", "Read", now) }, false},
		{"matching then unrelated tool in one poll", event.KindPermission, "Bash", func(s *state.State, now time.Time) {
			s.AddToolDone("s1", "Bash", now)
			s.AddToolDone("s1", "Read", now.Add(time.Second))
		}, false},
		{"idle ignores tool-done", event.KindIdle, "", func(s *state.State, now time.Time) { s.AddToolDone("s1", "Bash", now) }, true},
		{"held finished ignores a finished hook of its own kind", event.KindFinished, "", func(s *state.State, now time.Time) { s.LastFinished["s1"] = now }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHoldEnv(t, 3)
			t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0")
			sp := e.alert(tc.kind, tc.tool)
			e.onTick = func(n int) {
				if n == 1 {
					e.update(func(s *state.State) { tc.sig(s, e.clock.Add(time.Second)) })
				}
			}
			e.deliver(sp, true)
			if got := len(e.f.slack) == 1; got != tc.want {
				t.Errorf("delivered = %v, want %v", got, tc.want)
			}
			if st := e.read(); len(st.Holding) != 0 {
				t.Errorf("Holding left behind: %+v", st.Holding)
			}
			if !tc.want {
				if st := e.read(); len(st.Dedupe) != 0 || len(st.Sends) != 0 {
					t.Errorf("stale alert left dedupe/rate state: %+v", st)
				}
			}
		})
	}
}

func TestHoldIdleVersusFinished(t *testing.T) {
	// Done never sent (disabled, short turn): the held Waiting alert is sent.
	e := newHoldEnv(t, 3)
	e.update(func(s *state.State) {
		s.TurnStarts["s1"] = e.clock.Add(-time.Minute)
		s.LastFinished["s1"] = e.clock.Add(-30 * time.Second) // handled but suppressed
	})
	e.deliver(e.alert(event.KindIdle, ""), true)
	if len(e.f.slack) != 1 {
		t.Errorf("idle after a suppressed Done must be sent, got %d", len(e.f.slack))
	}

	// Done was sent this turn: the held Waiting alert is dropped.
	e2 := newHoldEnv(t, 3)
	e2.update(func(s *state.State) {
		s.TurnStarts["s1"] = e2.clock.Add(-time.Minute)
		s.Dedupe["s1|finished"] = e2.clock.Add(-30 * time.Second)
	})
	e2.deliver(e2.alert(event.KindIdle, ""), true)
	if len(e2.f.slack) != 0 || e2.sleeps != 0 {
		t.Errorf("idle after a sent Done must be dropped without holding: slack=%d sleeps=%d", len(e2.f.slack), e2.sleeps)
	}

	// Done held right now: the held Waiting alert is dropped.
	e3 := newHoldEnv(t, 3)
	e3.update(func(s *state.State) {
		s.Holding["s1|finished"] = state.HoldRecord{Start: e3.clock, T: e3.clock, Owner: "x", Held: true}
	})
	e3.deliver(e3.alert(event.KindIdle, ""), true)
	if len(e3.f.slack) != 0 {
		t.Errorf("idle while the Done is held must be dropped, got %d", len(e3.f.slack))
	}

	// No turn start known: fall back to the hold window.
	e4 := newHoldEnv(t, 3)
	e4.update(func(s *state.State) { s.Dedupe["s1|finished"] = e4.clock.Add(-30 * time.Second) })
	e4.deliver(e4.alert(event.KindIdle, ""), true)
	if len(e4.f.slack) != 0 {
		t.Errorf("fallback window: idle must be dropped, got %d", len(e4.f.slack))
	}
}

func TestHoldTakeoverByHookTime(t *testing.T) {
	// A newer alert already holds: this older one yields.
	e := newHoldEnv(t, 100)
	sp := e.alert(event.KindPermission, "Bash")
	e.update(func(s *state.State) {
		s.Holding["s1|permission"] = state.HoldRecord{Start: e.clock, T: sp.Alert.Time.Add(time.Second), Owner: "newer", Held: true}
	})
	e.deliver(sp, true)
	if e.sleeps != 0 || len(e.f.slack) != 0 {
		t.Errorf("older alert must exit superseded: sleeps=%d slack=%d", e.sleeps, len(e.f.slack))
	}
	if st := e.read(); st.Holding["s1|permission"].Owner != "newer" {
		t.Errorf("older alert must not touch the newer record: %+v", st.Holding)
	}

	// An older alert holds: the newer one takes over, the old holder exits
	// without sending at its next poll, the newer one sends.
	e2 := newHoldEnv(t, 3)
	older := e2.alert(event.KindPermission, "Bash")
	e2.update(func(s *state.State) {
		s.Holding["s1|permission"] = state.HoldRecord{Start: e2.clock, T: older.Alert.Time.Add(-time.Second), Owner: "older", Held: true}
	})
	e2.deliver(older, true)
	if len(e2.f.slack) != 1 {
		t.Errorf("newer alert must take over and send, got %d", len(e2.f.slack))
	}
}

func TestHoldCapOnlyDisablesHolding(t *testing.T) {
	e := newHoldEnv(t, 100)
	e.update(func(s *state.State) {
		for i := 0; i < maxLiveHolds; i++ {
			k := state.HoldKey("other"+string(rune('a'+i)), "question")
			s.Holding[k] = state.HoldRecord{Start: e.clock, T: e.clock, Owner: k, Held: true}
		}
	})
	e.deliver(e.alert(event.KindQuestion, ""), true)
	if e.sleeps != 0 {
		t.Error("held although the cap is reached")
	}
	// A user who is away still gets the alert at the cap.
	e2 := newHoldEnv(t, 0)
	e2.update(func(s *state.State) {
		for i := 0; i < maxLiveHolds; i++ {
			k := state.HoldKey("other"+string(rune('a'+i)), "question")
			s.Holding[k] = state.HoldRecord{Start: e2.clock, T: e2.clock, Owner: k, Held: true}
		}
	})
	e2.deliver(e2.alert(event.KindQuestion, ""), true)
	if len(e2.f.slack) != 1 {
		t.Errorf("away user at the cap must still get the alert, got %d", len(e2.f.slack))
	}
}

func TestHoldDeadRecordsDoNotCount(t *testing.T) {
	e := newHoldEnv(t, 3)
	e.update(func(s *state.State) {
		for i := 0; i < maxLiveHolds+5; i++ {
			k := state.HoldKey("dead"+string(rune('a'+i)), "question")
			s.Holding[k] = state.HoldRecord{Start: e.clock.Add(-30 * time.Minute), T: e.clock, Owner: k, Held: true}
		}
		// And a dead Done holder must not make the idle alert drop.
		s.Holding["s1|finished"] = state.HoldRecord{Start: e.clock.Add(-30 * time.Minute), T: e.clock, Owner: "x", Held: true}
	})
	e.deliver(e.alert(event.KindIdle, ""), true)
	if len(e.f.slack) != 1 {
		t.Errorf("dead records must be ignored, got %d alerts", len(e.f.slack))
	}
}

func TestToolDoneGate(t *testing.T) {
	setup(t, "")
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	read := func() state.State {
		st, _ := state.OpenDefault().Read()
		return st
	}
	post := func(tool string) {
		hook(t, "tool-done", `{"session_id":"s1","hook_event_name":"PostToolUse","tool_name":"`+tool+`","tool_input":{}}`)
	}
	post("Read")
	if n := len(read().ToolDone["s1"]); n != 0 {
		t.Errorf("ordinary tool recorded without a held alert: %d", n)
	}
	post("AskUserQuestion")
	post("ExitPlanMode")
	if n := len(read().ToolDone["s1"]); n != 2 {
		t.Errorf("question/plan tools must always be recorded: %d", n)
	}
	if err := state.OpenDefault().Update(func(s *state.State) error {
		s.Holding["s1|permission"] = state.HoldRecord{Start: time.Now(), T: time.Now(), Owner: "x", Held: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	post("Read")
	if n := len(read().ToolDone["s1"]); n != 3 {
		t.Errorf("ordinary tool must be recorded while held: %d", n)
	}
	for i := 0; i < 30; i++ {
		post("Read")
	}
	if n := len(read().ToolDone["s1"]); n != 16 {
		t.Errorf("ToolDone must be capped at 16, got %d", n)
	}
	// Holding disabled: nothing is recorded, not even question tools.
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "0")
	if err := state.OpenDefault().Update(func(s *state.State) error { s.ToolDone = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	post("AskUserQuestion")
	if n := len(read().ToolDone["s1"]); n != 0 {
		t.Errorf("recorded with holding disabled: %d", n)
	}
}

func TestHookParentRecordsSignalsOnlyForOwnedAlerts(t *testing.T) {
	setup(t, "")
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	t.Setenv("HOOKBELL_AWAY_IDLE_THRESHOLD", "1ms")
	hook(t, "permission", permIn)
	st, _ := state.OpenDefault().Read()
	if a := st.LastAlert["sess-SECRETID-1"]; a.Kind != "permission" || a.Time.IsZero() {
		t.Errorf("LastAlert: %+v", st.LastAlert)
	}
	hook(t, "finished", `{"session_id":"sess-SECRETID-1","cwd":"/tmp/proj","hook_event_name":"Stop"}`)
	st, _ = state.OpenDefault().Read()
	if st.LastFinished["sess-SECRETID-1"].IsZero() {
		t.Errorf("LastFinished not recorded: %+v", st.LastFinished)
	}
	// With holding off nothing extra is written.
	setup2 := func() { t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "0") }
	setup2()
	_ = state.OpenDefault().Update(func(s *state.State) error { s.LastAlert = nil; return nil })
	hook(t, "permission", permIn)
	st, _ = state.OpenDefault().Read()
	if len(st.LastAlert) != 0 {
		t.Errorf("recorded with holding disabled: %+v", st.LastAlert)
	}
}

func TestPermissionToolFromNotification(t *testing.T) {
	log := logger("")
	a := event.Alert{Kind: event.KindPermission, Message: "Claude needs your permission to use Bash"}
	if got := alertTool(log, a); got != "Bash" {
		t.Errorf("tool = %q", got)
	}
	a.Message = "Something else entirely"
	if got := alertTool(log, a); got != "" {
		t.Errorf("unmatched message must give no tool, got %q", got)
	}
	a = event.Alert{Kind: event.KindQuestion, Tool: "AskUserQuestion"}
	if got := alertTool(log, a); got != "AskUserQuestion" {
		t.Errorf("tool = %q", got)
	}
}

const postBash = `{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"rm -rf build"}}`

func TestRespondHoldsThenSendsButtons(t *testing.T) {
	e := newHoldEnvX(t, 3, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string {
		for _, x := range d {
			if strings.HasSuffix(x, ":a") {
				return x
			}
		}
		return ""
	}
	placeholder := false
	e.onTick = func(n int) {
		if st := e.read(); len(st.Pending) == 1 {
			placeholder = true
		}
		if tg.sentCount() != 0 {
			t.Error("sent while the user was active")
		}
	}
	code, out := respondRun(t, permReq("Bash", bashReq))
	if code != 0 || !strings.Contains(out, `"allow"`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if !placeholder || e.sleeps != 3 || tg.sentCount() != 1 {
		t.Errorf("placeholder=%v polls=%d sent=%d", placeholder, e.sleeps, tg.sentCount())
	}
	st := e.read()
	if len(st.Pending) != 1 {
		t.Fatalf("pending: %+v", st.Pending)
	}
	for _, p := range st.Pending {
		if p.Resolved != state.ResolvedPhone {
			t.Errorf("pending: %+v", p)
		}
		if p.Expires.After(p.Created.Add(31*time.Minute)) || p.Created.Before(e.clock.Add(-time.Minute)) {
			t.Errorf("Created/Expires must come from release time: %+v", p)
		}
	}
	if len(st.Holding) != 0 {
		t.Errorf("respond must not write Holding records: %+v", st.Holding)
	}
}

func TestRespondHoldCancelledByTerminalSignals(t *testing.T) {
	tests := []struct {
		name string
		kind string
		in   string
	}{
		{"tool-done", "tool-done", postBash},
		{"finished", "finished", `{"session_id":"sess-1","cwd":"/tmp/proj","hook_event_name":"Stop"}`},
		{"new prompt", "turn-start", `{"session_id":"sess-1","cwd":"/tmp/proj","hook_event_name":"UserPromptSubmit"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newHoldEnvX(t, 1000, repliesOn)
			tg := newReplyTG(t)
			fastReplies(t)
			e.onTick = func(n int) {
				if n == 2 {
					hook(t, tc.kind, tc.in) // no process signal at all (Windows-style)
				}
			}
			code, out := respondRun(t, permReq("Bash", bashReq))
			if code != 0 || out != "" {
				t.Fatalf("code=%d out=%q", code, out)
			}
			if tg.sentCount() != 0 || len(e.f.slack) != 0 {
				t.Errorf("alert sent after the terminal answered: tg=%d slack=%d", tg.sentCount(), len(e.f.slack))
			}
			if e.sleeps != 2 {
				t.Errorf("must stop on the poll that sees the signal, polls=%d", e.sleeps)
			}
			if st := e.read(); len(st.Pending) != 0 {
				t.Errorf("placeholder left behind: %+v", st.Pending)
			}
		})
	}
}

func TestRespondHoldCancelledByContext(t *testing.T) {
	e := newHoldEnvX(t, 1000, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.onTick = func(n int) { cancel() }
	if out := respond(ctx, cfg, logger(""), strings.NewReader(permReq("Bash", bashReq))); out != nil {
		t.Errorf("out = %q", out)
	}
	if tg.sentCount() != 0 || e.sleeps != 1 {
		t.Errorf("sent=%d polls=%d", tg.sentCount(), e.sleeps)
	}
	if st := e.read(); len(st.Pending) != 0 {
		t.Errorf("placeholder left behind: %+v", st.Pending)
	}
}

func TestRespondHoldTimeout(t *testing.T) {
	e := newHoldEnvX(t, 1000, repliesOn)
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "30s")
	tg := newReplyTG(t)
	fastReplies(t)
	if code, out := respondRun(t, permReq("Bash", bashReq)); code != 0 || out != "" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if tg.sentCount() != 0 || e.sleeps != 6 {
		t.Errorf("sent=%d polls=%d", tg.sentCount(), e.sleeps)
	}
	if st := e.read(); len(st.Pending) != 0 {
		t.Errorf("placeholder left behind: %+v", st.Pending)
	}
}

func TestRespondPermissionNotificationDoesNotCancelItsOwnHold(t *testing.T) {
	e := newHoldEnvX(t, 3, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string { return d[0] }
	e.onTick = func(n int) {
		if n == 1 {
			// The follow-up permission_prompt Notification fires ~6s later.
			hook(t, "permission", strings.Replace(permIn, "sess-SECRETID-1", "sess-1", 1))
		}
	}
	respondRun(t, permReq("Bash", bashReq))
	if tg.sentCount() != 1 {
		t.Errorf("the hold was cancelled by its own Notification: sent=%d", tg.sentCount())
	}
	if st := e.read(); len(st.LastAlert) != 0 {
		t.Errorf("respond-owned alert recorded as a legacy alert: %+v", st.LastAlert)
	}
}

func TestRespondHoldBoundAndExpiry(t *testing.T) {
	cfg := config.Defaults()
	cfg.Replies.Timeout = config.Duration(55 * time.Minute)
	cfg.Noise.HoldWhileActiveTimeout = config.Duration(55 * time.Minute)
	if got, want := respondHoldBound(cfg), 54*time.Minute; got != want {
		t.Errorf("bound = %s, want %s", got, want)
	}
	cfg.Noise.HoldWhileActiveTimeout = config.Duration(2 * time.Minute)
	if got := respondHoldBound(cfg); got != 2*time.Minute {
		t.Errorf("bound = %s", got)
	}
	start := time.Now()
	if got, max := respondExpires(cfg, start, start.Add(50*time.Minute)), start.Add(59*time.Minute); !got.Equal(max) {
		t.Errorf("expires = %s, want hook start + 59m", got.Sub(start))
	}
	if got := respondExpires(cfg, start, start.Add(time.Minute)); !got.Equal(start.Add(56 * time.Minute)) {
		t.Errorf("expires = %s", got.Sub(start))
	}
}

func TestRespondParallelHoldsKeepTheirOwnPlaceholders(t *testing.T) {
	e := newHoldEnvX(t, 2, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string { return d[0] }
	nested := false
	e.onTick = func(n int) {
		if n == 1 && !nested {
			nested = true
			// A second call of the same tool in the same session, while the
			// first is held: it must not take the first one's placeholder.
			respondRun(t, permReq("Bash", `{"command":"ls"}`))
		}
	}
	respondRun(t, permReq("Bash", bashReq))
	if tg.sentCount() != 2 {
		t.Errorf("both held requests must be sent, got %d", tg.sentCount())
	}
}

func TestHoldTakeoverEndToEnd(t *testing.T) {
	e := newHoldEnv(t, 3)
	older := e.alert(event.KindPermission, "Bash")
	older.Alert.Message = "OLDER"
	nested := false
	e.onTick = func(n int) {
		if n == 1 && !nested {
			nested = true
			newer := e.alert(event.KindPermission, "Bash")
			newer.Alert.Time = older.Alert.Time.Add(time.Second)
			newer.Alert.Message = "NEWER"
			e.deliver(newer, true) // takes over, holds, then sends
		}
	}
	e.deliver(older, true)
	if len(e.f.slack) != 1 || !strings.Contains(e.f.slack[0], "NEWER") || strings.Contains(e.f.slack[0], "OLDER") {
		t.Fatalf("exactly the newest alert must be sent: %v", e.f.slack)
	}
	st := e.read()
	if len(st.Holding) != 0 || len(st.Sends) != 1 {
		t.Errorf("state: holding=%+v sends=%d", st.Holding, len(st.Sends))
	}
	// The dedupe slot was taken when the alert was sent (release time), not at hook time.
	if d := st.Dedupe["s1|permission"]; d.Before(e.clock.Add(-time.Minute)) {
		t.Errorf("dedupe time %v looks like the hook time", d)
	}
}

func TestLastAlertKeepsNewestPrompt(t *testing.T) {
	setup(t, "")
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	t.Setenv("HOOKBELL_AWAY_IDLE_THRESHOLD", "1ms")
	hook(t, "permission", permIn)
	hook(t, "idle", `{"session_id":"sess-SECRETID-1","cwd":"/tmp/proj","hook_event_name":"Notification","notification_type":"idle_prompt","message":"waiting"}`)
	st, _ := state.OpenDefault().Read()
	if got := st.LastAlert["sess-SECRETID-1"].Kind; got != "permission" {
		t.Errorf("LastAlert kind = %q: an idle alert must not overwrite the newest prompt", got)
	}
}
