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
