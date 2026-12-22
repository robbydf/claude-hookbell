package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var fixtures = map[string]string{
	"empty": ``,
	"minimal": `{}
`,
	"rich": `{
  "$schema": "https://json.schemastore.org/claude-code-settings.json",
  "permissions": {
    "allow": [
      "Bash(git status)",
      "Read(~/<docs>&)"
    ],
    "deny": []
  },
  "env": {
    "FOO": "bar",
    "GREETING": "héllo wörld 日本語 ☃"
  },
  "numbers": [
    1.0,
    1e3,
    -0.5,
    12345678901234567890,
    0
  ],
  "enabledPlugins": {
    "other@market": true
  },
  "statusLine": {
    "type": "command",
    "command": "~/bin/status.sh"
  },
  "flag": null,
  "disableAllHooks": false
}
`,
	"userhooks": `{
  "model": "opus",
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "notify-send done"
          }
        ]
      }
    ],
    "Notification": [
      {
        "matcher": "permission_prompt",
        "hooks": [
          {
            "type": "command",
            "command": "my-script.sh",
            "timeout": 5
          }
        ]
      }
    ],
    "PostToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "gofmt -w ."
          }
        ]
      }
    ]
  },
  "theme": "dark"
}
`,
}

func mustNormalize(t *testing.T, doc string) string {
	t.Helper()
	o, err := parseDoc([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return string(encodeDoc(o))
}

func TestRoundTripAndIdempotent(t *testing.T) {
	for name, fx := range fixtures {
		t.Run(name, func(t *testing.T) {
			norm := mustNormalize(t, fx)
			if fx != "" && fx != norm {
				t.Fatalf("fixture not canonical:\n%s\nvs\n%s", fx, norm)
			}
			m1, changed, err := Merge([]byte(fx), "hookbell")
			if err != nil || !changed {
				t.Fatalf("merge: changed=%v err=%v", changed, err)
			}
			m2, changed2, err := Merge(m1, "hookbell")
			if err != nil || changed2 || !bytes.Equal(m1, m2) {
				t.Fatalf("merge not idempotent: changed=%v err=%v", changed2, err)
			}
			if st := Inspect(m1); len(st.Missing) != 0 || len(st.InstalledEntries) != len(Entries("hookbell")) {
				t.Fatalf("inspect after merge: %+v", st)
			}
			u, changedU, err := Unmerge(m1)
			if err != nil || !changedU {
				t.Fatalf("unmerge: %v %v", changedU, err)
			}
			if string(u) != norm {
				t.Fatalf("round trip mismatch:\n%s\nwant\n%s", u, norm)
			}
			if _, c, _ := Unmerge(u); c {
				t.Fatal("second unmerge changed")
			}
		})
	}
}

func TestUserGroupsUntouched(t *testing.T) {
	out, _, err := Merge([]byte(fixtures["userhooks"]), "hookbell")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `"command": "my-script.sh"`) || !strings.Contains(s, "notify-send done") {
		t.Fatal("user hooks lost")
	}
	if strings.Index(s, `"model"`) > strings.Index(s, `"hooks"`) || strings.Index(s, `"hooks"`) > strings.Index(s, `"theme"`) {
		t.Fatal("key order changed")
	}
}

func TestStaleReplacedInPlace(t *testing.T) {
	m, _, _ := Merge([]byte(fixtures["minimal"]), `/old/path/hookbell`)
	out, changed, err := Merge(m, "/usr/local/bin/hookbell")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if strings.Contains(string(out), "/old/path") || strings.Count(string(out), `"matcher": "permission_prompt"`) != 1 {
		t.Fatalf("not replaced in place:\n%s", out)
	}
	// stale fields (no async)
	stale := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"hookbell hook finished"}]}]}}`
	out, changed, _ = Merge([]byte(stale), "hookbell")
	if !changed || strings.Count(string(out), `"hookbell hook finished"`) != 1 || !strings.Contains(string(out), `"async": true`) {
		t.Fatalf("stale fields not fixed:\n%s", out)
	}
}

func TestQuotingAndRecognition(t *testing.T) {
	if c := Command("idle"); c != `hookbell hook idle` {
		t.Fatal(c)
	}
	for _, c := range []string{
		`hookbell hook finished`, `"/a b/hookbell" hook idle`, `C:\Tools\HookBell.EXE hook plan`,
		`"C:\Program Files\hookbell\hookbell.exe" hook question`,
	} {
		if _, ok := hookbellKind(c); !ok {
			t.Errorf("should recognise %q", c)
		}
	}
	for _, c := range []string{`hookbell notify`, `foo hook x`, `hookbell2 hook x`, ``, `hookbell`, `/x/hookbell hook`, `hookbell hook finished && notify-send done`, `hookbell hook idle; say hi`, `hookbell hook idle extra`, `hookbell hook bogus`} {
		if _, ok := hookbellKind(c); ok {
			t.Errorf("should not recognise %q", c)
		}
	}
	// spaced path round trip through Merge/Unmerge
	m, _, _ := Merge([]byte("{}"), `C:\Program Files\hb\hookbell.exe`)
	u, _, _ := Unmerge(m)
	if string(u) != "{}\n" {
		t.Fatalf("got %q", u)
	}
}

func TestNoHTMLEscape(t *testing.T) {
	out, _, _ := Merge([]byte(`{"a":"<b>&"}`), "hookbell")
	if !strings.Contains(string(out), `"<b>&"`) {
		t.Fatalf("escaped: %s", out)
	}
}

func TestInvalid(t *testing.T) {
	for _, d := range []string{`{`, `[]`, `{"hooks":[]}`, `{"hooks":{"Stop":{}}}`, `{} x`} {
		if _, _, err := Merge([]byte(d), "hookbell"); err == nil {
			t.Errorf("expected error for %q", d)
		}
	}
}

func TestInspect(t *testing.T) {
	st := Inspect([]byte(`{"enabledPlugins":{"hookbell@robbydf":true},"disableAllHooks":true}`))
	if !st.PluginEnabled || !st.DisableAllHooks || len(st.Missing) != len(Entries("hookbell")) {
		t.Fatalf("%+v", st)
	}
	st = Inspect([]byte(`{"enabledPlugins":{"hookbell@x":false}}`))
	if st.PluginEnabled {
		t.Fatal("disabled plugin counted")
	}
	a, d := InspectManaged([]byte(`{"allowManagedHooksOnly":true}`))
	if !a || d {
		t.Fatal("managed")
	}
	if len(ManagedSettingsPaths()) == 0 {
		t.Fatal("no managed paths")
	}
}

func TestDiff(t *testing.T) {
	if Diff([]byte("a\n"), []byte("a\n")) != "" {
		t.Fatal("expected empty")
	}
	d := Diff([]byte("a\nb\nc\n"), []byte("a\nB\nc\nd\n"))
	for _, w := range []string{"-b", "+B", "+d", "@@ -1,3 +1,4 @@", " a"} {
		if !strings.Contains(d, w) {
			t.Errorf("missing %q in\n%s", w, d)
		}
	}
}

func TestInstallUninstallFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "settings.json")
	var buf bytes.Buffer
	if err := Install(path, "hookbell", true, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("dry run wrote file")
	}
	if err := Install(path, "hookbell", false, &buf); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("mode %v", st.Mode())
	}
	// existing file: backup + mode kept
	orig := []byte(fixtures["rich"])
	p2 := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(p2, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Install(p2, "hookbell", false, &buf); err != nil {
		t.Fatal(err)
	}
	baks, _ := filepath.Glob(p2 + ".hookbell-backup-*")
	if len(baks) != 1 {
		t.Fatalf("backups: %v", baks)
	}
	if b, _ := os.ReadFile(baks[0]); !bytes.Equal(b, orig) {
		t.Fatal("backup differs")
	}
	if st, _ := os.Stat(p2); st.Mode().Perm() != 0o644 && os.PathSeparator == '/' {
		t.Fatalf("mode changed %v", st.Mode())
	}
	buf.Reset()
	if err := Install(p2, "hookbell", false, &buf); err != nil || !strings.Contains(buf.String(), "nothing to do") {
		t.Fatalf("%v %q", err, buf.String())
	}
	if err := Uninstall(p2, false, &buf); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p2); !bytes.Equal(b, orig) {
		t.Fatalf("uninstall mismatch:\n%s", b)
	}
	if err := Uninstall(filepath.Join(dir, "missing.json"), false, &buf); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsPathEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if SettingsPath() != filepath.Join(dir, "settings.json") {
		t.Fatal(SettingsPath())
	}
}

func TestPluginHooksMatchEntries(t *testing.T) {
	b, err := os.ReadFile("../../hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string  `json:"type"`
				Command string  `json:"command"`
				Async   bool    `json:"async"`
				Timeout float64 `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	got := map[Entry]bool{}
	for ev, groups := range f.Hooks {
		for _, g := range groups {
			if len(g.Hooks) != 1 {
				t.Fatalf("%s: want 1 handler", ev)
			}
			h := g.Hooks[0]
			k, ok := hookbellKind(h.Command)
			if !ok || h.Type != "command" || h.Command != Command(k) {
				t.Fatalf("bad handler %+v", h)
			}
			if wa, wt := Spec(k); h.Async != wa || h.Timeout != float64(wt) {
				t.Fatalf("handler %s: async=%v timeout=%v, want %v/%d", k, h.Async, h.Timeout, wa, wt)
			}
			got[Entry{ev, g.Matcher, k}] = true
		}
	}
	want := Entries("hookbell")
	if len(got) != len(want) {
		t.Fatalf("got %d entries want %d", len(got), len(want))
	}
	for _, e := range want {
		if !got[e] {
			t.Errorf("hooks.json missing %+v", e)
		}
	}
	// and the file is itself a valid merge target equal to Merge("{}")
	m, _, _ := Merge([]byte("{}"), "hookbell")
	if mustNormalize(t, string(b)) != string(m) {
		t.Errorf("hooks.json differs from Merge output:\n%s\nvs\n%s", b, m)
	}
}

