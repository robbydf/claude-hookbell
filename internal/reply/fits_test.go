package reply

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
)

func descFlow(n int) qflow.Flow {
	return qflow.Flow{Questions: []qflow.Question{{Text: "Q?", Labels: []string{"A", "B"},
		Descs: []string{strings.Repeat("d", n), ""}}}}
}

// boundary finds the first description length that does not fit.
func boundary(t *testing.T, ch Channel) int {
	t.Helper()
	for n := 0; n < 20000; n++ {
		if !ch.Fits(flowAlert, descFlow(n), 0) {
			return n
		}
	}
	t.Fatal("always fits")
	return 0
}

// Fits must agree with the real send on both sides of the limit.
func TestFitsAgreesWithPost(t *testing.T) {
	s := newSEnv(t)
	for _, ch := range []Channel{s.flowChan("abcdef"), s.flowSlackChan("abcdef")} {
		t.Run(ch.Name(), func(t *testing.T) {
			n := boundary(t, ch)
			if n == 0 {
				t.Fatal("empty description does not fit")
			}
			if _, err := ch.Post(context.Background(), flowAlert, descFlow(n-1), 0); err != nil {
				t.Errorf("just under: Fits but Post failed: %v", err)
			}
			_, err := ch.Post(context.Background(), flowAlert, descFlow(n), 0)
			if !errors.Is(err, telegram.ErrTooLong) && !errors.Is(err, slack.ErrTooLong) {
				t.Errorf("just over: !Fits but Post err = %v", err)
			}
		})
	}
}

func TestFitsChecksTheGivenStep(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	f := twoQ()
	f.Questions[1].Descs = []string{strings.Repeat("d", 6000), "", ""}
	if !ch.Fits(flowAlert, f, 0) || ch.Fits(flowAlert, f, 1) {
		t.Error("step 0 should fit and step 1 not")
	}
}

// A tap on a message that is no longer live gets the stale toast, even for an
// Other button the message never had.
func TestSlackStaleOtherTapIsAlreadyAnswered(t *testing.T) {
	s := newSEnv(t)
	s.sl.Scopes = "chat:write,channels:read"
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	addFlow(t, s.store, "abcdef", twoQ(), time.Hour, s.flowSlackChan("abcdef"))
	m := postedOf(t, s.store, "abcdef", 0, "slack")
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, m.MessageID, "hb:abcdef:0o1")) {
		t.Fatal("answer refused")
	}
	if s.disp.Handle(context.Background(), tapOf(slUser, slChan, m.MessageID, "hb:abcdef:0x")) {
		t.Fatal("stale Other accepted")
	}
	if eph := s.ephemerals(); len(eph) != 1 || !strings.HasSuffix(eph[0], noticeAnswered) {
		t.Errorf("ephemerals: %v", eph)
	}
}

// The echoed answer is sanitized like the body; the stored answer is raw.
func TestFlowEchoSanitizesAnswer(t *testing.T) {
	raw := "a\u202eb"
	f := qflow.Flow{Questions: []qflow.Question{{Text: "Q?", Labels: []string{raw, "x"}, Descs: []string{"", ""}}}}
	t.Run("telegram", func(t *testing.T) {
		e := newEnv(t)
		addFlow(t, e.store, "abcdef", f, time.Hour, e.flowChan("abcdef"))
		m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
		if !e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
			MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0o0"}) {
			t.Fatal("refused")
		}
		ed := e.f.last("editMessageText")
		if ed == nil || !strings.Contains(ed["text"].(string), "✅ ab") || strings.Contains(ed["text"].(string), "\u202e") {
			t.Errorf("edit: %v", ed)
		}
		if p := e.pending(t, "abcdef"); p.Flow.Answers[0] != raw {
			t.Errorf("stored answer: %q", p.Flow.Answers[0])
		}
	})
	t.Run("slack", func(t *testing.T) {
		s := newSEnv(t)
		addFlow(t, s.store, "abcdef", f, time.Hour, s.flowSlackChan("abcdef"))
		m0 := postedOf(t, s.store, "abcdef", 0, "slack")
		if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, m0.MessageID, "hb:abcdef:0o0")) {
			t.Fatal("refused")
		}
		if up := s.updateText(0); !strings.Contains(up, "✅ ab") || strings.Contains(up, "\u202e") || strings.Contains(up, `\u202e`) {
			t.Errorf("update: %s", up)
		}
		if p := s.pending(t, "abcdef"); p.Flow.Answers[0] != raw {
			t.Errorf("stored answer: %q", p.Flow.Answers[0])
		}
	})
}
