package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// copilotTimeout is the timeoutSec of every Copilot handler.
const copilotTimeout = 10

// copilotHookArgs is the fixed argument prefix of every Copilot hook command.
const copilotHookArgs = "hook --host copilot "

// CopilotEntries returns the hook table hookbell installs for GitHub Copilot.
// There is no idle, plan or PermissionRequest hook (Copilot alerts are
// one-way). The PostToolUse matchers stay empty: Copilot compiles them as
// native regexes, where "*" is invalid.
func CopilotEntries() []Entry {
	return []Entry{
		{"Notification", "permission_prompt", "permission"},
		{"Notification", "elicitation_dialog", "question"},
		{"PreToolUse", "AskUserQuestion", "question"},
		{"Stop", "", "finished"},
		{"UserPromptSubmit", "", "turn-start"},
		{"SessionStart", "", "session-start"},
		{"PostToolUse", "", KindToolDone},
		{"PostToolUseFailure", "", KindToolDone},
	}
}

// CopilotHome returns $COPILOT_HOME, or ~/.copilot when it is unset. A
// relative COPILOT_HOME is an error.
func CopilotHome() (string, error) {
	if h := os.Getenv("COPILOT_HOME"); h != "" {
		if !filepath.IsAbs(h) {
			return "", fmt.Errorf("COPILOT_HOME must be an absolute path, got %q", h)
		}
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".copilot"), nil
}

// CopilotPath returns the hook file hookbell owns: <CopilotHome>/hooks/hookbell.json.
func CopilotPath() (string, error) {
	h, err := CopilotHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "hooks", "hookbell.json"), nil
}

func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSpace(b.Bytes())
}