func TestPluginManifest(t *testing.T) {
	b, err := os.ReadFile("../../.claude-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["name"] != "hookbell" || m["version"] != "0.10.0" {
		t.Fatalf("%v", m)
	}
}

// Documented limitation: an empty event array / empty "hooks" object that
// existed before install is dropped by Unmerge (we cannot know who created it).
func TestEmptyContainersDropped(t *testing.T) {
	m, _, _ := Merge([]byte(`{"hooks":{"SessionStart":[]}}`), "hookbell")
	u, _, _ := Unmerge(m)
	if string(u) != "{}\n" {
		t.Fatalf("got %s", u)
	}
}

func TestCompoundCommandUntouched(t *testing.T) {
	in := `{
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "/usr/local/bin/hookbell hook finished && notify-send done"
          },
          {
            "type": "command",
            "command": "hookbell hook idle; say hi"
          }
        ]
      }
    ]
  }
}
`
	if st := Inspect([]byte(in)); len(st.InstalledEntries) != 0 {
		t.Fatalf("compound counted as installed: %v", st.InstalledEntries)
	}
	m, changed, err := Merge([]byte(in), "hookbell")
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	if !strings.Contains(string(m), "hookbell hook finished && notify-send done") || !strings.Contains(string(m), "hookbell hook idle; say hi") {
		t.Fatalf("compound lost:\n%s", m)
	}
	u, changed, err := Unmerge(m)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected unmerge to remove canonical entries")
	}
	if string(u) != in {
		t.Fatalf("round trip differs:\n%s", u)
	}
}

