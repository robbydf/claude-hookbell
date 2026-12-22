package filter

import (
	"strings"

	"github.com/robbydf/claude-hookbell/internal/config"
)

// Muted returns the first valid rule, as written, whose project and session
// patterns both match the names, and whether there is one. Broken rules are
// skipped. Matching covers the whole name, ignores case and extra whitespace,
// and treats "*" as any text.
func Muted(rules []config.MuteRule, project, session string) (config.MuteRule, bool) {
	project, session = normalise(project), normalise(session)
	for _, r := range rules {
		if r.Problem() == "" &&
			wildcard(normalise(r.Project), project) &&
			wildcard(normalise(r.Session), session) {
			return r, true
		}
	}
	return config.MuteRule{}, false
}

// normalise lower-cases s and collapses its whitespace to single spaces.
func normalise(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// wildcard reports whether pattern matches the whole of name, where "*" stands
// for any text and every other character for itself.
func wildcard(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	rest, ok := strings.CutPrefix(name, parts[0])
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, parts[len(parts)-1])
	if !ok {
		return false
	}
	for _, p := range parts[1 : len(parts)-1] {
		if _, rest, ok = strings.Cut(rest, p); !ok {
			return false
		}
	}
	return true
}
