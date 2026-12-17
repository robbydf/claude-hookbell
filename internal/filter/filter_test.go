package filter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/state"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func cfg() config.Config {
	c := config.Defaults()
	return c
}

func newState() *state.State {
	return &state.State{TurnStarts: map[string]time.Time{}, Dedupe: map[string]time.Time{}}
}

func alert(k event.Kind) event.Alert { return event.Alert{Kind: k, SessionID: "s1"} }

func TestCheckTable(t *testing.T) {
	tests := []struct {
		name   string
		mod    func(*config.Config, *state.State)
		kind   event.Kind
		now    time.Time
		send   bool
		reason string
	}{
		{"ok", nil, event.KindPermission, t0, true, "ok"},
		{"disabled", func(c *config.Config, _ *state.State) { c.Events.Permission = false }, event.KindPermission, t0, false, "disabled"},
		{"unknown kind disabled", nil, event.Kind("bogus"), t0, false, "disabled"},
		{"short finished", func(_ *config.Config, s *state.State) { s.TurnStarts["s1"] = t0.Add(-5 * time.Second) }, event.KindFinished, t0, false, "short-turn"},
		{"long finished", func(_ *config.Config, s *state.State) { s.TurnStarts["s1"] = t0.Add(-31 * time.Second) }, event.KindFinished, t0, true, "ok"},
		{"exactly min", func(_ *config.Config, s *state.State) { s.TurnStarts["s1"] = t0.Add(-30 * time.Second) }, event.KindFinished, t0, true, "ok"},
		{"missing start allows", nil, event.KindFinished, t0, true, "ok"},
		{"other session start ignored", func(_ *config.Config, s *state.State) { s.TurnStarts["x"] = t0 }, event.KindFinished, t0, true, "ok"},
		{"short-turn only for finished", func(_ *config.Config, s *state.State) { s.TurnStarts["s1"] = t0 }, event.KindPermission, t0, true, "ok"},
		{"min duration zero disables", func(c *config.Config, s *state.State) {
			c.Noise.MinTaskDuration = 0
			s.TurnStarts["s1"] = t0
		}, event.KindFinished, t0, true, "ok"},
		{"duplicate", func(_ *config.Config, s *state.State) { s.Dedupe["s1|permission"] = t0.Add(-10 * time.Second) }, event.KindPermission, t0, false, "duplicate"},
		{"dedupe expired", func(_ *config.Config, s *state.State) { s.Dedupe["s1|permission"] = t0.Add(-61 * time.Second) }, event.KindPermission, t0, true, "ok"},
		{"dedupe different kind", func(_ *config.Config, s *state.State) { s.Dedupe["s1|plan"] = t0 }, event.KindPermission, t0, true, "ok"},
		{"dedupe different session", func(_ *config.Config, s *state.State) { s.Dedupe["s2|permission"] = t0 }, event.KindPermission, t0, true, "ok"},
		{"dedupe zero disables", func(c *config.Config, s *state.State) {
			c.Noise.DedupeWindow = 0
			s.Dedupe["s1|permission"] = t0
		}, event.KindPermission, t0, true, "ok"},
		{"rate limited", func(_ *config.Config, s *state.State) {
			for i := 0; i < 10; i++ {
				s.Sends = append(s.Sends, t0.Add(-time.Duration(i+1)*time.Second))
			}
		}, event.KindPermission, t0, false, "rate-limited"},
		{"rate under limit", func(_ *config.Config, s *state.State) {
			for i := 0; i < 9; i++ {
				s.Sends = append(s.Sends, t0.Add(-time.Duration(i+1)*time.Second))
			}
		}, event.KindPermission, t0, true, "ok"},
		{"rate old sends ignored", func(_ *config.Config, s *state.State) {
			for i := 0; i < 20; i++ {
				s.Sends = append(s.Sends, t0.Add(-10*time.Minute))
			}
		}, event.KindPermission, t0, true, "ok"},
		{"rate zero count disables", func(c *config.Config, s *state.State) {
			c.Noise.RateLimit.Count = 0
			for i := 0; i < 50; i++ {
				s.Sends = append(s.Sends, t0)
			}
		}, event.KindPermission, t0, true, "ok"},
		// ordering
		{"disabled beats short-turn", func(c *config.Config, s *state.State) {
			c.Events.Finished = false
			s.TurnStarts["s1"] = t0
		}, event.KindFinished, t0, false, "disabled"},
		{"short-turn beats duplicate", func(_ *config.Config, s *state.State) {
			s.TurnStarts["s1"] = t0
			s.Dedupe["s1|finished"] = t0
		}, event.KindFinished, t0, false, "short-turn"},
		{"duplicate beats rate", func(c *config.Config, s *state.State) {
			c.Noise.RateLimit.Count = 1
			s.Sends = []time.Time{t0}
			s.Dedupe["s1|permission"] = t0
		}, event.KindPermission, t0, false, "duplicate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, s := cfg(), newState()
			if tc.mod != nil {
				tc.mod(&c, s)
			}
			d := Check(c, s, alert(tc.kind), tc.now)
			if d.Send != tc.send || d.Reason != tc.reason {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

func TestCheckDoesNotMutate(t *testing.T) {
	c, s := cfg(), newState()
	Check(c, s, alert(event.KindPermission), t0)
	if len(s.Dedupe) != 0 || len(s.Sends) != 0 {
		t.Fatalf("mutated: %+v", s)
	}
}

func TestSuppressedRecordsNothing(t *testing.T) {
	c, s := cfg(), newState()
	c.Events.Plan = false
	if Check(c, s, alert(event.KindPlan), t0).Send {
		t.Fatal("should suppress")
	}
	if len(s.Dedupe) != 0 || len(s.Sends) != 0 {
		t.Fatalf("recorded: %+v", s)
	}
}

func TestRecordThenDuplicate(t *testing.T) {
	c := cfg()
	s := &state.State{} // nil maps
	a := alert(event.KindPermission)
	if !Check(c, s, a, t0).Send {
		t.Fatal("first should send")
	}
	Record(s, a, t0)
	if d := Check(c, s, a, t0.Add(time.Second)); d.Send || d.Reason != "duplicate" {
		t.Fatalf("got %+v", d)
	}
	if len(s.Sends) != 1 {
		t.Fatal("sends not recorded")
	}
	// Rate limit reached through Record.
	c.Noise.DedupeWindow = 0
	c.Noise.RateLimit = config.RateLimit{Count: 2, Window: time.Minute}
	Record(s, a, t0.Add(2*time.Second))
	if d := Check(c, s, a, t0.Add(3*time.Second)); d.Send || d.Reason != "rate-limited" {
		t.Fatalf("got %+v", d)
	}
}

func TestRecordTurnStart(t *testing.T) {
	s := &state.State{}
	RecordTurnStart(s, "s1", t0)
	if !s.TurnStarts["s1"].Equal(t0) {
		t.Fatal("not recorded")
	}
	c := cfg()
	if d := Check(c, s, alert(event.KindFinished), t0.Add(time.Second)); d.Reason != "short-turn" {
		t.Fatalf("got %+v", d)
	}
}

func TestAway(t *testing.T) {
	ctx := context.Background()
	c := cfg()
	tests := []struct {
		name   string
		only   bool
		d      idle.Detector
		send   bool
		reason string
	}{
		{"not only-when-away", false, idle.Fixed(0, nil), true, "ok"},
		{"active", true, idle.Fixed(10*time.Second, nil), false, "user-active"},
		{"idle enough", true, idle.Fixed(5*time.Minute, nil), true, "ok"},
		{"exactly threshold", true, idle.Fixed(2*time.Minute, nil), true, "ok"},
		{"unknown", true, idle.Fixed(0, idle.ErrUnavailable), true, "ok (idle unknown: idle detection unavailable)"},
		{"other error", true, idle.Fixed(0, errors.New("boom")), true, "ok (idle unknown: boom)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c.Noise.OnlyWhenAway = tc.only
			d := Away(ctx, c, tc.d)
			if d.Send != tc.send || d.Reason != tc.reason {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

func TestAwayLocked(t *testing.T) {
	ctx := context.Background()
	active := idle.Fixed(5*time.Second, nil)
	tests := []struct {
		name   string
		on     bool
		d      idle.Detector
		send   bool
		reason string
	}{
		{"locked while active", true, idle.FixedLock(active, true, nil), true, ReasonLocked},
		{"unlocked while active", true, idle.FixedLock(active, false, nil), false, "user-active"},
		{"lock unknown while active", true, idle.FixedLock(active, false, idle.ErrUnavailable), false, "user-active"},
		{"no lock support", true, active, false, "user-active"},
		{"locked but setting off", false, idle.FixedLock(active, true, nil), false, "user-active"},
		{"idle beats lock check", true, idle.FixedLock(idle.Fixed(time.Hour, nil), false, nil), true, "ok"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg()
			c.Noise.OnlyWhenAway = true
			c.Noise.LockCountsAsAway = tc.on
			d := Away(ctx, c, tc.d)
			if d.Send != tc.send || d.Reason != tc.reason {
				t.Fatalf("got %+v", d)
			}
		})
	}
}

func TestCheckRateAndRecordSend(t *testing.T) {
	cfg := config.Defaults()
	cfg.Noise.RateLimit = config.RateLimit{Count: 2, Window: time.Minute}
	cfg.Noise.DedupeWindow = config.Duration(time.Hour)
	st := &state.State{}
	now := time.Now()
	for i := 0; i < 2; i++ {
		if d := CheckRate(cfg, st, now); !d.Send {
			t.Fatalf("send %d refused: %+v", i, d)
		}
		RecordSend(st, now) // identical sends are fine: dedupe does not apply
	}
	if d := CheckRate(cfg, st, now); d.Send || d.Reason != "rate-limited" {
		t.Errorf("third: %+v", d)
	}
	if d := CheckRate(cfg, st, now.Add(2*time.Minute)); !d.Send {
		t.Errorf("after window: %+v", d)
	}
	if len(st.Dedupe) != 0 {
		t.Error("RecordSend touched dedupe")
	}
}
