package reply

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const qInput = `{"questions":[{"question":"Tea or coffee?","header":"Drink","options":[{"label":"Tea","description":"hot"},{"label":"Coffee","description":"black"}],"multiSelect":false}],"unknown":{"keep":[1,2]}}`

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return m
}

func TestDecision(t *testing.T) {
	planIn := `{"plan":"do it","planFilePath":"/p/plan.md","extra":true}`
	tests := []struct {
		name     string
		kind     event.Kind
		input    string
		choice   string
		behavior string
		message  string
		input2   map[string]any // expected updatedInput, nil = absent
		perms    bool
		wantErr  bool
	}{
		{name: "permission allow", kind: event.KindPermission, input: `{"command":"ls"}`, choice: "a", behavior: "allow"},
		{name: "permission deny", kind: event.KindPermission, input: `{"command":"ls"}`, choice: "d", behavior: "deny", message: DenyMessage},
		{name: "permission bad choice", kind: event.KindPermission, input: `{}`, choice: "o0", wantErr: true},
		{name: "plan approve", kind: event.KindPlan, input: planIn, choice: "a", behavior: "allow",
			input2: map[string]any{"plan": "do it", "planFilePath": "/p/plan.md", "extra": true}, perms: true},
		{name: "plan keep planning", kind: event.KindPlan, input: planIn, choice: "d", behavior: "deny", message: PlanMessage},
		{name: "question option 1", kind: event.KindQuestion, input: qInput, choice: "o1", behavior: "allow",
			input2: map[string]any{
				"questions": []any{map[string]any{"question": "Tea or coffee?", "header": "Drink", "multiSelect": false,
					"options": []any{map[string]any{"label": "Tea", "description": "hot"}, map[string]any{"label": "Coffee", "description": "black"}}}},
				"unknown": map[string]any{"keep": []any{1.0, 2.0}},
				"answers": map[string]any{"Tea or coffee?": "Coffee"},
			}},
		{name: "question out of range", kind: event.KindQuestion, input: qInput, choice: "o2", wantErr: true},
		{name: "question bad choice", kind: event.KindQuestion, input: qInput, choice: "a", wantErr: true},
		{name: "multi-select refused", kind: event.KindQuestion, choice: "o0", wantErr: true,
			input: `{"questions":[{"question":"q","options":[{"label":"x"}],"multiSelect":true}]}`},
		{name: "unsupported kind", kind: event.KindIdle, input: `{}`, choice: "a", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Decision(tc.kind, json.RawMessage(tc.input), tc.choice)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %s", out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			m := decode(t, out)
			hso, _ := m["hookSpecificOutput"].(map[string]any)
			if hso["hookEventName"] != "PermissionRequest" {
				t.Fatalf("hookEventName: %s", out)
			}
			d, _ := hso["decision"].(map[string]any)
			if d["behavior"] != tc.behavior {
				t.Errorf("behavior = %v, want %s", d["behavior"], tc.behavior)
			}
			if got, _ := d["message"].(string); got != tc.message {
				t.Errorf("message = %q, want %q", got, tc.message)
			}
			if tc.input2 == nil {
				if _, has := d["updatedInput"]; has {
					t.Errorf("unexpected updatedInput: %s", out)
				}
			} else if !reflect.DeepEqual(d["updatedInput"], any(tc.input2)) {
				t.Errorf("updatedInput = %v\nwant %v", d["updatedInput"], tc.input2)
			}
			perms, has := d["updatedPermissions"]
			if tc.perms {
				want := []any{map[string]any{"type": "setMode", "mode": "default", "destination": "session"}}
				if !reflect.DeepEqual(perms, any(want)) {
					t.Errorf("updatedPermissions = %v", perms)
				}
			} else if has {
				t.Errorf("unexpected updatedPermissions: %s", out)
			}
		})
	}
}

func TestSingleQuestion(t *testing.T) {
	tests := []struct {
		name, in string
		ok       bool
	}{
		{"single", qInput, true},
		{"two questions", `{"questions":[{"question":"a","options":[{"label":"x"}]},{"question":"b","options":[{"label":"y"}]}]}`, false},
		{"multiselect", `{"questions":[{"question":"a","multiSelect":true,"options":[{"label":"x"}]}]}`, false},
		{"no options", `{"questions":[{"question":"a","options":[]}]}`, false},
		{"empty label", `{"questions":[{"question":"a","options":[{"label":""}]}]}`, false},
		{"garbage", `nope`, false},
	}
	for _, tc := range tests {
		if _, ok := SingleQuestion(json.RawMessage(tc.in)); ok != tc.ok {
			t.Errorf("%s: ok = %v", tc.name, ok)
		}
	}
}

