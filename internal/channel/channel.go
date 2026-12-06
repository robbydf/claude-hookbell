// Package channel defines the Notifier interface implemented by Slack and
// Telegram, plus the channel-neutral rendering policy they share.
package channel

import (
	"context"
	"fmt"
	"strings"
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
const PreviewLimit = 300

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
	Branch      string
	SessionName string
	Account     string // summary and full, only when show_account is on
	Message     string // summary and full
	Tool        string // summary and full
	Preview     string // full only, at most PreviewLimit runes
}

// Fields applies the level policy to a:
//
//	minimal: Title, Project, Branch, SessionName only
//	summary: plus Message and Tool
//	full:    plus Preview (truncated to 300 runes with an ellipsis)
//
// An unknown level is treated as minimal.
func Fields(a event.Alert, lvl Level) Rendered {
	r := Rendered{
		Title:       Prefix(a.Kind),
		Project:     Sanitize(a.Project),
		Branch:      Sanitize(a.Branch),
		SessionName: Sanitize(a.SessionName),
	}
	if lvl == LevelSummary || lvl == LevelFull {
		r.Account = OneLine(a.Account, 100)
		r.Message = Truncate(Sanitize(a.Message), MessageLimit)
		r.Tool = Sanitize(a.Tool)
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
