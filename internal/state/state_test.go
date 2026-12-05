package state

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRoundTripAndMissing(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "nested"))
	st, err := s.Read()
	if err != nil || st.TurnStarts == nil {
		t.Fatalf("read missing: %v %+v", err, st)
	}
	now := time.Now()
	err = s.Update(func(st *State) error {
		st.TurnStarts["a"] = now
		st.SessionTitles["a"] = SessionTitle{Title: "T", Seen: now}
		st.Sends = append(st.Sends, now)
		st.Messages = append(st.Messages, MessageRecord{SessionID: "a", Channel: "slack", Time: now})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _ = s.Read()
	if !st.TurnStarts["a"].Equal(now) || st.SessionTitles["a"].Title != "T" || len(st.Sends) != 1 || len(st.Messages) != 1 {
		t.Errorf("%+v", st)
	}
}

func TestUpdateErrorDoesNotWrite(t *testing.T) {
	s := Open(t.TempDir())
	_ = s.Update(func(st *State) error { st.Dedupe["k"] = time.Now(); return nil })
	_ = s.Update(func(st *State) error { delete(st.Dedupe, "k"); return os.ErrInvalid })
	st, _ := s.Read()
	if _, ok := st.Dedupe["k"]; !ok {
		t.Error("failed update was persisted")
	}
}

func TestCorruptStartsFresh(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not json"), 0o600)
	s := Open(dir)
	if _, err := s.Read(); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(st *State) error { st.TurnStarts["x"] = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Read()
	if len(st.TurnStarts) != 1 {
		t.Errorf("%+v", st)
	}
}

func TestPrune(t *testing.T) {
	now := time.Now()
	old := now.Add(-25 * time.Hour)
	st := State{
		TurnStarts:    map[string]time.Time{"old": old, "new": now},
		SessionTitles: map[string]SessionTitle{"old": {Seen: old}, "new": {Seen: now}},
		Dedupe:        map[string]time.Time{"old": old, "new": now},
		Sends:         []time.Time{old, now},
	}
	for i := 0; i < 250; i++ {
		st.Messages = append(st.Messages, MessageRecord{MessageID: string(rune('a' + i%26)), Time: now.Add(time.Duration(i) * time.Second)})
	}
	st.Messages = append(st.Messages, MessageRecord{Time: old})
	st.Prune(now.Add(time.Hour), MaxAge)
	if len(st.TurnStarts) != 1 || len(st.SessionTitles) != 1 || len(st.Dedupe) != 1 || len(st.Sends) != 1 {
		t.Errorf("%+v", st)
	}
	if len(st.Messages) != 200 || !st.Messages[199].Time.Equal(now.Add(249*time.Second)) {
		t.Errorf("messages: %d", len(st.Messages))
	}
}

func TestConcurrentUpdates(t *testing.T) {
	s := Open(t.TempDir())
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Separate Store values mimic separate processes (own lock fds).
			err := Open(s.dir).Update(func(st *State) error {
				st.Sends = append(st.Sends, time.Now())
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	st, _ := s.Read()
	if len(st.Sends) != n {
		t.Errorf("lost updates: %d/%d", len(st.Sends), n)
	}
}

func TestPendingPersistsAndPrunes(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now()
	err := s.Update(func(st *State) error {
		st.TelegramOffset = 12
		st.Pending["fresh1"] = PendingRequest{ID: "fresh1", Kind: "permission", Created: now, Expires: now.Add(time.Hour),
			Answer: &Answer{Choice: "a", By: 5, At: now}, Text: "t"}
		st.Pending["old001"] = PendingRequest{ID: "old001", Created: now.Add(-25 * time.Hour), Expires: now.Add(-24*time.Hour - time.Minute), Resolved: ResolvedPhone}
		st.Pending["old002"] = PendingRequest{ID: "old002", Created: now.Add(-30 * time.Hour), Expires: now.Add(-29 * time.Hour)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read()
	if got.TelegramOffset != 12 || len(got.Pending) != 1 {
		t.Fatalf("state: offset=%d pending=%v", got.TelegramOffset, got.Pending)
	}
	if p := got.Pending["fresh1"]; p.Answer == nil || p.Answer.Choice != "a" || p.Answer.By != 5 || p.Text != "t" {
		t.Errorf("fresh1: %+v", p)
	}
	// An old state file without the new fields still loads with a usable map.
	if err := os.WriteFile(filepath.Join(s.dir, "state.json"), []byte(`{"turn_starts":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(st *State) error { st.Pending["x"] = PendingRequest{ID: "x", Created: now}; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsRespondSeenAndClearsDeadText(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now()
	err := s.Update(func(st *State) error {
		st.RespondSeen = now.Add(-6 * 24 * time.Hour) // far older than MaxAge
		st.Pending["live01"] = PendingRequest{ID: "live01", Created: now, Expires: now.Add(time.Hour), Text: "keep"}
		st.Pending["exp001"] = PendingRequest{ID: "exp001", Created: now.Add(-time.Hour), Expires: now.Add(-time.Minute), Text: "secret command"}
		st.Pending["res001"] = PendingRequest{ID: "res001", Created: now, Expires: now.Add(time.Hour), Resolved: ResolvedTerminal, Text: "secret command"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read()
	if !got.RespondActive(now) || got.RespondSeen.IsZero() {
		t.Errorf("RespondSeen pruned: %v", got.RespondSeen)
	}
	if got.Pending["live01"].Text != "keep" || got.Pending["exp001"].Text != "" || got.Pending["res001"].Text != "" {
		t.Errorf("pending texts: %+v", got.Pending)
	}
}

func TestRespondActive(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		seen time.Time
		want bool
	}{
		{time.Time{}, false},
		{now.Add(-time.Minute), true},
		{now.Add(-RespondFresh + time.Minute), true},
		{now.Add(-RespondFresh - time.Minute), false},
	} {
		if got := (State{RespondSeen: tc.seen}).RespondActive(now); got != tc.want {
			t.Errorf("seen %v: %v, want %v", tc.seen, got, tc.want)
		}
	}
}
