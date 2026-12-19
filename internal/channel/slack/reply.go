package slack

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
)

// Block Kit limits that matter here (Slack's documented maximums).
const (
	// SectionLimit is the most characters in a section's text. Lengths are
	// counted in UTF-16 code units, the larger of the plausible measures.
	SectionLimit = 3000
	// ButtonLimit is the most characters on a button label.
	ButtonLimit = 75
	// ActionIDLimit and ValueLimit bound a button's action_id and value.
	ActionIDLimit = 255
	ValueLimit    = 2000
	// MaxBlocks is the most blocks in a message. One is kept free: closing a
	// message replaces the buttons by a result line and must never overflow.
	MaxBlocks  = 50
	maxButtons = 25 // elements in one actions block
)

// Style of a button.
const (
	StylePrimary = "primary"
	StyleDanger  = "danger"
)

// Button is one interactive button. ID is both its action_id and its value.
type Button struct {
	Text  string
	ID    string
	Style string // "", StylePrimary or StyleDanger
}

// Review is content a person must read in full to make a decision. The
// content goes into a preformatted rich_text block, which Slack shows
// verbatim (nothing in it is interpreted as mrkdwn), and is never truncated.
type Review struct {
	Warnings    []string // prominent lines above everything else
	Description string   // Claude's own description of the action, shown labelled; may be empty
	Content     string   // the command, plan or tool input itself
	Notes       []string // plain lines after the content: further settings and grants
}

// SendOptions customises SendWith.
type SendOptions struct {
	Buttons []Button // one actions block; none when empty
	Footer  string   // plain text appended on its own line

	// Review, when set, replaces the alert's short preview with the full
	// content. Review and Lines are never shortened: SendWith returns
	// ErrTooLong instead.
	Review *Review
	Lines  []string // extra plain lines after the header, e.g. full option labels
	Strict bool     // fail with ErrTooLong rather than shrink the header fields
}

// ErrTooLong is returned by SendWith, before anything is sent, when a message
// that must not be truncated does not fit Slack's limits.
var ErrTooLong = errors.New("slack: message too long to send untruncated")

// Len is the length of s in UTF-16 code units.
func Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func section(text string) map[string]any {
	return map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}
}

func preformatted(content string) map[string]any {
	if content == "" {
		content = "(empty)"
	}
	return map[string]any{"type": "rich_text", "elements": []any{map[string]any{
		"type":     "rich_text_preformatted",
		"elements": []any{map[string]any{"type": "text", "text": content}},
	}}}
}

func actions(btns []Button) (map[string]any, error) {
	if len(btns) == 0 || len(btns) > maxButtons {
		return nil, ErrTooLong
	}
	var els []any
	for _, b := range btns {
		if utf8.RuneCountInString(b.Text) > ButtonLimit || len(b.ID) > ActionIDLimit || len(b.ID) > ValueLimit {
			return nil, ErrTooLong
		}
		el := map[string]any{
			"type":      "button",
			"text":      map[string]any{"type": "plain_text", "text": b.Text, "emoji": true},
			"action_id": b.ID,
			"value":     b.ID,
		}
		if b.Style != "" {
			el["style"] = b.Style
		}
		els = append(els, el)
	}
	return map[string]any{"type": "actions", "block_id": "hb", "elements": els}, nil
}

