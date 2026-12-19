package qflow

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"
)

func two() Flow {
	return Flow{Questions: []Question{
		{Text: "q1", Labels: []string{"A", "B"}},
		{Text: "q2", Labels: []string{"X", "Y"}},
	}}
}

func multi() Flow {
	return Flow{Questions: []Question{{Text: "m", Labels: []string{"A", "B", "C"}, Multi: true}}}
}

func TestApplyPickAdvances(t *testing.T) {
	f, r, err := Apply(two(), Event{Kind: EvPick, Step: 0, Option: 1, Via: "telegram"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Step != 1 || !reflect.DeepEqual(f.Answers, []string{"B"}) {
		t.Fatalf("flow = %+v", f)
	}
	if !r.Answered || r.Answer != "B" || r.Complete || f.Complete() {
		t.Fatalf("result = %+v", r)
	}
	f, r, err = Apply(f, Event{Kind: EvPick, Step: 1, Option: 0, Via: "slack"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Complete || !f.Complete() || !reflect.DeepEqual(f.Answers, []string{"B", "X"}) {
		t.Fatalf("flow = %+v result = %+v", f, r)
	}
	if !reflect.DeepEqual(f.AnsweredVia, []string{"telegram", "slack"}) {
		t.Fatalf("via = %v", f.AnsweredVia)
	}
}

func TestApplyStaleStep(t *testing.T) {
	f := two()
	f.Step = 1
	f.Answers = []string{"A"}
	f.AnsweredVia = []string{"slack"}
	before := f.Clone()
	g, _, err := Apply(f, Event{Kind: EvPick, Step: 0})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(g, before) || !reflect.DeepEqual(f, before) {
		t.Fatal("flow changed")
	}
}

func TestApplyToggleAndDone(t *testing.T) {
	f := multi()
	var err error
	var r Result
	for _, o := range []int{0, 2, 0} {
		f, r, err = Apply(f, Event{Kind: EvToggle, Step: 0, Option: o})
		if err != nil || !r.Refresh {
			t.Fatalf("toggle %d: %v %+v", o, err, r)
		}
	}
	if !reflect.DeepEqual(f.Picks, []int{2}) {
		t.Fatalf("picks = %v", f.Picks)
	}
	g, r, err := Apply(f, Event{Kind: EvDone, Step: 0})
	if err != nil || r.Answer != "C" || !r.Complete {
		t.Fatalf("done: %v %+v", err, r)
	}
	if len(g.Picks) != 0 {
		t.Fatalf("picks not cleared: %v", g.Picks)
	}
	f, _, _ = Apply(f, Event{Kind: EvToggle, Step: 0, Option: 0})
	if !reflect.DeepEqual(f.Picks, []int{2, 0}) {
		t.Fatalf("picks = %v", f.Picks)
	}
	_, r, err = Apply(f, Event{Kind: EvDone, Step: 0})
	if err != nil || r.Answer != "A, C" {
		t.Fatalf("done: %v %+v", err, r)
	}
}

func TestApplyDoneWithNoPicks(t *testing.T) {
	_, _, err := Apply(multi(), Event{Kind: EvDone, Step: 0})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyPickOnMultiInvalid(t *testing.T) {
	_, _, err := Apply(multi(), Event{Kind: EvPick, Step: 0, Option: 0})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyToggleOnSingleInvalid(t *testing.T) {
	_, _, err := Apply(two(), Event{Kind: EvToggle, Step: 0, Option: 0})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyOptionOutOfRange(t *testing.T) {
	for _, ev := range []Event{
		{Kind: EvPick, Step: 0, Option: 2},
		{Kind: EvPick, Step: 0, Option: -1},
	} {
		if _, _, err := Apply(two(), ev); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: err = %v", ev, err)
		}
	}
	if _, _, err := Apply(multi(), Event{Kind: EvToggle, Step: 0, Option: 3}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("toggle err = %v", err)
	}
}

func TestApplyOtherThenText(t *testing.T) {
	f, r, err := Apply(two(), Event{Kind: EvOther, Step: 0, Via: "telegram"})
	if err != nil || !f.Typing || !r.Prompt || f.TypingVia != "telegram" {
		t.Fatalf("other: %v %+v %+v", err, f, r)
	}
	f, r, err = Apply(f, Event{Kind: EvText, Step: 0, Text: "my own", Via: "telegram"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answer != "my own" || !r.Answered || f.Typing || f.TypingVia != "" || f.Step != 1 {
		t.Fatalf("text: %+v %+v", f, r)
	}
}

func TestApplyTextWithoutOther(t *testing.T) {
	_, _, err := Apply(two(), Event{Kind: EvText, Step: 0, Text: "x"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyTextWrongChannel(t *testing.T) {
	f, _, _ := Apply(two(), Event{Kind: EvOther, Step: 0, Via: "telegram"})
	if _, _, err := Apply(f, Event{Kind: EvText, Step: 0, Text: "x", Via: "slack"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	g, _, err := Apply(f, Event{Kind: EvText, Step: 0, Text: "x", Via: "telegram"})
	if err != nil || !reflect.DeepEqual(g.AnsweredVia, []string{"telegram"}) {
		t.Fatalf("%v %v", err, g.AnsweredVia)
	}
}

func TestApplyTextStaleStep(t *testing.T) {
	f := two()
	f.Step = 1
	f.Typing = true
	f.TypingVia = "slack"
	_, _, err := Apply(f, Event{Kind: EvText, Step: 0, Text: "x", Via: "slack"})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyTextEmptyInvalid(t *testing.T) {
	f, _, _ := Apply(two(), Event{Kind: EvOther, Step: 0, Via: "slack"})
	if _, _, err := Apply(f, Event{Kind: EvText, Step: 0, Text: "  ", Via: "slack"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyMultiPicksPlusText(t *testing.T) {
	f := multi()
	f, _, _ = Apply(f, Event{Kind: EvToggle, Step: 0, Option: 0})
	f, _, _ = Apply(f, Event{Kind: EvToggle, Step: 0, Option: 2})
	f, r, err := Apply(f, Event{Kind: EvOther, Step: 0, Via: "slack"})
	if err != nil || !r.Prompt {
		t.Fatal(err, r)
	}
	_, r, err = Apply(f, Event{Kind: EvText, Step: 0, Text: "D", Via: "slack"})
	if err != nil || r.Answer != "A, C, D" || !r.Complete {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestApplyOtherOnlyQuestion(t *testing.T) {
	f := Flow{Questions: []Question{{Text: "free", Labels: []string{"A"}, OtherOnly: true}}}
	for _, k := range []EventKind{EvPick, EvToggle, EvDone} {
		if _, _, err := Apply(f, Event{Kind: k, Step: 0}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("kind %d: err = %v", k, err)
		}
	}
	f, _, err := Apply(f, Event{Kind: EvOther, Step: 0, Via: "slack"})
	if err != nil {
		t.Fatal(err)
	}
	_, r, err := Apply(f, Event{Kind: EvText, Step: 0, Text: "hi", Via: "slack"})
	if err != nil || r.Answer != "hi" || !r.Complete {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestApplyPickCancelsTyping(t *testing.T) {
	f, _, _ := Apply(two(), Event{Kind: EvOther, Step: 0, Via: "slack"})
	g, _, err := Apply(f, Event{Kind: EvPick, Step: 0, Option: 0})
	if err != nil || g.Typing || g.TypingVia != "" || g.Step != 1 {
		t.Fatalf("%v %+v", err, g)
	}
	m := multi()
	m, _, _ = Apply(m, Event{Kind: EvOther, Step: 0, Via: "slack"})
	m, _, err = Apply(m, Event{Kind: EvToggle, Step: 0, Option: 1})
	if err != nil || m.Typing || m.TypingVia != "" || !reflect.DeepEqual(m.Picks, []int{1}) {
		t.Fatalf("%v %+v", err, m)
	}
}

func TestApplyAfterComplete(t *testing.T) {
	f := Flow{Questions: []Question{{Text: "q", Labels: []string{"A"}}}}
	f, _, _ = Apply(f, Event{Kind: EvPick, Step: 0, Option: 0})
	for _, k := range []EventKind{EvPick, EvToggle, EvDone, EvOther, EvText} {
		if _, _, err := Apply(f, Event{Kind: k, Step: 1, Text: "x"}); !errors.Is(err, ErrStale) {
			t.Fatalf("kind %d: err = %v", k, err)
		}
	}
}

func TestApplyDoesNotMutateInput(t *testing.T) {
	f := multi()
	f.Picks = []int{1, 0}
	f.Answers = nil
	f.Posted = []PostedMsg{{Text: "t", Blocks: json.RawMessage(`[1]`)}}
	orig := f.Clone()
	for _, ev := range []Event{
		{Kind: EvToggle, Step: 0, Option: 2},
		{Kind: EvToggle, Step: 0, Option: 1},
		{Kind: EvDone, Step: 0},
		{Kind: EvOther, Step: 0, Via: "slack"},
	} {
		if _, _, err := Apply(f, ev); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(f, orig) {
			t.Fatalf("mutated after %+v: %+v", ev, f)
		}
	}
}

func TestCloneIsDeep(t *testing.T) {
	f := two()
	f.Picks = []int{1}
	f.Answers = []string{"A"}
	f.AnsweredVia = []string{"slack"}
	f.Posted = []PostedMsg{{Text: "hello", Blocks: json.RawMessage(`[{"a":1}]`)}}
	c := f.Clone()
	c.Posted[0].Text = ""
	c.Posted[0].Blocks[2] = 'Z'
	c.Questions[0].Labels[0] = "Q"
	c.Picks[0] = 9
	c.Answers[0] = "Z"
	if f.Posted[0].Text != "hello" || string(f.Posted[0].Blocks) != `[{"a":1}]` ||
		f.Questions[0].Labels[0] != "A" || f.Picks[0] != 1 || f.Answers[0] != "A" {
		t.Fatalf("original changed: %+v", f)
	}
}

func TestNeverCompleteEarly(t *testing.T) {
	root := Flow{Questions: []Question{
		{Text: "s", Labels: []string{"A", "B", "C", "D"}},
		{Text: "m", Labels: []string{"A", "B", "C", "D"}, Multi: true},
		{Text: "o", OtherOnly: true},
	}}
	var evs []Event
	for _, k := range []EventKind{EvPick, EvToggle, EvDone, EvOther, EvText} {
		for s := 0; s < 4; s++ {
			for o := 0; o < 4; o++ {
				if k == EvText && o > 1 || (k == EvDone || k == EvOther) && o > 0 {
					continue
				}
				ev := Event{Kind: k, Step: s, Option: o, Via: "slack"}
				if k == EvText {
					ev.Text = "t" + strconv.Itoa(o)
					if o == 1 {
						ev.Text = "  "
					}
				}
				evs = append(evs, ev)
			}
		}
	}
	// Full enumeration is too large; use a deterministic LCG for 200k walks of length 12.
	seed := uint64(1)
	next := func() int {
		seed = seed*6364136223846793005 + 1442695040888963407
		return int(seed >> 33)
	}
	completed := 0
	for w := 0; w < 200000; w++ {
		f := root.Clone()
		for i := 0; i < 12; i++ {
			g, r, err := Apply(f, evs[next()%len(evs)])
			if err != nil {
				continue
			}
			f = g
			if r.Complete != f.Complete() {
				t.Fatalf("result/flow Complete disagree: %+v", f)
			}
			if f.Complete() {
				completed++
				if len(f.Answers) != len(f.Questions) || len(f.AnsweredVia) != len(f.Questions) {
					t.Fatalf("complete with %d answers: %+v", len(f.Answers), f)
				}
				for _, a := range f.Answers {
					if a == "" {
						t.Fatalf("empty answer: %+v", f)
					}
				}
				break
			}
			if f.Step != len(f.Answers) {
				t.Fatalf("step %d answers %d", f.Step, len(f.Answers))
			}
		}
	}
	if completed == 0 {
		t.Fatal("walk never completed; test is vacuous")
	}
}

func TestChoiceRoundTrip(t *testing.T) {
	for _, k := range []EventKind{EvPick, EvToggle, EvDone, EvOther} {
		for s := 0; s < 4; s++ {
			for o := 0; o < 20; o++ {
				if (k == EvDone || k == EvOther) && o > 0 {
					continue
				}
				ev := Event{Kind: k, Step: s, Option: o}
				c := EncodeChoice(ev)
				if len("hb:abcdef:"+c) > 64 {
					t.Fatalf("too long: %q", c)
				}
				got, ok := DecodeChoice(c)
				if !ok || !reflect.DeepEqual(got, ev) {
					t.Fatalf("%q: got %+v ok=%v want %+v", c, got, ok, ev)
				}
			}
		}
	}
	for _, bad := range []string{"o1", "9o1", "4o1", "0o20", "0t", "0k1", "0x1", "", "0o", "0o-1", "0o+1", "0o01", "0z1"} {
		if _, ok := DecodeChoice(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestApplyCheckShown(t *testing.T) {
	f := multi()
	f.Picks = []int{2, 0}
	before := f.Clone()

	g, _, err := Apply(f, Event{Kind: EvDone, Step: 0, Shown: []int{0}, CheckShown: true})
	if !errors.Is(err, ErrPicksChanged) {
		t.Fatalf("done mismatch: %v", err)
	}
	if !reflect.DeepEqual(g, before) || !reflect.DeepEqual(f, before) {
		t.Fatal("flow changed on refusal")
	}
	_, _, err = Apply(f, Event{Kind: EvOther, Step: 0, Shown: nil, CheckShown: true})
	if !errors.Is(err, ErrPicksChanged) {
		t.Fatalf("other mismatch: %v", err)
	}
	_, r, err := Apply(f, Event{Kind: EvDone, Step: 0, Shown: []int{0, 2}, CheckShown: true})
	if err != nil || r.Answer != "A, C" {
		t.Fatalf("same set, other order: %v %+v", err, r)
	}
	_, r, err = Apply(f, Event{Kind: EvDone, Step: 0, Shown: nil})
	if err != nil || r.Answer != "A, C" {
		t.Fatalf("CheckShown off: %v %+v", err, r)
	}
}
