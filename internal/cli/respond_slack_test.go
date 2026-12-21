package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// slackRig configures Slack replies against a fake Slack (Web API and Socket
// Mode) with Telegram off; env overrides are applied last.
func slackRig(t *testing.T, env map[string]string) *slacktest.Server {
	t.Helper()
	sl, _ := slackRigF(t, env)
	return sl
}

// slackRigF is slackRig that also returns the plain fakes (Telegram, and the
// old Slack fake that the API override no longer points at).
func slackRigF(t *testing.T, env map[string]string) (*slacktest.Server, *fakes) {
	t.Helper()
	f := setup(t, repliesOn)
	sl := slacktest.New(t)
	t.Setenv("HOOKBELL_SLACK_API_URL", sl.URL())
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", slacktest.BotToken)
	t.Setenv("HOOKBELL_SLACK_APP_TOKEN", slacktest.AppToken)
	t.Setenv("HOOKBELL_SLACK_ALLOWED_USER_IDS", "U1")
	t.Setenv("HOOKBELL_TELEGRAM_ENABLED", "false")
	for k, v := range env {
		t.Setenv(k, v)
	}
	fastReplies(t)
	return sl, f
}

// slackBlocksOf returns the blocks of a recorded call body.
func slackBlocksOf(body map[string]any) []map[string]any {
	var out []map[string]any
	raw, _ := json.Marshal(body["blocks"])
	_ = json.Unmarshal(raw, &out)
	return out
}

func actionIDs(blocks []map[string]any) []string {
	var out []string
	for _, b := range blocks {
		if b["type"] != "actions" {
			continue
		}
		for _, e := range b["elements"].([]any) {
			out = append(out, e.(map[string]any)["action_id"].(string))
		}
	}
	return out
}

func buttonStyles(blocks []map[string]any) map[string]string {
	out := map[string]string{}
	for _, b := range blocks {
		if b["type"] != "actions" {
			continue
		}
		for _, e := range b["elements"].([]any) {
			m := e.(map[string]any)
			st, _ := m["style"].(string)
			out[m["action_id"].(string)] = st
		}
	}
	return out
}

func suffixOf(id string) string { return id[strings.LastIndex(id, ":")+1:] }

// slackAutoTap taps (as user U1) the button pick chooses on every posted message.
func slackAutoTap(sl *slacktest.Server, pick func(ids []string) string) {
	sl.OnPost = func(ch, ts string, blocks []any) {
		raw, _ := json.Marshal(map[string]any{"blocks": blocks})
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if id := pick(actionIDs(slackBlocksOf(body))); id != "" {
			sl.Tap(slacktest.Tap{User: "U1", Channel: ch, TS: ts, ActionID: id})
		}
	}
}

func lastPost(t *testing.T, sl *slacktest.Server) map[string]any {
	t.Helper()
	c := sl.Calls("chat.postMessage")
	if len(c) != 1 {
		t.Fatalf("%d chat.postMessage calls", len(c))
	}
	return c[0].Body
}

func blocksText(blocks []map[string]any) string {
	b, _ := json.Marshal(blocks)
	return string(b)
}

func preformattedOf(t *testing.T, blocks []map[string]any) string {
	t.Helper()
	for _, b := range blocks {
		if b["type"] == "rich_text" {
			pre := b["elements"].([]any)[0].(map[string]any)
			return pre["elements"].([]any)[0].(map[string]any)["text"].(string)
		}
	}
	t.Fatalf("no rich_text block: %s", blocksText(blocks))
	return ""
}

func sectionsText(blocks []map[string]any) string {
	var sb strings.Builder
	for _, b := range blocks {
		if b["type"] == "section" {
			sb.WriteString(b["text"].(map[string]any)["text"].(string))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func TestSlackRespondDecisions(t *testing.T) {
	askInput := `{"questions":[{"question":"Tea or coffee?","header":"Drink","options":[{"label":"Tea","description":"hot"},{"label":"Coffee","description":"black"}],"multiSelect":false}],"metadata":{"source":"x"}}`
	planInput := `{"plan":"Step 1","planFilePath":"/p/plan.md"}`
	tests := []struct {
		name   string
		tool   string
		input  string
		choice string
		check  func(t *testing.T, d map[string]any)
		edit   string
	}{
		{"permission allow", "Bash", bashReq, "a", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "allow" || d["updatedInput"] != nil {
				t.Errorf("%v", d)
			}
		}, "Allowed from phone"},
		{"permission deny", "Bash", bashReq, "d", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "deny" || d["message"] != "Denied from phone via hookbell." {
				t.Errorf("%v", d)
			}
		}, "Denied from phone"},
		{"question", "AskUserQuestion", askInput, "0o1", func(t *testing.T, d map[string]any) {
			ui, _ := d["updatedInput"].(map[string]any)
			ans, _ := ui["answers"].(map[string]any)
			if d["behavior"] != "allow" || ans["Tea or coffee?"] != "Coffee" || ui["metadata"] == nil {
				t.Errorf("%v", d)
			}
		}, "✅ Coffee (from phone"},
		{"plan approve", "ExitPlanMode", planInput, "a", func(t *testing.T, d map[string]any) {
			ui, _ := d["updatedInput"].(map[string]any)
			perms, _ := d["updatedPermissions"].([]any)
			if d["behavior"] != "allow" || ui["plan"] != "Step 1" || len(perms) != 1 {
				t.Errorf("%v", d)
			}
		}, "Plan approved from phone"},
		{"plan keep planning", "ExitPlanMode", planInput, "d", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "deny" || !strings.Contains(d["message"].(string), "keep planning") {
				t.Errorf("%v", d)
			}
		}, "Keep planning"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sl := slackRig(t, nil)
			slackAutoTap(sl, func(ids []string) string {
				for _, id := range ids {
					if suffixOf(id) == tc.choice {
						return id
					}
				}
				t.Errorf("no %q button in %v", tc.choice, ids)
				return ""
			})
			code, out := respondRun(t, permReq(tc.tool, tc.input))
			if code != 0 {
				t.Fatalf("exit %d", code)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(out), &m); err != nil {
				t.Fatalf("stdout is not JSON: %q", out)
			}
			hso := m["hookSpecificOutput"].(map[string]any)
			if hso["hookEventName"] != "PermissionRequest" {
				t.Errorf("%v", hso)
			}
			tc.check(t, hso["decision"].(map[string]any))
			ups := sl.Calls("chat.update")
			if len(ups) != 1 {
				t.Fatalf("%d updates", len(ups))
			}
			upText := blocksText(slackBlocksOf(ups[0].Body))
			if !strings.Contains(upText, tc.edit) || strings.Contains(upText, `"actions"`) {
				t.Errorf("edit: %s", upText)
			}
			st, _ := state.OpenDefault().Read()
			if len(st.Pending) != 1 {
				t.Fatalf("pending: %+v", st.Pending)
			}
			for _, p := range st.Pending {
				if p.Resolved != state.ResolvedPhone || p.HasText() || p.Answer.Via() != "slack" || p.Answer.ByID != "U1" {
					t.Errorf("pending: %+v", p)
				}
				if p.ChatID != "" || p.MessageID != "" {
					t.Errorf("telegram fields on a slack-only request: %+v", p)
				}
			}
			if len(st.Messages) != 1 || st.Messages[0].Channel != "slack" || st.Messages[0].MessageID == "" {
				t.Errorf("message refs: %+v", st.Messages)
			}
			if log := logOf(t); !strings.Contains(log, `"msg":"decision emitted"`) || !strings.Contains(log, `"channel":"slack"`) {
				t.Errorf("log:\n%s", log)
			}
		})
	}
}

