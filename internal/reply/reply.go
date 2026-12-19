// Package reply implements two-way replies: a PermissionRequest hook posts a
// message with buttons to Telegram and waits for a tap, racing the terminal's
// own dialog. Pending requests live in the shared state file so that any
// waiting hook process can poll Telegram and answer for all of them.
package reply

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Tool names that get dedicated handling.
const (
	ToolAskUserQuestion = "AskUserQuestion"
	ToolExitPlanMode    = "ExitPlanMode"
)

// Callback choices. Question options are "o0", "o1", ...
const (
	ChoiceAllow = "a" // allow a tool / approve a plan
	ChoiceDeny  = "d" // deny a tool / keep planning

	// ChoiceComplete is the Answer.Choice written when a question flow completes.
	ChoiceComplete = "q"
)

// MaxOptions caps the question options offered as buttons.
const MaxOptions = 20

// Texts of the decisions that Claude sees.
const (
	DenyMessage = "Denied from phone via hookbell."
	PlanMessage = "The user wants to keep planning (sent from phone via hookbell). Stay in plan mode and ask what to change."
)

const idAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// idLen is the length of a request ID.
const idLen = 6

// newID is NewID; tests replace it to force collisions.
var newID = NewID

// ReserveID picks a request ID that is not in use in s and reserves it with
// an already-expired placeholder, so a concurrent process cannot draw the same
// one. Call it inside a state update. The caller overwrites the placeholder
// with the real request, or deletes it.
func ReserveID(s *state.State, now time.Time) string {
	for {
		id := newID()
		if _, taken := s.Pending[id]; taken {
			continue
		}
		s.Pending[id] = state.PendingRequest{ID: id, Created: now, Expires: now, Resolved: state.ResolvedExpired}
		return id
	}
}

// NewID returns a random request ID of 6 lowercase base32 characters.
func NewID() string {
	var b [idLen]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; fall back to the clock.
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (8 * i))
		}
	}
	out := make([]byte, idLen)
	for i, c := range b {
		out[i] = idAlphabet[int(c)%len(idAlphabet)]
	}
	return string(out)
}

// KindFor maps a tool name to the alert kind of its PermissionRequest.
func KindFor(tool string) event.Kind {
	switch tool {
	case ToolAskUserQuestion:
		return event.KindQuestion
	case ToolExitPlanMode:
		return event.KindPlan
	}
	return event.KindPermission
}

// InputHash is the SHA-256 (hex) of the canonical form of a tool_input JSON
// value: object keys sorted and whitespace removed, so the PermissionRequest
// and PostToolUse copies of one input hash identically.
func InputHash(raw json.RawMessage) string {
	canon := []byte(raw)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			canon = b
		}
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// CallbackData builds the callback_data of a button: hb:<id>:<choice>.
func CallbackData(id, choice string) string { return "hb:" + id + ":" + choice }

// ParseCallbackData splits callback_data built by CallbackData.
func ParseCallbackData(s string) (id, choice string, ok bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 || parts[0] != "hb" || len(parts[1]) != idLen || parts[2] == "" || len(parts[2]) > 8 {
		return "", "", false
	}
	for _, r := range parts[1] {
		if !strings.ContainsRune(idAlphabet, r) {
			return "", "", false
		}
	}
	return parts[1], parts[2], true
}

// OptionIndex parses an "o<n>" choice.
func OptionIndex(choice string) (int, bool) {
	if !strings.HasPrefix(choice, "o") {
		return 0, false
	}
	n, err := strconv.Atoi(choice[1:])
	if err != nil || n < 0 || n >= MaxOptions || strconv.Itoa(n) != choice[1:] {
		return 0, false
	}
	return n, true
}

// ValidChoice reports whether choice is a possible answer for kind.
func ValidChoice(kind, choice string) bool {
	switch event.Kind(kind) {
	case event.KindPermission, event.KindPlan:
		return choice == ChoiceAllow || choice == ChoiceDeny
	case event.KindQuestion:
		if _, ok := OptionIndex(choice); ok {
			return true
		}
		_, ok := qflow.DecodeChoice(choice)
		return ok
	}
	return false
}

// ReviewMax is the most runes of reviewable content (command, plan or tool
// input) a phone message will carry. The message as a whole must also fit
// Telegram's limit after escaping and the rest of the text; content that does
// not is "too long", never cut.
const ReviewMax = 3000

// Review is what a person has to read before approving a tool or a plan.
// Everything that approving would grant must be visible in it.
type Review struct {
	Warnings    []string // prominent, shown above the rest
	Description string   // Claude's own description (Bash), for a separate labelled line
	Content     string   // the command, the plan, or the pretty-printed tool input
	Notes       []string // plain lines after the content: settings and extra grants
}

