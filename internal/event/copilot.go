package event

import (
	"cmp"
	"encoding/json"
	"io"
	"strings"
)

// copilotAdapter parses GitHub Copilot hook input. Copilot sends either
// camelCase or snake_case ("VS Code compatible") field names depending on the
// event-name spelling, so both are accepted; snake_case wins when both appear.
type copilotAdapter struct{}

func (copilotAdapter) Host() Host { return HostCopilot }

// copilotInput lists only fields that have the same type in both formats.
// timestamp, tool_result/toolResult and error are deliberately absent: their
// types differ between formats.
type copilotInput struct {
	SessionID        string          `json:"session_id"`
	SessionIDCamel   string          `json:"sessionId"`
	HookEventName    string          `json:"hook_event_name"`
	Cwd              string          `json:"cwd"`
	TranscriptPath   string          `json:"transcript_path"`
	TranscriptCamel  string          `json:"transcriptPath"`
	Message          string          `json:"message"`
	Title            string          `json:"title"`
	NotificationType string          `json:"notification_type"`
	ToolName         string          `json:"tool_name"`
	ToolNameCamel    string          `json:"toolName"`
	ToolInput        json.RawMessage `json:"tool_input"`
	ToolInputCamel   json.RawMessage `json:"toolInput"`
	ToolArgs         json.RawMessage `json:"toolArgs"`
	ToolUseID        string          `json:"tool_use_id"`
	ToolUseIDCamel   string          `json:"toolUseId"`
	Prompt           string          `json:"prompt"`
}

// copilotToolNames maps Copilot runtime tool names to the Claude names that
// the rest of hookbell understands.
var copilotToolNames = map[string]string{
	"bash":               "Bash",
	"powershell":         "Bash",
	"view":               "Read",
	"create":             "Write",
	"edit":               "Edit",
	"str_replace_editor": "Edit",
	"apply_patch":        "Edit",
	"grep":               "Grep",
	"rg":                 "Grep",
	"glob":               "Glob",
	"web_fetch":          "WebFetch",
	"web_search":         "WebSearch",
	"ask_user":           "AskUserQuestion",
	"update_todo":        "TodoWrite",
	"task":               "Agent",
}

func isNullOrEmpty(m json.RawMessage) bool {
	return len(m) == 0 || string(m) == "null"
}

// Payloads without hook_event_name (camelCase events) get no Tool/Preview from
// Build, by design (D2: PascalCase is the supported format).
func (copilotAdapter) Parse(r io.Reader) (HookInput, error) {
	var in HookInput
	data, err := io.ReadAll(io.LimitReader(r, maxInput))
	if err != nil {
		return in, err
	}
	var c copilotInput
	if err := json.Unmarshal(data, &c); err != nil {
		return in, err
	}

	raw := c.ToolInput
	if isNullOrEmpty(raw) {
		raw = c.ToolInputCamel
	}
	if isNullOrEmpty(raw) {
		raw = c.ToolArgs
	}
	if isNullOrEmpty(raw) {
		raw = nil
	} else if obj, ok := unwrapJSONObject(raw); ok {
		raw = obj
	}

	name := cmp.Or(c.ToolName, c.ToolNameCamel)
	if mapped, ok := copilotToolNames[name]; ok {
		name = mapped
	}
	if name == "AskUserQuestion" {
		raw = normalizeAskUser(raw)
	}

	in = HookInput{
		Host:             HostCopilot,
		SessionID:        cmp.Or(c.SessionID, c.SessionIDCamel),
		TranscriptPath:   cmp.Or(c.TranscriptPath, c.TranscriptCamel),
		Cwd:              c.Cwd,
		HookEventName:    c.HookEventName,
		Message:          c.Message,
		Title:            c.Title,
		NotificationType: c.NotificationType,
		ToolName:         name,
		ToolInput:        raw,
		ToolUseID:        cmp.Or(c.ToolUseID, c.ToolUseIDCamel),
		Prompt:           c.Prompt,
	}
	return in, nil
}

// unwrapJSONObject returns the object held in a JSON string value such as
// "{\"command\":\"ls\"}". ok is false when raw is not a string holding an
// object.
func unwrapJSONObject(raw json.RawMessage) (json.RawMessage, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(s), &obj) != nil || obj == nil {
		return nil, false
	}
	return json.RawMessage(s), true
}

// normalizeAskUser rewrites Copilot's native ask_user input
// {"question":"…","choices":["a","b"]} to Claude's
// {"questions":[{"question":"…"}]} so toolPreview finds the text. Choices are
// appended to the question as "(a / b)" so the alert shows what is on offer.
// "prompt" and "message" are accepted as aliases for "question". Other shapes
// pass through unchanged.
func normalizeAskUser(raw json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw
	}
	if _, has := obj["questions"]; has {
		return raw
	}
	var q string
	for _, k := range []string{"question", "prompt", "message"} {
		if json.Unmarshal(obj[k], &q) == nil && q != "" {
			break
		}
		q = ""
	}
	if q == "" {
		return raw
	}
	for _, k := range []string{"choices", "options"} {
		var choices []string
		if json.Unmarshal(obj[k], &choices) == nil && len(choices) > 0 {
			q += " (" + strings.Join(choices, " / ") + ")"
			break
		}
	}
	out, err := json.Marshal(map[string]any{"questions": []map[string]string{{"question": q}}})
	if err != nil {
		return raw
	}
	return out
}
