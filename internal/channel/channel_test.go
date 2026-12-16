package channel

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
)

func leaky() event.Alert {
	return event.Alert{
		Kind:        event.KindPermission,
		SessionID:   "SESSION-ID-1234",
		SessionName: "refactor",
		Project:     "proj",
		Branch:      "main",
		Message:     "Claude needs your permission to use Bash",
		Tool:        "Bash",
		Preview:     `{"command":"cat /etc/passwd"}`,
		Cwd:         "/home/secret/work",
		Time:        time.Now(),
	}
}

func TestPrefix(t *testing.T) {
	want := map[event.Kind]string{
		event.KindPermission: "🔐 Permission", event.KindQuestion: "❓ Question",
		event.KindPlan: "📋 Plan", event.KindIdle: "💤 Waiting", event.KindFinished: "✅ Done",
	}
	for k, w := range want {
		if Prefix(k) != w {
			t.Errorf("%s: %q", k, Prefix(k))
		}
	}
}

func TestMinimalLeaksNothing(t *testing.T) {
	r := Fields(leaky(), LevelMinimal)
	if r.Message != "" || r.Tool != "" || r.Preview != "" {
		t.Errorf("minimal leaked: %+v", r)
	}
	if r.Project != "proj" || r.Branch != "main" || r.SessionName != "refactor" || r.Title == "" {
		t.Errorf("minimal lost identity: %+v", r)
	}
	// Unknown level behaves as minimal.
	if Fields(leaky(), Level("weird")) != r {
		t.Error("unknown level not minimal")
	}
}

func TestLevels(t *testing.T) {
	s := Fields(leaky(), LevelSummary)
	if s.Message == "" || s.Tool != "Bash" || s.Preview != "" {
		t.Errorf("summary: %+v", s)
	}
	f := Fields(leaky(), LevelFull)
	if f.Preview == "" || f.Message == "" {
		t.Errorf("full: %+v", f)
	}
}

func TestNeverSessionIDOrCwd(t *testing.T) {
	for _, l := range []Level{LevelMinimal, LevelSummary, LevelFull} {
		r := Fields(leaky(), l)
		v := reflect.ValueOf(r)
		for i := 0; i < v.NumField(); i++ {
			s := v.Field(i).String()
			if strings.Contains(s, "SESSION-ID") || strings.Contains(s, "/home/secret") {
				t.Errorf("%s: field %s leaks: %q", l, v.Type().Field(i).Name, s)
			}
		}
	}
}

func TestTruncate(t *testing.T) {
	a := leaky()
	a.Preview = strings.Repeat("é", 3000)
	p := Fields(a, LevelFull).Preview
	if n := len([]rune(p)); n != PreviewLimit || !strings.HasSuffix(p, "…") {
		t.Errorf("len %d %q", n, p[len(p)-4:])
	}
	if Truncate("short", 300) != "short" {
		t.Error("short changed")
	}
}

func TestParseLevel(t *testing.T) {
	if l, err := ParseLevel(" Full "); err != nil || l != LevelFull {
		t.Error(l, err)
	}
	if _, err := ParseLevel("x"); err == nil {
		t.Error("want error")
	}
}

func TestSanitize(t *testing.T) {
	in := "a\x00b\x1b[31mc\rd\u202ee\u2066f\u2069g\u200eh\u200fi\u061cj\u0085k\nl\tm"
	want := "ab[31mcdefghijk\nl\tm"
	if got := Sanitize(in); got != want {
		t.Errorf("Sanitize = %q, want %q", got, want)
	}
	if got := Sanitize("plain ünïcode ✅"); got != "plain ünïcode ✅" {
		t.Errorf("clean text changed: %q", got)
	}
}

func TestFieldsSanitizeEverything(t *testing.T) {
	a := leaky()
	a.Project, a.Branch, a.SessionName = "p\u202e", "b\x07", "s\u2066"
	a.Message, a.Tool, a.Preview = "m\u200f", "t\x1b", "pre\u061cview"
	r := Fields(a, LevelFull)
	for _, f := range []string{r.Project, r.Branch, r.SessionName, r.Message, r.Tool, r.Preview} {
		if Sanitize(f) != f {
			t.Errorf("field not sanitized: %q", f)
		}
	}
}

func TestAccountOnlyAtSummaryAndFull(t *testing.T) {
	a := event.Alert{Kind: event.KindFinished, Project: "p", Account: "me@example.com"}
	if got := Fields(a, LevelMinimal).Account; got != "" {
		t.Errorf("minimal leaked account %q", got)
	}
	if got := Fields(a, Level("weird")).Account; got != "" {
		t.Errorf("unknown level leaked account %q", got)
	}
	for _, l := range []Level{LevelSummary, LevelFull} {
		if got := Fields(a, l).Account; got != "me@example.com" {
			t.Errorf("%s: account %q", l, got)
		}
	}
}