func TestNewIDAndCallbackData(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := NewID()
		if len(id) != 6 || strings.Trim(id, idAlphabet) != "" {
			t.Fatalf("bad id %q", id)
		}
		seen[id] = true
		data := CallbackData(id, "o19")
		if len(data) > 64 {
			t.Fatalf("callback data too long: %d", len(data))
		}
		gid, ch, ok := ParseCallbackData(data)
		if !ok || gid != id || ch != "o19" {
			t.Fatalf("round trip: %q %q %v", gid, ch, ok)
		}
	}
	if len(seen) < 150 {
		t.Errorf("ids not random enough: %d distinct of 200", len(seen))
	}
	for _, bad := range []string{"", "hb", "hb:abc:a", "hb:abcdef:", "xx:abcdef:a", "hb:ABCDEF:a", "hb:abcdef:a:b", "hb:abcde1:a", "hb:abcdef:" + strings.Repeat("a", 9)} {
		if _, _, ok := ParseCallbackData(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestValidChoice(t *testing.T) {
	tests := []struct {
		kind, choice string
		ok           bool
	}{
		{"permission", "a", true}, {"permission", "d", true}, {"permission", "o0", false},
		{"plan", "a", true}, {"plan", "x", false},
		{"question", "o0", true}, {"question", "o19", true}, {"question", "o20", false},
		{"question", "o01", false}, {"question", "a", false}, {"question", "o", false},
		{"idle", "a", false},
	}
	for _, tc := range tests {
		if got := ValidChoice(tc.kind, tc.choice); got != tc.ok {
			t.Errorf("ValidChoice(%s,%s) = %v", tc.kind, tc.choice, got)
		}
	}
}

func TestInputHashCanonical(t *testing.T) {
	a := InputHash(json.RawMessage(`{"command": "ls", "n": 1.50, "o": {"b":1,"a":2}}`))
	b := InputHash(json.RawMessage(`{"o":{"a":2,"b":1},"n":1.50,"command":"ls"}`))
	c := InputHash(json.RawMessage(`{"command":"ls -l"}`))
	if a != b || a == c || len(a) != 64 {
		t.Errorf("hashes: %s %s %s", a, b, c)
	}
	_ = InputHash(nil) // must not panic
}

func TestMarkTerminal(t *testing.T) {
	now := time.Now()
	mk := func(id, sess, tool, hash string, age time.Duration) state.PendingRequest {
		return state.PendingRequest{ID: id, SessionID: sess, Tool: tool, InputHash: hash,
			Created: now.Add(-age), Expires: now.Add(time.Hour), Text: "t"}
	}
	s := &state.State{Pending: map[string]state.PendingRequest{}}
	for _, r := range []state.PendingRequest{
		mk("old", "s1", "Bash", "h1", 3*time.Minute),
		mk("new", "s1", "Bash", "h1", time.Minute),
		mk("otherhash", "s1", "Bash", "h2", 5*time.Minute),
		mk("othersess", "s2", "Bash", "h1", 9*time.Minute),
		mk("q", "s1", ToolAskUserQuestion, "hq", time.Minute),
	} {
		s.Pending[r.ID] = r
	}
	answered := mk("answered", "s1", "Bash", "h1", 10*time.Minute)
	answered.Answer = &state.Answer{Choice: "a"}
	s.Pending["answered"] = answered
	expired := mk("expired", "s1", "Bash", "h1", 11*time.Minute)
	expired.Expires = now.Add(-time.Second)
	s.Pending["expired"] = expired

	if id, ok := MarkTerminal(s, "s1", "Bash", "h1", now); !ok || id != "old" {
		t.Fatalf("first: %q %v", id, ok)
	}
	if s.Pending["old"].Resolved != state.ResolvedTerminal || s.Pending["old"].Text != "" {
		t.Errorf("old: %+v", s.Pending["old"])
	}
	if id, ok := MarkTerminal(s, "s1", "Bash", "h1", now); !ok || id != "new" {
		t.Fatalf("second: %q %v", id, ok)
	}
	if _, ok := MarkTerminal(s, "s1", "Bash", "h1", now); ok {
		t.Error("answered / expired / other-session requests must not match")
	}
	// Questions match without a hash.
	if id, ok := MarkTerminal(s, "s1", ToolAskUserQuestion, "different", now); !ok || id != "q" {
		t.Errorf("question: %q %v", id, ok)
	}
	if s.Pending["answered"].Resolved != "" || s.Pending["otherhash"].Resolved != "" {
		t.Error("wrong request resolved")
	}
}

func TestResolveSession(t *testing.T) {
	now := time.Now()
	mk := func(id, sess string) state.PendingRequest {
		return state.PendingRequest{ID: id, SessionID: sess, Tool: "Bash", Created: now, Expires: now.Add(time.Hour), Text: "t"}
	}
	s := &state.State{Pending: map[string]state.PendingRequest{}}
	for _, r := range []state.PendingRequest{mk("a", "s1"), mk("b", "s1"), mk("other", "s2")} {
		s.Pending[r.ID] = r
	}
	answered := mk("answered", "s1")
	answered.Answer = &state.Answer{Choice: "a"}
	s.Pending["answered"] = answered
	expired := mk("expired", "s1")
	expired.Expires = now.Add(-time.Second)
	s.Pending["expired"] = expired

	if ids := ResolveSession(s, "", now); len(ids) != 0 {
		t.Errorf("empty session resolved %v", ids)
	}
	ids := ResolveSession(s, "s1", now)
	if len(ids) != 2 {
		t.Fatalf("resolved %v", ids)
	}
	for _, id := range []string{"a", "b"} {
		if r := s.Pending[id]; r.Resolved != state.ResolvedTerminal || r.Text != "" {
			t.Errorf("%s: %+v", id, r)
		}
	}
	for _, id := range []string{"other", "answered", "expired"} {
		if s.Pending[id].Resolved != "" {
			t.Errorf("%s must stay open: %+v", id, s.Pending[id])
		}
	}
}

func TestReviewable(t *testing.T) {
	tests := []struct {
		name, tool, input string
		wantDesc, want    string
		wantOK            bool
	}{
		{"bash is the command itself", "Bash", `{"command":"ls -la && rm x","description":"Just listing"}`, "Just listing", "ls -la && rm x", true},
		{"bash keeps multiple lines", "Bash", `{"command":"a\nb"}`, "", "a\nb", true},
		{"plan is the plan text", "ExitPlanMode", `{"plan":"1. do\n2. more","planFilePath":"/x"}`, "", "1. do\n2. more", true},
		{"other tools are pretty JSON", "Write", `{"file_path":"/a","content":"hi"}`, "", "{\n  \"file_path\": \"/a\",\n  \"content\": \"hi\"\n}", true},
		{"bash without command falls back to JSON", "Bash", `{"description":"x"}`, "", "{\n  \"description\": \"x\"\n}", true},
		{"no input", "Foo", ``, "", "(no input)", true},
		{"bash settings are shown", "Bash", `{"command":"make","timeout":120000,"run_in_background":true,"dangerouslyDisableSandbox":true}`, "", "make", true},
		{"bash unknown key falls back to JSON", "Bash", `{"command":"make","sandbox":{"x":1}}`, "", "{\n  \"command\": \"make\",\n  \"sandbox\": {\n    \"x\": 1\n  }\n}", true},
		{"plan grants are shown", "ExitPlanMode", `{"plan":"P","planFilePath":"/x","allowedPrompts":[{"tool":"Bash","prompt":"run tests"}]}`, "", "P", true},
		{"plan unknown key falls back to JSON", "ExitPlanMode", `{"plan":"P","extra":true}`, "", "{\n  \"plan\": \"P\",\n  \"extra\": true\n}", true},
		{"too long", "Bash", `{"command":"` + strings.Repeat("a", ReviewMax+1) + `"}`, "", "", false},
		{"exactly the limit", "Bash", `{"command":"` + strings.Repeat("a", ReviewMax) + `"}`, "", strings.Repeat("a", ReviewMax), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rv, ok := Reviewable(tc.tool, json.RawMessage(tc.input))
			if ok != tc.wantOK {
				t.Fatalf("ok = %v", ok)
			}
			if !ok {
				return
			}
			if rv.Content != tc.want || rv.Description != tc.wantDesc {
				t.Errorf("got %+v", rv)
			}
		})
	}
}

func TestReserveIDRegeneratesOnCollision(t *testing.T) {
	old := newID
	t.Cleanup(func() { newID = old })
	seq := []string{"aaaaaa", "aaaaaa", "bbbbbb"}
	newID = func() string { v := seq[0]; seq = seq[1:]; return v }

	s := &state.State{Pending: map[string]state.PendingRequest{
		"aaaaaa": {ID: "aaaaaa", SessionID: "other", Created: time.Now()},
	}}
	id := ReserveID(s, time.Now())
	if id != "bbbbbb" {
		t.Fatalf("id = %q, want bbbbbb", id)
	}
	if s.Pending["aaaaaa"].SessionID != "other" {
		t.Error("the existing request was overwritten")
	}
	ph, ok := s.Pending["bbbbbb"]
	if !ok || ph.Resolved == "" {
		t.Errorf("the new ID is not reserved with an inert placeholder: %+v", ph)
	}
}

func TestReviewableExtras(t *testing.T) {
	rv, _ := Reviewable("Bash", json.RawMessage(`{"command":"make","timeout":120000,"run_in_background":true,"dangerouslyDisableSandbox":true}`))
	if len(rv.Warnings) != 1 || !strings.Contains(rv.Warnings[0], "OUTSIDE the sandbox") {
		t.Errorf("warnings: %v", rv.Warnings)
	}
	if want := []string{"Timeout: 120s", "Runs in background"}; !slices.Equal(rv.Notes, want) {
		t.Errorf("notes: %v", rv.Notes)
	}
	rv, _ = Reviewable("Bash", json.RawMessage(`{"command":"make","run_in_background":false,"dangerouslyDisableSandbox":false}`))
	if len(rv.Warnings) != 0 || len(rv.Notes) != 0 {
		t.Errorf("false flags shown: %+v", rv)
	}
	rv, _ = Reviewable("ExitPlanMode", json.RawMessage(`{"plan":"P","allowedPrompts":[{"tool":"Bash","prompt":"run tests"},{"tool":"Bash","prompt":"npm install"}]}`))
	if want := []string{"Also grants:", "Bash: run tests", "Bash: npm install"}; !slices.Equal(rv.Notes, want) {
		t.Errorf("notes: %v", rv.Notes)
	}
	// A nested key that would be granted but not shown forces the full view.
	rv, _ = Reviewable("ExitPlanMode", json.RawMessage(`{"plan":"P","allowedPrompts":[{"tool":"Bash","prompt":"x","scope":"all"}]}`))
	if !strings.Contains(rv.Content, "scope") || len(rv.Notes) != 0 {
		t.Errorf("hidden nested key: %+v", rv)
	}
}

func TestReviewablePlanFilePathShownAsNote(t *testing.T) {
	rv, _ := Reviewable("ExitPlanMode", json.RawMessage(`{"plan":"P","planFilePath":"/home/u/.claude/plans/x.md"}`))
	if want := []string{"Plan file: /home/u/.claude/plans/x.md"}; !slices.Equal(rv.Notes, want) {
		t.Errorf("notes: %v", rv.Notes)
	}
}

func TestReviewMisleading(t *testing.T) {
	for _, tc := range []struct {
		name string
		rv   Review
		bad  bool
	}{
		{"clean", Review{Content: "make test", Description: "Run tests", Notes: []string{"Timeout: 5s"}}, false},
		{"content", Review{Content: "a\u200bb"}, true},
		{"description", Review{Content: "ls", Description: "x y"}, true},
		{"note", Review{Content: "ls", Notes: []string{"Bash: gіt"}}, true},
		{"padded content", Review{Content: "a" + strings.Repeat(" ", 16) + "b"}, true},
		{"long description is only capped", Review{Content: "ls", Description: strings.Repeat("a", 500)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rv.Misleading(); (got != "") != tc.bad {
				t.Errorf("Misleading = %q, want bad=%v", got, tc.bad)
			}
		})
	}
}

func flowInput(qs ...string) json.RawMessage {
	return json.RawMessage(`{"questions":[` + strings.Join(qs, ",") + `],"unknown":{"keep":[1]}}`)
}

func fq(text string, multi bool, labels ...string) string {
	var opts []string
	for _, l := range labels {
		opts = append(opts, `{"label":"`+l+`","description":"d-`+l+`"}`)
	}
	m := "false"
	if multi {
		m = "true"
	}
	return `{"question":"` + text + `","header":"H-` + text + `","multiSelect":` + m + `,"options":[` + strings.Join(opts, ",") + `]}`
}

func TestFlowOf(t *testing.T) {
	f, ok := FlowOf(flowInput(fq("Q1", false, "A", "B"), fq("Q2", true, "X", "Y", "Z")))
	if !ok || len(f.Questions) != 2 || !f.Questions[1].Multi || f.Questions[0].Multi {
		t.Fatalf("FlowOf = %+v, %v", f, ok)
	}
	q := f.Questions[1]
	if q.Header != "H-Q2" || !slices.Equal(q.Labels, []string{"X", "Y", "Z"}) || !slices.Equal(q.Descs, []string{"d-X", "d-Y", "d-Z"}) || q.OtherOnly {
		t.Errorf("question 2 = %+v", q)
	}

	many := make([]string, 21)
	for i := range many {
		many[i] = "L" + strings.Repeat("x", i)
	}
	five := []string{fq("1", false, "A"), fq("2", false, "A"), fq("3", false, "A"), fq("4", false, "A"), fq("5", false, "A")}
	for name, in := range map[string]json.RawMessage{
		"five":      flowInput(five...),
		"none":      flowInput(),
		"empty":     flowInput(fq("", false, "A")),
		"duplicate": flowInput(fq("Q", false, "A"), fq("Q", false, "B")),
		"0 options": flowInput(fq("Q", false)),
		"21":        flowInput(fq("Q", false, many...)),
		"empty lbl": flowInput(fq("Q", false, "A", "")),
		"garbage":   json.RawMessage(`{`),
	} {
		if _, ok := FlowOf(in); ok {
			t.Errorf("%s: FlowOf accepted", name)
		}
	}
	if _, ok := FlowOf(flowInput(fq("Q", false, many[:20]...))); !ok {
		t.Error("20 options rejected")
	}
}

func TestDecisionAnswers(t *testing.T) {
	in := flowInput(fq("Q1", false, "A", "B"), fq("Q2", true, "A", "B", "C"))
	f, ok := FlowOf(in)
	if !ok {
		t.Fatal("FlowOf")
	}
	if b, err := DecisionAnswers(in, f); err == nil || b != nil {
		t.Fatalf("incomplete flow: %s, %v", b, err)
	}
	f.Step, f.Answers = 1, []string{"B"}
	if b, err := DecisionAnswers(in, f); err == nil || b != nil {
		t.Fatalf("half flow: %s, %v", b, err)
	}
	f.Step, f.Answers = 2, []string{"B", "A, C"}
	b, err := DecisionAnswers(in, f)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"behavior":"allow"`, `"answers":{"Q1":"B","Q2":"A, C"}`, `"hookEventName":"PermissionRequest"`, `"unknown":{"keep":[1]}`, `"header":"H-Q1"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if _, err := DecisionAnswers(json.RawMessage(`[1]`), f); err == nil {
		t.Error("non-object input accepted")
	}
	other := flowInput(fq("Q1", false, "A", "B"), fq("Other Q2", true, "A", "B", "C"))
	if b, err := DecisionAnswers(other, f); err == nil || b != nil {
		t.Errorf("flow from another input accepted: %s", b)
	}
}

func TestValidChoiceFlow(t *testing.T) {
	for _, c := range []string{"0o1", "1t3", "2k", "3x", "o1"} {
		if !ValidChoice(string(event.KindQuestion), c) {
			t.Errorf("%q invalid", c)
		}
	}
	for _, c := range []string{"4o1", "", "0z", "0k1"} {
		if ValidChoice(string(event.KindQuestion), c) {
			t.Errorf("%q valid", c)
		}
	}
	if ValidChoice(string(event.KindPermission), "0o1") {
		t.Error("flow choice valid for permission")
	}
}

func TestResultLineToastComplete(t *testing.T) {
	at := time.Date(2026, 1, 2, 9, 5, 0, 0, time.UTC)
	if got := ResultLine(string(event.KindQuestion), ChoiceComplete, at); got != "✅ Answered from phone 09:05" {
		t.Errorf("ResultLine = %q", got)
	}
	if got := Toast(string(event.KindQuestion), ChoiceComplete); got != "✅ Sent" {
		t.Errorf("Toast = %q", got)
	}
}

func TestQflowLimitMatchesMaxOptions(t *testing.T) {
	if _, ok := qflow.DecodeChoice("0o19"); !ok {
		t.Error("0o19 rejected")
	}
	if _, ok := qflow.DecodeChoice(fmt.Sprintf("0o%d", MaxOptions)); ok {
		t.Errorf("0o%d accepted", MaxOptions)
	}
}
