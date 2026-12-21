// Package channel defines the Notifier interface implemented by Slack and
// Telegram, plus the channel-neutral rendering policy they share.
package channel

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/robbydf/claude-hookbell/internal/event"
)

// Level controls how much of an alert is disclosed.
type Level string

// Content levels.
const (
	LevelMinimal Level = "minimal"
	LevelSummary Level = "summary"
	LevelFull    Level = "full"
)

// ParseLevel converts a config string to a Level.
func ParseLevel(s string) (Level, error) {
	switch l := Level(strings.ToLower(strings.TrimSpace(s))); l {
	case LevelMinimal, LevelSummary, LevelFull:
		return l, nil
	}
	return "", fmt.Errorf("invalid content level %q (want minimal, summary or full)", s)
}

// MessageRef identifies a delivered message so a future reply can be mapped
// back to the waiting session.
type MessageRef struct {
	Channel   string
	ChatID    string
	MessageID string
}

// Notifier delivers an alert to one channel.
type Notifier interface {
	Name() string
	Send(ctx context.Context, a event.Alert, lvl Level) (MessageRef, error)
}

// PreviewLimit is the maximum number of runes in a rendered preview.
const PreviewLimit = 2000

// MessageLimit is the maximum number of runes in a rendered message.
const MessageLimit = 1000

// Prefix returns the fixed per-kind headline, scannable on a lock screen.
func Prefix(k event.Kind) string {
	switch k {
	case event.KindPermission:
		return "🔐 Permission"
	case event.KindQuestion:
		return "❓ Question"
	case event.KindPlan:
		return "📋 Plan"
	case event.KindIdle:
		return "💤 Waiting"
	case event.KindFinished:
		return "✅ Done"
	}
	return "🔔 Alert"
}

// Rendered is the plain, unescaped, channel-neutral text of an alert after
// the content-level policy has been applied. Channels escape each field for
// their own markup. It deliberately has no session ID or working directory.
type Rendered struct {
	Title       string // kind prefix
	Project     string
	App         string // app that sent the alert, e.g. Copilot; empty for Claude
	Branch      string
	SessionName string
	Held        string // how long the alert was held while you were active, empty if not worth showing
	Account     string // summary and full, only when show_account is on
	Message     string // summary and full
	Tool        string // summary and full
	Preview     string // full only, at most PreviewLimit runes
}

// Fields applies the level policy to a:
//
//	minimal: Title, Project, Branch, SessionName only
//	summary: plus Message and Tool
//	full:    plus Preview (truncated to PreviewLimit runes with an ellipsis)
//
// An unknown level is treated as minimal.
func Fields(a event.Alert, lvl Level) Rendered {
	r := Rendered{
		Title:       Prefix(a.Kind),
		Project:     OneLine(a.Project, 0),
		App:         a.Host.Label(),
		Branch:      OneLine(a.Branch, 0),
		SessionName: OneLine(a.SessionName, 0),
	}
	if a.HeldFor > 0 {
		r.Held = HeldText(a.HeldFor)
	}
	if lvl == LevelSummary || lvl == LevelFull {
		r.Account = OneLine(a.Account, 100)
		r.Message = Truncate(OneLine(a.Message, 0), MessageLimit)
		r.Tool = OneLine(a.Tool, 0)
	}
	if lvl == LevelFull {
		r.Preview = Truncate(Sanitize(a.Preview), PreviewLimit)
	}
	return r
}

// Sanitize removes characters that could disguise text on a phone screen:
// control characters other than newline and tab, and Unicode bidirectional
// controls (U+202A to U+202E, U+2066 to U+2069, U+200E, U+200F, U+061C). It
// is applied to everything derived from Claude or the repository before it is
// rendered.
func Sanitize(s string) string {
	clean := true
	for _, r := range s {
		if drop(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	return strings.Map(func(r rune) rune {
		if drop(r) {
			return -1
		}
		return r
	}, s)
}

func drop(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case unicode.IsControl(r):
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return r == 0x200E || r == 0x200F || r == 0x061C
}

// Truncate shortens s to at most n runes, ending with "…" when cut.
func Truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n-1]) + "…"
}

