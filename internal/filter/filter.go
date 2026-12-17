// Package filter decides whether an alert should be delivered, based on the
// noise settings in config.Config and the shared state.State.
//
// Intended call sequence (the idle probe is slow and must not run while the
// state file lock is held):
//
//  1. store.Update(func(st) { d = Check(cfg, st, a, now) })  // cheap; no mutation
//     If !d.Send, stop.
//  2. d = Away(ctx, cfg, idle.Detect())                       // outside any lock
//     If !d.Send, stop. A user-active suppression consumes no dedupe/rate slot.
//  3. store.Update(func(st) {                                 // re-check, then record
//     if d = Check(cfg, st, a, now); d.Send { Record(st, a, now) }
//     })
//     Re-checking closes the race with concurrent hooks; only if it still
//     passes does the caller deliver.
//
// Check never mutates state, so suppressed alerts leave no trace.
package filter

import (
	"context"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Decision is the outcome of a filter check.
type Decision struct {
	Send   bool
	Reason string
}

func suppress(reason string) Decision { return Decision{false, reason} }
func send(reason string) Decision     { return Decision{true, reason} }

func dedupeKey(a event.Alert) string { return a.SessionID + "|" + string(a.Kind) }

// RecordTurnStart notes that a turn began for the session.
func RecordTurnStart(st *state.State, sessionID string, now time.Time) {
	if st.TurnStarts == nil {
		st.TurnStarts = map[string]time.Time{}
	}
	st.TurnStarts[sessionID] = now
}

// Check applies, in order: event enabled, minimum task duration (finished
// alerts only), dedupe, rate limit. It does not modify st.
func Check(cfg config.Config, st *state.State, a event.Alert, now time.Time) Decision {
	if !cfg.Events.Enabled(string(a.Kind)) {
		return suppress("disabled")
	}
	n := cfg.Noise
	if a.Kind == event.KindFinished && n.MinTaskDuration > 0 {
		if start, ok := st.TurnStarts[a.SessionID]; ok && now.Sub(start) < n.MinTaskDuration.D() {
			return suppress("short-turn")
		}
	}
	if w := n.DedupeWindow.D(); w > 0 {
		if last, ok := st.Dedupe[dedupeKey(a)]; ok && now.Sub(last) < w {
			return suppress("duplicate")
		}
	}
	return CheckRate(cfg, st, now)
}

// CheckRate applies only the rate limit. It does not modify st.
func CheckRate(cfg config.Config, st *state.State, now time.Time) Decision {
	if rl := cfg.Noise.RateLimit; rl.Count > 0 && rl.Window > 0 {
		cnt := 0
		for _, t := range st.Sends {
			if now.Sub(t) < rl.Window {
				cnt++
			}
		}
		if cnt >= rl.Count {
			return suppress("rate-limited")
		}
	}
	return send("ok")
}

// Record stores the dedupe key and send time for an alert that is about to be
// delivered. Call it under the state lock after Check (and Away) passed.
func Record(st *state.State, a event.Alert, now time.Time) {
	if st.Dedupe == nil {
		st.Dedupe = map[string]time.Time{}
	}
	st.Dedupe[dedupeKey(a)] = now
	st.Sends = append(st.Sends, now)
}

// RecordSend counts one send against the rate limit without touching dedupe.
func RecordSend(st *state.State, now time.Time) { st.Sends = append(st.Sends, now) }

// ReasonIdleUnknown prefixes the Decision reason when idle time could not be
// determined and the alert is sent anyway (fail open).
const ReasonIdleUnknown = "ok (idle unknown"

// ReasonUserActive is the Decision reason when Away suppresses an alert
// because the user is at the machine.
const ReasonUserActive = "user-active"

// ReasonLocked is the Decision reason when the screen is locked, which counts
// as away even though idle time is below the threshold.
const ReasonLocked = "ok (locked)"

// HoldEnabled reports whether alerts suppressed only because the user is
// active are held (see Stale and the cli package).
func HoldEnabled(cfg config.Config) bool {
	return cfg.Noise.OnlyWhenAway && cfg.Noise.HoldWhileActiveTimeout > 0
}

// Stale reports why a held alert should be dropped instead of delivered, or ""
// when it is still worth sending. a.Time is the hook time. tool is the tool the
// alert is about (empty when unknown: then any finished tool call after the
// alert counts as an answer). The signals are written by the hook parent and by
// the tool-done hook; all comparisons are strict, so an alert's own write
// (which carries the alert's own time) never counts.
func Stale(st state.State, a event.Alert, tool string, timeout time.Duration, now time.Time) string {
	sid := a.SessionID
	if sid == "" {
		return ""
	}
	t := a.Time
	if ts, ok := st.TurnStarts[sid]; ok && ts.After(t) {
		return "new-turn"
	}
	if a.Kind != event.KindFinished {
		if lf, ok := st.LastFinished[sid]; ok && lf.After(t) {
			return "turn-finished"
		}
	}
	if la, ok := st.LastAlert[sid]; ok && la.Time.After(t) && la.Kind != string(a.Kind) {
		switch event.Kind(la.Kind) {
		case event.KindPermission, event.KindQuestion, event.KindPlan:
			return "superseded"
		}
	}
	switch a.Kind {
	case event.KindPermission, event.KindQuestion, event.KindPlan:
		for _, r := range st.ToolDone[sid] {
			if r.Time.After(t) && (tool == "" || r.Tool == tool) {
				return "answered"
			}
		}
	case event.KindIdle:
		// The Done of the same turn was (or will be) delivered: do not add a
		// Waiting on top of it. Only a Done that was really sent counts
		// (Dedupe), not one that was suppressed.
		fk := string(event.KindFinished)
		if h, ok := st.Holding[state.HoldKey(sid, fk)]; ok && h.Live(timeout, now) {
			return "done-held"
		}
		if sent, ok := st.Dedupe[state.HoldKey(sid, fk)]; ok {
			if ts, ok := st.TurnStarts[sid]; ok {
				if sent.After(ts) {
					return "done-sent"
				}
			} else if t.Sub(sent) < timeout && !sent.After(t) {
				return "done-sent"
			}
		}
	}
	return ""
}

// Away applies the only_when_away setting using the idle detector.
func Away(ctx context.Context, cfg config.Config, d idle.Detector) Decision {
	if !cfg.Noise.OnlyWhenAway {
		return send("ok")
	}
	got, err := d.Idle(ctx)
	if err != nil {
		return send(ReasonIdleUnknown + ": " + err.Error() + ")")
	}
	if got < cfg.Noise.AwayIdleThreshold.D() {
		// Only probe the lock state when idle time alone says "active"; an
		// unknown lock state falls back to the idle result.
		if cfg.Noise.LockCountsAsAway {
			if locked, lerr := idle.Locked(ctx, d); lerr == nil && locked {
				return send(ReasonLocked)
			}
		}
		return suppress(ReasonUserActive)
	}
	return send("ok")
}
