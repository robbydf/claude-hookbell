// Package install wires hookbell into Claude Code's settings.json hooks,
// preserving every unrelated key, its order and its value.
package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/fsutil"
)

// Entry is one hook wiring: Claude Code event, matcher ("" = none) and the
// hookbell kind passed as `hookbell hook <kind>`.
type Entry struct {
	Event   string
	Matcher string
	Kind    string
}

// DefaultBinary is used when no --binary override is given.
const DefaultBinary = "hookbell"

// Entries returns the canonical hook table for the given binary. The binary
// only affects Command(); the table itself is binary independent.
func Entries(binary string) []Entry {
	_ = binary
	return []Entry{
		{"Notification", "permission_prompt", "permission"},
		{"Notification", "idle_prompt", "idle"},
		{"Notification", "elicitation_dialog", "question"},
		{"PreToolUse", "AskUserQuestion", "question"},
		{"PreToolUse", "ExitPlanMode", "plan"},
		{"Stop", "", "finished"},
		{"UserPromptSubmit", "", "turn-start"},
		{"SessionStart", "", "session-start"},
		{"PermissionRequest", "*", KindRespond},
		{"PostToolUse", "*", KindToolDone},
		{"PostToolUseFailure", "*", KindToolDone},
	}
}

// Hook kinds of the two-way reply hooks.
const (
	KindRespond  = "respond"   // PermissionRequest: waits for a phone answer; not async
	KindToolDone = "tool-done" // PostToolUse and PostToolUseFailure: tells a waiting respond hook the terminal answered
)

// RespondTimeout is the timeout (seconds) of the PermissionRequest hook. The
// hook may legitimately wait up to replies.timeout (at most 55 minutes).
const RespondTimeout = 3600

// Spec returns the async flag and timeout in seconds hookbell installs for kind.
func Spec(kind string) (async bool, timeout int) {
	if kind == KindRespond {
		return false, RespondTimeout
	}
	return true, 10
}

// execForm reports whether binary is written as an exec-form handler (command
// plus args, no shell parsing). Only the default bare name stays a shell
// command line, which works in every shell.
func execForm(binary string) bool {
	return binary != "" && binary != DefaultBinary
}

// Command renders the shell-form command line `hookbell hook <kind>`. It is
// only used for the default binary name; a custom binary is written as an
// exec-form handler (see handlerMembers), so no quoting is ever needed.
func Command(kind string) string {
	return DefaultBinary + " hook " + kind
}

// handlerMembers returns the canonical handler keys for binary and kind.
func handlerMembers(binary, kind string) []member {
	ms := []member{{"type", "command"}}
	if execForm(binary) {
		ms = append(ms, member{"command", binary}, member{"args", []any{"hook", kind}})
	} else {
		ms = append(ms, member{"command", Command(kind)})
	}
	async, timeout := Spec(kind)
	return append(ms, member{"async", async}, member{"timeout", json.Number(strconv.Itoa(timeout))})
}

func handlerObject(binary, kind string) *object {
	return &object{members: handlerMembers(binary, kind)}
}

func groupObject(binary string, e Entry) *object {
	g := &object{}
	if e.Matcher != "" {
		g.members = append(g.members, member{"matcher", e.Matcher})
	}
	g.members = append(g.members, member{"hooks", []any{handlerObject(binary, e.Kind)}})
	return g
}

