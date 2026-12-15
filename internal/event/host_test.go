package event

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseHost(t *testing.T) {
	for in, want := range map[string]Host{"": HostClaude, "claude": HostClaude, "copilot": HostCopilot} {
		got, err := ParseHost(in)
		if err != nil || got != want {
			t.Errorf("ParseHost(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"Copilot", "opencode"} {
		if _, err := ParseHost(in); err == nil {
			t.Errorf("ParseHost(%q): want error", in)
		}
	}
}

func TestHostLabel(t *testing.T) {
	if got := HostClaude.Label(); got != "" {
		t.Errorf("claude label = %q", got)
	}
	if got := HostCopilot.Label(); got != "Copilot" {
		t.Errorf("copilot label = %q", got)
	}
}

func TestHostSupportsKind(t *testing.T) {
	for _, k := range []Kind{KindPermission, KindIdle, KindQuestion, KindPlan, KindFinished, KindTurnStart} {
		if !HostClaude.SupportsKind(k) {
			t.Errorf("claude should support %s", k)
		}
	}
	for k, want := range map[Kind]bool{
		KindIdle: false, KindPlan: false,
		KindPermission: true, KindQuestion: true, KindFinished: true, KindTurnStart: true,
	} {
		if got := HostCopilot.SupportsKind(k); got != want {
			t.Errorf("copilot SupportsKind(%s) = %v, want %v", k, got, want)
		}
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClaudeAdapterMatchesParseInput(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if strings.HasPrefix(name, "copilot_") {
			continue
		}
		data := readFixture(t, name)
		want, werr := ParseInput(bytes.NewReader(data))
		got, gerr := AdapterFor(HostClaude).Parse(bytes.NewReader(data))
		if (werr == nil) != (gerr == nil) || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: adapter differs from ParseInput", name)
		}
		if got.Host != "" {
			t.Errorf("%s: Host = %q, want empty", name, got.Host)
		}
	}
}

func TestCopilotAdapter(t *testing.T) {
	tests := []struct {
		file  string
		check func(t *testing.T, in HookInput)
	}{
		{"copilot_notification_permission.json", func(t *testing.T, in HookInput) {
			if in.HookEventName != "Notification" || in.NotificationType != "permission_prompt" {
				t.Errorf("event/type = %q/%q", in.HookEventName, in.NotificationType)
			}
			if in.SessionID != "cop-1" {
				t.Errorf("SessionID = %q", in.SessionID)
			}
			if in.Message == "" {
				t.Error("empty Message")
			}
		}},
		{"copilot_notification_elicitation.json", func(t *testing.T, in HookInput) {
			if in.NotificationType != "elicitation_dialog" {
				t.Errorf("type = %q", in.NotificationType)
			}
		}},
		{"copilot_pretooluse_askuser.json", func(t *testing.T, in HookInput) {
			if in.ToolName != "AskUserQuestion" || !strings.Contains(string(in.ToolInput), "questions") {
				t.Errorf("tool = %q input = %s", in.ToolName, in.ToolInput)
			}
		}},
		{"copilot_stop.json", func(t *testing.T, in HookInput) {
			if in.HookEventName != "Stop" || in.TranscriptPath == "" {
				t.Errorf("event = %q transcript = %q", in.HookEventName, in.TranscriptPath)
			}
			if in.LastAssistantMessage != "" || in.BackgroundTasks != nil || in.SessionTitle != "" {
				t.Errorf("Claude-only fields set: %+v", in)
			}
		}},
		{"copilot_posttooluse.json", func(t *testing.T, in HookInput) {
			if in.ToolName != "AskUserQuestion" {
				t.Errorf("tool = %q", in.ToolName)
			}
		}},
		{"copilot_camel_toolargs.json", func(t *testing.T, in HookInput) {
			if in.ToolName != "Bash" {
				t.Errorf("tool = %q", in.ToolName)
			}
			if string(in.ToolInput) != `{"command":"ls"}` {
				t.Errorf("ToolInput = %s", in.ToolInput)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			in, err := AdapterFor(HostCopilot).Parse(bytes.NewReader(readFixture(t, tt.file)))
			if err != nil {
				t.Fatal(err)
			}
			if in.Host != HostCopilot {
				t.Errorf("Host = %q", in.Host)
			}
			tt.check(t, in)
		})
	}
}

func TestCopilotToolNameMapping(t *testing.T) {
	for name, want := range map[string]string{
		"bash": "Bash", "powershell": "Bash", "view": "Read", "create": "Write",
		"edit": "Edit", "str_replace_editor": "Edit", "apply_patch": "Edit",
		"grep": "Grep", "rg": "Grep", "glob": "Glob", "web_fetch": "WebFetch",
		"web_search": "WebSearch", "ask_user": "AskUserQuestion",
		"update_todo": "TodoWrite", "task": "Agent", "run_program": "run_program",
	} {
		in, err := AdapterFor(HostCopilot).Parse(strings.NewReader(`{"tool_name":"` + name + `"}`))
		if err != nil || in.ToolName != want {
			t.Errorf("%s -> %q (%v), want %q", name, in.ToolName, err, want)
		}
	}
}

func TestCopilotAdapterSnakeWins(t *testing.T) {
	in, err := AdapterFor(HostCopilot).Parse(strings.NewReader(`{"session_id":"a","sessionId":"b"}`))
	if err != nil || in.SessionID != "a" {
		t.Errorf("SessionID = %q, %v", in.SessionID, err)
	}
}

func TestCopilotAdapterLimits(t *testing.T) {
	big := `{"message":"` + strings.Repeat("x", maxInput) + `"}`
	if _, err := AdapterFor(HostCopilot).Parse(strings.NewReader(big)); err == nil {
		t.Error("oversize input: want error")
	}
	if _, err := AdapterFor(HostCopilot).Parse(strings.NewReader("not json")); err == nil {
		t.Error("bad json: want error")
	}
}

func TestBuildCopiesHost(t *testing.T) {
	now := time.Unix(1700000000, 0)
	if got := Build(KindFinished, HookInput{Host: HostCopilot}, now).Host; got != HostCopilot {
		t.Errorf("Host = %q", got)
	}
	b, err := json.Marshal(Build(KindFinished, HookInput{}, now))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"host"`) {
		t.Errorf("claude alert has host key: %s", b)
	}
}

func TestCopilotToolInputForms(t *testing.T) {
	tests := []struct {
		name, in, tool, input, transcript, useID string
	}{
		{name: "camel toolInput", in: `{"toolInput":{"a":1}}`, input: `{"a":1}`},
		{name: "snake wins", in: `{"tool_input":{"s":1},"toolInput":{"c":1},"toolArgs":{"x":1}}`, input: `{"s":1}`},
		{name: "null falls through", in: `{"tool_input":null,"toolArgs":{"x":1}}`, input: `{"x":1}`},
		{name: "all null", in: `{"tool_input":null,"toolInput":null,"toolArgs":null}`, input: ""},
		{name: "non-object string kept", in: `{"toolArgs":"ls"}`, input: `"ls"`},
		{name: "snake wins others", in: `{"tool_name":"bash","toolName":"view","transcript_path":"/s","transcriptPath":"/c","tool_use_id":"s1","toolUseId":"c1"}`,
			tool: "Bash", transcript: "/s", useID: "s1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, err := AdapterFor(HostCopilot).Parse(strings.NewReader(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(in.ToolInput) != tt.input || in.ToolName != tt.tool ||
				in.TranscriptPath != tt.transcript || in.ToolUseID != tt.useID {
				t.Errorf("got %+v", in)
			}
		})
	}
	// Empty input is a JSON error; top-level null decodes to a zero input.
	if _, err := AdapterFor(HostCopilot).Parse(strings.NewReader("")); err == nil {
		t.Error("empty input: want error")
	}
	in, err := AdapterFor(HostCopilot).Parse(strings.NewReader("null"))
	if err != nil || in.SessionID != "" || in.Host != HostCopilot {
		t.Errorf("null: %+v, %v", in, err)
	}
}

func TestCopilotAskUserNativePreview(t *testing.T) {
	now := time.Now()
	check := func(t *testing.T, in HookInput) {
		t.Helper()
		if in.ToolName != "AskUserQuestion" {
			t.Errorf("ToolName = %q", in.ToolName)
		}
		if p := Build(KindQuestion, in, now).Preview; !strings.Contains(p, "Which DB?") {
			t.Errorf("Preview = %q", p)
		}
	}
	t.Run("fixture", func(t *testing.T) {
		in, err := AdapterFor(HostCopilot).Parse(bytes.NewReader(readFixture(t, "copilot_pretooluse_askuser_native.json")))
		if err != nil {
			t.Fatal(err)
		}
		check(t, in)
	})
	t.Run("string-wrapped toolArgs", func(t *testing.T) {
		const js = `{"hook_event_name":"PreToolUse","toolName":"ask_user","toolArgs":"{\"question\":\"Which DB?\",\"choices\":[\"pg\"]}"}`
		in, err := AdapterFor(HostCopilot).Parse(strings.NewReader(js))
		if err != nil {
			t.Fatal(err)
		}
		check(t, in)
	})
}

func TestCopilotAskUserChoicesAndAliases(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"choices", `{"question":"Which DB?","choices":["pg","sqlite"]}`, "Which DB? (pg / sqlite)"},
		{"options alias", `{"question":"Which DB?","options":["pg"]}`, "Which DB? (pg)"},
		{"prompt alias", `{"prompt":"Proceed?"}`, "Proceed?"},
		{"no choices", `{"question":"Proceed?","choices":[]}`, "Proceed?"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			js := `{"hook_event_name":"PreToolUse","tool_name":"ask_user","tool_input":` + tc.input + `}`
			in, err := AdapterFor(HostCopilot).Parse(strings.NewReader(js))
			if err != nil {
				t.Fatal(err)
			}
			if p := Build(KindQuestion, in, time.Now()).Preview; p != tc.want {
				t.Errorf("Preview = %q, want %q", p, tc.want)
			}
		})
	}
}

func TestAskUserUnknownShapeFallsBackToRawInput(t *testing.T) {
	in := HookInput{HookEventName: "PreToolUse", ToolName: "AskUserQuestion",
		ToolInput: []byte(`{"questions":[{"text":"Which DB?"}]}`)}
	if p := Build(KindQuestion, in, time.Now()).Preview; p != `{"questions":[{"text":"Which DB?"}]}` {
		t.Errorf("Preview = %q", p)
	}
}
