package filter

import (
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

func holdTestState() state.State {
	return state.State{
		TurnStarts:   map[string]time.Time{},
		LastFinished: map[string]time.Time{},
		LastAlert:    map[string]state.AlertRecord{},
		ToolDone:     map[string][]state.ToolDoneRecord{},
		Dedupe:       map[string]time.Time{},
		Holding:      map[string]state.HoldRecord{},
	}
}

func TestStale(t *testing.T) {
	t0 := time.Now()
	later := t0.Add(time.Second)
	earlier := t0.Add(-time.Second)
	alert := func(k event.Kind) event.Alert { return event.Alert{Kind: k, SessionID: "s", Time: t0} }
	tests := []struct {
		name string
		a    event.Alert
		tool string
		set  func(*state.State)
		want string
	}{
		{"nothing", alert(event.KindQuestion), "AskUserQuestion", func(*state.State) {}, ""},
		{"no session id", event.Alert{Kind: event.KindQuestion, Time: t0}, "", func(s *state.State) { s.TurnStarts[""] = later }, ""},
		{"turn start is not newer than itself", alert(event.KindQuestion), "", func(s *state.State) { s.TurnStarts["s"] = t0 }, ""},
		{"new turn", alert(event.KindPermission), "Bash", func(s *state.State) { s.TurnStarts["s"] = later }, "new-turn"},
		{"new turn cancels held finished", alert(event.KindFinished), "", func(s *state.State) { s.TurnStarts["s"] = later }, "new-turn"},
		{"earlier events ignored", alert(event.KindPermission), "Bash", func(s *state.State) {
			s.TurnStarts["s"], s.LastFinished["s"] = earlier, earlier
			s.AddToolDone("s", "Bash", earlier)
			s.LastAlert["s"] = state.AlertRecord{Time: earlier, Kind: "question"}
		}, ""},
		{"turn finished", alert(event.KindIdle), "", func(s *state.State) { s.LastFinished["s"] = later }, "turn-finished"},
		{"finished is not cancelled by finished", alert(event.KindFinished), "", func(s *state.State) { s.LastFinished["s"] = later }, ""},
		{"other kind of prompt supersedes", alert(event.KindPermission), "Bash", func(s *state.State) {
			s.LastAlert["s"] = state.AlertRecord{Time: later, Kind: "plan"}
		}, "superseded"},
		{"same kind is left to takeover", alert(event.KindPermission), "Bash", func(s *state.State) {
			s.LastAlert["s"] = state.AlertRecord{Time: later, Kind: "permission"}
		}, ""},
		{"idle alerts do not supersede", alert(event.KindPermission), "Bash", func(s *state.State) {
			s.LastAlert["s"] = state.AlertRecord{Time: later, Kind: "idle"}
		}, ""},
		{"matching tool", alert(event.KindPermission), "Bash", func(s *state.State) { s.AddToolDone("s", "Bash", later) }, "answered"},
		{"other tool", alert(event.KindPermission), "Bash", func(s *state.State) { s.AddToolDone("s", "Read", later) }, ""},
		{"unknown tool", alert(event.KindPermission), "", func(s *state.State) { s.AddToolDone("s", "Read", later) }, "answered"},
		{"other session", alert(event.KindPermission), "Bash", func(s *state.State) { s.AddToolDone("x", "Bash", later) }, ""},
		{"idle ignores tool-done", alert(event.KindIdle), "", func(s *state.State) { s.AddToolDone("s", "Bash", later) }, ""},
		{"done held", alert(event.KindIdle), "", func(s *state.State) {
			s.Holding["s|finished"] = state.HoldRecord{Start: t0, Held: true}
		}, "done-held"},
		{"done holder dead", alert(event.KindIdle), "", func(s *state.State) {
			s.Holding["s|finished"] = state.HoldRecord{Start: t0.Add(-time.Hour), Held: true}
		}, ""},
		{"done sent this turn", alert(event.KindIdle), "", func(s *state.State) {
			s.TurnStarts["s"] = earlier.Add(-time.Minute)
			s.Dedupe["s|finished"] = earlier
		}, "done-sent"},
		{"done sent in a previous turn", alert(event.KindIdle), "", func(s *state.State) {
			s.TurnStarts["s"] = earlier
			s.Dedupe["s|finished"] = earlier.Add(-time.Minute)
		}, ""},
		{"no turn start: done sent within the window", alert(event.KindIdle), "", func(s *state.State) { s.Dedupe["s|finished"] = earlier }, "done-sent"},
		{"no turn start: done sent long ago", alert(event.KindIdle), "", func(s *state.State) { s.Dedupe["s|finished"] = t0.Add(-time.Hour) }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := holdTestState()
			tc.set(&st)
			if got := Stale(st, tc.a, tc.tool, 10*time.Minute, t0); got != tc.want {
				t.Errorf("Stale = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHoldEnabled(t *testing.T) {
	cfg := config.Defaults()
	if !HoldEnabled(cfg) {
		t.Error("default must hold")
	}
	cfg.Noise.HoldWhileActiveTimeout = 0
	if HoldEnabled(cfg) {
		t.Error("timeout 0 disables")
	}
	cfg = config.Defaults()
	cfg.Noise.OnlyWhenAway = false
	if HoldEnabled(cfg) {
		t.Error("only_when_away=false disables")
	}
}
