package qflow

import (
	"strconv"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
)

// UI strings shared by every channel.
const (
	otherLabel = "✍️ Other"
	doneLabel  = "✅ Done"
	cutNote    = " (question cut — full text in the app/terminal)"
	noOtherMsg = "Answer this one on another channel or in the app/terminal."
)

// Button is one inline button: its caption and callback choice.
type Button struct{ Text, Choice string }

// StepView is the channel-neutral rendering of one question step. Lines and
// button captions are plain text; each channel escapes them itself.
type StepView struct {
	Header string
	Lines  []string
	Rows   [][]Button
	// Fits is false when the step cannot be answered on this channel: the
	// question is OtherOnly and Other is unavailable.
	Fits bool
}

// View renders step of f. full adds option descriptions; otherOK offers the
// Other button; maxText cuts a Cut question's text; maxLabel cuts button
// captions. It is never called for content level minimal.
func View(f Flow, step int, full, otherOK bool, maxText, maxLabel int) StepView {
	if step < 0 || step >= len(f.Questions) {
		return StepView{}
	}
	v := StepView{Fits: true}
	q := f.Questions[step]
	if n := len(f.Questions); n > 1 {
		v.Header = "Question " + strconv.Itoa(step+1) + "/" + strconv.Itoa(n)
	}

	text := channel.Sanitize(q.Text)
	if q.Cut {
		text = channel.Truncate(text, max(maxText-utf8.RuneCountInString(cutNote), 0)) + cutNote
	}
	v.Lines = append(v.Lines, text)
	for i, l := range q.Labels {
		line := strconv.Itoa(i+1) + ". " + channel.Sanitize(l)
		if full && i < len(q.Descs) {
			if d := channel.Sanitize(q.Descs[i]); d != "" {
				line += ": " + d
			}
		}
		v.Lines = append(v.Lines, line)
	}

	if q.OtherOnly && !otherOK {
		v.Lines = append(v.Lines, noOtherMsg)
		v.Fits = false
		return v
	}
	if !q.OtherOnly {
		for i, l := range q.Labels {
			caption := channel.Truncate(channel.Sanitize(l), maxLabel)
			ev := Event{Kind: EvPick, Step: step, Option: i}
			if q.Multi {
				ev.Kind = EvToggle
				mark := "☐ "
				if hasPick(f.Picks, i) {
					mark = "☑ "
				}
				caption = mark + caption
			}
			v.Rows = append(v.Rows, []Button{{caption, EncodeChoice(ev)}})
		}
		if q.Multi {
			v.Rows = append(v.Rows, []Button{{doneLabel, EncodeChoice(Event{Kind: EvDone, Step: step})}})
		}
	}
	if otherOK {
		v.Rows = append(v.Rows, []Button{{otherLabel, EncodeChoice(Event{Kind: EvOther, Step: step})}})
	}
	return v
}

func hasPick(picks []int, i int) bool {
	for _, p := range picks {
		if p == i {
			return true
		}
	}
	return false
}

// MarkFit sets OtherOnly on every question that cannot be shown as buttons
// (D17): text longer than maxText runes (also sets Cut), an empty label, or
// labels that look the same once cut to maxLabel. It returns false when such
// a question exists but otherOK is false, so the whole call must go to the
// terminal.
func MarkFit(f *Flow, maxText, maxLabel int, otherOK bool) bool {
	ok := true
	for i := range f.Questions {
		q := &f.Questions[i]
		if utf8.RuneCountInString(channel.Sanitize(q.Text)) > maxText {
			q.OtherOnly, q.Cut = true, true
		} else if labelsClash(q.Labels, maxLabel) {
			q.OtherOnly = true
		}
		if q.OtherOnly && !otherOK {
			ok = false
		}
	}
	return ok
}

// labelsClash reports an empty label, or two buttons that look the same
// where at least one was cut (same rule as the old single-question check).
func labelsClash(labels []string, maxLabel int) bool {
	btns := make([]string, len(labels))
	cut := make([]bool, len(labels))
	for i, l := range labels {
		s := channel.Sanitize(l)
		if s == "" {
			return true
		}
		btns[i] = channel.Truncate(s, maxLabel)
		cut[i] = utf8.RuneCountInString(s) > maxLabel
	}
	for i := range btns {
		for j := range btns {
			if i != j && (cut[i] || cut[j]) && btns[i] == btns[j] {
				return true
			}
		}
	}
	return false
}