// Reviewable extracts the reviewable content of a PermissionRequest. A Bash
// request yields the command plus its settings (timeout, background, sandbox
// override), ExitPlanMode the plan text plus the permissions it grants, any
// other tool its pretty-printed tool_input. A request with a key that is not
// handled explicitly falls back to the full pretty-printed input, so nothing
// that gets approved stays hidden. ok is false when the content is longer than
// ReviewMax runes.
func Reviewable(tool string, input json.RawMessage) (rv Review, ok bool) {
	switch tool {
	case "Bash":
		rv = reviewBash(input)
	case ToolExitPlanMode:
		rv = reviewPlan(input)
	}
	if rv.Content == "" {
		rv = Review{}
		var buf bytes.Buffer
		if len(input) == 0 {
			rv.Content = "(no input)"
		} else if json.Indent(&buf, input, "", "  ") == nil {
			rv.Content = buf.String()
		} else {
			rv.Content = string(input)
		}
	}
	if utf8.RuneCountInString(rv.Content) > ReviewMax {
		return rv, false
	}
	return rv, true
}

// Misleading returns a non-empty explanation (suitable as the footer of a
// deny-only message) when the review could look different on a phone than it
// is: hidden or look-alike characters in the content, description or notes, or
// very long or padded lines in the content.
func (rv Review) Misleading() string {
	for _, s := range append([]string{rv.Content, rv.Description}, rv.Notes...) {
		if reason, bad := channel.Suspicious(s); bad {
			return reason
		}
	}
	if reason, bad := channel.PaddedLines(rv.Content); bad {
		return reason
	}
	return ""
}

// knownKeys decodes input as an object and reports whether every key is in
// known. The empty Review's Content tells the caller to use the generic view.
func knownKeys(input json.RawMessage, known ...string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(input, &m) != nil {
		return false
	}
	for k := range m {
		if !slices.Contains(known, k) {
			return false
		}
	}
	return true
}

func reviewBash(input json.RawMessage) Review {
	if !knownKeys(input, "command", "description", "timeout", "run_in_background", "dangerouslyDisableSandbox") {
		return Review{}
	}
	var ti struct {
		Command     string   `json:"command"`
		Description string   `json:"description"`
		Timeout     *float64 `json:"timeout"`
		Background  bool     `json:"run_in_background"`
		NoSandbox   bool     `json:"dangerouslyDisableSandbox"`
	}
	if json.Unmarshal(input, &ti) != nil || ti.Command == "" {
		return Review{}
	}
	rv := Review{Description: ti.Description, Content: ti.Command}
	if ti.NoSandbox {
		rv.Warnings = append(rv.Warnings, "⚠️ Runs OUTSIDE the sandbox")
	}
	// Claude Code's Bash timeout is in milliseconds.
	if ti.Timeout != nil {
		rv.Notes = append(rv.Notes, "Timeout: "+strconv.FormatFloat(*ti.Timeout/1000, 'f', -1, 64)+"s")
	}
	if ti.Background {
		rv.Notes = append(rv.Notes, "Runs in background")
	}
	return rv
}

func reviewPlan(input json.RawMessage) Review {
	if !knownKeys(input, "plan", "planFilePath", "allowedPrompts") {
		return Review{}
	}
	var raw struct {
		AllowedPrompts []json.RawMessage `json:"allowedPrompts"`
	}
	if json.Unmarshal(input, &raw) != nil {
		return Review{}
	}
	for _, p := range raw.AllowedPrompts {
		if !knownKeys(p, "tool", "prompt") {
			return Review{}
		}
	}
	var ti struct {
		Plan           string `json:"plan"`
		PlanFilePath   string `json:"planFilePath"`
		AllowedPrompts []struct {
			Tool   string `json:"tool"`
			Prompt string `json:"prompt"`
		} `json:"allowedPrompts"`
	}
	if json.Unmarshal(input, &ti) != nil || ti.Plan == "" {
		return Review{}
	}
	rv := Review{Content: ti.Plan}
	if ti.PlanFilePath != "" {
		rv.Notes = append(rv.Notes, "Plan file: "+ti.PlanFilePath)
	}
	if len(ti.AllowedPrompts) > 0 {
		rv.Notes = append(rv.Notes, "Also grants:")
		for _, p := range ti.AllowedPrompts {
			rv.Notes = append(rv.Notes, p.Tool+": "+p.Prompt)
		}
	}
	return rv
}

