package slack

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
	"github.com/robbydf/claude-hookbell/internal/event"
)

func blockTypes(bl []map[string]any) []string {
	var out []string
	for _, b := range bl {
		out = append(out, b["type"].(string))
	}
	return out
}

func sectionText(b map[string]any) string {
	return b["text"].(map[string]any)["text"].(string)
}

func preText(t *testing.T, b map[string]any) string {
	t.Helper()
	els := b["elements"].([]any)
	pre := els[0].(map[string]any)
	if pre["type"] != "rich_text_preformatted" {
		t.Fatalf("not preformatted: %v", pre)
	}
	return pre["elements"].([]any)[0].(map[string]any)["text"].(string)
}

func twoButtons() []Button {
	return []Button{
		{Text: "✅ Allow", ID: "hb:abcdef:a", Style: StylePrimary},
		{Text: "❌ Deny", ID: "hb:abcdef:d", Style: StyleDanger},
	}
}

func TestBlocksReview(t *testing.T) {
	cmd := "echo '*bold*' `date` <!channel> & \"x\" ```\nline2\ttab"
	o := SendOptions{Buttons: twoButtons(), Review: &Review{
		Warnings:    []string{"⚠️ Runs OUTSIDE the sandbox"},
		Description: "lists <files>\nand *more*",
		Content:     cmd,
		Notes:       []string{"Timeout: 5s", "Runs in background <x>"},
	}}
	bl, fb, err := Blocks(alert(), channel.LevelFull, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(blockTypes(bl), ","); got != "section,rich_text,section,actions" {
		t.Fatalf("blocks: %s", got)
	}
	head := sectionText(bl[0])
	for _, want := range []string{"*🔐 Permission*", "Project: p&amp;q", "*⚠️ Runs OUTSIDE the sandbox*",
		"Claude's description: lists &lt;files&gt; and ∗more∗", "Tool: Bash"} {
		if !strings.Contains(head, want) {
			t.Errorf("header lacks %q:\n%s", want, head)
		}
	}
	if strings.Contains(head, "```") || strings.Contains(head, "date") {
		t.Errorf("preview or command leaked into the header:\n%s", head)
	}
	// The command is raw: nothing in it is escaped or interpreted.
	if got := preText(t, bl[1]); got != cmd {
		t.Errorf("preformatted text = %q, want the raw command", got)
	}
	notes := sectionText(bl[2])
	if !strings.Contains(notes, "Timeout: 5s") || !strings.Contains(notes, "Runs in background &lt;x&gt;") {
		t.Errorf("notes: %s", notes)
	}
	acts := bl[3]["elements"].([]any)
	if len(acts) != 2 {
		t.Fatalf("buttons: %v", acts)
	}
	b0 := acts[0].(map[string]any)
	if b0["action_id"] != "hb:abcdef:a" || b0["value"] != "hb:abcdef:a" || b0["style"] != "primary" ||
		b0["text"].(map[string]any)["type"] != "plain_text" {
		t.Errorf("allow button: %v", b0)
	}
	if b1 := acts[1].(map[string]any); b1["style"] != "danger" || b1["action_id"] != "hb:abcdef:d" {
		t.Errorf("deny button: %v", b1)
	}
	if !strings.HasPrefix(fb, "🔐 Permission · p&amp;q") {
		t.Errorf("fallback %q", fb)
	}
}

func TestBlocksSanitizeEverything(t *testing.T) {
	o := SendOptions{Buttons: twoButtons(), Review: &Review{
		Description: "ok\u202edrow", Content: "rm\u202e -rf\x00 /\u2066", Notes: []string{"n\u200eote\x07"},
	}}
	a := alert()
	a.Message = "msg\u202e\x1b[31m"
	bl, _, err := Blocks(a, channel.LevelFull, o)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(bl)
	for _, bad := range []string{`\u202e`, `\u2066`, `\u200e`, `\u0000`, `\u0007`, `\u001b`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("message still contains %s: %s", bad, raw)
		}
	}
	if got := preText(t, bl[1]); got != "rm -rf /" {
		t.Errorf("content %q", got)
	}
}