// Shrink returns r with its longest free-text field halved (in runes). It
// reports false when every field is already empty. Renderers call it in a loop
// until the escaped body fits the channel's size limit, so markup is never cut.
func Shrink(r Rendered) (Rendered, bool) {
	fields := []*string{&r.Message, &r.Preview, &r.Tool, &r.Account, &r.SessionName, &r.Branch, &r.Project, &r.Title}
	var best *string
	bl := 0
	for _, f := range fields {
		if n := len([]rune(*f)); n > bl {
			best, bl = f, n
		}
	}
	if best == nil {
		return r, false
	}
	*best = Truncate(*best, bl/2)
	return r, true
}

// DescriptionMax caps Claude's own description of an action, which is only a hint.
const DescriptionMax = 200

// OneLine collapses every whitespace run (newlines included) to one space,
// strips what Sanitize strips and caps the result at max runes (0 = no cap),
// so text from Claude cannot fake extra lines.
func OneLine(s string, max int) string {
	s = strings.Join(strings.Fields(Sanitize(s)), " ")
	if max > 0 {
		s = Truncate(s, max)
	}
	return s
}

// Reasons Suspicious and PaddedLines give; they double as the line shown on
// the phone in place of the Allow/Approve buttons.
const (
	ReasonHidden = "Contains hidden or unusual characters — approve in the app/terminal"
	ReasonPadded = "Contains very long or padded lines — approve in the app/terminal"
)

// MaxReviewLine is the longest line (in runes) a reviewed command or plan may
// have before it is considered padded.
const MaxReviewLine = 200

// MaxSpaceRun is the length of a run of spaces or tabs counted as padding.
const MaxSpaceRun = 16

// Suspicious reports text that could look different on a phone than it is
// to the terminal: characters Sanitize drops, other format characters
// (zero-width, soft hyphen, tag characters), variation selectors, letters
// that render blank, line and paragraph separators, any space other than
// U+0020, and words that mix Latin with Cyrillic, Greek, Armenian or
// Cherokee letters (homoglyph spoofing). Accented Latin is fine. The emoji
// presentation selector (U+FE0F/FE0E) after a symbol and the zero-width
// joiner between two symbols are allowed, so ordinary emoji pass.
func Suspicious(s string) (reason string, bad bool) {
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case drop(r):
			return ReasonHidden, true
		case r == 0x2028 || r == 0x2029:
			return ReasonHidden, true
		case r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0xFFA0 || r == 0x2800:
			return ReasonHidden, true
		case r == 0xFE0E || r == 0xFE0F:
			if i == 0 || !unicode.Is(unicode.So, rs[i-1]) {
				return ReasonHidden, true
			}
		case r == 0x200D:
			if i == 0 || i+1 >= len(rs) || (!unicode.Is(unicode.So, rs[i-1]) && rs[i-1] != 0xFE0F) || !unicode.Is(unicode.So, rs[i+1]) {
				return ReasonHidden, true
			}
		case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF:
			return ReasonHidden, true
		case unicode.Is(unicode.Cf, r):
			return ReasonHidden, true
		case unicode.Is(unicode.Zs, r) && r != ' ':
			return ReasonHidden, true
		}
	}
	latin, other := false, false
	flush := func() bool { return latin && other }
	for _, r := range rs {
		if !unicode.IsLetter(r) {
			if flush() {
				return ReasonHidden, true
			}
			latin, other = false, false
			continue
		}
		switch {
		case unicode.Is(unicode.Latin, r):
			latin = true
		case unicode.Is(unicode.Cyrillic, r), unicode.Is(unicode.Greek, r),
			unicode.Is(unicode.Armenian, r), unicode.Is(unicode.Cherokee, r):
			other = true
		}
	}
	if flush() {
		return ReasonHidden, true
	}
	return "", false
}

// PaddedLines reports a line longer than MaxReviewLine runes or a run of
// MaxSpaceRun or more spaces and tabs, which can push text off the screen.
func PaddedLines(s string) (reason string, bad bool) {
	line, run := 0, 0
	for _, r := range s {
		if r == '\n' {
			line, run = 0, 0
			continue
		}
		line++
		if line > MaxReviewLine {
			return ReasonPadded, true
		}
		if r == ' ' || r == '\t' {
			run++
			if run >= MaxSpaceRun {
				return ReasonPadded, true
			}
		} else {
			run = 0
		}
	}
	return "", false
}

// HeldText formats how long an alert was held, rounded to whole seconds under a
// minute and to whole minutes above it.
func HeldText(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return fmt.Sprintf("%dm", int(d.Round(time.Minute)/time.Minute))
}
