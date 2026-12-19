// Package qflow is the pure model of answering a sequence of AskUserQuestion
// questions one at a time from a phone: pick, multi-select toggles plus Done,
// and "Other" followed by typed text. It does no I/O and has no clock.
//
// The package guards one invariant: a Flow is complete only when every
// question has a non-empty accepted answer, so a partial answer never reaches
// Claude.
package qflow

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// Limits shared with the callback encoding.
const (
	maxStep    = 3  // steps 0-3
	maxOptions = 20 // options 0-19 (mirrors reply.MaxOptions)
)

// Question is one AskUserQuestion question.
type Question struct {
	Text      string   `json:"text"`
	Header    string   `json:"header"`
	Labels    []string `json:"labels"`
	Descs     []string `json:"descs"`
	Multi     bool     `json:"multi"`
	OtherOnly bool     `json:"other_only"`
	Cut       bool     `json:"cut"`
}

// PostedMsg records a message posted for a step on one channel.
type PostedMsg struct {
	Step      int             `json:"step"`
	Channel   string          `json:"channel"`
	ChatID    string          `json:"chat_id"`
	MessageID string          `json:"message_id"`
	Text      string          `json:"text"`
	Blocks    json.RawMessage `json:"blocks,omitempty"`
	Prompt    bool            `json:"prompt"`
	Closed    bool            `json:"closed"`
	// Picks is the set of multi-select picks the message currently shows.
	Picks []int `json:"picks,omitempty"`
}

// Flow is the state of one AskUserQuestion call. Step == len(Questions) means
// complete.
type Flow struct {
	Questions   []Question  `json:"questions"`
	Step        int         `json:"step"`
	Picks       []int       `json:"picks"`
	Typing      bool        `json:"typing"`
	TypingVia   string      `json:"typing_via"`
	Answers     []string    `json:"answers"`
	AnsweredVia []string    `json:"answered_via"`
	PostedStep  int         `json:"posted_step"`
	Posted      []PostedMsg `json:"posted"`
}

// EventKind is the kind of user input.
type EventKind int

// Event kinds.
const (
	EvPick EventKind = iota
	EvToggle
	EvDone
	EvOther
	EvText
)

// Event is one user input for a step. Via is the channel it came from.
type Event struct {
	Kind         EventKind
	Step, Option int
	Text, Via    string
	// Shown is the set of picks on the tapped message. With CheckShown, Done
	// and Other are refused (ErrPicksChanged) when it differs from f.Picks.
	Shown      []int
	CheckShown bool
}

// Result says what the caller should do after an accepted event.
type Result struct {
	Refresh, Prompt, Answered, Complete bool
	Answer                              string
}

// Errors returned by Apply.
var (
	ErrStale   = errors.New("stale step")
	ErrInvalid = errors.New("invalid event")
	// ErrPicksChanged: the tapped message shows other picks than the flow has.
	ErrPicksChanged = errors.New("picks changed")
)

// Complete reports whether every question has an accepted answer.
func (f Flow) Complete() bool {
	return len(f.Questions) > 0 && f.Step == len(f.Questions) && len(f.Answers) == len(f.Questions)
}

// Clone returns a deep copy of f.
func (f Flow) Clone() Flow {
	c := f
	c.Questions = make([]Question, len(f.Questions))
	for i, q := range f.Questions {
		q.Labels = slices.Clone(q.Labels)
		q.Descs = slices.Clone(q.Descs)
		c.Questions[i] = q
	}
	if f.Questions == nil {
		c.Questions = nil
	}
	c.Picks = slices.Clone(f.Picks)
	c.Answers = slices.Clone(f.Answers)
	c.AnsweredVia = slices.Clone(f.AnsweredVia)
	c.Posted = slices.Clone(f.Posted)
	for i := range c.Posted {
		c.Posted[i].Blocks = slices.Clone(f.Posted[i].Blocks)
	}
	return c
}

// Apply applies ev to f and returns the new flow. It never mutates f.
func Apply(f Flow, ev Event) (Flow, Result, error) {
	n, r, err := apply(f, ev)
	if err != nil {
		return f, Result{}, err
	}
	return n, r, nil
}

