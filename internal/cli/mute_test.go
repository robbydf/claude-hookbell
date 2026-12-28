package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	muteAll   = `mute_finished = [ { project = "*", session = "*" } ]`
	muteProj  = `mute_finished = [ { project = "proj", session = "*" } ]`
	muteNamed = `mute_finished = [ { project = "proj", session = "nightly*" } ]`

	inProj = `,"cwd":"/tmp/proj"`
)

// nameSession records title as the session's name through a turn-start hook.
func nameSession(t *testing.T, id, title string) {
	t.Helper()
	code, out := hook(t, "turn-start", `{"session_id":"`+id+`","hook_event_name":"UserPromptSubmit","prompt":"hi","session_title":"`+title+`"`+inProj+`}`)
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
}

// done runs a finished hook and returns how many messages it sent.
func done(t *testing.T, f *fakes, session, extra string) int {
	t.Helper()
	before := sentCount(f)
	code, out := hook(t, "finished", stopJSON(session, extra))
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	return sentCount(f) - before
}

func muteLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HOOKBELL_CONFIG")), "hb.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantMuted checks that the log has one "muted" line per muted Done.
func wantMuted(t *testing.T, n int) {
	t.Helper()
	got := 0
	for _, line := range strings.Split(muteLog(t), "\n") {
		if strings.Contains(line, `"muted"`) {
			got++
		}
	}
	if got != n {
		t.Errorf("muted log lines = %d, want %d: %s", got, n, muteLog(t))
	}
}

// deliverLogged is holdEnv.deliver, logging to the test's log file.
func deliverLogged(t *testing.T, sp spool) {
	t.Helper()
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	deliver(cfg, logger(cfg.General.LogFile), sp, true)
}

func TestMutedDoneNotSent(t *testing.T) {
	f := setup(t, muteNamed)
	t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0s")
	nameSession(t, "m1", "Nightly 1")
	if n := done(t, f, "m1", inProj); n != 0 {
		t.Errorf("muted session sent %d", n)
	}
	wantMuted(t, 1)
	nameSession(t, "m2", "Docs")
	if n := done(t, f, "m2", inProj); n != 2 {
		t.Errorf("Docs sent %d, want 2", n)
	}
	if n := done(t, f, "m3", inProj); n != 2 {
		t.Errorf("unnamed sent %d, want 2", n)
	}
	wantMuted(t, 1)
}