func TestSlackApprovalOnlyAtFullLevel(t *testing.T) {
	plan := `{"plan":"Step 1"}`
	for _, level := range []string{"minimal", "summary"} {
		for _, tc := range []struct{ tool, input, deny string }{
			{"Bash", bashReq, "❌ Deny"},
			{"ExitPlanMode", plan, "✏️ Keep planning"},
		} {
			t.Run(level+" "+tc.tool, func(t *testing.T) {
				sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_CONTENT_LEVEL": level})
				slackAutoTap(sl, func(ids []string) string { return ids[0] })
				code, out := respondRun(t, permReq(tc.tool, tc.input))
				body := lastPost(t, sl)
				blocks := slackBlocksOf(body)
				if got := actionIDs(blocks); len(got) != 1 || suffixOf(got[0]) != "d" {
					t.Fatalf("buttons: %v, want only deny", got)
				}
				if !strings.Contains(blocksText(blocks), tc.deny) {
					t.Errorf("blocks: %s", blocksText(blocks))
				}
				if !strings.Contains(sectionsText(blocks), `Set content_level = "full" for Slack to approve from your phone`) {
					t.Errorf("sections: %s", sectionsText(blocks))
				}
				if strings.Contains(blocksText(blocks), "rm -rf") || strings.Contains(blocksText(blocks), "rich_text") {
					t.Error("command shown below full")
				}
				if code != 0 || !strings.Contains(out, `"behavior":"deny"`) {
					t.Errorf("code=%d out=%s", code, out)
				}
			})
		}
	}
}

func TestSlackFullLevelShowsRawCommandWithAllowAndDeny(t *testing.T) {
	sl := slackRig(t, nil)
	slackAutoTap(sl, func(ids []string) string { return ids[0] })
	cmd := "echo '*x*' `date` <!channel> && cat <<'EOF'\n```\nEOF"
	in := `{"command":` + jsonStr(cmd) + `,"description":"prints <b>stuff</b>\nand more","timeout":5000,"run_in_background":true,"dangerouslyDisableSandbox":true}`
	_, out := respondRun(t, permReq("Bash", in))
	if !strings.Contains(out, `"behavior":"allow"`) {
		t.Errorf("out: %s", out)
	}
	blocks := slackBlocksOf(lastPost(t, sl))
	if got := preformattedOf(t, blocks); got != cmd {
		t.Errorf("preformatted = %q, want the raw command", got)
	}
	ids := actionIDs(blocks)
	if len(ids) != 2 || suffixOf(ids[0]) != "a" || suffixOf(ids[1]) != "d" {
		t.Fatalf("buttons: %v", ids)
	}
	st := buttonStyles(blocks)
	if st[ids[0]] != "primary" || st[ids[1]] != "danger" {
		t.Errorf("styles: %v", st)
	}
	text := sectionsText(blocks)
	for _, want := range []string{"*⚠️ Runs OUTSIDE the sandbox*", "Claude's description: prints &lt;b&gt;stuff&lt;/b&gt; and more",
		"Timeout: 5s", "Runs in background"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "echo") || strings.Contains(text, "<!channel>") {
		t.Errorf("command in an mrkdwn section:\n%s", text)
	}
	// Ordering: the warning is above the command, the notes below it.
	var order []string
	for _, b := range blocks {
		order = append(order, b["type"].(string))
	}
	if strings.Join(order, ",") != "section,rich_text,section,actions" {
		t.Errorf("order: %v", order)
	}
}

