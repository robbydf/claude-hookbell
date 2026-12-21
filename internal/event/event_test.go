package event

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, name string) HookInput {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	in, err := ParseInput(f)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return in
}

func TestBuild(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tests := []struct {
		file                string
		kind                Kind
		message, tool, prev string
	}{
		{"notification_permission.json", KindPermission, "Claude needs your permission to use Bash", "", ""},
		{"notification_idle.json", KindIdle, "Claude is waiting for your input", "", ""},
		{"notification_elicitation.json", KindQuestion, "Server asks: which environment?", "", "Server asks: which environment?"},
		{"pretooluse_askuserquestion.json", KindQuestion, "", "AskUserQuestion", "1. DB: Which database?\n   pg\n2. M: Use migrations?"},
		{"pretooluse_exitplanmode.json", KindPlan, "", "ExitPlanMode", "1. Do A\n2. Do B"},
		{"pretooluse_bash.json", KindQuestion, "", "Bash", `{"command":"npm test","description":"run"}`},
		{"stop.json", KindFinished, "", "", "All done, tests pass."},
		{"unknown_fields.json", KindIdle, "hi", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			in := load(t, tc.file)
			a := Build(tc.kind, in, now)
			if a.Kind != tc.kind || a.Message != tc.message || a.Tool != tc.tool || a.Preview != tc.prev {
				t.Errorf("got %+v", a)
			}
			if a.SessionID != in.SessionID || a.Cwd != in.Cwd || !a.Time.Equal(now) {
				t.Errorf("identity fields wrong: %+v", a)
			}
		})
	}
}

func TestUserPromptSubmit(t *testing.T) {
	in := load(t, "userpromptsubmit.json")
	if in.SessionTitle != "My Renamed Session" {
		t.Errorf("title = %q", in.SessionTitle)
	}
	a := Build(KindTurnStart, in, time.Now())
	if strings.Contains(a.Message+a.Preview+a.Tool, "secret") {
		t.Error("prompt leaked into alert")
	}
}

func TestParseInputErrors(t *testing.T) {
	if _, err := ParseInput(strings.NewReader("not json")); err == nil {
		t.Error("want error")
	}
	if _, err := ParseInput(strings.NewReader("")); err == nil {
		t.Error("want error on empty")
	}
}

func TestProjectAndBranch(t *testing.T) {
	// Non-repo directory falls back to the cwd basename.
	dir := filepath.Join(t.TempDir(), "plain")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	p, b := ProjectAndBranch(context.Background(), dir)
	if p != "plain" || b != "" {
		t.Errorf("got %q %q", p, b)
	}

	if _, err := exec.LookPath("git"); err == nil {
		repo := filepath.Join(t.TempDir(), "myrepo")
		sub := filepath.Join(repo, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", repo, "init", "-q", "-b", "feat/x").CombinedOutput(); err != nil {
			t.Skipf("git init: %v %s", err, out)
		}
		p, b = ProjectAndBranch(context.Background(), sub)
		if p != "myrepo" {
			t.Errorf("project = %q", p)
		}
		// A fresh repo has no commits, so rev-parse HEAD may fail: both are acceptable.
		if b != "" && b != "feat/x" {
			t.Errorf("branch = %q", b)
		}
	}
}

func TestProjectAndBranchNoGit(t *testing.T) {
	t.Setenv("PATH", "")
	dir := filepath.Join(t.TempDir(), "nogit")
	_ = os.Mkdir(dir, 0o755)
	p, b := ProjectAndBranch(context.Background(), dir)
	if p != "nogit" || b != "" {
		t.Errorf("got %q %q", p, b)
	}
}

