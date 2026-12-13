package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type copilotFile struct {
	Version int                         `json:"version"`
	Hooks   map[string][]map[string]any `json:"hooks"`
}

func parseCopilot(t *testing.T, b []byte) copilotFile {
	t.Helper()
	var f copilotFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("parse: %v\n%s", err, b)
	}
	return f
}

func renderCopilot(t *testing.T, bin string) []byte {
	t.Helper()
	b, err := RenderCopilot(bin)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRenderCopilotDefault(t *testing.T) {
	want, err := os.ReadFile("../../com.github.copilot/hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may convert the file to CRLF line endings.
	want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
	if got := renderCopilot(t, DefaultBinary); !bytes.Equal(got, want) {
		t.Fatalf("plugin hooks.json differs from RenderCopilot(%q)\n got: %s\nwant: %s", DefaultBinary, got, want)
	}
}

func TestRenderCopilotExec(t *testing.T) {
	f := parseCopilot(t, renderCopilot(t, "/opt/bin/hookbell"))
	n := 0
	for ev, hs := range f.Hooks {
		for _, h := range hs {
			n++
			if h["exec"] != "/opt/bin/hookbell" {
				t.Errorf("%s: exec = %v", ev, h["exec"])
			}
			if _, ok := h["command"]; ok {
				t.Errorf("%s: unexpected command key", ev)
			}
			args, _ := h["args"].([]any)
			if len(args) != 4 || args[0] != "hook" || args[1] != "--host" || args[2] != "copilot" || args[3] == "" {
				t.Errorf("%s: args = %v", ev, h["args"])
			}
		}
	}
	if n != len(CopilotEntries()) {
		t.Errorf("handlers = %d, want %d", n, len(CopilotEntries()))
	}
}

func TestRenderCopilotShape(t *testing.T) {
	b := renderCopilot(t, DefaultBinary)
	if !bytes.HasSuffix(b, []byte("}\n")) {
		t.Error("missing trailing newline")
	}
	f := parseCopilot(t, b)
	if f.Version != 1 {
		t.Errorf("version = %d", f.Version)
	}
	if _, ok := f.Hooks["PermissionRequest"]; ok {
		t.Error("PermissionRequest must not be present")
	}
	for ev, hs := range f.Hooks {
		for _, h := range hs {
			if h["timeoutSec"] != float64(10) {
				t.Errorf("%s: timeoutSec = %v", ev, h["timeoutSec"])
			}
			if _, ok := h["async"]; ok {
				t.Errorf("%s: async present", ev)
			}
			switch ev {
			case "PostToolUse", "PostToolUseFailure", "Stop", "UserPromptSubmit", "SessionStart":
				if _, ok := h["matcher"]; ok {
					t.Errorf("%s: unexpected matcher", ev)
				}
			}
		}
	}
	for ev, want := range map[string]string{"PreToolUse": "AskUserQuestion"} {
		if f.Hooks[ev][0]["matcher"] != want {
			t.Errorf("%s matcher = %v", ev, f.Hooks[ev][0]["matcher"])
		}
	}
	var ms []any
	for _, h := range f.Hooks["Notification"] {
		ms = append(ms, h["matcher"])
	}
	if !reflect.DeepEqual(ms, []any{"permission_prompt", "elicitation_dialog"}) {
		t.Errorf("Notification matchers = %v", ms)
	}
	// Event order = first appearance in CopilotEntries.
	var order []string
	for _, e := range CopilotEntries() {
		if !slices.Contains(order, e.Event) {
			order = append(order, e.Event)
		}
	}
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^    "([A-Za-z]+)": \[`).FindAllSubmatch(b, -1) {
		got = append(got, string(m[1]))
	}
	if !reflect.DeepEqual(got, order) {
		t.Errorf("event order = %v, want %v", got, order)
	}
	if !strings.Contains(string(b), `"command": "hookbell hook --host copilot permission"`) {
		t.Errorf("unexpected shell form:\n%s", b)
	}
}

func TestRenderCopilotMatchersCompile(t *testing.T) {
	f := parseCopilot(t, renderCopilot(t, DefaultBinary))
	for ev, hs := range f.Hooks {
		if ev == "PreToolUse" {
			continue
		}
		for _, h := range hs {
			m, ok := h["matcher"].(string)
			if !ok {
				continue
			}
			if _, err := regexp.Compile("^(?:" + m + ")$"); err != nil {
				t.Errorf("%s matcher %q: %v", ev, m, err)
			}
		}
	}
}

func TestCopilotPath(t *testing.T) {
	x := t.TempDir()
	t.Setenv("COPILOT_HOME", x)
	got, err := CopilotPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(x, "hooks", "hookbell.json"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	got, err = CopilotPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".copilot", "hooks", "hookbell.json"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestInstallCopilotFresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "hooks", "hookbell.json")
	var out bytes.Buffer
	if err := InstallCopilot(path, DefaultBinary, false, &out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, renderCopilot(t, DefaultBinary)) {
		t.Error("content differs from render")
	}
	if runtime.GOOS != "windows" { // Windows has no Unix permission bits
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("file mode = %v", st.Mode().Perm())
		}
		if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
			t.Errorf("dir mode = %v", st.Mode().Perm())
		}
	}
}

func TestInstallCopilotIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks", "hookbell.json")
	if err := InstallCopilot(path, DefaultBinary, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	var out bytes.Buffer
	if err := InstallCopilot(path, DefaultBinary, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already up to date") {
		t.Errorf("output = %q", out.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Error("file changed")
	}
}

const foreignCopilot = `{"version":1,"hooks":{"Stop":[{"type":"command","bash":"echo hi","timeoutSec":30}]}}`

func TestInstallCopilotRefusesForeign(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hookbell.json")
	if err := os.WriteFile(path, []byte(foreignCopilot), 0o600); err != nil {
		t.Fatal(err)
	}
	err := InstallCopilot(path, DefaultBinary, false, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not a hookbell hook file; not overwriting") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != foreignCopilot {
		t.Error("file was modified")
	}
}

func TestInstallCopilotDryRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks", "hookbell.json")
	var out bytes.Buffer
	if err := InstallCopilot(path, DefaultBinary, true, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file exists after dry run: %v", err)
	}
	if !strings.Contains(out.String(), `"version": 1`) {
		t.Errorf("output lacks rendered file:\n%s", out.String())
	}
}

func TestInspectCopilot(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	check := func(name string, path string, want CopilotStatus) {
		t.Helper()
		got, err := InspectCopilot(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	check("missing", filepath.Join(dir, "nope.json"), CopilotMissing)
	check("current", write("cur.json", renderCopilot(t, DefaultBinary)), CopilotCurrent)
	check("exec", write("exec.json", renderCopilot(t, "/usr/local/bin/hookbell")), CopilotCurrent)
	check("exec dir shell", write("win.json", bytes.ReplaceAll(renderCopilot(t, DefaultBinary),
		[]byte(`"hookbell hook`), []byte(`"/opt/hookbell hook`))), CopilotCurrent)
	stale := bytes.Replace(renderCopilot(t, DefaultBinary), []byte(`"timeoutSec": 10`), []byte(`"timeoutSec": 30`), 1)
	check("stale", write("stale.json", stale), CopilotStale)
	// Missing one handler is stale too.
	f := parseCopilot(t, renderCopilot(t, DefaultBinary))
	delete(f.Hooks, "Stop")
	b, _ := json.Marshal(f)
	check("fewer", write("fewer.json", b), CopilotStale)
	check("foreign", write("foreign.json", []byte(foreignCopilot)), CopilotForeign)
	check("garbage", write("garbage.json", []byte("not json")), CopilotForeign)
	// A foreign handler next to hookbell ones is still foreign.
	mixed := bytes.Replace(renderCopilot(t, DefaultBinary), []byte(`"Stop": [`),
		[]byte(`"Stop": [{"type":"command","bash":"echo hi","timeoutSec":10},`), 1)
	check("empty", write("empty.json", []byte(`{}`)), CopilotForeign)
	check("null", write("null.json", []byte(`null`)), CopilotForeign)
	check("nohandlers", write("nohandlers.json", []byte(`{"version":1,"hooks":{}}`)), CopilotForeign)
	check("evil kind", write("evil.json", bytes.ReplaceAll(renderCopilot(t, DefaultBinary),
		[]byte("copilot permission"), []byte("copilot x;evil"))), CopilotForeign)
	check("version 2", write("v2.json", bytes.Replace(renderCopilot(t, DefaultBinary),
		[]byte(`"version": 1`), []byte(`"version": 2`), 1)), CopilotForeign)
	check("extra key", write("extra.json", bytes.Replace(renderCopilot(t, DefaultBinary),
		[]byte(`"version": 1,`), []byte(`"version": 1, "x": 1,`), 1)), CopilotForeign)
	check("mixed", write("mixed.json", mixed), CopilotForeign)
}

func TestUninstallCopilot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hookbell.json")

	var out bytes.Buffer
	if err := UninstallCopilot(path, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("output = %q", out.String())
	}

	if err := os.WriteFile(path, renderCopilot(t, DefaultBinary), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallCopilot(path, true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("dry run removed the file")
	}
	if err := UninstallCopilot(path, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file still exists: %v", err)
	}

	if err := os.WriteFile(path, []byte(foreignCopilot), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallCopilot(path, false, &bytes.Buffer{}); err == nil {
		t.Error("expected error for foreign file")
	}
	if b, _ := os.ReadFile(path); string(b) != foreignCopilot {
		t.Error("foreign file modified")
	}
}

func TestCopilotPluginInstalled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	if CopilotPluginInstalled() {
		t.Error("true without installed-plugins dir")
	}
	p := filepath.Join(home, "installed-plugins", "m", "hookbell")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(p, "plugin.json")
	if err := os.WriteFile(manifest, []byte(`{"name":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if CopilotPluginInstalled() {
		t.Error("true for another plugin name")
	}
	if err := os.WriteFile(manifest, []byte(`{"name":"hookbell"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !CopilotPluginInstalled() {
		t.Error("false for installed hookbell plugin")
	}
}

func TestCopilotPluginManifest(t *testing.T) {
	read := func(p string) map[string]any {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := read("../../plugin.json")
	if m["$schema"] != "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json" {
		t.Errorf("$schema = %v", m["$schema"])
	}
	if m["name"] != "hookbell" {
		t.Errorf("name = %v", m["name"])
	}
	if claude := read("../../.claude-plugin/plugin.json"); m["version"] != claude["version"] {
		t.Errorf("version %v != claude plugin version %v", m["version"], claude["version"])
	}
	allowed := map[string]bool{"$schema": true, "name": true, "version": true, "description": true, "author": true,
		"homepage": true, "repository": true, "license": true, "keywords": true}
	for k := range m {
		if !allowed[k] {
			t.Errorf("unexpected key %q", k)
		}
	}
}

func TestCopilotEmptyFilesAreForeign(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"hooks":{}}`, `{"version":1,"hooks":{}}`} {
		path := filepath.Join(t.TempDir(), "hookbell.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := InstallCopilot(path, DefaultBinary, false, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: install did not refuse", body)
		}
		if err := UninstallCopilot(path, false, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: uninstall did not refuse", body)
		}
		if b, _ := os.ReadFile(path); string(b) != body {
			t.Errorf("%s: file changed", body)
		}
	}
}

func TestInstallCopilotOverStale(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hookbell.json")
	stale := bytes.Replace(renderCopilot(t, DefaultBinary), []byte(`"timeoutSec": 10`), []byte(`"timeoutSec": 30`), 1)
	if err := os.WriteFile(path, stale, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	// dry run leaves it unchanged
	if err := InstallCopilot(path, DefaultBinary, true, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, stale) {
		t.Error("dry run changed the file")
	}
	if err := InstallCopilot(path, DefaultBinary, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, renderCopilot(t, DefaultBinary)) {
		t.Error("not overwritten")
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("leftover files: %v", ents)
	}
}

func TestUninstallCopilotOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hookbell.json")
	if err := os.WriteFile(path, renderCopilot(t, DefaultBinary), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := UninstallCopilot(path, false, &out); err != nil {
		t.Fatal(err)
	}
	if want := "hookbell: removing " + path + "\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

func TestCopilotPluginInstalledTooDeep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	p := filepath.Join(home, "installed-plugins", "a", "b", "c", "d", "e")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "plugin.json"), []byte(`{"name":"hookbell"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if CopilotPluginInstalled() {
		t.Error("true for plugin nested deeper than 4 levels")
	}
}

func TestCopilotHomeRelativeRejected(t *testing.T) {
	t.Setenv("COPILOT_HOME", "rel/copilot")
	_, err := CopilotHome()
	if err == nil || !strings.Contains(err.Error(), "COPILOT_HOME") {
		t.Fatalf("err = %v", err)
	}
	if _, err := CopilotPath(); err == nil {
		t.Error("CopilotPath: want error")
	}
}

func TestCopilotSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	rendered := renderCopilot(t, DefaultBinary)
	if err := os.WriteFile(target, rendered, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hookbell.json")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink: %v", err)
	}
	for name, fn := range map[string]func() error{
		"install":   func() error { return InstallCopilot(path, "/other/hookbell", false, &bytes.Buffer{}) },
		"uninstall": func() error { return UninstallCopilot(path, false, &bytes.Buffer{}) },
	} {
		err := fn()
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("%s: err = %v", name, err)
		}
		fi, lerr := os.Lstat(path)
		if lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: symlink replaced or removed: %v", name, lerr)
		}
		if b, _ := os.ReadFile(target); !bytes.Equal(b, rendered) {
			t.Errorf("%s: target modified", name)
		}
	}
}