// Blocks builds the message for an alert: the header section (title, project,
// branch, session, message, tool), then either the short preview or the
// review, the extra lines and footer, and the buttons. fallback is the
// notification text.
func Blocks(a event.Alert, lvl channel.Level, o SendOptions) (blocks []map[string]any, fallback string, err error) {
	r := channel.Fields(a, lvl)
	strict := o.Strict || o.Review != nil || len(o.Lines) > 0
	if o.Review != nil {
		r.Preview = ""
	}
	var head string
	for {
		if strict {
			head, fallback = render(r)
		} else {
			head, fallback = Render(r)
		}
		if o.Review != nil {
			for _, w := range o.Review.Warnings {
				head += "\n*" + esc(channel.OneLine(w, 0)) + "*"
			}
			if d := channel.OneLine(o.Review.Description, channel.DescriptionMax); d != "" {
				head += "\nClaude's description: " + esc(d)
			}
		}
		if !strict && o.Footer != "" && Len(head)+2+Len(esc(o.Footer)) > SectionLimit {
			var ok bool
			if r, ok = channel.Shrink(r); ok {
				continue
			}
		}
		break
	}
	if !strict && o.Footer != "" {
		head += "\n\n" + esc(o.Footer)
	}
	if Len(head) > SectionLimit {
		return nil, "", ErrTooLong
	}
	blocks = append(blocks, section(head))
	if o.Review != nil {
		blocks = append(blocks, preformatted(channel.Sanitize(o.Review.Content)))
	}
	if strict {
		var tail []string
		if o.Review != nil {
			for _, n := range o.Review.Notes {
				tail = append(tail, esc(channel.OneLine(n, 0)))
			}
		}
		for _, l := range o.Lines {
			tail = append(tail, esc(l))
		}
		body := strings.Join(tail, "\n")
		if o.Footer != "" {
			if body != "" {
				body += "\n\n"
			}
			body += esc(o.Footer)
		}
		if body != "" {
			if Len(body) > SectionLimit {
				return nil, "", ErrTooLong
			}
			blocks = append(blocks, section(body))
		}
	}
	if len(o.Buttons) > 0 {
		ab, err := actions(o.Buttons)
		if err != nil {
			return nil, "", err
		}
		blocks = append(blocks, ab)
	}
	if len(blocks) > MaxBlocks-1 {
		return nil, "", ErrTooLong
	}
	return blocks, fallback, nil
}

// SendWith posts a with optional buttons, a footer and a full review. It also
// returns the exact blocks and fallback text that were sent, so the message
// can be edited later.
func (b *Bot) SendWith(ctx context.Context, a event.Alert, lvl channel.Level, o SendOptions) (channel.MessageRef, json.RawMessage, string, error) {
	blocks, fallback, err := Blocks(a, lvl, o)
	if err != nil {
		return channel.MessageRef{}, nil, "", err
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		return channel.MessageRef{}, nil, "", err
	}
	ref, err := b.api.PostBlocks(ctx, b.channelID, json.RawMessage(raw), fallback)
	if err != nil {
		return channel.MessageRef{}, nil, "", err
	}
	return ref, raw, fallback, nil
}

// Closing returns the blocks of a sent message with its buttons removed and a
// result line appended, and the fallback text to go with them. It never grows
// the message beyond Slack's block limit: when the original cannot be
// extended, only its first block (the headline) is kept.
func Closing(blocks json.RawMessage, fallback, line string) (json.RawMessage, string) {
	var all []map[string]any
	_ = json.Unmarshal(blocks, &all)
	var kept []map[string]any
	for _, bl := range all {
		if bl["type"] != "actions" {
			kept = append(kept, bl)
		}
	}
	res := map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": esc(line)}}}
	if len(kept) >= MaxBlocks {
		kept = kept[:1]
	}
	out, _ := json.Marshal(append(kept, res))
	fb := esc(line)
	if fallback != "" {
		fb = fallback + " · " + fb
	}
	return out, fb
}

// WithButtons returns the blocks of a sent message with its buttons replaced
// by btns (removed when btns is empty), keeping every other block.
func WithButtons(blocks json.RawMessage, btns []Button) (json.RawMessage, error) {
	var all []map[string]any
	if err := json.Unmarshal(blocks, &all); err != nil {
		return nil, err
	}
	var kept []map[string]any
	for _, bl := range all {
		if bl["type"] != "actions" {
			kept = append(kept, bl)
		}
	}
	if len(btns) > 0 {
		ab, err := actions(btns)
		if err != nil {
			return nil, err
		}
		kept = append(kept, ab)
	}
	return json.Marshal(kept)
}