func TestStaleHandlerKeepsExtraKeys(t *testing.T) {
	in := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/old/hookbell hook finished","statusMessage":"hi","timeout":3}]}]}}`
	m, changed, err := Merge([]byte(in), "hookbell")
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	s := string(m)
	if !strings.Contains(s, `"statusMessage"`) || strings.Contains(s, "/old/") || !strings.Contains(s, `"async": true`) {
		t.Fatalf("unexpected:\n%s", s)
	}
	if _, changed, _ := Merge(m, "hookbell"); changed {
		t.Fatal("not idempotent")
	}
}

func TestInstallBinaryNameRequired(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	const orig = "{\n  \"x\": 1\n}\n"
	if err := os.WriteFile(p, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Install(p, "/opt/tools/hb", false, nil)
	if err == nil || !strings.Contains(err.Error(), "must be named hookbell") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Fatalf("file changed: %s", b)
	}
	if err := Install(p, "/opt/tools/hookbell", false, nil); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(p)
	if err := Install(p, "/opt/tools/hookbell", false, nil); err != nil {
		t.Fatal(err)
	}
	if second, _ := os.ReadFile(p); !bytes.Equal(first, second) {
		t.Fatal("second install changed file")
	}
	if err := Uninstall(p, false, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "hookbell") {
		t.Fatalf("hooks remain: %s", b)
	}
	if err := CheckBinaryName(`C:\Tools\HookBell.EXE`); err != nil {
		t.Fatal(err)
	}
}

