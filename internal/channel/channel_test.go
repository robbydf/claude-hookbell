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
	a.Preview = strings.Repeat("é", 500)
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