func TestAccountIsOneSanitisedLine(t *testing.T) {
	a := event.Alert{Account: "me@example.com\nSession: fake\u202e"}
	if got := Fields(a, LevelSummary).Account; strings.ContainsAny(got, "\n\u202e") {
		t.Errorf("account not flattened: %q", got)
	}
}

func TestSuspicious(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		bad      bool
	}{
		{"ascii command", "git clone https://github.com/x/y && make\n\tls -la", false},
		{"accented latin", "café déjà vu naïve Ångström", false},
		{"emoji in a plan", "🚀 Launch ✅ done ⚠️ careful 👨‍👩‍👧 family", false},
		{"cjk", "計画: ファイルを更新する 한국어", false},
		{"greek alone", "α β γ", false},
		{"control char", "echo a\x07b", true},
		{"bidi override", "a\u202eb", true},
		{"zero width space", "a\u200bb", true},
		{"zero width joiner after letter", "a\u200db", true},
		{"word joiner", "a\u2060b", true},
		{"bom", "\ufeffa", true},
		{"soft hyphen", "a\u00adb", true},
		{"tag character", "a\U000e0041", true},
		{"variation selector after letter", "a\ufe0f", true},
		{"variation selector supplement", "a\U000e0100", true},
		{"hangul filler", "a\u3164b", true},
		{"hangul choseong filler", "a\u115fb", true},
		{"halfwidth hangul filler", "a\uffa0b", true},
		{"braille blank", "a\u2800b", true},
		{"line separator", "a\u2028b", true},
		{"paragraph separator", "a\u2029b", true},
		{"nbsp", "a\u00a0b", true},
		{"ideographic space", "a\u3000b", true},
		{"en space", "a\u2002b", true},
		{"cyrillic i in latin word", "g\u0456thub", true},
		{"greek omicron in latin word", "g\u03bfogle", true},
		{"armenian in latin word", "pay\u0585l", true},
		{"cherokee in latin word", "a\u13aab", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, bad := Suspicious(tc.in)
			if bad != tc.bad || (bad && reason == "") {
				t.Errorf("Suspicious(%q) = %q, %v; want bad=%v", tc.in, reason, bad, tc.bad)
			}
		})
	}
}

func TestPaddedLines(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		bad      bool
	}{
		{"normal", "a b\n  indented\n\t\tdeep", false},
		{"200 runes", strings.Repeat("a", 200), false},
		{"201 runes", strings.Repeat("a", 201), true},
		{"long total many lines", strings.Repeat(strings.Repeat("a", 100)+"\n", 50), false},
		{"15 spaces", "a" + strings.Repeat(" ", 15) + "b", false},
		{"16 spaces", "a" + strings.Repeat(" ", 16) + "b", true},
		{"mixed tabs and spaces", "a" + strings.Repeat(" \t", 8) + "b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, bad := PaddedLines(tc.in); bad != tc.bad {
				t.Errorf("PaddedLines = %v, want %v", bad, tc.bad)
			}
		})
	}
}

func TestFieldsHeaderIsOneLine(t *testing.T) {
	r := Fields(event.Alert{Kind: event.KindPermission, Project: "p\nTool: Read", Branch: "b\r\nx", SessionName: "s\nSession: y",
		Message: "m\nTool: Read", Tool: "Bash\nTool: Read", Preview: "keep\nlines"}, LevelFull)
	for _, f := range []string{r.Project, r.Branch, r.SessionName, r.Message, r.Tool} {
		if strings.ContainsAny(f, "\r\n") {
			t.Errorf("field spans lines: %q", f)
		}
	}
	if r.Preview != "keep\nlines" {
		t.Errorf("preview: %q", r.Preview)
	}
}

func TestHeldText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Second: "20s", 90 * time.Second: "2m", 3 * time.Minute: "3m", 42*time.Minute + 10*time.Second: "42m",
	} {
		if got := HeldText(d); got != want {
			t.Errorf("HeldText(%s) = %q, want %q", d, got, want)
		}
	}
	a := event.Alert{Kind: event.KindQuestion, Project: "p", Message: "m", HeldFor: 3 * time.Minute}
	if r := Fields(a, LevelMinimal); r.Held != "3m" {
		t.Errorf("held is not content and shows at every level: %+v", r)
	}
	if r := Fields(event.Alert{Kind: event.KindQuestion}, LevelFull); r.Held != "" {
		t.Errorf("unheld alert has Held %q", r.Held)
	}
}