// RenderCopilot renders the Copilot hook file for binary. The default bare
// name is a shell command; any other binary is an exec-form handler.
func RenderCopilot(binary string) ([]byte, error) {
	var events []string
	for _, e := range CopilotEntries() {
		if !slices.Contains(events, e.Event) {
			events = append(events, e.Event)
		}
	}
	var b bytes.Buffer
	b.WriteString(`{"version":1,"hooks":{`)
	for i, ev := range events {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(jsonString(ev))
		b.WriteString(":[")
		first := true
		for _, e := range CopilotEntries() {
			if e.Event != ev {
				continue
			}
			if !first {
				b.WriteByte(',')
			}
			first = false
			b.WriteString(`{"type":"command",`)
			if execForm(binary) {
				b.WriteString(`"exec":`)
				b.Write(jsonString(binary))
				b.WriteString(`,"args":["hook","--host","copilot",`)
				b.Write(jsonString(e.Kind))
				b.WriteByte(']')
			} else {
				b.WriteString(`"command":`)
				b.Write(jsonString(DefaultBinary + " " + copilotHookArgs + e.Kind))
			}
			fmt.Fprintf(&b, `,"timeoutSec":%d`, copilotTimeout)
			if e.Matcher != "" {
				b.WriteString(`,"matcher":`)
				b.Write(jsonString(e.Matcher))
			}
			b.WriteByte('}')
		}
		b.WriteByte(']')
	}
	b.WriteString("}}")
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// CopilotStatus describes the state of the hookbell-owned Copilot hook file.
type CopilotStatus int

// CopilotStatus values.
const (
	CopilotMissing CopilotStatus = iota
	CopilotCurrent
	CopilotStale
	CopilotForeign
)

func (s CopilotStatus) String() string {
	switch s {
	case CopilotMissing:
		return "missing"
	case CopilotCurrent:
		return "current"
	case CopilotStale:
		return "stale"
	case CopilotForeign:
		return "foreign"
	}
	return "unknown"
}

// isHookbellBinary reports whether p names the hookbell executable.
func isHookbellBinary(p string) bool {
	base := p[strings.LastIndexAny(p, `/\`)+1:]
	return base == "hookbell" || base == "hookbell.exe"
}

// copilotHandlerKey returns "event|matcher|kind|timeout" for a hookbell
// Copilot handler, or ok=false when h is not one.
func copilotHandlerKey(event string, h map[string]any) (key string, ok bool) {
	for k := range h {
		switch k {
		case "type", "command", "exec", "args", "timeoutSec", "matcher":
		default:
			return "", false
		}
	}
	if t, _ := h["type"].(string); t != "command" {
		return "", false
	}
	var kind string
	if cmd, has := h["command"].(string); has {
		if _, bad := h["exec"]; bad {
			return "", false
		}
		if _, bad := h["args"]; bad {
			return "", false
		}
		prog, k, found := strings.Cut(cmd, " "+copilotHookArgs)
		if !found || !isHookbellBinary(prog) {
			return "", false
		}
		kind = k
	} else {
		exe, _ := h["exec"].(string)
		args, _ := h["args"].([]any)
		if !isHookbellBinary(exe) || len(args) != 4 {
			return "", false
		}
		for i, want := range []string{"hook", "--host", "copilot"} {
			if s, _ := args[i].(string); s != want {
				return "", false
			}
		}
		kind, _ = args[3].(string)
	}
	if !slices.ContainsFunc(CopilotEntries(), func(e Entry) bool { return e.Kind == kind }) {
		return "", false
	}
	matcher, _ := h["matcher"].(string)
	timeout, _ := h["timeoutSec"].(float64)
	return fmt.Sprintf("%s|%s|%s|%v", event, matcher, kind, timeout), true
}

// InspectCopilot classifies the hook file at path.
func InspectCopilot(path string) (CopilotStatus, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return CopilotMissing, nil
	}
	if err != nil {
		return CopilotMissing, err
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil || top == nil {
		return CopilotForeign, nil
	}
	for k := range top {
		if k != "version" && k != "hooks" {
			return CopilotForeign, nil
		}
	}
	var ver int
	if json.Unmarshal(top["version"], &ver) != nil || ver != 1 {
		return CopilotForeign, nil
	}
	var f struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if json.Unmarshal(data, &f) != nil {
		return CopilotForeign, nil
	}
	var got []string
	for ev, hs := range f.Hooks {
		for _, h := range hs {
			k, ok := copilotHandlerKey(ev, h)
			if !ok {
				return CopilotForeign, nil
			}
			got = append(got, k)
		}
	}
	if len(got) == 0 {
		return CopilotForeign, nil
	}
	var want []string
	for _, e := range CopilotEntries() {
		want = append(want, fmt.Sprintf("%s|%s|%s|%v", e.Event, e.Matcher, e.Kind, float64(copilotTimeout)))
	}
	slices.Sort(got)
	slices.Sort(want)
	if slices.Equal(got, want) {
		return CopilotCurrent, nil
	}
	return CopilotStale, nil
}

func errForeignCopilot(path string) error {
	return fmt.Errorf("%s exists and is not a hookbell hook file; not overwriting", path)
}

// refuseCopilotSymlink errors when path is a symlink, which writeAtomic and
// os.Remove would replace or delete instead of following.
func refuseCopilotSymlink(path string) error {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; not modifying it", path)
	}
	return nil
}

// InstallCopilot writes the hookbell-owned Copilot hook file at path.
func InstallCopilot(path, binary string, dryRun bool, w io.Writer) error {
	if err := refuseCopilotSymlink(path); err != nil {
		return err
	}
	st, err := InspectCopilot(path)
	if err != nil {
		return err
	}
	if st == CopilotForeign {
		return errForeignCopilot(path)
	}
	data, err := RenderCopilot(binary)
	if err != nil {
		return err
	}
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
		_, _ = fmt.Fprintf(w, "hookbell: %s is already up to date\n", path)
		return nil
	}
	_, _ = fmt.Fprintf(w, "hookbell: writing %s\n", path)
	if dryRun {
		_, _ = w.Write(data)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeAtomic(path, data, st != CopilotMissing)
}

// UninstallCopilot deletes the hookbell-owned Copilot hook file at path.
func UninstallCopilot(path string, dryRun bool, w io.Writer) error {
	if err := refuseCopilotSymlink(path); err != nil {
		return err
	}
	st, err := InspectCopilot(path)
	if err != nil {
		return err
	}
	switch st {
	case CopilotMissing:
		_, _ = fmt.Fprintf(w, "hookbell: nothing to remove at %s\n", path)
		return nil
	case CopilotForeign:
		return errForeignCopilot(path)
	}
	_, _ = fmt.Fprintf(w, "hookbell: removing %s\n", path)
	if dryRun {
		return nil
	}
	return os.Remove(path)
}

// CopilotPluginInstalled reports, best effort, whether a Copilot plugin named
// hookbell sits under <CopilotHome>/installed-plugins/.
func CopilotPluginInstalled() bool {
	home, err := CopilotHome()
	if err != nil {
		return false
	}
	root := filepath.Join(home, "installed-plugins")
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return fs.SkipAll
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		depth := len(strings.Split(rel, string(filepath.Separator)))
		if d.IsDir() {
			if depth > 4 {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() != "plugin.json" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		var m struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(data, &m) == nil && m.Name == "hookbell" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
