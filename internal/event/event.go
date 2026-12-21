// Package event normalises hook input from a host app (Claude Code by default,
// via per-host adapters) into an Alert.
package event

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/procutil"
)

// Kind is the alert kind.
type Kind string

// Alert kinds. KindTurnStart is internal and never produces an alert.
const (
	KindPermission Kind = "permission"
	KindIdle       Kind = "idle"
	KindQuestion   Kind = "question"
	KindPlan       Kind = "plan"
	KindFinished   Kind = "finished"
	KindTurnStart  Kind = "turn-start"
)

// Alert is the channel-neutral description of something worth notifying.
type Alert struct {
	Kind        Kind      `json:"kind"`
	SessionID   string    `json:"session_id"` // INTERNAL ONLY; never rendered
	SessionName string    `json:"session_name,omitempty"`
	Project     string    `json:"project,omitempty"`
	Branch      string    `json:"branch,omitempty"`
	Account     string    `json:"account,omitempty"` // signed-in Claude account (summary+, opt-in)
	Message     string    `json:"message,omitempty"` // Claude's notification text (summary+)
	Tool        string    `json:"tool,omitempty"`    // tool name (summary+)
	Preview     string    `json:"preview,omitempty"` // question/plan/tool input preview (full only)
	Time        time.Time `json:"time"`
	Cwd         string    `json:"cwd,omitempty"` // INTERNAL ONLY; never rendered
	// Host is the app that sent the alert; empty for Claude Code.
	Host Host `json:"host,omitempty"`
	// HeldFor is how long the alert was held while the user was active. Set
	// only when the hold was long enough to explain a late alert.
	HeldFor time.Duration `json:"held_for,omitempty"`
}

// HookInput is the subset of a host's hook stdin JSON that hookbell uses. The
// field names follow Claude Code, the default host; per-host adapters map other
// hosts onto them.
// Unknown fields are ignored by encoding/json.
type HookInput struct {
	// Host is set by the host adapter; empty for Claude Code.
	Host Host `json:"-"`

	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
	PermissionMode string `json:"permission_mode"`
	// AgentID is set by Claude Code when the hook fires inside a subagent.
	AgentID string `json:"agent_id"`

	// Notification.
	Message          string `json:"message"`
	Title            string `json:"title"`
	NotificationType string `json:"notification_type"`

	// PreToolUse.
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	ToolUseID string          `json:"tool_use_id"`

	// Stop.
	StopHookActive       bool   `json:"stop_hook_active"`
	LastAssistantMessage string `json:"last_assistant_message"`
	// BackgroundTasks lists work still in flight when the turn ended; empty or
	// absent when nothing is pending.
	BackgroundTasks []BackgroundTask `json:"background_tasks"`

	// UserPromptSubmit / SessionStart. Prompt is parsed but must never be
	// stored or rendered.
	SessionTitle string `json:"session_title"`
	Prompt       string `json:"prompt"`
}

// BackgroundTask is one in-flight task from a Stop hook's background_tasks.
// Only the fields hookbell needs are parsed.
type BackgroundTask struct {
	ID     string `json:"id"`
	Type   string `json:"type"`   // shell | subagent | monitor | teammate
	Status string `json:"status"` // empty counts as pending
}

// PendingBackground counts the background shells and subagents that are still
// running. These wake the main agent when they finish, so a Stop while any are
// pending is not the end of the work. Other task types (monitor, teammate,
// unknown) are not counted, and neither are tasks in a terminal status.
func (in HookInput) PendingBackground() int {
	n := 0
	for _, t := range in.BackgroundTasks {
		switch strings.ToLower(t.Type) {
		case "shell", "subagent":
		default:
			continue
		}
		switch strings.ToLower(strings.TrimSpace(t.Status)) {
		case "completed", "failed", "killed", "stopped", "cancelled", "canceled", "error":
			continue
		}
		n++
	}
	return n
}

// maxInput caps how much hook stdin is read.
const maxInput = 1 << 20

// ParseInput decodes hook JSON from r, reading at most 1 MiB.
func ParseInput(r io.Reader) (HookInput, error) {
	var in HookInput
	data, err := io.ReadAll(io.LimitReader(r, maxInput))
	if err != nil {
		return in, err
	}
	err = json.Unmarshal(data, &in)
	return in, err
}

// Build fills the parts of an Alert that come straight from the hook input.
// Project, Branch and SessionName are left for the caller (see
// ProjectAndBranch and TranscriptTitle). Nothing is truncated here.
func Build(kind Kind, in HookInput, now time.Time) Alert {
	a := Alert{
		Kind:      kind,
		SessionID: in.SessionID,
		Cwd:       in.Cwd,
		Host:      in.Host,
		Message:   in.Message,
		Time:      now,
	}
	switch strings.ToLower(in.HookEventName) {
	case "pretooluse", "permissionrequest":
		a.Tool = in.ToolName
		a.Preview = toolPreview(in)
	case "stop":
		a.Preview = in.LastAssistantMessage
	case "notification":
		if in.NotificationType == "elicitation_dialog" {
			a.Preview = in.Message
		}
	}
	return a
}

func toolPreview(in HookInput) string {
	switch in.ToolName {
	case "AskUserQuestion":
		var ti struct {
			Questions []struct {
				Question string `json:"question"`
				Header   string `json:"header"`
				Options  []struct {
					Label string `json:"label"`
				} `json:"options"`
			} `json:"questions"`
		}
		if json.Unmarshal(in.ToolInput, &ti) == nil {
			// Each question is one block: "[<header>: ]<question>", then an
			// options line "   <label> · <label>" when it has options.
			blocks := make([]string, 0, len(ti.Questions))
			for _, q := range ti.Questions {
				text, header := strings.TrimSpace(q.Question), strings.TrimSpace(q.Header)
				if text == "" {
					continue
				}
				block := text
				if header != "" {
					block = header + ": " + block
				}
				labels := make([]string, 0, len(q.Options))
				for _, o := range q.Options {
					if l := strings.TrimSpace(o.Label); l != "" {
						labels = append(labels, l)
					}
				}
				if len(labels) > 0 {
					block += "\n   " + strings.Join(labels, " · ")
				}
				blocks = append(blocks, block)
			}
			if len(blocks) == 1 {
				return blocks[0]
			}
			if len(blocks) > 1 {
				for i := range blocks {
					blocks[i] = strconv.Itoa(i+1) + ". " + blocks[i]
				}
				return strings.Join(blocks, "\n")
			}
			// No question text in a shape we know: fall through to the raw
			// input so the alert still shows what was asked.
		}
	case "ExitPlanMode":
		var ti struct {
			Plan string `json:"plan"`
		}
		if json.Unmarshal(in.ToolInput, &ti) == nil {
			return ti.Plan
		}
	}
	if len(in.ToolInput) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if json.Compact(&buf, in.ToolInput) != nil {
		return ""
	}
	return buf.String()
}

// ProjectAndBranch returns the project name (git toplevel basename, else the
// cwd basename) and the current git branch (empty on any failure). The whole
// lookup is bounded only by ctx (the caller picks the budget) and works when
// git is not installed.
func ProjectAndBranch(ctx context.Context, cwd string) (project, branch string) {
	if cwd == "" {
		return "", ""
	}
	project = filepath.Base(filepath.Clean(cwd))

	if top, err := git(ctx, cwd, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		project = filepath.Base(filepath.Clean(top))
	} else {
		return project, "" // not a repo (or no git): skip the branch call
	}
	if b, err := git(ctx, cwd, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && b != "HEAD" {
		branch = b
	}
	return project, branch
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	procutil.HideWindow(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