func TestSlackFullLevelTooLongOffersOnlyDeny(t *testing.T) {
	manyPrompts := `{"plan":"p","allowedPrompts":[` + strings.TrimSuffix(strings.Repeat(`{"tool":"Bash","prompt":"`+strings.Repeat("g", 300)+`"},`, 12), ",") + `]}`
	for _, tc := range []struct {
		name, tool, input, deny string
	}{
		{"bash over the limit", "Bash", `{"command":` + jsonStr(strings.Repeat("a", 3100)) + `}`, "❌ Deny"},
		{"plan", "ExitPlanMode", `{"plan":` + jsonStr(strings.Repeat("p", 3100)) + `}`, "✏️ Keep planning"},
		{"other tool", "Write", `{"file_path":"/a","content":` + jsonStr(strings.Repeat("c", 3100)) + `}`, "❌ Deny"},
		{"grants do not fit a section", "ExitPlanMode", manyPrompts, "✏️ Keep planning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sl := slackRig(t, nil)
			slackAutoTap(sl, func(ids []string) string { return ids[0] })
			respondRun(t, permReq(tc.tool, tc.input))
			blocks := slackBlocksOf(lastPost(t, sl))
			if got := actionIDs(blocks); len(got) != 1 || suffixOf(got[0]) != "d" {
				t.Fatalf("buttons: %v", got)
			}
			text := blocksText(blocks)
			if !strings.Contains(text, tc.deny) || !strings.Contains(text, "Too long to review here — approve in the app/terminal") {
				t.Errorf("blocks: %s", text)
			}
			if strings.Contains(text, "rich_text") || strings.Contains(text, strings.Repeat("a", channel.PreviewLimit+500)) ||
				strings.Contains(text, strings.Repeat("p", channel.PreviewLimit+500)) || strings.Contains(text, strings.Repeat("g", channel.PreviewLimit+500)) {
				t.Error("partial content shown")
			}
		})
	}
}

func TestSlackFullLevelBoundary(t *testing.T) {
	// Exactly the review maximum is approvable; one more is not.
	for _, tc := range []struct {
		n     int
		allow bool
	}{{3000, true}, {3001, false}} {
		sl := slackRig(t, nil)
		slackAutoTap(sl, func(ids []string) string { return ids[len(ids)-1] })
		// Short lines, so only the length decides.
		cmd := strings.Repeat(strings.Repeat("a", 99)+"\n", tc.n/100) + strings.Repeat("a", tc.n%100)
		respondRun(t, permReq("Bash", `{"command":`+jsonStr(cmd)+`}`))
		ids := actionIDs(slackBlocksOf(lastPost(t, sl)))
		if has := len(ids) == 2; has != tc.allow {
			t.Errorf("%d runes: buttons %v", tc.n, ids)
		}
	}
}

func TestSlackReplyMessageStripsControlAndBidi(t *testing.T) {
	sl := slackRig(t, nil)
	slackAutoTap(sl, func(ids []string) string { return ids[0] })
	in := `{"command":"echo \u202eevil\u0007 ok","description":"d\u2066x"}`
	respondRun(t, permReq("Bash", in))
	blocks := slackBlocksOf(lastPost(t, sl))
	text := blocksText(blocks)
	for _, bad := range []string{"\u202e", "\u2066", "\u0007"} {
		if strings.Contains(text, bad) {
			t.Errorf("message contains %q", bad)
		}
	}
	// Characters dropped on screen make the review unreliable: no Allow.
	if got := actionIDs(blocks); len(got) != 1 || suffixOf(got[0]) != "d" {
		t.Errorf("buttons: %v", got)
	}
	if !strings.Contains(sectionsText(blocks), "Contains hidden or unusual characters") {
		t.Errorf("reason missing: %s", sectionsText(blocks))
	}
}

func TestSlackQuestionButtons(t *testing.T) {
	sl := slackRig(t, nil)
	slackAutoTap(sl, func(ids []string) string { return ids[1] })
	long := strings.Repeat("a", 75)
	in := `{"questions":[{"question":"Pick<1>?","options":[{"label":"B <x>"},{"label":` + jsonStr(long) + `}]}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	if !strings.Contains(out, long) {
		t.Errorf("out: %s", out)
	}
	blocks := slackBlocksOf(lastPost(t, sl))
	ids := actionIDs(blocks)
	if len(ids) != 3 || suffixOf(ids[0]) != "0o0" || suffixOf(ids[1]) != "0o1" || suffixOf(ids[2]) != "0x" {
		t.Errorf("buttons: %v", ids)
	}
	text := sectionsText(blocks)
	if !strings.Contains(text, "Pick&lt;1&gt;?") || !strings.Contains(text, "1. B &lt;x&gt;") || !strings.Contains(text, "2. "+long) {
		t.Errorf("sections:\n%s", text)
	}
}

func TestSlackQuestionWithoutButtons(t *testing.T) {
	prefix := strings.Repeat("a", 80)
	q := func(text string) string { return `{"question":"` + text + `","options":[{"label":"x"}]}` }
	five := `{"questions":[` + strings.Join([]string{q("A?"), q("B?"), q("C?"), q("D?"), q("E?")}, ",") + `]}`
	same := `{"questions":[` + q("A?") + `,` + q("A?") + `]}`
	for _, tc := range []struct{ name, level, in string }{
		{"five questions", "full", five},
		{"repeated question", "full", same},
		{"minimal level", "minimal", `{"questions":[{"question":"A?","options":[{"label":"x"}]}]}`},
		{"cut labels collide", "full", `{"questions":[{"question":"Q?","options":[{"label":"` + prefix + `1"},{"label":"` + prefix + `2"}]}]}`},
		{"question too long", "full", `{"questions":[{"question":` + jsonStr(strings.Repeat("q", 1001)) + `,"options":[{"label":"x"},{"label":"y"}]}]}`},
		{"options do not fit a section", "full", `{"questions":[{"question":"Q?","options":[` + strings.TrimSuffix(strings.Repeat(`{"label":"`+strings.Repeat("z", 300)+`"},`, 11), ",") + `]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_CONTENT_LEVEL": tc.level})
			sl.Scopes = "chat:write" // no history scope: no Other either
			start := time.Now()
			code, out := respondRun(t, permReq("AskUserQuestion", tc.in))
			if code != 0 || out != "" || time.Since(start) > 3*time.Second {
				t.Fatalf("code=%d out=%q after %v", code, out, time.Since(start))
			}
			blocks := slackBlocksOf(lastPost(t, sl))
			if len(actionIDs(blocks)) != 0 {
				t.Error("buttons on an unanswerable question")
			}
			if !strings.Contains(sectionsText(blocks), "Answer in the app/terminal") {
				t.Errorf("sections: %s", sectionsText(blocks))
			}
			if st, _ := state.OpenDefault().Read(); len(st.Pending) != 0 {
				t.Errorf("pending: %+v", st.Pending)
			}
			if sl.Connections() != 0 {
				t.Error("held a socket for a message that needs no answer")
			}
		})
	}
}