// splitCommand tokenizes a command line honouring double and single quotes
// (backslashes are literal so Windows paths survive).
func splitCommand(s string) []string {
	var toks []string
	var cur strings.Builder
	var quote rune
	has := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			has = true
		case r == ' ' || r == '\t':
			if has || cur.Len() > 0 {
				toks = append(toks, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has || cur.Len() > 0 {
		toks = append(toks, cur.String())
	}
	return toks
}

// knownKind reports whether kind is one of the hook kinds hookbell installs.
func knownKind(kind string) bool {
	for _, e := range Entries(DefaultBinary) {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

// isHookbellName reports whether the basename of path is hookbell or
// hookbell.exe (case-insensitive, either separator).
func isHookbellName(path string) bool {
	p := strings.ReplaceAll(path, `\`, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(p), ".exe") == "hookbell"
}

// hookbellParse recognises a shell-form command that is exactly
// `<path>/hookbell hook <kind>`: three tokens, an executable whose basename is
// hookbell (or hookbell.exe, case-insensitive), a known kind and no shell
// operators. Older installs wrapped the path in quotes, which splitCommand
// still understands. Anything else (compound commands, extra arguments,
// hand-written variants) is not hookbell's and is left untouched.
func hookbellParse(command string) (binary, kind string, ok bool) {
	t := splitCommand(command)
	if len(t) != 3 || t[1] != "hook" || !knownKind(t[2]) || !isHookbellName(t[0]) {
		return "", "", false
	}
	return t[0], t[2], true
}

func handlerKind(h any) (string, bool) {
	_, k, ok := handlerParse(h)
	return k, ok
}

// handlerParse recognises a hookbell handler in either form: exec form
// (command basename hookbell[.exe] and args exactly ["hook", <kind>]) or the
// shell form (see hookbellParse). It returns the executable.
func handlerParse(h any) (binary, kind string, ok bool) {
	o, isObj := h.(*object)
	if !isObj {
		return "", "", false
	}
	c, _ := o.get("command")
	cs, isStr := c.(string)
	if !isStr {
		return "", "", false
	}
	a, hasArgs := o.get("args")
	if !hasArgs {
		return hookbellParse(cs)
	}
	args, isArr := a.([]any)
	if !isArr || len(args) != 2 || !isHookbellName(cs) {
		return "", "", false
	}
	if args[0] != "hook" {
		return "", "", false
	}
	k, isStr := args[1].(string)
	if !isStr || !knownKind(k) {
		return "", "", false
	}
	return cs, k, true
}

func handlerInfo(e Entry, h any) Handler {
	hi := Handler{Entry: e}
	if o, ok := h.(*object); ok {
		if v, ok := o.get("async"); ok {
			hi.Async = v == true
		}
		if v, ok := o.get("timeout"); ok {
			if n, ok := v.(json.Number); ok {
				hi.Timeout, _ = n.Float64()
			}
		}
	}
	return hi
}

func groupMatcher(g *object) string {
	m, _ := g.get("matcher")
	s, _ := m.(string)
	return s
}

func groupHandlers(g *object) []any {
	h, _ := g.get("hooks")
	a, _ := h.([]any)
	return a
}

// handlerEquivalent reports whether h carries the desired canonical keys
// (extra user keys are ignored).
func handlerEquivalent(h any, binary, kind string) bool {
	o, ok := h.(*object)
	if !ok {
		return false
	}
	if _, hasArgs := o.get("args"); hasArgs && !execForm(binary) {
		return false
	}
	for _, m := range handlerMembers(binary, kind) {
		v, ok := o.get(m.Key)
		if !ok {
			return false
		}
		switch w := m.Val.(type) {
		case []any:
			a, ok := v.([]any)
			if !ok || !slices.Equal(a, w) {
				return false
			}
		case json.Number:
			n, ok := v.(json.Number)
			if !ok {
				return false
			}
			a, e1 := n.Float64()
			b, e2 := w.Float64()
			if e1 != nil || e2 != nil || a != b {
				return false
			}
		default:
			if v != m.Val {
				return false
			}
		}
	}
	return true
}

// Merge adds any missing hookbell hook entries to doc. It never modifies user
// groups: each missing entry is appended as a new matcher group. An existing
// hookbell handler for the same event+matcher+kind is skipped when identical
// and replaced in place when stale (different binary or fields).
func Merge(doc []byte, binary string) (out []byte, changed bool, err error) {
	root, err := parseDoc(doc)
	if err != nil {
		return nil, false, err
	}
	var hooks *object
	if v, ok := root.get("hooks"); ok {
		hooks, ok = v.(*object)
		if !ok {
			return nil, false, errors.New(`"hooks" in settings is not an object`)
		}
	} else {
		hooks = &object{}
	}
	hooksAttached := hooks != nil && root.index("hooks") >= 0
	changed = pruneStale(hooks, binary)

	for _, e := range Entries(binary) {
		var arr []any
		if v, ok := hooks.get(e.Event); ok {
			a, ok := v.([]any)
			if !ok {
				return nil, false, fmt.Errorf(`hooks.%s in settings is not an array`, e.Event)
			}
			arr = a
		}
		found := false
		for _, g := range arr {
			go_, ok := g.(*object)
			if !ok || groupMatcher(go_) != e.Matcher {
				continue
			}
			hs := groupHandlers(go_)
			for i, h := range hs {
				k, ok := handlerKind(h)
				if !ok || k != e.Kind {
					continue
				}
				found = true
				if !handlerEquivalent(h, binary, e.Kind) {
					// Refresh the canonical keys in place so extra
					// user keys on the handler survive.
					if o, ok := h.(*object); ok {
						for _, m := range handlerMembers(binary, e.Kind) {
							o.set(m.Key, m.Val)
						}
						if !execForm(binary) {
							o.del("args")
						}
					} else {
						hs[i] = handlerObject(binary, e.Kind)
					}
					changed = true
				}
				break
			}
			if found {
				break
			}
		}
		if found {
			continue
		}
		arr = append(arr, groupObject(binary, e))
		hooks.set(e.Event, arr)
		changed = true
	}
	if !changed {
		return doc, false, nil
	}
	if !hooksAttached {
		root.set("hooks", hooks)
	}
	return encodeDoc(root), true, nil
}

// pruneStale removes hookbell handlers that are not part of the canonical
// table (for example from an older version with a different matcher) and
// duplicates of a canonical entry, so Merge never leaves two hookbell
// handlers firing for one event. Other handlers are never touched.
func pruneStale(hooks *object, binary string) bool {
	canon := map[Entry]bool{}
	for _, e := range Entries(binary) {
		canon[e] = true
	}
	seen := map[Entry]bool{}
	changed := false
	var emptyEvents []string
	for i := range hooks.members {
		arr, ok := hooks.members[i].Val.([]any)
		if !ok {
			continue
		}
		event := hooks.members[i].Key
		newArr := make([]any, 0, len(arr))
		for _, g := range arr {
			go_, ok := g.(*object)
			if !ok {
				newArr = append(newArr, g)
				continue
			}
			hs := groupHandlers(go_)
			kept := make([]any, 0, len(hs))
			removed := false
			for _, h := range hs {
				k, is := handlerKind(h)
				if !is {
					kept = append(kept, h)
					continue
				}
				e := Entry{event, groupMatcher(go_), k}
				if canon[e] && !seen[e] {
					seen[e] = true
					kept = append(kept, h)
					continue
				}
				removed = true
			}
			if !removed {
				newArr = append(newArr, g)
				continue
			}
			changed = true
			if len(kept) > 0 {
				go_.set("hooks", kept)
				newArr = append(newArr, go_)
			}
		}
		switch {
		case len(arr) == len(newArr) && !changed:
		case len(newArr) == 0 && len(arr) > 0:
			emptyEvents = append(emptyEvents, event)
		default:
			hooks.members[i].Val = newArr
		}
	}
	for _, k := range emptyEvents {
		hooks.del(k)
	}
	return changed
}

// Unmerge removes every hookbell handler: one whose command is exactly
// `<path>/hookbell hook <kind>` or the exec form (see handlerParse); compound
// or hand-written commands are left untouched. A matcher group whose hooks
// array becomes empty is dropped,
// then an event whose array becomes empty, then "hooks" itself if it becomes
// empty (we cannot know whether we created it, so an emptied "hooks" is always
// removed). Nothing is touched when no hookbell handler is found.
func Unmerge(doc []byte) (out []byte, changed bool, err error) {
	root, err := parseDoc(doc)
	if err != nil {
		return nil, false, err
	}
	v, ok := root.get("hooks")
	if !ok {
		return doc, false, nil
	}
	hooks, ok := v.(*object)
	if !ok {
		return doc, false, nil
	}
	var emptyEvents []string
	for i := range hooks.members {
		arr, ok := hooks.members[i].Val.([]any)
		if !ok {
			continue
		}
		removedHere := false
		newArr := make([]any, 0, len(arr))
		for _, g := range arr {
			go_, ok := g.(*object)
			if !ok {
				newArr = append(newArr, g)
				continue
			}
			hs := groupHandlers(go_)
			kept := make([]any, 0, len(hs))
			removed := false
			for _, h := range hs {
				if _, is := handlerKind(h); is {
					removed = true
					continue
				}
				kept = append(kept, h)
			}
			if !removed {
				newArr = append(newArr, g)
				continue
			}
			removedHere = true
			if len(kept) == 0 {
				continue
			}
			go_.set("hooks", kept)
			newArr = append(newArr, go_)
		}
		if !removedHere {
			continue
		}
		changed = true
		if len(newArr) == 0 {
			emptyEvents = append(emptyEvents, hooks.members[i].Key)
		} else {
			hooks.members[i].Val = newArr
		}
	}
	if !changed {
		return doc, false, nil
	}
	for _, k := range emptyEvents {
		hooks.del(k)
	}
	if len(hooks.members) == 0 {
		root.del("hooks")
	}
	return encodeDoc(root), true, nil
}

// Status is the result of inspecting a settings document.
type Status struct {
	InstalledEntries []Entry   // hookbell entries found
	Handlers         []Handler // the same entries with their async flag and timeout
	Missing          []Entry   // canonical entries not found (binary ignored)
	Binaries         []string  // distinct executables used by installed entries
	PluginEnabled    bool      // enabledPlugins has "hookbell@..." == true
	DisableAllHooks  bool
}

// Handler is an installed hookbell handler as written in settings.
type Handler struct {
	Entry   Entry
	Async   bool
	Timeout float64 // seconds; 0 when absent
}

// Inspect reports how hookbell is wired in doc.
func Inspect(doc []byte) Status {
	var st Status
	root, err := parseDoc(doc)
	if err != nil {
		st.Missing = Entries(DefaultBinary)
		return st
	}
	if v, ok := root.get("hooks"); ok {
		if hooks, ok := v.(*object); ok {
			for _, m := range hooks.members {
				arr, _ := m.Val.([]any)
				for _, g := range arr {
					go_, ok := g.(*object)
					if !ok {
						continue
					}
					for _, h := range groupHandlers(go_) {
						if b, k, ok := handlerParse(h); ok {
							if !slices.Contains(st.Binaries, b) {
								st.Binaries = append(st.Binaries, b)
							}
							e := Entry{m.Key, groupMatcher(go_), k}
							st.InstalledEntries = append(st.InstalledEntries, e)
							st.Handlers = append(st.Handlers, handlerInfo(e, h))
						}
					}
				}
			}
		}
	}
	for _, want := range Entries(DefaultBinary) {
		found := false
		for _, have := range st.InstalledEntries {
			if have == want {
				found = true
				break
			}
		}
		if !found {
			st.Missing = append(st.Missing, want)
		}
	}
	if v, ok := root.get("enabledPlugins"); ok {
		if ep, ok := v.(*object); ok {
			for _, m := range ep.members {
				if strings.HasPrefix(m.Key, "hookbell@") && m.Val == true {
					st.PluginEnabled = true
				}
			}
		}
	}
	if v, ok := root.get("disableAllHooks"); ok && v == true {
		st.DisableAllHooks = true
	}
	return st
}

// ManagedSettingsPaths lists the managed-settings.json locations for this OS.
func ManagedSettingsPaths() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{"/Library/Application Support/ClaudeCode/managed-settings.json"}
	case "windows":
		return []string{`C:\Program Files\ClaudeCode\managed-settings.json`}
	default:
		return []string{"/etc/claude-code/managed-settings.json"}
	}
}

// InspectManaged reads the two managed-settings flags relevant to hooks.
func InspectManaged(doc []byte) (allowManagedHooksOnly, disableAllHooks bool) {
	root, err := parseDoc(doc)
	if err != nil {
		return false, false
	}
	if v, ok := root.get("allowManagedHooksOnly"); ok && v == true {
		allowManagedHooksOnly = true
	}
	if v, ok := root.get("disableAllHooks"); ok && v == true {
		disableAllHooks = true
	}
	return
}

// SettingsPath returns the user settings.json path, honouring CLAUDE_CONFIG_DIR.
func SettingsPath() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(fsutil.ExpandCwd(d), "settings.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// CheckBinaryName requires the binary's basename to be hookbell or
// hookbell.exe (case-insensitive); otherwise installed hooks would not be
// recognised by later installs or uninstall.
func CheckBinaryName(binary string) error {
	if !isHookbellName(binary) {
		return errors.New("the binary must be named hookbell (rename it or copy it to a file named hookbell)")
	}
	return nil
}

// Install merges hookbell hooks into the settings file at path.
func Install(path, binary string, dryRun bool, w io.Writer) error {
	if err := CheckBinaryName(binary); err != nil {
		return err
	}
	return apply(path, dryRun, w, true, func(doc []byte) ([]byte, bool, error) {
		return Merge(doc, binary)
	})
}

// Uninstall removes hookbell hooks from the settings file at path.
func Uninstall(path string, dryRun bool, w io.Writer) error {
	return apply(path, dryRun, w, false, Unmerge)
}

func apply(path string, dryRun bool, w io.Writer, install bool, fn func([]byte) ([]byte, bool, error)) error {
	if w == nil {
		w = io.Discard
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	orig, err := os.ReadFile(path)
	existed := true
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read %s: %w", path, err)
		}
		existed = false
		orig = nil
	}
	out, changed, err := fn(orig)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !changed {
		if install {
			_, _ = fmt.Fprintf(w, "hookbell hooks already installed in %s; nothing to do\n", path)
		} else {
			_, _ = fmt.Fprintf(w, "no hookbell hooks found in %s; nothing to do\n", path)
		}
		return nil
	}
	if dryRun {
		_, _ = fmt.Fprintf(w, "dry run: would modify %s\n%s", path, Diff(orig, out))
		return nil
	}
	if existed {
		backup, err := writeBackup(path, orig)
		if err != nil {
			return fmt.Errorf("write backup: %w", err)
		}
		_, _ = fmt.Fprintf(w, "backup: %s\n", backup)
	}
	if err := writeAtomic(path, out, existed); err != nil {
		return err
	}
	if install {
		_, _ = fmt.Fprintf(w, "installed hookbell hooks into %s\n", path)
	} else {
		_, _ = fmt.Fprintf(w, "removed hookbell hooks from %s\n", path)
	}
	return nil
}

// writeBackup saves orig next to path as <path>.hookbell-backup-YYYYMMDD-HHMMSS,
// adding -1, -2, ... when that name exists, so a backup is never overwritten.
func writeBackup(path string, orig []byte) (string, error) {
	base := path + ".hookbell-backup-" + time.Now().Format("20060102-150405")
	for i := 0; i < 1000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(orig)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(name)
			return "", werr
		}
		return name, nil
	}
	return "", errors.New("too many backups with the same timestamp")
}

func writeAtomic(path string, data []byte, existed bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if existed {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
	}
	tmp, err := os.CreateTemp(dir, ".settings.json.hookbell-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		cleanup()
		return err
	}
	if err := fsutil.RenameLong(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
