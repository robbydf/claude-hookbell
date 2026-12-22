package filter

import (
	"testing"

	"github.com/robbydf/claude-hookbell/internal/config"
)

func TestMuted(t *testing.T) {
	tests := []struct {
		ruleProject, ruleSession string
		project, session         string
		want                     bool
	}{
		{"hookbell", "docs", "hookbell", "docs", true},
		{"HookBell", "DOCS", "hookbell", "Docs", true},
		{"hookbell", "docs", "hookbell", "docs2", false},
		{"hookbell", "docs", "other", "docs", false},
		{"hookbell", "nightly-*", "hookbell", "nightly-", true},
		{"hookbell", "nightly-*", "hookbell", "my nightly-1", false},
		{"hookbell", "*fix*", "hookbell", "bug fix 2", true},
		{"hookbell", "a*b*c", "hookbell", "a-b-b-c", true},
		{"hookbell", "a*a", "hookbell", "a", false},
		{"*", "docs", "anything", "docs", true},
		{"hookbell", "feat/*", "hookbell", "feat/a/b", true},
		{"hookbell", "v[1].?", "hookbell", "v[1].?", true},
		{"hookbell", "v[1].?", "hookbell", "v1.0", false},
		{"hookbell", " my  task ", "hookbell", "my task", true},
		{"hookbell", "*", "hookbell", "", true},
		{"hookbell", "**", "hookbell", "", true},
		{"hookbell", "docs*", "hookbell", "", false},
		{"hookbell", "", "hookbell", "", false},
		{"", "*", "", "docs", false},
	}
	for _, tc := range tests {
		rule := config.MuteRule{Project: tc.ruleProject, Session: tc.ruleSession}
		got, ok := Muted([]config.MuteRule{rule}, tc.project, tc.session)
		want := config.MuteRule{}
		if tc.want {
			want = rule
		}
		if ok != tc.want || got != want {
			t.Errorf("Muted(%q/%q, %q, %q) = %+v, %v; want %v",
				tc.ruleProject, tc.ruleSession, tc.project, tc.session, got, ok, tc.want)
		}
	}
}

func TestMutedFirstValidRule(t *testing.T) {
	rules := []config.MuteRule{
		{Project: "p", Session: ""},
		{Project: "P", Session: "*"},
		{Project: "p", Session: "x"},
	}
	want := config.MuteRule{Project: "P", Session: "*"}
	if got, ok := Muted(rules, "p", "x"); !ok || got != want {
		t.Errorf("got %+v, %v; want %+v, true", got, ok, want)
	}
	if got, ok := Muted(nil, "p", "x"); ok {
		t.Errorf("nil rules: got %+v, true", got)
	}
}