// hookbellKind recognises a shell-form command line.
func hookbellKind(command string) (string, bool) {
	_, k, ok := hookbellParse(command)
	return k, ok
}

// handlersOf decodes settings and returns every handler object under hooks.
func handlersOf(t *testing.T, doc []byte) []map[string]any {
	t.Helper()
	var v struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(doc, &v); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, doc)
	}
	var out []map[string]any
	for _, groups := range v.Hooks {
		for _, g := range groups {
			out = append(out, g.Hooks...)
		}
	}
	return out
}

func absHookbell(t *testing.T, dir string) string {
	t.Helper()
	name := "hookbell"
	if runtime.GOOS == "windows" {
		name = "hookbell.exe"
	}
	return filepath.Join(t.TempDir(), dir, name)
}

func TestExecFormForCustomBinary(t *testing.T) {
	for _, dir := range []string{"bin", "with space", "a b/c d"} {
		bin := absHookbell(t, dir)
		out, changed, err := Merge([]byte("{}"), bin)
		if err != nil || !changed {
			t.Fatal(err, changed)
		}
		hs := handlersOf(t, out)
		if len(hs) != len(Entries(bin)) {
			t.Fatalf("handlers = %d", len(hs))
		}
		for _, h := range hs {
			args, _ := h["args"].([]any)
			if h["type"] != "command" || h["command"] != bin || len(args) != 2 || args[0] != "hook" {
				t.Errorf("bad exec handler %v", h)
			}
			if k, ok := handlerKind(&object{members: []member{{"command", bin}, {"args", []any{"hook", args[1]}}}}); !ok || k != args[1] {
				t.Errorf("exec form not recognised: %v", h)
			}
		}
		if strings.Contains(string(out), `\"`) {
			t.Errorf("shell quoting leaked into exec form:\n%s", out)
		}
		// Idempotent, and Inspect sees every entry with the path.
		if _, changed, _ := Merge(out, bin); changed {
			t.Error("exec form not idempotent")
		}
		st := Inspect(out)
		if len(st.Missing) != 0 || len(st.Binaries) != 1 || st.Binaries[0] != bin {
			t.Errorf("inspect: %+v", st)
		}
	}
}

func TestDefaultStaysShellForm(t *testing.T) {
	out, _, _ := Merge([]byte("{}"), "hookbell")
	for _, h := range handlersOf(t, out) {
		if _, has := h["args"]; has {
			t.Errorf("default must be shell form: %v", h)
		}
		if c, _ := h["command"].(string); !strings.HasPrefix(c, "hookbell hook ") {
			t.Errorf("command %q", c)
		}
	}
}

func TestSwitchBetweenFormsReplaces(t *testing.T) {
	bin := absHookbell(t, "my bin")
	shell, _, _ := Merge([]byte(`{"x":1}`), "hookbell")
	exec1, changed, err := Merge(shell, bin)
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	hs := handlersOf(t, exec1)
	if len(hs) != len(Entries(bin)) {
		t.Fatalf("shell->exec duplicated: %d handlers\n%s", len(hs), exec1)
	}
	for _, h := range hs {
		if h["command"] != bin || h["args"] == nil {
			t.Errorf("not exec form: %v", h)
		}
	}
	back, changed, err := Merge(exec1, "hookbell")
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	hs = handlersOf(t, back)
	if len(hs) != len(Entries("hookbell")) {
		t.Fatalf("exec->shell duplicated: %d", len(hs))
	}
	for _, h := range hs {
		if _, has := h["args"]; has || !strings.HasPrefix(h["command"].(string), "hookbell hook ") {
			t.Errorf("stale args/command after switch: %v", h)
		}
	}
	// A path change within exec form also replaces.
	other := absHookbell(t, "other")
	again, _, _ := Merge(exec1, other)
	for _, h := range handlersOf(t, again) {
		if h["command"] != other {
			t.Errorf("stale binary: %v", h)
		}
	}
	if len(handlersOf(t, again)) != len(Entries(other)) {
		t.Error("path change duplicated handlers")
	}
}