func TestSlackPendingRequestCarriesItsAuthorization(t *testing.T) {
	sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_ALLOWED_USER_IDS": "U1, W2"})
	slackAutoTap(sl, func(ids []string) string { return ids[0] })
	respondRun(t, permReq("Bash", bashReq))
	st, _ := state.OpenDefault().Read()
	if len(st.Pending) != 1 {
		t.Fatalf("pending: %+v", st.Pending)
	}
	for _, p := range st.Pending {
		m := p.Slack
		if m == nil || len(m.AllowedUsers) != 2 || m.AllowedUsers[0] != "U1" || m.AllowedUsers[1] != "W2" ||
			m.AuthChannel != "C1" || m.Channel != "C1" || !strings.HasPrefix(m.TS, "1700000000.") {
			t.Errorf("authorization not stored: %+v", m)
		}
		if p.AuthChatID != 0 || len(p.AllowedUsers) != 0 {
			t.Errorf("telegram authorization on a slack request: %+v", p)
		}
	}
}

func TestSlackStrangersAndWrongTapsAreRefused(t *testing.T) {
	tests := []struct {
		name   string
		tap    func(ch, ts, id string) slacktest.Tap
		notice string
	}{
		{"user not allowed", func(ch, ts, id string) slacktest.Tap {
			return slacktest.Tap{User: "U9", Channel: ch, TS: ts, ActionID: id}
		}, "You are not allowed to answer this."},
		{"other channel", func(ch, ts, id string) slacktest.Tap {
			return slacktest.Tap{User: "U1", Channel: "C2", TS: ts, ActionID: id}
		}, "You are not allowed to answer this."},
		{"other message", func(ch, ts, id string) slacktest.Tap {
			return slacktest.Tap{User: "U1", Channel: ch, TS: "1700000000.999999", ActionID: id}
		}, "This request has expired."},
		{"unknown request", func(ch, ts, id string) slacktest.Tap {
			return slacktest.Tap{User: "U1", Channel: ch, TS: ts, ActionID: "hb:zzzzzz:a"}
		}, "This request has expired."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sl := slackRig(t, nil)
			cfg, _, err := config.LoadLenient()
			if err != nil || !cfg.RepliesActive() {
				t.Fatalf("replies should be active: %v", err)
			}
			cfg.Replies.Timeout = config.Duration(500 * time.Millisecond)
			slackAutoTap(sl, func(ids []string) string { return "" })
			sl.OnPost = func(ch, ts string, blocks []any) {
				raw, _ := json.Marshal(map[string]any{"blocks": blocks})
				var body map[string]any
				_ = json.Unmarshal(raw, &body)
				ids := actionIDs(slackBlocksOf(body))
				sl.Tap(tc.tap(ch, ts, ids[len(ids)-1]))
			}
			out := respond(context.Background(), cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq)))
			if out != nil {
				t.Fatalf("a refused tap produced a decision: %s", out)
			}
			eph := sl.Calls("chat.postEphemeral")
			if len(eph) != 1 || eph[0].Body["text"] != tc.notice {
				t.Errorf("ephemerals: %+v, want %q", eph, tc.notice)
			}
			// The message is closed by the timeout only.
			ups := sl.Calls("chat.update")
			if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Timed out") {
				t.Errorf("updates: %+v", ups)
			}
			// Not a word of the request in the notice.
			if strings.Contains(string(mustJSON(eph[0].Body)), "rm -rf") {
				t.Error("notice carries content")
			}
		})
	}
}

func TestSlackTerminalWinsAndTimeoutCloseTheMessage(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		sl := slackRig(t, nil)
		cfg, _, _ := config.LoadLenient()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan []byte, 1)
		go func() { done <- respond(ctx, cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq))) }()
		waitCond(t, "message", func() bool { return sl.Count("chat.postMessage") == 1 && sl.Connected() })
		cancel()
		select {
		case out := <-done:
			if out != nil {
				t.Fatalf("printed %s", out)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("respond ignored cancellation")
		}
		ups := sl.Calls("chat.update")
		if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Answered in app/terminal") {
			t.Errorf("updates: %+v", ups)
		}
		st, _ := state.OpenDefault().Read()
		for _, p := range st.Pending {
			if p.Resolved != state.ResolvedTerminal || p.HasText() {
				t.Errorf("pending: %+v", p)
			}
		}
	})
	t.Run("timeout", func(t *testing.T) {
		sl := slackRig(t, nil)
		cfg, _, _ := config.LoadLenient()
		cfg.Replies.Timeout = config.Duration(150 * time.Millisecond)
		if out := respond(context.Background(), cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq))); out != nil {
			t.Fatalf("a timeout must never allow: %s", out)
		}
		ups := sl.Calls("chat.update")
		if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Timed out") {
			t.Errorf("updates: %+v", ups)
		}
	})
	t.Run("tool done", func(t *testing.T) {
		sl := slackRig(t, nil)
		done := make(chan string, 1)
		go func() { _, out := respondRun(t, permReq("Bash", bashReq)); done <- out }()
		waitCond(t, "message", func() bool { return sl.Count("chat.postMessage") == 1 && sl.Connected() })
		post := `{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"rm -rf build"},"tool_response":{}}`
		if code, out := hook(t, "tool-done", post); code != 0 || out != "" {
			t.Fatalf("tool-done: %d %q", code, out)
		}
		select {
		case out := <-done:
			if out != "" {
				t.Fatalf("printed %q", out)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("respond did not notice tool-done")
		}
		ups := sl.Calls("chat.update")
		if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Answered in app/terminal") {
			t.Errorf("updates: %+v", ups)
		}
		waitCond(t, "socket closed", func() bool { return !sl.Connected() })
	})
}

func waitCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSlackWithoutAppTokenSendsPlainAlert(t *testing.T) {
	sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_APP_TOKEN": ""})
	start := time.Now()
	code, out := respondRun(t, permReq("Bash", bashReq))
	if code != 0 || out != "" || time.Since(start) > 3*time.Second {
		t.Fatalf("code=%d out=%q after %v", code, out, time.Since(start))
	}
	blocks := slackBlocksOf(lastPost(t, sl))
	if len(actionIDs(blocks)) != 0 || strings.Contains(blocksText(blocks), "rich_text") {
		t.Errorf("interactive message without an app token: %s", blocksText(blocks))
	}
	if st, _ := state.OpenDefault().Read(); len(st.Pending) != 0 {
		t.Errorf("pending: %+v", st.Pending)
	}
	if !strings.Contains(logOf(t), "slack replies unavailable") {
		t.Errorf("not logged:\n%s", logOf(t))
	}
}

func TestSlackWebhookModeStaysSendOnly(t *testing.T) {
	f := setup(t, repliesOn)
	t.Setenv("HOOKBELL_SLACK_MODE", "webhook")
	t.Setenv("HOOKBELL_SLACK_ALLOWED_USER_IDS", "U1")
	t.Setenv("HOOKBELL_SLACK_APP_TOKEN", slacktest.AppToken)
	t.Setenv("HOOKBELL_TELEGRAM_ENABLED", "false")
	cfg, _, _ := config.LoadLenient()
	if cfg.RepliesActive() || cfg.SlackRepliesActive() {
		t.Fatal("webhook mode must not take part in replies")
	}
	fastReplies(t)
	code, out := respondRun(t, permReq("Bash", bashReq))
	if code != 0 || out != "" || len(f.slack) != 0 {
		t.Errorf("code=%d out=%q slack=%v", code, out, f.slack)
	}
}

func TestSlackInactiveWithoutAllowedUsersOrIDChannel(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"no allowed users", map[string]string{"HOOKBELL_SLACK_ALLOWED_USER_IDS": ""}},
		{"only invalid users", map[string]string{"HOOKBELL_SLACK_ALLOWED_USER_IDS": "bob,@alice,123"}},
		{"channel name instead of ID", map[string]string{"HOOKBELL_SLACK_CHANNEL": "#general"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup(t, repliesOn)
			t.Setenv("HOOKBELL_SLACK_ALLOWED_USER_IDS", "U1")
			t.Setenv("HOOKBELL_TELEGRAM_ENABLED", "false")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, _, err := config.LoadLenient()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.SlackRepliesActive() || cfg.RepliesActive() {
				t.Errorf("replies active: %+v", cfg.Channels.Slack)
			}
		})
	}
}