func TestBlocksEmptyContentStillValid(t *testing.T) {
	bl, _, err := Blocks(alert(), channel.LevelFull, SendOptions{Review: &Review{Content: "\u202e"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := preText(t, bl[1]); got != "(empty)" {
		t.Errorf("%q", got)
	}
}

func TestBlocksLimits(t *testing.T) {
	long := strings.Repeat("x", 2980)
	tests := []struct {
		name string
		a    func(*event.Alert)
		o    SendOptions
		ok   bool
	}{
		{"short review", nil, SendOptions{Review: &Review{Content: "ls"}, Buttons: twoButtons()}, true},
		{"description pushes the header over", func(a *event.Alert) { a.SessionName = long },
			SendOptions{Review: &Review{Description: "d", Content: "ls"}}, false},
		{"notes over a section", nil,
			SendOptions{Review: &Review{Content: "ls", Notes: []string{strings.Repeat("n", 3001)}}}, false},
		{"notes just fit", nil,
			SendOptions{Review: &Review{Content: "ls", Notes: []string{strings.Repeat("n", 3000)}}}, true},
		{"emoji count as two", nil,
			SendOptions{Review: &Review{Content: "ls", Notes: []string{strings.Repeat("😀", 1501)}}}, false},
		{"button label 75", nil, SendOptions{Buttons: []Button{{Text: strings.Repeat("b", 75), ID: "hb:abcdef:o0"}}, Strict: true}, true},
		{"button label 76", nil, SendOptions{Buttons: []Button{{Text: strings.Repeat("b", 76), ID: "hb:abcdef:o0"}}, Strict: true}, false},
		{"action id over 255", nil, SendOptions{Buttons: []Button{{Text: "b", ID: strings.Repeat("i", 256)}}}, false},
		{"26 buttons", nil, SendOptions{Buttons: func() []Button {
			var b []Button
			for i := 0; i < 26; i++ {
				b = append(b, Button{Text: "b", ID: "hb:abcdef:o1"})
			}
			return b
		}()}, false},
		{"strict header over", func(a *event.Alert) { a.SessionName = long; a.Project = strings.Repeat("p", 100) },
			SendOptions{Lines: []string{"1. a"}, Strict: true}, false},
		{"non-strict shrinks instead", func(a *event.Alert) { a.Message = strings.Repeat("m", 5000); a.Preview = strings.Repeat("p", 5000) },
			SendOptions{Footer: "Too long to review here"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := alert()
			if tc.a != nil {
				tc.a(&a)
			}
			bl, _, err := Blocks(a, channel.LevelFull, tc.o)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !errors.Is(err, ErrTooLong) {
				t.Errorf("err %v is not ErrTooLong", err)
			}
			if err == nil {
				if len(bl) >= MaxBlocks {
					t.Errorf("%d blocks", len(bl))
				}
				for _, b := range bl {
					if b["type"] == "section" {
						if n := Len(sectionText(b)); n > SectionLimit {
							t.Errorf("section of %d units", n)
						}
					}
				}
			}
		})
	}
}

func TestBlocksNonStrictFooterOnly(t *testing.T) {
	bl, _, err := Blocks(alert(), channel.LevelFull, SendOptions{Footer: "Answer in the app/terminal"})
	if err != nil {
		t.Fatal(err)
	}
	if len(bl) != 1 || !strings.HasSuffix(sectionText(bl[0]), "\n\nAnswer in the app/terminal") {
		t.Errorf("%v", bl)
	}
	// The ordinary alert keeps its short code-fenced preview.
	if !strings.Contains(sectionText(bl[0]), "```\na ˋˋˋ b &lt;c&gt;\n```") {
		t.Errorf("%s", sectionText(bl[0]))
	}
}

func TestBlocksQuestionLines(t *testing.T) {
	a := alert()
	a.Message = "Tea or <coffee>?"
	bl, _, err := Blocks(a, channel.LevelSummary, SendOptions{
		Strict: true, Lines: []string{"Options:", "1. Tea", "2. <b>Coffee</b>"},
		Buttons: []Button{{Text: "Tea", ID: "hb:abcdef:o0"}, {Text: "Coffee", ID: "hb:abcdef:o1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(blockTypes(bl), ","); got != "section,section,actions" {
		t.Fatalf("blocks %s", got)
	}
	if !strings.Contains(sectionText(bl[0]), "Tea or &lt;coffee&gt;?") ||
		!strings.Contains(sectionText(bl[1]), "2. &lt;b&gt;Coffee&lt;/b&gt;") {
		t.Errorf("%v", bl)
	}
}

func TestClosing(t *testing.T) {
	bl, fb, _ := Blocks(alert(), channel.LevelFull, SendOptions{Buttons: twoButtons(), Review: &Review{Content: "ls"}})
	raw, _ := json.Marshal(bl)
	out, ofb := Closing(raw, fb, "✅ Allowed from phone 14:02 <x>")
	var got []map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if types := strings.Join(blockTypes(got), ","); types != "section,rich_text,context" {
		t.Fatalf("blocks %s", types)
	}
	ctxText := got[2]["elements"].([]any)[0].(map[string]any)["text"].(string)
	if ctxText != "✅ Allowed from phone 14:02 &lt;x&gt;" {
		t.Errorf("context %q", ctxText)
	}
	if strings.Contains(string(out), "hb:abcdef") || strings.Contains(string(out), `"actions"`) {
		t.Errorf("buttons not removed: %s", out)
	}
	if !strings.HasPrefix(ofb, fb) || !strings.Contains(ofb, "Allowed from phone") {
		t.Errorf("fallback %q", ofb)
	}
	// A message already at the limit is cut to its headline, never over.
	many := make([]map[string]any, 0, MaxBlocks)
	for i := 0; i < MaxBlocks; i++ {
		many = append(many, section("s"))
	}
	raw, _ = json.Marshal(many)
	out, _ = Closing(raw, "", "line")
	_ = json.Unmarshal(out, &got)
	if len(got) > MaxBlocks || got[len(got)-1]["type"] != "context" {
		t.Errorf("%d blocks", len(got))
	}
	// Garbage in still yields a valid message with the line.
	out, _ = Closing(nil, "", "line")
	if err := json.Unmarshal(out, &got); err != nil || len(got) != 1 {
		t.Errorf("%s %v", out, err)
	}
}

func TestSendWithPostsBlocks(t *testing.T) {
	srv := slacktest.New(t)
	bot := NewBot(slacktest.BotToken, "D1", WithBaseURL(srv.URL()))
	ref, raw, fb, err := bot.SendWith(context.Background(), alert(), channel.LevelFull,
		SendOptions{Buttons: twoButtons(), Review: &Review{Content: "echo `x`"}})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Channel != "slack" || ref.ChatID != "D1" || ref.MessageID == "" || fb == "" {
		t.Errorf("%+v %q", ref, fb)
	}
	c := srv.Calls("chat.postMessage")
	if len(c) != 1 {
		t.Fatalf("calls %d", len(c))
	}
	sent, _ := json.Marshal(c[0].Body["blocks"])
	var a, b any
	_ = json.Unmarshal(sent, &a)
	_ = json.Unmarshal(raw, &b)
	if ja, jb := mustMarshal(a), mustMarshal(b); ja != jb {
		t.Errorf("returned blocks differ from the posted ones:\n%s\n%s", ja, jb)
	}
	if !strings.Contains(string(sent), "rich_text_preformatted") {
		t.Errorf("%s", sent)
	}
	// Too long: nothing is posted.
	_, _, _, err = bot.SendWith(context.Background(), alert(), channel.LevelFull,
		SendOptions{Review: &Review{Content: "x", Notes: []string{strings.Repeat("n", 4000)}}})
	if !errors.Is(err, ErrTooLong) || srv.Count("chat.postMessage") != 1 {
		t.Errorf("err %v, posts %d", err, srv.Count("chat.postMessage"))
	}
}

func mustMarshal(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestUpdateAndEphemeral(t *testing.T) {
	srv := slacktest.New(t)
	api := NewAPI(slacktest.BotToken, WithBaseURL(srv.URL()))
	if err := api.UpdateMessage(context.Background(), "C1", "1.2", json.RawMessage(`[{"type":"section"}]`), "fb"); err != nil {
		t.Fatal(err)
	}
	if err := api.PostEphemeral(context.Background(), "C1", "U1", "hello"); err != nil {
		t.Fatal(err)
	}
	u := srv.Calls("chat.update")[0].Body
	if u["channel"] != "C1" || u["ts"] != "1.2" || u["text"] != "fb" || u["blocks"] == nil {
		t.Errorf("%v", u)
	}
	e := srv.Calls("chat.postEphemeral")[0].Body
	if e["channel"] != "C1" || e["user"] != "U1" || e["text"] != "hello" {
		t.Errorf("%v", e)
	}
	srv.APIError["chat.update"] = "message_not_found"
	err := api.UpdateMessage(context.Background(), "C1", "1.2", nil, "x")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "message_not_found" {
		t.Errorf("%v", err)
	}
}