func TestUninstallRemovesBothFormsAndOldQuoted(t *testing.T) {
	bin := absHookbell(t, "my bin")
	old := `{"keep":true,"hooks":{"Stop":[{"hooks":[
	  {"type":"command","command":"\"C:\\Program Files\\hookbell\\hookbell.exe\" hook finished","async":true,"timeout":10},
	  {"type":"command","command":"/x/other hook finished"}]}]}}`
	out, changed, err := Unmerge([]byte(old))
	if err != nil || !changed || strings.Contains(string(out), "hookbell") || !strings.Contains(string(out), "/x/other") {
		t.Fatalf("old quoted form not removed: %v\n%s", err, out)
	}
	exec1, _, _ := Merge([]byte(`{"keep":true}`), bin)
	out, changed, err = Unmerge(exec1)
	if err != nil || !changed || strings.TrimSpace(string(out)) != "{\n  \"keep\": true\n}" {
		t.Fatalf("exec form not removed: %v\n%s", err, out)
	}
	// Foreign exec-form handlers are untouched.
	foreign := `{"hooks":{"Stop":[{"hooks":[
	  {"type":"command","command":"/x/hookbell","args":["hook","finished","extra"]},
	  {"type":"command","command":"/x/hookbell","args":["hook","bogus"]},
	  {"type":"command","command":"/x/notify","args":["hook","finished"]},
	  {"type":"command","command":"hookbell hook finished","args":["x"]}]}]}}`
	if _, changed, _ := Unmerge([]byte(foreign)); changed {
		t.Error("foreign handlers were removed")
	}
	if st := Inspect([]byte(foreign)); len(st.InstalledEntries) != 0 {
		t.Errorf("foreign recognised: %+v", st)
	}
}

func TestExecFormRoundTripLossless(t *testing.T) {
	bin := absHookbell(t, "my bin")
	for name, doc := range fixtures {
		out, _, err := Merge([]byte(doc), bin)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		back, _, err := Unmerge(out)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(back) != string(canonicalAfterUnmerge(t, doc)) {
			t.Errorf("%s: round trip differs:\n%s", name, back)
		}
	}
}

func canonicalAfterUnmerge(t *testing.T, doc string) []byte {
	t.Helper()
	// The shell-form round trip is the established lossless reference.
	out, _, _ := Merge([]byte(doc), "hookbell")
	back, _, _ := Unmerge(out)
	return back
}