func TestSlackTokensAndTicketNeverReachTheLog(t *testing.T) {
	sl := slackRig(t, nil)
	sl.OpenError = "invalid_auth"
	cfg, _, _ := config.LoadLenient()
	cfg.Replies.Timeout = config.Duration(300 * time.Millisecond)
	logPath := filepath.Join(t.TempDir(), "x.log")
	respond(context.Background(), cfg, logx.New(logPath, true), strings.NewReader(permReq("Bash", bashReq)))
	waitCond(t, "an open attempt", func() bool { return sl.Count("apps.connections.open") > 0 })
	b, _ := os.ReadFile(logPath)
	log := string(b)
	for _, secret := range []string{slacktest.AppToken, slacktest.BotToken, "TICKETSECRET", "xapp-"} {
		if strings.Contains(log, secret) {
			t.Errorf("log contains %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, "invalid_auth") {
		t.Errorf("the failure is not logged:\n%s", log)
	}
}

func TestSlackAndTelegramBothGetInteractiveMessages(t *testing.T) {
	t.Run("answer on slack", func(t *testing.T) {
		sl := slackRig(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true"})
		tg := newReplyTG(t)
		slackAutoTap(sl, func(ids []string) string { return ids[0] })
		_, out := respondRun(t, permReq("Bash", bashReq))
		if !strings.Contains(out, `"behavior":"allow"`) {
			t.Fatalf("out: %s", out)
		}
		edits := tg.editTexts()
		if len(edits) != 1 || !strings.Contains(edits[0], "Answered on Slack") {
			t.Errorf("telegram edits: %v", edits)
		}
		tg.mu.Lock()
		kb := tg.edits[0]["reply_markup"]
		tg.mu.Unlock()
		if !strings.Contains(string(mustJSON(kb)), `"inline_keyboard":[]`) {
			t.Errorf("telegram buttons not removed: %v", kb)
		}
		ups := sl.Calls("chat.update")
		if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Allowed from phone") {
			t.Errorf("slack updates: %+v", ups)
		}
		st, _ := state.OpenDefault().Read()
		if len(st.Messages) != 2 {
			t.Errorf("message refs: %+v", st.Messages)
		}
		for _, p := range st.Pending {
			if p.ChatID == "" || p.Slack == nil || p.Answer.Via() != "slack" {
				t.Errorf("pending: %+v", p)
			}
		}
	})
	t.Run("answer on telegram", func(t *testing.T) {
		sl := slackRig(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true"})
		tg := newReplyTG(t)
		tg.autoTap = func(d []string) string { return d[len(d)-1] } // deny
		_, out := respondRun(t, permReq("Bash", bashReq))
		if !strings.Contains(out, `"behavior":"deny"`) {
			t.Fatalf("out: %s", out)
		}
		edits := tg.editTexts()
		if len(edits) != 1 || !strings.Contains(edits[0], "Denied from phone") || strings.Contains(edits[0], "Answered on") {
			t.Errorf("telegram edits: %v", edits)
		}
		ups := sl.Calls("chat.update")
		if len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Answered on Telegram") ||
			strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), `"actions"`) {
			t.Errorf("slack updates: %+v", ups)
		}
	})
	t.Run("local answer closes both", func(t *testing.T) {
		sl := slackRig(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true"})
		tg := newReplyTG(t)
		done := make(chan string, 1)
		go func() { _, out := respondRun(t, permReq("Bash", bashReq)); done <- out }()
		waitCond(t, "both messages", func() bool { return sl.Count("chat.postMessage") == 1 && tg.sentCount() == 1 })
		post := `{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"rm -rf build"},"tool_response":{}}`
		hook(t, "tool-done", post)
		select {
		case out := <-done:
			if out != "" {
				t.Fatalf("printed %q", out)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("respond did not end")
		}
		if e := tg.editTexts(); len(e) != 1 || !strings.Contains(e[0], "Answered in app/terminal") {
			t.Errorf("telegram edits: %v", e)
		}
		if ups := sl.Calls("chat.update"); len(ups) != 1 || !strings.Contains(blocksText(slackBlocksOf(ups[0].Body)), "Answered in app/terminal") {
			t.Errorf("slack updates: %+v", ups)
		}
	})
}

func TestTelegramRepliesOnlyKeepsSlackPlainAndViceVersa(t *testing.T) {
	t.Run("telegram replies, slack enabled but not set up", func(t *testing.T) {
		f := setup(t, repliesOn)
		tg := newReplyTG(t)
		fastReplies(t)
		tg.autoTap = func(d []string) string { return d[0] }
		respondRun(t, permReq("Bash", bashReq))
		if len(f.slack) != 1 || strings.Contains(f.slack[0], `"actions"`) {
			t.Errorf("slack: %v", f.slack)
		}
	})
	t.Run("slack replies, telegram enabled but a group chat", func(t *testing.T) {
		sl, f := slackRigF(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true", "HOOKBELL_TELEGRAM_CHAT_ID": "-100123"})
		slackAutoTap(sl, func(ids []string) string { return ids[0] })
		_, out := respondRun(t, permReq("Bash", bashReq))
		if !strings.Contains(out, `"behavior":"allow"`) {
			t.Fatalf("out: %s", out)
		}
		if len(f.tg) != 1 || strings.Contains(f.tg[0], "inline_keyboard") {
			t.Errorf("telegram should get the plain alert: %v", f.tg)
		}
	})
}

func TestLegacyAlertsWhenOnlySlackRepliesAreActive(t *testing.T) {
	askPre := `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"A?"}]}}`
	for _, tc := range []struct {
		name, kind, in string
		seen           bool
		wantSent       bool
	}{
		{"permission suppressed once respond ran", "permission", permIn, true, false},
		{"question PreToolUse suppressed", "question", askPre, true, false},
		{"permission stays when respond never ran", "permission", permIn, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Telegram is a group chat without allowed users: no replies there.
			sl, f := slackRigF(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true", "HOOKBELL_TELEGRAM_CHAT_ID": "-100123"})
			t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0s")
			if tc.seen {
				err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Now().Add(-time.Minute); return nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			code, out := hook(t, tc.kind, tc.in)
			if code != 0 || out != "" {
				t.Fatalf("code=%d stdout=%q", code, out)
			}
			if sent := sl.Count("chat.postMessage") > 0; sent != tc.wantSent {
				t.Errorf("slack sent = %v, want %v", sent, tc.wantSent)
			}
			if sent := len(f.tg) > 0; sent != tc.wantSent {
				t.Errorf("telegram sent = %v, want %v", sent, tc.wantSent)
			}
		})
	}
}

func TestSlackSendFallsBackWhenSlackRejectsTheBlocks(t *testing.T) {
	for _, code := range []string{"invalid_blocks", "msg_too_long", "invalid_blocks_format", "too_many_blocks"} {
		t.Run(code+" once", func(t *testing.T) {
			sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_CONTENT_LEVEL": "full"})
			sl.APIErrorSeq["chat.postMessage"] = []string{code}
			slackAutoTap(sl, func(ids []string) string { return ids[0] })
			respondRun(t, permReq("Bash", bashReq))
			calls := sl.Calls("chat.postMessage")
			if len(calls) != 2 {
				t.Fatalf("%d posts, want 2", len(calls))
			}
			ids := actionIDs(slackBlocksOf(calls[1].Body))
			if len(ids) != 1 || suffixOf(ids[0]) != "d" {
				t.Errorf("retry buttons: %v, want Deny only", ids)
			}
		})
		t.Run(code+" twice", func(t *testing.T) {
			sl := slackRig(t, map[string]string{"HOOKBELL_SLACK_CONTENT_LEVEL": "full"})
			sl.APIErrorSeq["chat.postMessage"] = []string{code, code}
			respondRun(t, permReq("Bash", bashReq))
			calls := sl.Calls("chat.postMessage")
			if len(calls) != 3 {
				t.Fatalf("%d posts, want 3", len(calls))
			}
			if ids := actionIDs(slackBlocksOf(calls[2].Body)); len(ids) != 0 {
				t.Errorf("plain alert has buttons: %v", ids)
			}
		})
	}
	t.Run("other errors are not retried", func(t *testing.T) {
		sl := slackRig(t, nil)
		sl.APIErrorSeq["chat.postMessage"] = []string{"channel_not_found"}
		respondRun(t, permReq("Bash", bashReq))
		if n := sl.Count("chat.postMessage"); n != 1 {
			t.Errorf("%d posts", n)
		}
	})
}

func TestSlackHiddenOrPaddedContentOffersOnlyDeny(t *testing.T) {
	for _, tc := range []struct{ name, tool, input, why string }{
		{"zero width space", "Bash", "{\"command\":\"curl a\u200b.example\"}", "hidden or unusual"},
		{"homoglyph", "Bash", `{"command":"git clone https://gіthub.com/x"}`, "hidden or unusual"},
		{"plan with hidden char", "ExitPlanMode", "{\"plan\":\"step\u200b 1\"}", "hidden or unusual"},
		{"16 spaces", "Bash", `{"command":"echo a` + strings.Repeat(" ", 16) + `rm -rf ~"}`, "long or padded"},
		{"line over 200", "ExitPlanMode", `{"plan":"` + strings.Repeat("a", 201) + `"}`, "long or padded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sl := slackRig(t, nil)
			slackAutoTap(sl, func(ids []string) string { return ids[0] })
			respondRun(t, permReq(tc.tool, tc.input))
			blocks := slackBlocksOf(lastPost(t, sl))
			if got := actionIDs(blocks); len(got) != 1 || suffixOf(got[0]) != "d" {
				t.Fatalf("buttons: %v", got)
			}
			if !strings.Contains(sectionsText(blocks), tc.why) {
				t.Errorf("sections: %s", sectionsText(blocks))
			}
		})
	}
}

func TestRespondQuestionNotFitTerminal(t *testing.T) {
	// Slack only, without typed answers: a question whose buttons would look
	// the same cannot be offered as "Other only", so the call goes to the terminal.
	sl := slackRig(t, nil)
	sl.Scopes = "chat:write"
	prefix := strings.Repeat("a", 80)
	in := `{"questions":[{"question":"Fine?","options":[{"label":"y"}]},` +
		`{"question":"Q?","options":[{"label":"` + prefix + `1"},{"label":"` + prefix + `2"}]}]}`
	start := time.Now()
	code, out := respondRun(t, permReq("AskUserQuestion", in))
	if code != 0 || out != "" || time.Since(start) > 3*time.Second {
		t.Fatalf("code=%d out=%q after %v", code, out, time.Since(start))
	}
	blocks := slackBlocksOf(lastPost(t, sl))
	if len(actionIDs(blocks)) != 0 || !strings.Contains(sectionsText(blocks), "Answer in the app/terminal") {
		t.Errorf("blocks: %s", blocksText(blocks))
	}
	if st, _ := state.OpenDefault().Read(); len(st.Pending) != 0 {
		t.Errorf("pending: %+v", st.Pending)
	}
}

func TestFlowMinimalChannel(t *testing.T) {
	sl := slackRig(t, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "true", "HOOKBELL_SLACK_CONTENT_LEVEL": "minimal",
		"HOOKBELL_TELEGRAM_CONTENT_LEVEL": "full"})
	tg := newReplyTG(t)
	tg.autoTap = func(d []string) string { return d[0] }
	in := `{"questions":[{"question":"Tea or coffee?","options":[{"label":"Tea","description":"hot"},{"label":"Coffee"}]}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	if !strings.Contains(out, `"answers":{"Tea or coffee?":"Tea"}`) {
		t.Fatalf("out: %s", out)
	}
	body := sentBody(t, tg)
	if got := strings.Join(buttonSuffixes(tg, body), " "); got != "0o0 0o1 0x" {
		t.Errorf("telegram buttons: %s", got)
	}
	if !strings.Contains(body["text"].(string), "1. Tea: hot") {
		t.Errorf("telegram text (full level shows descriptions): %s", body["text"])
	}
	blocks := slackBlocksOf(lastPost(t, sl))
	if len(actionIDs(blocks)) != 0 || !strings.Contains(sectionsText(blocks), "Answer in the app/terminal") {
		t.Errorf("slack: %s", blocksText(blocks))
	}
	if n := sl.Count("chat.update"); n != 0 {
		t.Errorf("slack one-way alert edited %d times", n)
	}
	st, _ := state.OpenDefault().Read()
	for _, p := range st.Pending {
		if p.Slack != nil || p.Flow == nil || len(p.Flow.Posted) != 1 {
			t.Errorf("pending: %+v", p)
		}
	}
}

func TestSlackQuestionFlowTwoQuestions(t *testing.T) {
	sl := slackRig(t, nil)
	sl.OnPost = func(ch, ts string, blocks []any) {
		raw, _ := json.Marshal(map[string]any{"blocks": blocks})
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		for _, id := range actionIDs(slackBlocksOf(body)) {
			if s := suffixOf(id); s == "0o1" || s == "1o0" {
				go func() {
					waitPosted("slack", ts) // tap once the message is on record
					sl.Tap(slacktest.Tap{User: "U1", Channel: ch, TS: ts, ActionID: id})
				}()
			}
		}
	}
	in := `{"questions":[{"question":"Tea or coffee?","options":[{"label":"Tea"},{"label":"Coffee"}]},` +
		`{"question":"Now?","options":[{"label":"Yes"},{"label":"Later"}]}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	if !strings.Contains(out, `"Tea or coffee?":"Coffee"`) || !strings.Contains(out, `"Now?":"Yes"`) {
		t.Fatalf("out: %s", out)
	}
	posts := sl.Calls("chat.postMessage")
	if len(posts) != 2 || !strings.Contains(sectionsText(slackBlocksOf(posts[1].Body)), "Question 2/2") {
		t.Errorf("posts: %d", len(posts))
	}
	if ids := actionIDs(slackBlocksOf(posts[0].Body)); len(ids) != 3 || suffixOf(ids[2]) != "0x" {
		t.Errorf("slack with history scopes must offer Other: %v", ids)
	}
}

// With a bot that lacks the history scope, Slack offers no Other button.
func TestSlackQuestionFlowWithoutHistoryScopeHasNoOther(t *testing.T) {
	sl := slackRig(t, nil)
	sl.Scopes = "chat:write,im:write"
	slackAutoTap(sl, func(ids []string) string {
		for _, id := range ids {
			if suffixOf(id) == "0o1" {
				return id
			}
		}
		return ""
	})
	in := `{"questions":[{"question":"Tea or coffee?","options":[{"label":"Tea"},{"label":"Coffee"}]}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	if !strings.Contains(out, `"Tea or coffee?":"Coffee"`) {
		t.Fatalf("out: %s", out)
	}
	posts := sl.Calls("chat.postMessage")
	if len(posts) != 1 {
		t.Fatalf("posts: %d", len(posts))
	}
	for _, id := range actionIDs(slackBlocksOf(posts[0].Body)) {
		if strings.HasSuffix(id, "x") {
			t.Errorf("Other offered without the history scope: %s", id)
		}
	}
	if sl.Count("auth.test") != 1 {
		t.Errorf("auth.test calls: %d", sl.Count("auth.test"))
	}
}

// A question whose labels collide as buttons is Other-only on Slack with the
// history scope: the user taps Other and types the answer in the thread.
func TestSlackTypedAnswerEndToEnd(t *testing.T) {
	sl := slackRig(t, nil)
	prefix := strings.Repeat("a", 80)
	sl.OnPost = func(ch, ts string, blocks []any) {
		if blocks == nil {
			return // the thread hint
		}
		raw, _ := json.Marshal(map[string]any{"blocks": blocks})
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		ids := actionIDs(slackBlocksOf(body))
		if len(ids) != 1 || suffixOf(ids[0]) != "0x" {
			t.Errorf("want only Other: %v", ids)
			return
		}
		go func() {
			waitPosted("slack", ts)
			sl.Tap(slacktest.Tap{User: "U1", Channel: ch, TS: ts, ActionID: ids[0]})
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				st, _ := state.OpenDefault().Read()
				for _, p := range st.Pending {
					if p.Flow != nil && len(p.Flow.Posted) == 2 {
						sl.Message(slacktest.Message{User: "U1", Channel: ch, ThreadTS: ts, TS: "99.1", Text: "my own <answer>"})
						return
					}
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	in := `{"questions":[{"question":"Q?","options":[{"label":"` + prefix + `1"},{"label":"` + prefix + `2"}]}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	var dec struct {
		Hook struct {
			Decision struct {
				UpdatedInput struct {
					Answers map[string]string `json:"answers"`
				} `json:"updatedInput"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &dec); err != nil {
		t.Fatalf("stdout is not JSON: %q", out)
	}
	if got := dec.Hook.Decision.UpdatedInput.Answers["Q?"]; got != "my own <answer>" {
		t.Fatalf("answer %q, out: %s", got, out)
	}
	var hint bool
	for _, c := range sl.Calls("chat.postMessage") {
		if c.Body["text"] == "✍️ Reply in this thread with your answer to question 1/1." {
			hint = true
		}
	}
	if !hint {
		t.Error("no thread hint")
	}
}

// When auth.test fails the scopes stay unknown: no Other button, and a
// question that needs Other falls back to the terminal.
func TestSlackScopeProbeFailureOffersNoOther(t *testing.T) {
	t.Run("buttons without Other", func(t *testing.T) {
		sl := slackRig(t, nil)
		sl.APIError["auth.test"] = "invalid_auth"
		sl.Scopes = "" // an error response carries no usable scopes
		slackAutoTap(sl, func(ids []string) string { return ids[1] })
		in := `{"questions":[{"question":"Tea or coffee?","options":[{"label":"Tea"},{"label":"Coffee"}]}]}`
		_, out := respondRun(t, permReq("AskUserQuestion", in))
		if !strings.Contains(out, `"Tea or coffee?":"Coffee"`) {
			t.Fatalf("out: %s", out)
		}
		for _, id := range actionIDs(slackBlocksOf(lastPost(t, sl))) {
			if suffixOf(id) == "0x" {
				t.Errorf("Other offered: %s", id)
			}
		}
	})
	t.Run("other-only falls back to the terminal", func(t *testing.T) {
		sl := slackRig(t, nil)
		sl.APIError["auth.test"] = "invalid_auth"
		sl.Scopes = "" // an error response carries no usable scopes
		prefix := strings.Repeat("a", 80)
		in := `{"questions":[{"question":"Q?","options":[{"label":"` + prefix + `1"},{"label":"` + prefix + `2"}]}]}`
		start := time.Now()
		code, out := respondRun(t, permReq("AskUserQuestion", in))
		if code != 0 || out != "" || time.Since(start) > 3*time.Second {
			t.Fatalf("code=%d out=%q after %v", code, out, time.Since(start))
		}
		blocks := slackBlocksOf(lastPost(t, sl))
		if len(actionIDs(blocks)) != 0 || !strings.Contains(sectionsText(blocks), "Answer in the app/terminal") {
			t.Errorf("blocks: %s", blocksText(blocks))
		}
	})
}