func apply(f Flow, ev Event) (Flow, Result, error) {
	if f.Complete() || ev.Step != f.Step || f.Step < 0 || f.Step >= len(f.Questions) {
		return f, Result{}, ErrStale
	}
	q := f.Questions[f.Step]
	opt := func() bool { return ev.Option >= 0 && ev.Option < len(q.Labels) }
	n := f.Clone()
	if q.Multi && ev.CheckShown && (ev.Kind == EvDone || ev.Kind == EvOther) &&
		!slices.Equal(slices.Sorted(slices.Values(ev.Shown)), slices.Sorted(slices.Values(f.Picks))) {
		return f, Result{}, ErrPicksChanged
	}

	switch ev.Kind {
	case EvPick:
		if q.Multi || q.OtherOnly || !opt() {
			return f, Result{}, ErrInvalid
		}
		n.cancelTyping()
		return n.accept(q.Labels[ev.Option], ev.Via)

	case EvToggle:
		if !q.Multi || q.OtherOnly || !opt() {
			return f, Result{}, ErrInvalid
		}
		n.cancelTyping()
		if i := slices.Index(n.Picks, ev.Option); i >= 0 {
			n.Picks = slices.Delete(n.Picks, i, i+1)
		} else {
			n.Picks = append(n.Picks, ev.Option)
		}
		return n, Result{Refresh: true}, nil

	case EvDone:
		if !q.Multi || q.OtherOnly || len(f.Picks) == 0 {
			return f, Result{}, ErrInvalid
		}
		n.cancelTyping()
		return n.accept(pickedText(q, n.Picks), ev.Via)

	case EvOther:
		// Latest Other wins: a second channel's Other tap takes over typing.
		n.Typing = true
		n.TypingVia = ev.Via
		return n, Result{Prompt: true}, nil

	case EvText:
		if !f.Typing || ev.Via != f.TypingVia {
			return f, Result{}, ErrInvalid
		}
		text := strings.TrimSpace(ev.Text)
		if text == "" {
			return f, Result{}, ErrInvalid
		}
		ans := text
		if len(n.Picks) > 0 {
			ans = pickedText(q, n.Picks) + ", " + text
		}
		n.cancelTyping()
		return n.accept(ans, ev.Via)
	}
	return f, Result{}, ErrInvalid
}

func (f *Flow) cancelTyping() {
	f.Typing = false
	f.TypingVia = ""
}

// accept records answer for the current step and advances.
func (f Flow) accept(answer, via string) (Flow, Result, error) {
	if answer == "" {
		return f, Result{}, ErrInvalid
	}
	f.Answers = append(f.Answers, answer)
	f.AnsweredVia = append(f.AnsweredVia, via)
	f.Step++
	f.Picks = nil
	f.cancelTyping()
	return f, Result{Answered: true, Answer: answer, Complete: f.Complete()}, nil
}

// pickedText joins the picked labels in option order.
func pickedText(q Question, picks []int) string {
	s := slices.Sorted(slices.Values(picks))
	parts := make([]string, 0, len(s))
	for _, i := range s {
		if i < 0 || i >= len(q.Labels) {
			continue // corrupted state: never index out of range
		}
		parts = append(parts, q.Labels[i])
	}
	return strings.Join(parts, ", ")
}

// EncodeChoice encodes ev as a callback choice: <s>o<n>, <s>t<n>, <s>k, <s>x.
// EvText has no encoding and yields "".
func EncodeChoice(ev Event) string {
	s := strconv.Itoa(ev.Step)
	switch ev.Kind {
	case EvPick:
		return s + "o" + strconv.Itoa(ev.Option)
	case EvToggle:
		return s + "t" + strconv.Itoa(ev.Option)
	case EvDone:
		return s + "k"
	case EvOther:
		return s + "x"
	}
	return ""
}

// DecodeChoice parses a choice produced by EncodeChoice. It never returns EvText.
func DecodeChoice(s string) (Event, bool) {
	if len(s) < 2 || s[0] < '0' || s[0] > '0'+maxStep {
		return Event{}, false
	}
	ev := Event{Step: int(s[0] - '0')}
	rest := s[2:]
	switch s[1] {
	case 'k', 'x':
		if rest != "" {
			return Event{}, false
		}
		ev.Kind = EvDone
		if s[1] == 'x' {
			ev.Kind = EvOther
		}
		return ev, true
	case 'o', 't':
		ev.Kind = EvPick
		if s[1] == 't' {
			ev.Kind = EvToggle
		}
	default:
		return Event{}, false
	}
	if rest == "" || len(rest) > 2 || (len(rest) > 1 && rest[0] == '0') {
		return Event{}, false
	}
	n := 0
	for _, c := range []byte(rest) {
		if c < '0' || c > '9' {
			return Event{}, false
		}
		n = n*10 + int(c-'0')
	}
	if n >= maxOptions {
		return Event{}, false
	}
	ev.Option = n
	return ev, true
}