func handlerFor(t *testing.T, doc []byte, event, kind string) map[string]any {
	t.Helper()
	var f struct {
		Hooks map[string][]struct {
			Matcher string           `json:"matcher"`
			Hooks   []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(doc, &f); err != nil {
		t.Fatal(err)
	}
	for _, g := range f.Hooks[event] {
		for _, h := range g.Hooks {
			if strings.HasSuffix(h["command"].(string), " hook "+kind) {
				if g.Matcher != "*" {
					t.Errorf("%s matcher = %q", event, g.Matcher)
				}
				return h
			}
		}
	}
	t.Fatalf("no %s handler under %s", kind, event)
	return nil
}

func TestReplyHooksWiring(t *testing.T) {
	out, _, err := Merge([]byte("{}"), "hookbell")
	if err != nil {
		t.Fatal(err)
	}
	resp := handlerFor(t, out, "PermissionRequest", "respond")
	if resp["command"] != "hookbell hook respond" || resp["async"] != false || resp["timeout"] != float64(3600) {
		t.Errorf("respond handler: %v", resp)
	}
	done := handlerFor(t, out, "PostToolUse", "tool-done")
	if done["command"] != "hookbell hook tool-done" || done["async"] != true || done["timeout"] != float64(10) {
		t.Errorf("tool-done handler: %v", done)
	}
	fail := handlerFor(t, out, "PostToolUseFailure", "tool-done")
	if fail["command"] != "hookbell hook tool-done" || fail["async"] != true || fail["timeout"] != float64(10) {
		t.Errorf("tool-done failure handler: %v", fail)
	}
	st := Inspect(out)
	found := map[string]Handler{}
	for _, h := range st.Handlers {
		found[h.Entry.Kind] = h
	}
	if h := found["respond"]; h.Async || h.Timeout != 3600 || h.Entry.Event != "PermissionRequest" || h.Entry.Matcher != "*" {
		t.Errorf("inspect respond: %+v", h)
	}
	if h := found["tool-done"]; !h.Async || h.Timeout != 10 {
		t.Errorf("inspect tool-done: %+v", h)
	}
}

func TestStaleReplyHooksRepaired(t *testing.T) {
	// A respond hook someone made async with a short timeout, plus user extras.
	doc := `{"hooks":{"PermissionRequest":[{"matcher":"*","hooks":[{"type":"command","command":"hookbell hook respond","async":true,"timeout":10,"statusMessage":"mine"},{"type":"command","command":"my-guard.sh"}]}]}}`
	out, changed, err := Merge([]byte(doc), "hookbell")
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	resp := handlerFor(t, out, "PermissionRequest", "respond")
	if resp["async"] != false || resp["timeout"] != float64(3600) || resp["statusMessage"] != "mine" {
		t.Errorf("not repaired: %v", resp)
	}
	if !strings.Contains(string(out), "my-guard.sh") {
		t.Error("user hook lost")
	}
	if n := strings.Count(string(out), "hookbell hook respond"); n != 1 {
		t.Errorf("respond handlers = %d", n)
	}
	// A respond hook under another matcher is stale and pruned.
	doc = `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"hookbell hook respond","timeout":3600}]}]}}`
	out, _, err = Merge([]byte(doc), "hookbell")
	if err != nil || strings.Count(string(out), "hookbell hook respond") != 1 || strings.Contains(string(out), `"Bash"`) {
		t.Errorf("stale matcher kept (err %v):\n%s", err, out)
	}
}

func TestUninstallRemovesReplyHooks(t *testing.T) {
	user := `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"guard.sh"}]}],"PostToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"lint.sh"}]}]}}`
	merged, _, err := Merge([]byte(user), "hookbell")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), "hookbell hook respond") || !strings.Contains(string(merged), "hookbell hook tool-done") {
		t.Fatal("reply hooks not merged")
	}
	un, changed, err := Unmerge(merged)
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	if strings.Contains(string(un), "hookbell") || !strings.Contains(string(un), "guard.sh") || !strings.Contains(string(un), "lint.sh") {
		t.Errorf("uninstall result:\n%s", un)
	}
	if strings.Contains(string(un), "PostToolUseFailure") {
		t.Error("PostToolUseFailure group left behind")
	}
	if mustNormalize(t, user) != string(un) {
		t.Errorf("round trip changed user hooks:\n%s", un)
	}
}

func TestExecFormReplyHooks(t *testing.T) {
	bin := absHookbell(t, "with space")
	out, _, err := Merge([]byte("{}"), bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		event, kind string
		async       bool
		timeout     float64
	}{{"PermissionRequest", "respond", false, 3600}, {"PostToolUse", "tool-done", true, 10}, {"PostToolUseFailure", "tool-done", true, 10}} {
		var f struct {
			Hooks map[string][]struct {
				Hooks []map[string]any `json:"hooks"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(out, &f); err != nil {
			t.Fatal(err)
		}
		h := f.Hooks[c.event][0].Hooks[0]
		args, _ := h["args"].([]any)
		if h["command"] != bin || len(args) != 2 || args[1] != c.kind || h["async"] != c.async || h["timeout"] != c.timeout {
			t.Errorf("%s: %v", c.event, h)
		}
	}
	if _, changed, _ := Merge(out, bin); changed {
		t.Error("exec form reply hooks not idempotent")
	}
}
