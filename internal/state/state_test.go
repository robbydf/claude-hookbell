package state

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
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

func TestPruneDropsSlackText(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now()
	mk := func(id, res string, exp time.Time) PendingRequest {
		return PendingRequest{ID: id, Created: now, Expires: exp, Resolved: res,
			Slack: &SlackMessage{Channel: "C1", TS: "1.2", Blocks: []byte(`[{"type":"section"}]`), Fallback: "secret"}}
	}
	err := s.Update(func(st *State) error {
		st.Pending["live01"] = mk("live01", "", now.Add(time.Hour))
		st.Pending["res001"] = mk("res001", ResolvedTerminal, now.Add(time.Hour))
		st.Pending["exp001"] = mk("exp001", "", now.Add(-time.Minute))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read()
	if !got.Pending["live01"].HasText() {
		t.Error("live request lost its Slack text")
	}
	for _, id := range []string{"res001", "exp001"} {
		if got.Pending[id].HasText() {
			t.Errorf("%s kept Slack text", id)
		}
	}
}

func TestOldPendingJSONAndAnswerAllowed(t *testing.T) {
	dir := t.TempDir()
	old := `{"pending":{"abc123":{"id":"abc123","kind":"permission","chat_id":"5","message_id":"7","allowed_users":[5],"auth_chat_id":5,"answer":{"choice":"allow","by":5}}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := Open(dir).Read()
	r := st.Pending["abc123"]
	if r.Slack != nil || r.Answer == nil || r.Answer.Via() != ChannelTelegram || !r.AnswerAllowed() {
		t.Fatalf("old state not read as telegram answer: %+v", r)
	}
	r.Answer.By = 6
	if r.AnswerAllowed() {
		t.Error("telegram answer from a user outside the request list allowed")
	}
	sl := PendingRequest{Slack: &SlackMessage{AllowedUsers: []string{"U1"}}, Answer: &Answer{Choice: "allow", ByID: "U1", Channel: ChannelSlack}}
	if !sl.AnswerAllowed() {
		t.Error("slack answer by listed user refused")
	}
	sl.Answer.ByID = "U2"
	if sl.AnswerAllowed() {
		t.Error("slack answer by unlisted user allowed")
	}
	sl.Answer.ByID = ""
	if sl.AnswerAllowed() {
		t.Error("slack answer without user allowed")
	}
	if (PendingRequest{Answer: &Answer{ByID: "U1", Channel: ChannelSlack}}).AnswerAllowed() {
		t.Error("slack answer without slack message allowed")
	}
}

func TestHoldRecordLive(t *testing.T) {
	now := time.Now()
	h := HoldRecord{Start: now.Add(-9 * time.Minute), Held: true}
	if !h.Live(10*time.Minute, now) {
		t.Error("inside the timeout must be live")
	}
	if h.Live(8*time.Minute, now) {
		t.Error("past timeout+grace must be dead")
	}
	if (HoldRecord{Start: now}).Live(time.Hour, now) {
		t.Error("a record that never started holding is not live")
	}
}

func TestToolDoneCapAndHeldSession(t *testing.T) {
	var s State
	s.init()
	now := time.Now()
	for i := 0; i < 40; i++ {
		s.AddToolDone("a", "Read", now.Add(time.Duration(i)*time.Second))
	}
	if n := len(s.ToolDone["a"]); n != maxToolDone {
		t.Errorf("ToolDone = %d, want %d", n, maxToolDone)
	}
	s.Holding[HoldKey("a", "permission")] = HoldRecord{Start: now, Held: true}
	s.Holding[HoldKey("ab", "permission")] = HoldRecord{Start: now, Held: true}
	if !s.HeldSession("a", time.Minute, now) || s.HeldSession("b", time.Minute, now) {
		t.Error("HeldSession must match the exact session id")
	}
	if s.LiveHolds(time.Minute, now) != 2 || s.LiveHolds(time.Minute, now.Add(time.Hour)) != 0 {
		t.Error("LiveHolds")
	}
}

func TestPruneHoldSignals(t *testing.T) {
	var s State
	s.init()
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	s.LastFinished["old"], s.LastFinished["new"] = old, now
	s.LastAlert["old"] = AlertRecord{Time: old, Kind: "idle"}
	s.LastAlert["new"] = AlertRecord{Time: now, Kind: "idle"}
	s.ToolDone["old"] = []ToolDoneRecord{{Time: old, Tool: "x"}}
	s.ToolDone["mixed"] = []ToolDoneRecord{{Time: old, Tool: "x"}, {Time: now, Tool: "y"}}
	s.Holding["dead"] = HoldRecord{Start: now.Add(-2 * time.Hour), Held: true}
	s.Holding["live"] = HoldRecord{Start: now, Held: true}
	s.Prune(now, MaxAge)
	if len(s.LastFinished) != 1 || len(s.LastAlert) != 1 {
		t.Errorf("old signals kept: %+v %+v", s.LastFinished, s.LastAlert)
	}
	if _, ok := s.ToolDone["old"]; ok || len(s.ToolDone["mixed"]) != 1 {
		t.Errorf("ToolDone: %+v", s.ToolDone)
	}
	if _, ok := s.Holding["dead"]; ok || len(s.Holding) != 1 {
		t.Errorf("Holding: %+v", s.Holding)
	}
}

func flowFixture() *qflow.Flow {
	return &qflow.Flow{
		Questions: []qflow.Question{{Text: "Q1", Labels: []string{"A", "B"}, Descs: []string{"", ""}}},
		Step:      1,
		Answers:   []string{"B"},
		Posted: []qflow.PostedMsg{
			{Step: 0, Channel: "telegram", ChatID: "5", MessageID: "9", Text: "body", Blocks: []byte(`[{"x":1}]`)},
		},
	}
}

func TestStateFlowRoundTrip(t *testing.T) {
	s := Open(t.TempDir())
	want := PendingRequest{ID: "flow01", Created: time.Now().UTC().Truncate(time.Second),
		Expires: time.Now().Add(time.Hour).UTC().Truncate(time.Second), Flow: flowFixture()}
	if err := s.Update(func(st *State) error { st.Pending["flow01"] = want; return nil }); err != nil {
		t.Fatal(err)
	}
	st, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := st.Pending["flow01"]
	if !reflect.DeepEqual(got.Flow, want.Flow) {
		t.Fatalf("flow = %+v, want %+v", got.Flow, want.Flow)
	}

	got.DropText()
	p := got.Flow.Posted[0]
	if p.Text != "" || len(p.Blocks) != 0 {
		t.Errorf("DropText kept posted body: %+v", p)
	}
	if !reflect.DeepEqual(got.Flow.Answers, []string{"B"}) {
		t.Errorf("DropText lost answers: %v", got.Flow.Answers)
	}
}

func TestHasTextFlow(t *testing.T) {
	r := PendingRequest{ID: "flow02", Flow: flowFixture()}
	if !r.HasText() {
		t.Fatal("HasText false with text only in Flow.Posted")
	}
	r.DropText()
	if r.HasText() {
		t.Fatal("HasText true after DropText")
	}
}

func TestCopilotSessionRecords(t *testing.T) {
	now := time.Now()
	var s State
	s.Prune(now, MaxAge)
	s.RecordCopilotSessionStart("", now)
	if len(s.CopilotSessions) != 0 || !s.CopilotSessionStartSeen.IsZero() {
		t.Fatalf("empty id recorded: %+v", s)
	}
	s.RecordCopilotSessionStart("c1", now)
	if !s.CopilotSessionKnown("c1") || !s.CopilotSessionStartSeen.Equal(now) {
		t.Fatalf("c1 not recorded: %+v", s)
	}
	s.TouchCopilotSession("sub", now)
	if s.CopilotSessionKnown("sub") {
		t.Fatal("touch added unknown id")
	}
	s.TouchCopilotSession("c1", now.Add(time.Hour))
	if !s.CopilotSessions["c1"].Equal(now.Add(time.Hour)) {
		t.Fatalf("touch did not refresh: %v", s.CopilotSessions["c1"])
	}
}

func TestCopilotSessionsPrune(t *testing.T) {
	now := time.Now()
	var s State
	s.RecordCopilotSessionStart("fresh", now.Add(-47*time.Hour))
	s.RecordCopilotSessionStart("old", now.Add(-49*time.Hour))
	s.CopilotSessionStartSeen = now.Add(-30 * 24 * time.Hour)
	s.Prune(now, MaxAge)
	if !s.CopilotSessionKnown("fresh") || s.CopilotSessionKnown("old") {
		t.Fatalf("prune wrong: %+v", s.CopilotSessions)
	}
	if !s.CopilotSessionStartSeen.Equal(now.Add(-30 * 24 * time.Hour)) {
		t.Fatalf("start-seen pruned: %v", s.CopilotSessionStartSeen)
	}
	var c State
	for i := 0; i < 1005; i++ {
		c.RecordCopilotSessionStart(fmt.Sprintf("s%04d", i), now.Add(-time.Duration(1005-i)*time.Second))
	}
	c.Prune(now, MaxAge)
	if len(c.CopilotSessions) != 1000 {
		t.Fatalf("cap: got %d", len(c.CopilotSessions))
	}
	if c.CopilotSessionKnown("s0004") || !c.CopilotSessionKnown("s0005") || !c.CopilotSessionKnown("s1004") {
		t.Fatal("cap did not keep the newest")
	}
}

func TestCopilotSessionRecordsZeroState(t *testing.T) {
	now := time.Now()
	var s State
	s.RecordCopilotSessionStart("c1", now)
	if !s.CopilotSessionKnown("c1") {
		t.Fatal("c1 unknown")
	}
	var z State
	z.TouchCopilotSession("c1", now)
	if z.CopilotSessionKnown("c1") || len(z.CopilotSessions) != 0 {
		t.Fatalf("touch on zero state added: %+v", z.CopilotSessions)
	}
}

func TestCopilotSessionPrunedNotRevived(t *testing.T) {
	now := time.Now()
	var s State
	s.RecordCopilotSessionStart("c1", now.Add(-49*time.Hour))
	s.Prune(now, MaxAge)
	s.TouchCopilotSession("c1", now)
	if s.CopilotSessionKnown("c1") {
		t.Fatal("pruned session revived by touch")
	}
}

func TestCopilotSessionsRoundTrip(t *testing.T) {
	st := Open(t.TempDir())
	now := time.Now().Truncate(time.Second)
	if err := st.Update(func(s *State) error {
		s.RecordCopilotSessionStart("c1", now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !got.CopilotSessionKnown("c1") || !got.CopilotSessions["c1"].Equal(now) || !got.CopilotSessionStartSeen.Equal(now) {
		t.Fatalf("round trip lost data: %+v", got)
	}
}

func TestCopilotSessionsLegacyState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Open(dir).Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.CopilotSessions == nil || len(got.CopilotSessions) != 0 || !got.CopilotSessionStartSeen.IsZero() {
		t.Fatalf("legacy state: %+v", got)
	}
}