func TestTranscriptTitle(t *testing.T) {
	write := func(content string) string {
		p := filepath.Join(t.TempDir(), "t.jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	body := `{"type":"user","message":"hi"}
{"type":"custom-title","customTitle":"Old","sessionId":"s1"}
garbage {{{ "custom-title"
{"type":"custom-title","customTitle":"Other","sessionId":"s2"}
{"type":"ai-title","aiTitle":"Auto"}
{"type":"custom-title","customTitle":"New","sessionId":"s1"}
{"type":"custom-title","customTitle":"Other2","sessionId":"s2"}
`
	if got := TranscriptTitle(write(body), "s1"); got != "New" {
		t.Errorf("got %q", got)
	}
	if got := TranscriptTitle(write(body), "s3"); got != "" {
		t.Errorf("got %q", got)
	}
	if got := TranscriptTitle(write(`{"type":"custom-title","customTitle":"NoID"}`), "s1"); got != "NoID" {
		t.Errorf("missing sessionId: got %q", got)
	}
	if got := TranscriptTitle("/nonexistent/file", "s1"); got != "" {
		t.Errorf("got %q", got)
	}
	// Title beyond the 2 MiB tail window is not found; one inside is.
	big := `{"type":"custom-title","customTitle":"Far","sessionId":"s1"}` + "\n" +
		strings.Repeat(`{"type":"user","x":"`+strings.Repeat("a", 1000)+`"}`+"\n", 2500)
	if got := TranscriptTitle(write(big), "s1"); got != "" {
		t.Errorf("far title found: %q", got)
	}
	if got := TranscriptTitle(write(big+`{"type":"custom-title","customTitle":"Near","sessionId":"s1"}`+"\n"), "s1"); got != "Near" {
		t.Errorf("got %q", got)
	}
}

func TestProjectAndBranchHonoursCallerContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p, b := ProjectAndBranch(ctx, dir)
	if p != "proj" || b != "" {
		t.Errorf("got %q %q", p, b)
	}
}

func TestBuildPermissionRequestCarriesToolAndPreview(t *testing.T) {
	in := HookInput{SessionID: "s", HookEventName: "PermissionRequest", ToolName: "Bash", ToolInput: []byte(`{"command":"ls"}`)}
	a := Build(KindPermission, in, time.Unix(1, 0))
	if a.Tool != "Bash" || a.Preview != `{"command":"ls"}` {
		t.Errorf("%+v", a)
	}
	q := Build(KindQuestion, HookInput{HookEventName: "PermissionRequest", ToolName: "AskUserQuestion",
		ToolInput: []byte(`{"questions":[{"question":"A?"},{"question":"B?"}]}`)}, time.Unix(1, 0))
	if q.Preview != "1. A?\n2. B?" {
		t.Errorf("%+v", q)
	}
}

func TestPendingBackground(t *testing.T) {
	tests := []struct {
		name string
		json string
		want int
	}{
		{"absent", `{}`, 0},
		{"empty", `{"background_tasks":[]}`, 0},
		{"running subagent", `{"background_tasks":[{"id":"a","type":"subagent","status":"running"}]}`, 1},
		{"running shell", `{"background_tasks":[{"id":"a","type":"shell","status":"running"}]}`, 1},
		{"empty status is pending", `{"background_tasks":[{"id":"a","type":"subagent"}]}`, 1},
		{"type case-insensitive", `{"background_tasks":[{"type":"Subagent","status":"Running"}]}`, 1},
		{"monitor ignored", `{"background_tasks":[{"type":"monitor","status":"running"}]}`, 0},
		{"teammate ignored", `{"background_tasks":[{"type":"teammate","status":"running"}]}`, 0},
		{"unknown type ignored", `{"background_tasks":[{"type":"future","status":"running"}]}`, 0},
		{"completed", `{"background_tasks":[{"type":"subagent","status":"completed"}]}`, 0},
		{"failed", `{"background_tasks":[{"type":"shell","status":"failed"}]}`, 0},
		{"killed", `{"background_tasks":[{"type":"shell","status":"killed"}]}`, 0},
		{"stopped", `{"background_tasks":[{"type":"shell","status":"stopped"}]}`, 0},
		{"cancelled", `{"background_tasks":[{"type":"shell","status":"Cancelled"}]}`, 0},
		{"canceled", `{"background_tasks":[{"type":"shell","status":"canceled"}]}`, 0},
		{"error", `{"background_tasks":[{"type":"subagent","status":"ERROR"}]}`, 0},
		{"mixed", `{"background_tasks":[{"type":"subagent","status":"completed"},{"type":"shell","status":"running"},{"type":"subagent","status":"running"},{"type":"monitor","status":"running"}]}`, 2},
	}
	for _, tc := range tests {
		in, err := ParseInput(strings.NewReader(tc.json))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := in.PendingBackground(); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestToolPreviewAskUserQuestion(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{
			"single with header and options",
			`{"questions":[{"header":"DB","question":"Which database?","options":[{"label":"Postgres"},{"label":"SQLite"}]}]}`,
			"DB: Which database?\n   Postgres · SQLite",
		},
		{
			"single without header or options",
			`{"questions":[{"question":"Ready?"}]}`,
			"Ready?",
		},
		{
			"several questions numbered",
			`{"questions":[{"question":"A?","options":[{"label":"x"},{"label":"y"}]},{"header":"H","question":"B?"}]}`,
			"1. A?\n   x · y\n2. H: B?",
		},
		{
			"skips empty questions and labels",
			`{"questions":[{"question":""},{"question":"A?"},{"question":"B?","options":[{"label":""},{"label":"y"}]}]}`,
			"1. A?\n2. B?\n   y",
		},
		{
			"only empty labels gives no options line",
			`{"questions":[{"header":"  ","question":" A? ","options":[{"label":" "}]}]}`,
			"A?",
		},
		{
			"no question text falls back to raw input",
			`{"questions":[{"header":"H"}]}`,
			`{"questions":[{"header":"H"}]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := HookInput{ToolName: "AskUserQuestion", ToolInput: json.RawMessage(tc.input)}
			if got := toolPreview(in); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseAgentID(t *testing.T) {
	in, err := ParseInput(strings.NewReader(`{"session_id":"s","hook_event_name":"Stop","agent_id":"a2c4","agent_type":"general-purpose"}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.AgentID != "a2c4" {
		t.Errorf("AgentID = %q, want a2c4", in.AgentID)
	}
	if got := load(t, "stop.json").AgentID; got != "" {
		t.Errorf("stop.json AgentID = %q, want empty", got)
	}
}