// Question is the single, single-select question hookbell can answer.
type Question struct {
	Text    string
	Options []string // labels
}

// SingleQuestion extracts the question of an AskUserQuestion tool_input. It
// reports false unless there is exactly one question, it is not multi-select
// and it has between 1 and MaxOptions options.
func SingleQuestion(raw json.RawMessage) (Question, bool) {
	var ti struct {
		Questions []struct {
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(raw, &ti) != nil || len(ti.Questions) != 1 {
		return Question{}, false
	}
	q := ti.Questions[0]
	if q.MultiSelect || q.Question == "" || len(q.Options) == 0 || len(q.Options) > MaxOptions {
		return Question{}, false
	}
	out := Question{Text: q.Question}
	for _, o := range q.Options {
		if o.Label == "" {
			return Question{}, false
		}
		out.Options = append(out.Options, o.Label)
	}
	return out, true
}

// maxFlowQuestions is the most questions AskUserQuestion allows.
const maxFlowQuestions = 4

// FlowOf extracts a question flow from an AskUserQuestion tool_input. It
// reports false unless there are 1 to 4 questions with distinct non-empty
// texts (they key the answers map), each with 1 to MaxOptions options that all
// have a label.
func FlowOf(raw json.RawMessage) (qflow.Flow, bool) {
	var ti struct {
		Questions []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(raw, &ti) != nil || len(ti.Questions) == 0 || len(ti.Questions) > maxFlowQuestions {
		return qflow.Flow{}, false
	}
	var f qflow.Flow
	seen := map[string]bool{}
	for _, q := range ti.Questions {
		if q.Question == "" || seen[q.Question] || len(q.Options) == 0 || len(q.Options) > MaxOptions {
			return qflow.Flow{}, false
		}
		seen[q.Question] = true
		out := qflow.Question{Text: q.Question, Header: q.Header, Multi: q.MultiSelect}
		for _, o := range q.Options {
			if o.Label == "" {
				return qflow.Flow{}, false
			}
			out.Labels = append(out.Labels, o.Label)
			out.Descs = append(out.Descs, o.Description)
		}
		f.Questions = append(f.Questions, out)
	}
	return f, true
}

// sameQuestions reports whether f was built from input: the same question
// texts in the same order.
func sameQuestions(input json.RawMessage, f qflow.Flow) bool {
	in, ok := FlowOf(input)
	if !ok || len(in.Questions) != len(f.Questions) {
		return false
	}
	for i := range in.Questions {
		if in.Questions[i].Text != f.Questions[i].Text {
			return false
		}
	}
	return true
}

// DecisionAnswers renders the PermissionRequest hook output that answers every
// question of a completed flow. It returns an error, and nil bytes, unless the
// flow is complete.
func DecisionAnswers(input json.RawMessage, f qflow.Flow) ([]byte, error) {
	if !f.Complete() {
		return nil, errors.New("question flow is not complete")
	}
	if !sameQuestions(input, f) {
		return nil, errors.New("question flow does not match the tool input")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(input, &m); err != nil {
		return nil, err
	}
	answers := make(map[string]string, len(f.Questions))
	for i, q := range f.Questions {
		answers[q.Text] = f.Answers[i]
	}
	raw, err := json.Marshal(answers)
	if err != nil {
		return nil, err
	}
	m["answers"] = raw
	merged, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return marshalDecision(decision{Behavior: "allow", UpdatedInput: merged})
}

type permissionUpdate struct {
	Type        string `json:"type"`
	Mode        string `json:"mode"`
	Destination string `json:"destination"`
}

type decision struct {
	Behavior           string             `json:"behavior"`
	Message            string             `json:"message,omitempty"`
	UpdatedInput       json.RawMessage    `json:"updatedInput,omitempty"`
	UpdatedPermissions []permissionUpdate `json:"updatedPermissions,omitempty"`
}

// Decision renders the PermissionRequest hook output for a phone answer. It
// returns an error (and the caller prints nothing) for a choice that does not
// fit the request. updatedInput is attached only for AskUserQuestion and
// ExitPlanMode.
func Decision(kind event.Kind, input json.RawMessage, choice string) ([]byte, error) {
	var d decision
	switch kind {
	case event.KindPermission:
		switch choice {
		case ChoiceAllow:
			d.Behavior = "allow"
		case ChoiceDeny:
			d.Behavior, d.Message = "deny", DenyMessage
		default:
			return nil, fmt.Errorf("invalid permission choice %q", choice)
		}
	case event.KindPlan:
		switch choice {
		case ChoiceAllow:
			if !json.Valid(input) {
				return nil, errors.New("plan: tool_input is not valid JSON")
			}
			d.Behavior, d.UpdatedInput = "allow", input
			d.UpdatedPermissions = []permissionUpdate{{Type: "setMode", Mode: "default", Destination: "session"}}
		case ChoiceDeny:
			d.Behavior, d.Message = "deny", PlanMessage
		default:
			return nil, fmt.Errorf("invalid plan choice %q", choice)
		}
	case event.KindQuestion:
		q, ok := SingleQuestion(input)
		n, okc := OptionIndex(choice)
		if !ok || !okc || n >= len(q.Options) {
			return nil, fmt.Errorf("invalid question choice %q", choice)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(input, &m); err != nil {
			return nil, err
		}
		answers, _ := json.Marshal(map[string]string{q.Text: q.Options[n]})
		m["answers"] = answers
		merged, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		d.Behavior, d.UpdatedInput = "allow", merged
	default:
		return nil, fmt.Errorf("unsupported kind %q", kind)
	}
	return marshalDecision(d)
}

func marshalDecision(d decision) ([]byte, error) {
	out := struct {
		Hook struct {
			EventName string   `json:"hookEventName"`
			Decision  decision `json:"decision"`
		} `json:"hookSpecificOutput"`
	}{}
	out.Hook.EventName = "PermissionRequest"
	out.Hook.Decision = d
	return json.Marshal(out)
}

// ResultLine is the line appended to the message after a phone
// answer (plain text; the caller escapes it).
func ResultLine(kind, choice string, at time.Time) string {
	hm := at.Format("15:04")
	if choice == ChoiceComplete && event.Kind(kind) == event.KindQuestion {
		return "✅ Answered from phone " + hm
	}
	switch event.Kind(kind) {
	case event.KindPermission:
		if choice == ChoiceAllow {
			return "✅ Allowed from phone " + hm
		}
		return "❌ Denied from phone " + hm
	case event.KindPlan:
		if choice == ChoiceAllow {
			return "✅ Plan approved from phone " + hm
		}
		return "✏️ Keep planning (from phone) " + hm
	}
	return "✅ Answer sent from phone " + hm
}

// Toast is the short popup shown to the user after a tap.
func Toast(kind, choice string) string {
	if choice == ChoiceComplete && event.Kind(kind) == event.KindQuestion {
		return "✅ Sent"
	}
	switch event.Kind(kind) {
	case event.KindPermission:
		if choice == ChoiceAllow {
			return "Allowed"
		}
		return "Denied"
	case event.KindPlan:
		if choice == ChoiceAllow {
			return "Plan approved"
		}
		return "Keep planning"
	}
	return "Answer sent"
}

// Lines appended to the message when the terminal or the clock wins.
const (
	LineTerminal = "↩️ Answered in terminal"
	LineExpired  = "⌛ Timed out — answer in terminal"
)

// MarkTerminal resolves the oldest unresolved, unanswered, unexpired pending
// request of the session for tool as answered in the terminal. For tools other
// than AskUserQuestion and ExitPlanMode the input hash must match as well.
func MarkTerminal(s *state.State, sessionID, tool, inputHash string, now time.Time) (id string, ok bool) {
	hashed := tool != ToolAskUserQuestion && tool != ToolExitPlanMode
	var best *state.PendingRequest
	for _, r := range s.Pending {
		if r.SessionID != sessionID || r.Tool != tool || r.Resolved != "" || r.Answer != nil || !now.Before(r.Expires) {
			continue
		}
		if hashed && r.InputHash != inputHash {
			continue
		}
		if best == nil || r.Created.Before(best.Created) {
			c := r
			best = &c
		}
	}
	if best == nil {
		return "", false
	}
	best.Resolved = state.ResolvedTerminal
	best.DropText()
	s.Pending[best.ID] = *best
	return best.ID, true
}

// ResolveSession resolves every unresolved, unanswered, unexpired pending
// request of the session as answered in the terminal and returns their IDs. It
// is for when the session has moved on (its turn ended or the user sent a new
// prompt), which means no earlier prompt of it can still be open. Requests of
// other sessions are left alone.
func ResolveSession(s *state.State, sessionID string, now time.Time) []string {
	if sessionID == "" {
		return nil
	}
	var ids []string
	for id, r := range s.Pending {
		if r.SessionID != sessionID || r.Resolved != "" || r.Answer != nil || !now.Before(r.Expires) {
			continue
		}
		r.Resolved = state.ResolvedTerminal
		r.DropText()
		s.Pending[id] = r
		ids = append(ids, id)
	}
	return ids
}