func TestMutedDoneTranscriptTitle(t *testing.T) {
	f := setup(t, muteNamed)
	// Rules see the name as alerts show it, without control characters.
	for i, title := range []string{"Nightly 1", `Night\u0007ly 1`} {
		id := fmt.Sprintf("tr%d", i)
		path := filepath.Join(t.TempDir(), "t.jsonl")
		line := `{"type":"custom-title","customTitle":"` + title + `","sessionId":"` + id + `"}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if n := done(t, f, id, inProj+`,"transcript_path":"`+filepath.ToSlash(path)+`"`); n != 0 {
			t.Errorf("%s: sent %d, want 0", title, n)
		}
		wantMuted(t, i+1)
	}
}

func TestMuteWholeProject(t *testing.T) {
	f := setup(t, muteProj)
	if n := done(t, f, "w1", inProj); n != 0 {
		t.Errorf("unnamed Claude session sent %d", n)
	}
	wantMuted(t, 1)

	hookArgs(t, `{"sessionId":"cp1","hook_event_name":"SessionStart","cwd":"/tmp/proj"}`, "--host", "copilot", "session-start")
	code, out := hookArgs(t, stopJSON("cp1", inProj), "--host", "copilot", "finished")
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if n := sentCount(f); n != 0 {
		t.Errorf("Copilot Stop sent %d", n)
	}
	wantMuted(t, 2)

	if n := done(t, f, "w2", `,"cwd":"/tmp/other"`); n != 2 {
		t.Errorf("other project sent %d, want 2", n)
	}
	wantMuted(t, 2)
}

func TestMuteOnlyAffectsDone(t *testing.T) {
	f := setup(t, muteAll)
	if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if n := sentCount(f); n != 2 {
		t.Fatalf("permission sent %d, want 2", n)
	}
	if n := done(t, f, "o1", inProj); n != 0 {
		t.Errorf("Done sent %d", n)
	}
	wantMuted(t, 1)
	code, out := hook(t, "idle", `{"session_id":"o1","hook_event_name":"Notification","message":"Claude is waiting","notification_type":"idle_prompt"`+inProj+`}`)
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if n := sentCount(f); n != 4 {
		t.Errorf("idle sent %d, want 2", n-2)
	}
	wantMuted(t, 1)
}

func TestMutedDoneDoesNotDropHeldWaiting(t *testing.T) {
	e := newHoldEnvX(t, 1000, muteAll)
	deliverLogged(t, e.alert(event.KindFinished, ""))
	if n := sentCount(e.f); n != 0 {
		t.Fatalf("Done sent %d", n)
	}
	wantMuted(t, 1)

	e.probes = 0
	e.activeFor = 2
	e.clock = e.clock.Add(time.Minute)
	deliverLogged(t, e.alert(event.KindIdle, ""))
	if e.sleeps != 2 {
		t.Errorf("polls = %d, want 2", e.sleeps)
	}
	if n := sentCount(e.f); n != 2 {
		t.Errorf("idle sent %d, want 2", n)
	}
	wantMuted(t, 1)
}

func TestMutedDoneTouchesNoSlots(t *testing.T) {
	f := setup(t, muteAll)
	if n := done(t, f, "s1", inProj); n != 0 {
		t.Errorf("sent %d", n)
	}
	wantMuted(t, 1)
	st, err := state.OpenDefault().Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Dedupe) != 0 || len(st.Sends) != 0 || len(st.Holding) != 0 || len(st.Messages) != 0 {
		t.Errorf("muted Done touched state: %+v", st)
	}
}

func TestMutedDoneNeverHolds(t *testing.T) {
	e := newHoldEnvX(t, 1000, muteAll)
	deliverLogged(t, e.alert(event.KindFinished, ""))
	if e.sleeps != 0 || e.probes != 0 {
		t.Errorf("sleeps=%d probes=%d, want 0", e.sleeps, e.probes)
	}
	if st := e.read(); len(st.Holding) != 0 {
		t.Errorf("Holding: %+v", st.Holding)
	}
	if n := sentCount(e.f); n != 0 {
		t.Errorf("sent %d", n)
	}
	wantMuted(t, 1)
}

func TestBrokenMuteRuleSkipped(t *testing.T) {
	f := setup(t, `mute_finished = [ { project = "proj" }, { project = "other", session = "*" } ]`)
	if n := done(t, f, "b1", inProj); n != 2 {
		t.Errorf("proj sent %d, want 2", n)
	}
	if n := done(t, f, "b2", `,"cwd":"/tmp/other"`); n != 0 {
		t.Errorf("other sent %d, want 0", n)
	}
	wantMuted(t, 1)
	if log := muteLog(t); !strings.Contains(log, "noise.mute_finished rule 1: session is missing; rule ignored") {
		t.Errorf("log: %s", log)
	}
}

func TestWrongTypeMuteRuleKeepsAlerts(t *testing.T) {
	f := setup(t, `mute_finished = [ { project = "proj", session = 5 } ]`)
	if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if n := sentCount(f); n != 2 {
		t.Fatalf("permission sent %d, want 2", n)
	}
	if n := done(t, f, "wt1", inProj); n != 2 {
		t.Errorf("Done sent %d, want 2", n)
	}
}

func TestMuteRuleForFailsOpen(t *testing.T) {
	setup(t, muteAll)
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	st, log := state.OpenDefault(), logger(cfg.General.LogFile)
	a := event.Alert{Kind: event.KindFinished, SessionID: "f1", Cwd: "/tmp/proj"}
	if _, ok := muteRuleFor(context.Background(), log, st, cfg, a, ""); !ok {
		t.Error("live context: no rule matched")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := muteRuleFor(ctx, log, st, cfg, a, ""); ok {
		t.Error("cancelled context: matched, want fail open")
	}
	if got := muteLog(t); strings.Count(got, "mute rules skipped") != 1 {
		t.Errorf("want one skipped line, log: %s", got)
	}
}

func TestHeldDoneNamedDuringHoldIsMuted(t *testing.T) {
	e := newHoldEnvX(t, 3, muteNamed)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	e.onTick = func(n int) {
		line := `{"type":"custom-title","customTitle":"Nightly 1","sessionId":"s1"}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sp := e.alert(event.KindFinished, "")
	sp.Alert.Cwd, sp.TranscriptPath = "/tmp/proj", path
	deliverLogged(t, sp)
	if e.sleeps == 0 {
		t.Fatal("Done was not held")
	}
	if n := sentCount(e.f); n != 0 {
		t.Errorf("sent %d, want 0", n)
	}
	wantMuted(t, 1)
	if st := e.read(); len(st.Dedupe) != 0 || len(st.Sends) != 0 || len(st.Holding) != 0 {
		t.Errorf("muted Done left state: %+v", st)
	}
}

func TestMutedDoneWithSlowGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake git is a shell script")
	}
	f := setup(t, muteProj)
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in\n*--show-toplevel) sleep 1.7; echo /src/proj ;;\n*) echo develop ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The folder name differs from the rule, so only git's answer can match.
	cwd := t.TempDir()
	if n := done(t, f, "g1", `,"cwd":"`+cwd+`"`); n != 0 {
		t.Errorf("sent %d, want 0", n)
	}
	wantMuted(t, 1)
}
