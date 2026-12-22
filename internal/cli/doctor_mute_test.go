package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/config"
)

func TestDoctorMutes(t *testing.T) {
	run := func(cfg config.Config) (string, bool) {
		var buf bytes.Buffer
		r := &report{w: &buf}
		doctorMutes(r, cfg)
		return buf.String(), r.failed
	}

	cfg := config.Defaults()
	if out, failed := run(cfg); out != "" || failed {
		t.Errorf("no rules: out=%q failed=%v", out, failed)
	}

	cfg.Noise.MuteFinished = config.MuteRules{
		{Project: "hookbell", Session: "nightly-*"},
		{Project: "b", Session: ""},
		{Project: "scratch", Session: "*"},
	}
	want := "✓ muted ✅ Done: project \"hookbell\", session \"nightly-*\"\n" +
		"✓ muted ✅ Done: project \"scratch\", session \"*\"\n" +
		"! noise.mute_finished rule 2: session is missing; rule ignored\n"
	out, failed := run(cfg)
	if out != want {
		t.Errorf("output:\n%s\nwant:\n%s", out, want)
	}
	if failed {
		t.Errorf("broken rule must warn, not fail")
	}
}

func TestDoctorCommandListsMutes(t *testing.T) {
	setup(t, muteProj)
	var out bytes.Buffer
	Run([]string{"doctor"}, nil, &out, &out)
	if want := `muted ✅ Done: project "proj", session "*"`; !strings.Contains(out.String(), want) {
		t.Errorf("doctor output lacks %q:\n%s", want, out.String())
	}
}
