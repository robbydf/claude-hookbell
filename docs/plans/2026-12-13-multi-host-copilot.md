---
plan-work-status: reviewing
---

# Multi-host support (event adapters + GitHub Copilot app): Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let hookbell alert (and take permission replies) for GitHub Copilot sessions as well as Claude Code, through a per-host input-adapter seam that OpenCode can later plug into.

**Architecture:** `internal/event` gains a `Host` type and an `Adapter` interface (claude adapter = today's parser, new copilot adapter); the hook CLI takes `--host copilot` and threads the host to parsing, respond suppression, the reply decision encoder and the alert renderers. Copilot install/plugin/doctor live in new per-host functions beside the untouched Claude code.

**Tech stack:** Go 1.26 standard library only; existing packages `internal/{event,cli,install,reply,state,channel}`; GitHub Actions + GoReleaser.

**Request:** "/plan-work Do your suggested tasks 1 and 2" — (1) split internal/event into an app-neutral Alert plus one input adapter per app (claude, copilot, opencode-ready); (2) add GitHub Copilot app support: new hooks.json/plugin, field mapping, a different idle signal, a new install target, doctor checks.

## Goals, non-goals, anti-goals

**Goals:**

- G1: `internal/event` split into the app-neutral `Alert` plus per-host input adapters (claude, copilot), with no behaviour change for Claude (proved by: Task 1 tests + unchanged existing suite)
- G2: `hookbell hook --host copilot <kind>` produces correct alerts from Copilot PascalCase payloads (proved by: Task 2 fixture tests, Task 3 CLI tests)
- G3: Copilot permission prompts can be allowed/denied from the phone (proved by: Task 4 tests on the Copilot decision shape)
- G4: `hookbell install/uninstall --host copilot` and a Copilot plugin in this repo (proved by: Task 5 tests, Task 6 hooks.json consistency test)
- G5: `hookbell doctor` covers Copilot (proved by: Task 7 tests)
- G6: Docs: README + `docs/copilot.md` (proved by: Task 8 review)

**Non-goals:**

- N1: OpenCode adapter or plugin (why: separate follow-up; only the seam now)
- N2: Answering Copilot questions/plans from the phone (why: Copilot permissionRequest has no updatedInput)
- N3: Synthesized idle alerts for Copilot (why: D3)
- N4: Copilot cloud agent support (why: non-interactive, no user to alert)
- N5: Publishing the Copilot plugin to a marketplace (why: later)
- N6: Session names for Copilot (why: Copilot exposes no session title)

**Anti-goals:**

- A1: Claude behaviour or hook output changes in any way; existing tests and `hooks/hooks.json` unchanged (checked by: full `go test -race ./...` with no edits to existing assertions; `git diff hooks/hooks.json` empty)
- A2: A Copilot hook blocks, denies, or exits non-zero (Copilot treats exit 2 / crashes on preToolUse as deny), except `respond` printing a phone decision (checked by: Task 3/4 tests asserting exit 0 and empty stdout on errors)
- A3: Copilot traffic suppresses Claude alerts or vice versa via shared state (checked by: Task 4 test on per-host respond-seen keying)
- A4: No new runtime dependencies, no cgo (checked by: `git diff go.mod go.sum` empty; CGO_ENABLED=0 cross-build in CI)

## Delegation at a glance

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | `event.Host`, `Adapter`, claude + copilot adapters, Host on HookInput/Alert | `sonnet` | `sonnet` | none | 1 |
| 2 | `State.RespondSeenByHost` + helpers | `haiku` | `sonnet` | none | 1 |
| 3 | `install/copilot.go`, Copilot plugin files, tag.yml version check | `sonnet` | `sonnet` | none | 1 |
| 4 | "App:" line in rendered alerts | `haiku` | `sonnet` | 1 | 2 |
| 5 | `reply.DecisionFor` (Copilot decision shape) | `sonnet` | `sonnet` | 1 | 2 |
| 6 | `install`/`uninstall --host copilot` + `doctorCopilot` | `sonnet` | `sonnet` | 1, 3 | 2 |
| 7 | `hookbell hook --host` wiring in hook.go/respond.go | `sonnet` | `opus` (subagent) | 1, 2, 4, 5 | 3 |
| 8 | Docs: README, `docs/copilot.md`, `docs/hooks.md` | `sonnet` | `sonnet` | 1-7 | 4 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** 2 `haiku` · 6 `sonnet` · 0 `opus`. Tasks in the same wave run in parallel, and two tasks in a wave never touch the same file. Reviews always run in a separate subagent, never by the implementer reviewing its own work.

**Routing calls worth a second look:** Task 7 reviewer is `opus` because it gates permission-granting output and the cross-host suppression anti-goals (A2, A3). Task 5 implementer is `sonnet` rather than `haiku` because it emits allow/deny decisions.

## Context

**hookbell today (Claude Code only).**
- `internal/event/event.go`: `Alert` (app-neutral already, :31), `HookInput` (Claude stdin JSON, :50-77), `ParseInput` (:113, 1 MiB cap), `Build(kind, in, now)` (:126) maps input to Alert; `toolPreview` (:148) knows `AskUserQuestion` (questions[].question) and `ExitPlanMode` (plan); `PendingBackground` (:92) reads Claude `background_tasks`; `ProjectAndBranch` (:187) is git-only and app-neutral. `transcript.go:20` `TranscriptTitle` reads Claude's JSONL `custom-title` records.
- Callers: `internal/cli/hook.go` (`hookParent` :187, `readInput` :308, `Build` :239, `SessionTitle` :215, `PendingBackground` :230, `enrichAlert` :613-625), `internal/cli/respond.go` (:148 Build, :363-415 message building, :536-571 `runToolDone`), `respond_slack.go`, `notifiers.go`, `channel/*`, `filter/filter.go`, `reply/*` (Kind values only). Channels, filter, reply only consume `Alert`/`Kind` and need no change.
- Dispatch: `cli.go:132` → `runHook` (`hook.go:129-185`): kind is first non-flag arg; `respond`/`tool-done` → `runRespond`/`runToolDone`, the rest → `hookParent` (kinds permission, idle, question, plan, finished, turn-start, session-start).
- Respond output (`internal/reply/reply.go:342-409`): Claude shape `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":…,"message"?,"updatedInput"?,"updatedPermissions"?}}}`. Questions answered via `updatedInput.answers`, plans via `updatedInput` + `setMode`.
- Install: hook table is Go (`internal/install/install.go:35-50` `Entries`), handler shape `handlerMembers` :85-94 (shell `hookbell hook <kind>` or exec form `command`+`args`), respond sync 3600s, others async 10s (:53-68). `Merge`/`pruneStale`/`Unmerge` :285-502, backup `writeBackup` :695, atomic write :722, `SettingsPath` :607 (CLAUDE_CONFIG_DIR). `hooks/hooks.json` is a static copy checked against `Merge` output by `install_test.go:291-338`. CLI `internal/cli/installcmd.go:17-118`.
- Doctor: `doctorHooks` `internal/cli/doctor.go:243-291` (plugin detect via `enabledPlugins` "hookbell@", duplicates, disableAllHooks, managed), `doctorReplies` :458-535.
- No notion of "host/app" exists anywhere.

**GitHub Copilot hooks (from github/docs `content/copilot/reference/hooks-reference.md`, read 2026-12-13).**
- Documented surfaces: Copilot CLI and cloud agent. The Copilot app "supports repository hooks and hooks supplied by plugins" (concepts/customizations/hooks.md); user-level hooks in the app are not documented.
- Locations: policy dir; `.github/hooks/*.json`; user `~/.copilot/hooks/*.json` (`$COPILOT_HOME/hooks/`); inline `hooks` in `.github/copilot/settings(.local).json`, repo `.claude/settings(.local).json`, `~/.copilot/settings.json`; plugins (`hooks.json` or `hooks/hooks.json`; Agent Plugins layout `com.github.copilot/hooks/hooks.json`). All sources are combined (duplicates both run).
- File format: `{"version":1,"hooks":{"<event>":[{"type":"command","bash"|"powershell"|"command"|"exec"+"args","timeoutSec":30,"matcher"?}]}}` — flat list per event, `matcher` on the entry, no `async` field, default timeout 30s, timeouts fail-open.
- Two payload formats chosen by event-name case: camelCase (`sessionId`, `toolName`, `toolArgs`, `transcriptPath`) or PascalCase "VS Code compatible" (snake_case: `hook_event_name`, `session_id`, `cwd`, `tool_name`, `tool_input`, `transcript_path`, `timestamp` ISO string). PascalCase `PreToolUse`/`PermissionRequest` use Claude matcher semantics and report Claude tool names (`ask_user`→`AskUserQuestion`, `bash`→`Bash`). `Notification` input: `sessionId`, `cwd`, `hook_event_name:"Notification"`, `message`, `title?`, `notification_type` ∈ shell_completed, shell_detached_completed, agent_completed, agent_idle (background agents only), permission_prompt, elicitation_dialog. **No `idle_prompt`.**
- `agentStop`/`Stop`: `transcript_path`, `stop_reason`, `stop_hook_active`; no `last_assistant_message`, no `background_tasks`. `sessionStart` has no title. No session title anywhere.
- `permissionRequest` (CLI only): output is flat `{"behavior":"allow"|"deny","message"?,"interrupt"?}`; `{}`/empty falls through; exit 2 = deny. No `updatedInput` → questions/plans cannot be answered from a hook. Input schema for PermissionRequest is not documented (only `toolInput` mentioned).
- No documented plan-mode tool (no ExitPlanMode equivalent in the tool table).
- Plugins: Copilot reads a root `plugin.json` (Agent Plugins schema) in preference to `.claude-plugin/plugin.json` (legacy, also read). Installed with `copilot plugin install owner/repo`.

## Decisions

| # | Decision | Answer | Reason |
| --- | --- | --- | --- |
| D1 | How does the binary know the host? | `--host copilot` flag on `hookbell hook`; absent = claude | Explicit, testable; existing Claude installs unchanged |
| D2 | Copilot payload format | PascalCase event names / snake_case fields ("VS Code compatible") | Closest to current parser; Claude matcher semantics and tool names |
| D3 | Idle alert on Copilot | None; ✅ Done covers it | Copilot has no main-agent idle_prompt; no timers |
| D4 | Phone replies on Copilot | Permission allow/deny only; questions/plans stay one-way | Copilot permissionRequest output has no updatedInput |
| D5 | Copilot install target | `~/.copilot/hooks/hookbell.json` (honours `COPILOT_HOME`), owned wholly by hookbell: install writes it, uninstall deletes it | No merge into user settings; user-level hooks dir is documented |
| D6 | Copilot plugin packaging | In this repo: root `plugin.json` (Agent Plugins 1.0 schema) + `com.github.copilot/hooks/hooks.json` | `copilot plugin install robbydf/claude-hookbell` works; Claude Code ignores these files |
| D7 | Doctor for Copilot | Check hook file present and current; warn on duplicate (hook file + plugin both active). No disableAllHooks check | User choice |
| D8 | OpenCode readiness | Adapter seam only: host type + per-host adapter, claude and copilot implementations; no OpenCode code | Keep scope tight |
| D9 | Copilot plugin detection for doctor (fact) | Best effort: look for an installed plugin named `hookbell` under `~/.copilot/installed-plugins/` (`config.json` holds metadata but is internal state) | Docs: cli-config-dir-reference |
| D10 | Copilot hook set (follows D3/D4, facts) | Notification permission_prompt→permission, Notification elicitation_dialog→question, PreToolUse AskUserQuestion→question, Stop→finished, UserPromptSubmit→turn-start, SessionStart→session-start, PermissionRequest *→respond (timeoutSec 3600), PostToolUse/PostToolUseFailure *→tool-done. No idle, no plan (Copilot documents no plan-mode tool). Non-respond timeoutSec 10 | Derived from docs |
| D11 | Commit per task? | Yes: one commit per verified task on `claude/inspiring-bell-pxaxl2`, push + draft PR at the end | User choice |
| D12 | Respond-seen suppression across hosts (follows A3) | Keep `State.RespondSeen` for claude unchanged; add `State.RespondSeenByHost map[string]time.Time` for other hosts. Under copilot, the legacy `permission` alert is silenced only by a recent copilot respond; the copilot `question` alert is never silenced (copilot respond does not handle questions) | Avoid cross-host suppression |
| D13 | Show which app sent an alert | Add an "App: Copilot" field line for non-Claude hosts only; Claude alerts byte-identical | User choice |

## Design alternatives

**Explored with design-alternatives:** yes, 3 designs (sonnet subagents); user picked the recommended hybrid

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: Minimal switches | minimal surface | Alias fields on HookInput + `Host` value; switches in parse, respond, Decision, state, install | ~8 files, tiny diffs | Switch sprawl per host; HookInput grows Alt fields; no real seam for OpenCode | Rejected: fails G1 in spirit; its proportion folded into Hybrid |
| B: Host interface | ports & adapters | New `internal/host{,/claude,/copilot,/hosts}`; 6-method `Host` + 4-method `Installer` | Callers never name a host; OpenCode = one package | 3 packages, cycle avoidance, pass-through Claude adapter, moving `doctorHooks` risks A1 | Rejected as a whole; parse-adapter seam folded into Hybrid |
| C: Data profiles | data-driven | One `Profile` per host (aliases, entries, caps, enums) read by a generic path | Host = table row | Aliases can't express transforms (needs `Normalize` escape hatch); god-struct risk | Rejected |
| **Hybrid** | real seam only where it varies | `event.Host` + `event.Adapter` (claude, copilot); `reply.DecisionFor`; `install/copilot.go`; new `doctorCopilot`; `State.RespondSeenByHost` | Real seam (2 adapters, OpenCode third); Claude paths untouched; no new packages | Install/doctor stay per-host functions, not abstracted | **Chosen** |

**Chosen design:** Parsing is the seam that varies, so it gets a real interface; everything else gets per-host functions beside the untouched Claude code.
- `internal/event/host.go`: `type Host string`; `HostClaude Host = "claude"`, `HostCopilot Host = "copilot"`; `ParseHost(s string) (Host, error)` ("" or "claude" → HostClaude, "copilot" → HostCopilot, anything else → error); `(h Host) Label() string` ("" for claude, "Copilot" for copilot); `(h Host) SupportsKind(k Kind) bool` (copilot: false for KindIdle and KindPlan; else true); `(h Host) CanAnswer(k Kind) bool` (claude: permission, question, plan; copilot: permission only). `type Adapter interface { Host() Host; Parse(r io.Reader) (HookInput, error) }`; `AdapterFor(h Host) Adapter`.
- `internal/event/claude.go`: `claudeAdapter.Parse` calls today's `ParseInput`, which stays unchanged as the Claude entry point.
- `internal/event/copilot.go`: `copilotAdapter.Parse` decodes (same 1 MiB cap) into an intermediate struct accepting both spellings (`session_id`/`sessionId`, `tool_name`/`toolName`, `tool_input`/`toolInput`/`toolArgs`, `transcript_path`/`transcriptPath`, `hook_event_name`, `notification_type`, `message`, `title`, `cwd`, `prompt`); snake_case wins when both are present; a `tool_input` that is a JSON string holding an object is unwrapped to the object; Claude-only fields stay zero; sets `Host = HostCopilot`.
- `HookInput` gains `Host Host` (`json:"-"`); `Alert` gains `Host Host` (`json:"host,omitempty"`); `Build` copies `in.Host`. The claude adapter leaves Host "" so Claude alerts serialise byte-identically.
- `internal/channel`: `Rendered` gains `App string`, set by `Fields` from `a.Host.Label()`; each channel prints an `App: <label>` line only when non-empty.
- `internal/reply`: `DecisionFor(h event.Host, kind, input, choice) ([]byte, error)`; copilot → `{"behavior":"allow"|"deny","message"?}`, error for non-permission kinds; claude → existing `Decision`, unchanged.
- `internal/state`: `RespondSeenByHost map[string]time.Time` (`json:"respond_seen_by_host,omitempty"`), `MarkRespondSeen(h string, now)` and `RespondActiveFor(h string, now) bool`; the claude key maps to the existing `RespondSeen`/`RespondActive`.
- `internal/install/copilot.go`: `CopilotEntries() []Entry`, `CopilotPath() (string, error)`, `RenderCopilot(binary string) ([]byte, error)`, `InstallCopilot(path, binary string, dryRun bool, w io.Writer) error`, `UninstallCopilot(path string, dryRun bool, w io.Writer) error`, `InspectCopilot(path, binary string) (CopilotStatus, error)`, `CopilotPluginInstalled() bool`. Claude merge code untouched.
- `internal/cli`: `--host` parsed once in `runHook`, `runInstall`, `runUninstall`; `doctorCopilot` added beside the unchanged `doctorHooks`.

## Prototype

Skipped: the only open question (the real PermissionRequest/Notification input the Copilot desktop app sends) needs a signed-in Copilot app, which this environment can't run; the adapter accepts both spellings instead (see Risks).

## Global constraints

- Go version floor stays as in `go.mod` (1.26); standard library only; `go.mod`/`go.sum` unchanged; builds with `CGO_ENABLED=0`.
- Every `hookbell hook` invocation exits 0 and prints nothing to stdout, except `respond` printing exactly one decision JSON line for a phone answer.
- Claude paths byte-identical: `hooks/hooks.json`, `install.Entries`, `install.Merge/Unmerge/Inspect`, `event.ParseInput`, `reply.Decision`, `doctorHooks`, and every existing test assertion stay unchanged. Existing tests may only change where a function signature gains a host parameter (mechanical call-site update, same assertions).
- Host flag spelling: `--host <claude|copilot>`; absent = claude. Unknown host in `hookbell hook` → log error, drain stdin, exit 0. Unknown host in `install`/`uninstall` → stderr message, exit 2.
- Copilot hook commands: shell form `hookbell hook --host copilot <kind>`; exec form `{"exec":"<abs path>","args":["hook","--host","copilot","<kind>"]}`. `timeoutSec` 3600 for respond, 10 for all others. No `async` field.
- Label text: `Copilot`. Field line text: `App: Copilot`, placed directly after the `Project:` line.
- Run `gofmt`, `go vet ./...`, `go test -race ./...` and `golangci-lint run` before every commit.
- Commit per task (D11) on `claude/inspiring-bell-pxaxl2`, message `<type>: <summary>` ending with the session's Co-Authored-By/Claude-Session trailers.

## File structure

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `internal/event/host.go` | Create | `Host` type, `ParseHost`, `Label`, `SupportsKind`, `CanAnswer`, `Adapter`, `AdapterFor` |
| `internal/event/claude.go` | Create | `claudeAdapter` (delegates to `ParseInput`) |
| `internal/event/copilot.go` | Create | `copilotAdapter`: Copilot payload → `HookInput` |
| `internal/event/event.go` | Modify | `Host` field on `HookInput` and `Alert`; `Build` copies it |
| `internal/event/host_test.go` | Create | Host/adapter tests |
| `internal/event/testdata/copilot_*.json` | Create | Copilot fixtures (6 files, listed in Task 1) |
| `internal/state/state.go` | Modify | `RespondSeenByHost`, `MarkRespondSeen`, `RespondActiveFor` |
| `internal/state/state_test.go` | Modify | Tests for the above |
| `internal/install/copilot.go` | Create | Copilot entries, path, render, install, uninstall, inspect, plugin detection |
| `internal/install/copilot_test.go` | Create | Tests incl. plugin hooks.json consistency |
| `plugin.json` | Create | Copilot Agent Plugins 1.0 manifest |
| `com.github.copilot/hooks/hooks.json` | Create | Copilot plugin hooks (= `RenderCopilot("hookbell")`) |
| `.github/workflows/tag.yml` | Modify | Also check root `plugin.json` version |
| `internal/channel/channel.go` | Modify | `Rendered.App`; `Fields` sets it |
| `internal/channel/slack/slack.go`, `internal/channel/telegram/telegram.go` | Modify | Print `App:` line |
| `internal/channel/channel_test.go`, `internal/channel/slack/slack_test.go`, `internal/channel/telegram/telegram_test.go` | Modify | App line tests |
| `internal/reply/reply.go`, `internal/reply/reply_test.go` | Modify | `DecisionFor` + tests |
| `internal/cli/installcmd.go`, `internal/cli/doctor.go` | Modify | `--host` for install/uninstall; `doctorCopilot` |
| `internal/cli/copilot_install_test.go` | Create | CLI install/uninstall/doctor tests for Copilot |
| `internal/cli/hook.go`, `internal/cli/respond.go` | Modify | `--host` parsing and threading |
| `internal/cli/copilot_hook_test.go` | Create | CLI hook/respond tests for Copilot |
| `README.md`, `docs/copilot.md`, `docs/hooks.md` | Modify / Create / Modify | User docs |

## Tasks

### Task 1: Host type and input adapters

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: well-specified parsing with several edge cases.

**Files:**
- Create: `internal/event/host.go`, `internal/event/claude.go`, `internal/event/copilot.go`, `internal/event/host_test.go`
- Create fixtures: `internal/event/testdata/copilot_notification_permission.json`, `copilot_notification_elicitation.json`, `copilot_pretooluse_askuser.json`, `copilot_stop.json`, `copilot_permissionrequest_snake.json`, `copilot_permissionrequest_camel.json`
- Modify: `internal/event/event.go` (`HookInput` :50, `Alert` :31, `Build` :126)

**Interfaces:**
- Consumes: existing `ParseInput(io.Reader) (HookInput, error)`, `Build`, `Kind*` consts.
- Produces: `type Host string`; `const HostClaude Host = "claude"; const HostCopilot Host = "copilot"`; `func ParseHost(s string) (Host, error)`; `func (h Host) Label() string`; `func (h Host) SupportsKind(k Kind) bool`; `func (h Host) CanAnswer(k Kind) bool`; `type Adapter interface { Host() Host; Parse(r io.Reader) (HookInput, error) }`; `func AdapterFor(h Host) Adapter`; `HookInput.Host Host` (`json:"-"`); `Alert.Host Host` (`json:"host,omitempty"`).

**Done when:** `go test -race ./internal/event/...` passes and the pre-existing `TestBuild`/`TestUserPromptSubmit` assertions are unchanged.

- [ ] **Step 1: Write failing tests** in `host_test.go`:
  - `TestParseHost`: `""`→HostClaude, `"claude"`→HostClaude, `"copilot"`→HostCopilot, `"Copilot"`→error, `"opencode"`→error.
  - `TestHostLabel`: claude→`""`, copilot→`"Copilot"`.
  - `TestHostCapabilities`: claude SupportsKind true for all six kinds; copilot SupportsKind false for KindIdle and KindPlan, true otherwise; claude CanAnswer true for permission/question/plan, false for idle/finished; copilot CanAnswer true only for KindPermission.
  - `TestClaudeAdapterMatchesParseInput`: for every existing `testdata/*.json` without the `copilot_` prefix, `AdapterFor(HostClaude).Parse` equals `ParseInput` (reflect.DeepEqual) and `.Host == ""`.
  - `TestCopilotAdapter` (table over the six fixtures), asserting: `Host == HostCopilot`; notification_permission → `HookEventName "Notification"`, `NotificationType "permission_prompt"`, `SessionID "c0ffee-1"` (fixture uses camelCase `sessionId`), `Message` set; notification_elicitation → `NotificationType "elicitation_dialog"`; pretooluse_askuser → `ToolName "AskUserQuestion"`, `ToolInput` holds `questions`; stop → `HookEventName "Stop"`, `TranscriptPath` set, `LastAssistantMessage ""`, `BackgroundTasks` nil; permissionrequest_snake (`tool_name "Bash"`, `tool_input` object) and permissionrequest_camel (`toolName "bash"`, `toolArgs` as a JSON *string* `"{\"command\":\"ls\"}"`) → `ToolName` as given, `ToolInput` compacts to `{"command":"ls"}`.
  - `TestCopilotAdapterSnakeWins`: payload with both `session_id:"a"` and `sessionId:"b"` → `"a"`.
  - `TestCopilotAdapterLimits`: >1 MiB input → error; invalid JSON → error.
  - `TestBuildCopiesHost`: `Build(KindFinished, HookInput{Host: HostCopilot}, now).Host == HostCopilot`; and `json.Marshal(Build(KindFinished, HookInput{}, now))` contains no `"host"` key.
- [ ] **Step 2: Run** `go test ./internal/event/...` → FAIL (undefined: Host, ParseHost, AdapterFor).
- [ ] **Step 3: Implement** the Interfaces above. Copilot parse: decode with the same 1 MiB cap into an intermediate struct holding both spellings for each field (`session_id`/`sessionId`, `hook_event_name`, `cwd`, `transcript_path`/`transcriptPath`, `message`, `title`, `notification_type`, `tool_name`/`toolName`, `tool_input`/`toolInput`/`toolArgs` as `json.RawMessage`, `tool_use_id`/`toolUseId`, `prompt`); snake_case wins; if the chosen tool input is a JSON string whose content is a valid JSON object, replace it with that object. `ParseInput` itself is not modified.
- [ ] **Step 4: Run** `go test -race ./internal/event/...` → PASS.
- [ ] **Step 5: Commit** `feat(event): add host type and per-host input adapters`.

### Task 2: Per-host respond-seen state

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 1. Why this model: small mechanical addition with exact signatures.

**Files:** Modify `internal/state/state.go` (State :193-216), `internal/state/state_test.go`.

**Interfaces:**
- Produces: field `RespondSeenByHost map[string]time.Time` with tag `json:"respond_seen_by_host,omitempty"`; `func (s *State) MarkRespondSeen(host string, now time.Time)`; `func (s State) RespondActiveFor(host string, now time.Time) bool`. Host `""` or `"claude"` reads/writes the existing `RespondSeen`; any other host uses the map (created on first write). Not pruned.

**Done when:** `go test -race ./internal/state/...` passes.

- [ ] **Step 1: Write failing test** `TestRespondSeenPerHost`: after `MarkRespondSeen("copilot", now)`: `RespondActiveFor("copilot", now)` true, `RespondActiveFor("claude", now)` false, `RespondActive(now)` false, `RespondSeen.IsZero()` true. After `MarkRespondSeen("claude", now)`: `RespondSeen == now`, `RespondActiveFor("", now)` true. `RespondActiveFor("copilot", now.Add(RespondFresh))` false. A `State{}` round-tripped through `json.Marshal` contains no `respond_seen_by_host` key; `Prune` leaves the map untouched.
- [ ] **Step 2: Run** `go test ./internal/state/...` → FAIL (undefined MarkRespondSeen).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race ./internal/state/...` → PASS.
- [ ] **Step 5: Commit** `feat(state): track respond-hook freshness per host`.

### Task 3: Copilot install functions and plugin files

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: file ownership rules and exec-form rendering need care.

**Files:**
- Create: `internal/install/copilot.go`, `internal/install/copilot_test.go`, `plugin.json`, `com.github.copilot/hooks/hooks.json`
- Modify: `.github/workflows/tag.yml` (version check near :57)

**Interfaces:**
- Consumes: `Entry` type (`install.go`), `DefaultBinary`, `KindRespond`, `KindToolDone`, existing atomic-write helper (`install.go:722`).
- Produces:
  - `func CopilotEntries() []Entry` returning, in this order: `{"Notification","permission_prompt","permission"}`, `{"Notification","elicitation_dialog","question"}`, `{"PreToolUse","AskUserQuestion","question"}`, `{"Stop","","finished"}`, `{"UserPromptSubmit","","turn-start"}`, `{"SessionStart","","session-start"}`, `{"PermissionRequest","*",KindRespond}`, `{"PostToolUse","*",KindToolDone}`, `{"PostToolUseFailure","*",KindToolDone}`.
  - `func CopilotPath() (string, error)`: `$COPILOT_HOME/hooks/hookbell.json` if `COPILOT_HOME` is set, else `<os.UserHomeDir()>/.copilot/hooks/hookbell.json`.
  - `func RenderCopilot(binary string) ([]byte, error)`: `{"version":1,"hooks":{<Event>:[<handler>,…]}}`, events in first-appearance order of `CopilotEntries`, handlers in entry order, 2-space indent, trailing newline. Handler: `"type":"command"`, then `"command":"hookbell hook --host copilot <kind>"` when `binary == DefaultBinary`, else `"exec":<binary>,"args":["hook","--host","copilot",<kind>]`; `"timeoutSec"`: 3600 for respond, 10 otherwise; `"matcher"` only when non-empty.
  - `type CopilotStatus int` with `CopilotMissing`, `CopilotCurrent`, `CopilotStale`, `CopilotForeign`.
  - `func InspectCopilot(path string) (CopilotStatus, error)`: Missing if the file does not exist; Foreign if it does not parse or holds any handler that is not a hookbell Copilot handler (shell form exactly `<…/>hookbell hook --host copilot <kind>`, or exec whose base name is `hookbell`/`hookbell.exe` with args `["hook","--host","copilot",<kind>]`); Current if the (event, matcher, kind, timeoutSec) set equals `CopilotEntries`; else Stale.
  - `func InstallCopilot(path, binary string, dryRun bool, w io.Writer) error`: Foreign → error `"<path> exists and is not a hookbell hook file; not overwriting"`; content already equal to `RenderCopilot(binary)` → print `"hookbell: <path> is already up to date"` and do nothing; otherwise print `"hookbell: writing <path>"` (and with dryRun print the rendered file and stop); create parent dirs with 0700, write atomically with mode 0600.
  - `func UninstallCopilot(path string, dryRun bool, w io.Writer) error`: Missing → print `"hookbell: nothing to remove at <path>"`; Foreign → error, file left alone; else print `"hookbell: removing <path>"` and (unless dryRun) delete it.
  - `func CopilotPluginInstalled() bool`: true if any `plugin.json` within depth 4 under `<copilot home>/installed-plugins/` has `"name": "hookbell"`; false on any error.
- Plugin files: `plugin.json` = `{"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"hookbell","version":<same as .claude-plugin/plugin.json>,"description":"Phone alerts via Slack and/or Telegram when GitHub Copilot needs you. Requires the hookbell binary on PATH.","author":{"name":"Robenie Fernandez"},"homepage":"https://github.com/robbydf/claude-hookbell","repository":"https://github.com/robbydf/claude-hookbell","license":"MIT","keywords":["notifications","slack","telegram","hooks","copilot"]}`; `com.github.copilot/hooks/hooks.json` = `RenderCopilot("hookbell")` byte for byte.
- `tag.yml`: add the same version check for `plugin.json` as for `.claude-plugin/plugin.json`.

**Done when:** `go test -race ./internal/install/...` passes; `git diff hooks/hooks.json internal/install/install.go` is empty.

- [ ] **Step 1: Write failing tests** in `copilot_test.go`: `TestRenderCopilotDefault` (golden: compare to `../../com.github.copilot/hooks/hooks.json`); `TestRenderCopilotExec` (binary `/opt/bin/hookbell` → every handler has `exec` `/opt/bin/hookbell`, `args` `["hook","--host","copilot",<kind>]`, no `command`); `TestRenderCopilotTimeouts` (respond 3600, others 10, no `async` key anywhere); `TestCopilotPath` (with `COPILOT_HOME=/x` → `/x/hooks/hookbell.json`; unset → ends with `.copilot/hooks/hookbell.json`); `TestInstallCopilotIdempotent` (two installs into a temp dir: second prints "already up to date", file mode 0600, content = render); `TestInstallCopilotRefusesForeign` (pre-existing file with a user hook → error, file unchanged); `TestInstallCopilotDryRun` (no file created); `TestInspectCopilot` (Missing / Current / Stale (respond timeout 30) / Foreign); `TestUninstallCopilot` (removes current file; refuses foreign; Missing prints nothing-to-remove); `TestCopilotPluginInstalled` (temp `COPILOT_HOME` with `installed-plugins/m/hookbell/plugin.json` name hookbell → true; name other → false; no dir → false); `TestCopilotPluginManifest` (root `plugin.json` parses, `$schema` as above, `name` "hookbell", `version` equals `.claude-plugin/plugin.json` version).
- [ ] **Step 2: Run** `go test ./internal/install/...` → FAIL (undefined RenderCopilot).
- [ ] **Step 3: Implement** functions and create the two plugin files and the tag.yml check.
- [ ] **Step 4: Run** `go test -race ./internal/install/...` → PASS.
- [ ] **Step 5: Commit** `feat(install): add Copilot hook file and plugin`.

### Task 4: "App:" line in alerts

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 2. Why this model: applies one pattern in three files.

**Files:** Modify `internal/channel/channel.go` (`Rendered` :70ish, `Fields` :93), `internal/channel/slack/slack.go` (`render` :345), `internal/channel/telegram/telegram.go` (`render` :440), and their `_test.go` files.

**Interfaces:**
- Consumes: `Alert.Host`, `Host.Label()` (Task 1).
- Produces: `Rendered.App string`, set by `Fields` at every level to `a.Host.Label()`.

**Done when:** `go test -race ./internal/channel/...` passes with existing assertions unchanged.

- [ ] **Step 1: Write failing tests:** `TestFieldsApp` (channel): Host copilot → `App "Copilot"` at minimal, summary and full; Host "" → `App ""`. Slack and Telegram `render` tests: copilot alert text contains `"Project: p\nApp: Copilot\n"` (Telegram) / `"Project: p\nApp: Copilot"` followed by the next field (Slack); Claude alert text contains no `"App:"`.
- [ ] **Step 2: Run** `go test ./internal/channel/...` → FAIL.
- [ ] **Step 3: Implement:** in both renderers, right after writing the Project line: `if r.App != "" { b.WriteString("\nApp: " + esc(r.App)) }`. Slack fallback text unchanged.
- [ ] **Step 4: Run** `go test -race ./internal/channel/...` → PASS.
- [ ] **Step 5: Commit** `feat(channel): show the app for non-Claude alerts`.

### Task 5: Copilot decision encoding

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: emits permission-granting output.

**Files:** Modify `internal/reply/reply.go` (after `Decision` :353), `internal/reply/reply_test.go`.

**Interfaces:**
- Consumes: `event.Host`, `event.HostCopilot` (Task 1); existing `Decision`, `ChoiceAllow`, `ChoiceDeny`, `DenyMessage`.
- Produces: `func DecisionFor(h event.Host, kind event.Kind, input json.RawMessage, choice string) ([]byte, error)`.

**Done when:** `go test -race ./internal/reply/...` passes; `Decision` unchanged.

- [ ] **Step 1: Write failing test** `TestDecisionForCopilot`: (copilot, permission, allow) → exactly `{"behavior":"allow"}`; (copilot, permission, deny) → `{"behavior":"deny","message":<DenyMessage>}`; (copilot, permission, "maybe") → error; (copilot, question, any) → error; (copilot, plan, any) → error. `TestDecisionForClaudeDelegates`: for HostClaude and `""`, every row of the existing `TestDecision` table gives the same bytes/error as `Decision`.
- [ ] **Step 2: Run** `go test ./internal/reply/...` → FAIL.
- [ ] **Step 3: Implement:** copilot → marshal a struct `{Behavior string \`json:"behavior"\`; Message string \`json:"message,omitempty"\`}`; non-permission kinds → error; else `return Decision(kind, input, choice)`.
- [ ] **Step 4: Run** `go test -race ./internal/reply/...` → PASS.
- [ ] **Step 5: Commit** `feat(reply): encode Copilot permission decisions`.

### Task 6: Install/uninstall `--host` and doctor for Copilot

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: CLI wiring with exact messages.

**Files:** Modify `internal/cli/installcmd.go` (`runInstall` :17, `runUninstall` :99), `internal/cli/doctor.go` (call at :49, new func after `doctorHooks`); Create `internal/cli/copilot_install_test.go`.

**Interfaces:**
- Consumes: Task 3 functions; `event.ParseHost` (Task 1).
- Produces: `--host` flag on `install` and `uninstall`; `func doctorCopilot(r *report)`.

**Done when:** `go test -race ./internal/cli/...` passes with existing assertions unchanged.

- [ ] **Step 1: Write failing tests** (use `t.Setenv("COPILOT_HOME", t.TempDir())`):
  - `TestInstallHostCopilot`: `install --host copilot` writes `CopilotPath()` equal to `RenderCopilot("hookbell")`, exit 0, `~/.claude/settings.json` (via `CLAUDE_CONFIG_DIR` temp) untouched; `--binary` uses exec form with the absolute path.
  - `TestInstallHostCopilotRejectsSettings`: `install --host copilot --settings x` → exit 2, stderr mentions `--settings`.
  - `TestInstallUnknownHost`: `install --host opencode` → exit 2.
  - `TestInstallHostCopilotWarnsPlugin`: with a fake installed plugin → stdout contains `"the hookbell Copilot plugin is also installed"`.
  - `TestUninstallHostCopilot`: removes the file; exit 0.
  - `TestDoctorCopilot` table, asserting lines: no copilot home dir → no line starting `"copilot:"`; current file → `"✓ copilot: hooks installed"`; stale → `"! copilot: "` + `"out of date"`; foreign → `"! copilot: "` + `"not a hookbell hook file"`; missing + plugin → `"✓ copilot: hooks provided by the hookbell plugin"`; missing, no plugin → `"! copilot: no hookbell hooks"`; file + plugin → `"! copilot: both the hook file and the hookbell plugin are active"`.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'Copilot|UnknownHost'` → FAIL.
- [ ] **Step 3: Implement:** `fs.String("host", "claude", ...)`; validate with `event.ParseHost` (error → stderr, exit 2). Copilot branch: `--settings` set → exit 2; resolve binary exactly as the Claude branch does; `InstallCopilot(path, bin, *dry, stdout)`; PATH warning as today; plugin warning when `CopilotPluginInstalled()`. Claude branch unchanged. `doctorCopilot` runs only if the copilot home dir exists (`filepath.Dir(filepath.Dir(CopilotPath()))`), and is called right after `doctorHooks(r)`.
- [ ] **Step 4: Run** `go test -race ./internal/cli/...` → PASS.
- [ ] **Step 5: Commit** `feat(cli): install and doctor for GitHub Copilot`.

### Task 7: `hookbell hook --host` wiring

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` (subagent) · wave 3. Why this model: well-specified, but the review guards permission output and A2/A3.

**Files:** Modify `internal/cli/hook.go` (`runHook` :129, `hookParent` :187, `handledByRespond` :283, `readInput` :308, `enrichAlert` :613), `internal/cli/respond.go` (`runRespond`/`respond` :45-160, decision at :338, `runToolDone` :536); Create `internal/cli/copilot_hook_test.go`.

**Interfaces:**
- Consumes: Tasks 1, 2, 4, 5.
- Produces: `readInput(r io.Reader, h event.Host) (event.HookInput, error)` (uses `event.AdapterFor(h).Parse`); `handledByRespond(cfg, log, h event.Host, kind string, in event.HookInput, now time.Time) bool`; `hookParent`, `runRespond`, `runToolDone` gain an `h event.Host` parameter after `log`.

**Done when:** `go test -race ./internal/cli/...` passes with existing assertions unchanged (only mechanical call-site updates).

- [ ] **Step 1: Write failing tests** in `copilot_hook_test.go` (reuse the existing hook test helpers for config/state/fake channels):
  - `TestHookHostFlagOrder`: `hook --host copilot permission` and `hook permission --host copilot` both parse host copilot and kind permission.
  - `TestHookUnknownHost`: `hook --host nope permission` → exit 0, stdout empty, nothing sent, error logged.
  - `TestCopilotPermissionAlert`: fixture `copilot_notification_permission.json` → one alert, Kind permission, Host copilot, rendered text contains `"App: Copilot"`.
  - `TestCopilotIdleAndPlanIgnored`: `hook --host copilot idle` and `… plan` → nothing sent, exit 0.
  - `TestCopilotFinishedNoClaudeExtras`: `copilot_stop.json` → alert sent, `Account` empty even with `general.show_account` on, `SessionName` empty (transcript not read).
  - `TestCopilotRespondPermission`: replies active, phone answers allow → stdout exactly `{"behavior":"allow"}` + newline; deny → `{"behavior":"deny","message":…}`.
  - `TestCopilotRespondQuestionSilent`: `respond` with tool `AskUserQuestion` → stdout empty, exit 0, nothing sent.
  - `TestCopilotRespondSeenIsolated` (A3): after a copilot `respond` run, `state.RespondSeen` is zero and `RespondActiveFor("copilot")` true; a Claude `permission` alert is still sent (not suppressed); a copilot `permission` alert is suppressed; a copilot PreToolUse `question` alert is still sent.
  - `TestCopilotHookErrorsExitZero` (A2): invalid JSON and empty stdin for each copilot kind → exit 0, stdout empty.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'Copilot|HookHost|UnknownHost'` → FAIL.
- [ ] **Step 3: Implement:**
  - `runHook`: accept `--host <v>` anywhere in args (consume the value); `event.ParseHost` error → log, `drainInput(stdin)`, return 0.
  - `hookParent`: after the kind switch, `if !h.SupportsKind(event.Kind(kind)) { log.Debug("suppressed", "kind", kind, "reason", "unsupported by host"); drainInput(stdin); return }` (turn-start and session-start are always supported).
  - `handledByRespond`: for non-claude hosts return true only when `kind == "permission"` and `snap.RespondActiveFor(string(h), now)`; Claude branch unchanged except calling `RespondActiveFor("claude", now)`.
  - `respond`: replace `s.RespondSeen = time.Now()` with `s.MarkRespondSeen(string(h), time.Now())`; after `kind := reply.KindFor(in.ToolName)`, `if !h.CanAnswer(kind) { log.Debug(...); return nil }`; at :338 call `reply.DecisionFor(h, kind, in.ToolInput, out.Answer.Choice)`.
  - `enrichAlert`: when `a.Host != ""` skip `account.For` and `TranscriptTitle`.
- [ ] **Step 4: Run** `go test -race ./internal/cli/...` → PASS; `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(cli): hookbell hook --host copilot`.

### Task 8: Documentation

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 4. Why this model: user-facing prose that must match behaviour exactly.

**Files:** Create `docs/copilot.md`; Modify `README.md` (intro, a "GitHub Copilot" integration section, Documentation list), `docs/hooks.md` (a Copilot hooks table).

**Done when:** every command, path, flag and message quoted in the docs matches the code (reviewer checks against Tasks 3, 6, 7); README links resolve.

- [ ] **Step 1:** `docs/copilot.md` covers: supported surfaces (Copilot CLI documented; Copilot app via plugin, unverified for user-level hooks), the two install paths (`copilot plugin install robbydf/claude-hookbell` or `hookbell install --host copilot`, never both), the hook table (D10), what differs from Claude (no 💤 Waiting, no 📋 Plan, replies only for permissions, no session names or account line, "App: Copilot" line), `COPILOT_HOME`, `hookbell doctor` lines, uninstall.
- [ ] **Step 2:** README: one sentence in the intro that Copilot is supported, a short "GitHub Copilot" section linking `docs/copilot.md`, and the Documentation list entry. `docs/hooks.md`: Copilot hooks table.
- [ ] **Step 3: Commit** `docs: GitHub Copilot support`.

## Review focus

1. Copilot sends `tool_input` for PermissionRequest as a JSON string → unwrapped to the object so previews and question detection work (test added in Task 1).
2. A user's own `~/.copilot/hooks/hookbell.json` that isn't ours → install/uninstall refuse and leave it alone (test added in Task 3).
3. A Copilot `respond` run must not silence Claude's one-way permission alerts, and vice versa (test added in Task 7).
4. `--host` placed after the kind, or given an unknown value → still exits 0 with no output (test added in Task 7).
5. Copilot `Stop` with `general.show_account` on → no Claude account line (test added in Task 7).

## Verification

- [ ] Full test suite: `go test -race ./...`, expected all PASS; `go vet ./...` and `golangci-lint run` clean.
- [ ] `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` and `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./...` succeed.
- [ ] G1: Task 1 adapter tests; `git diff main -- internal/event/event.go` shows only the two Host fields and the `Build` copy.
- [ ] G2: Task 1 fixture tests + Task 7 alert tests. G3: Task 5 + `TestCopilotRespondPermission`. G4: Task 3 + Task 6 tests; `com.github.copilot/hooks/hooks.json` golden test. G5: `TestDoctorCopilot`. G6: Task 8 review.
- [ ] A1: `git diff main -- hooks/hooks.json .claude-plugin/` empty; no existing test assertion changed (reviewer checks `git diff main -- '*_test.go'` touches only call sites). A2: `TestCopilotHookErrorsExitZero`. A3: `TestCopilotRespondSeenIsolated`. A4: `git diff main -- go.mod go.sum` empty.
- [ ] Manual check: `COPILOT_HOME=$(mktemp -d) hookbell install --host copilot --dry-run` prints the file; real install then `hookbell doctor` shows `✓ copilot: hooks installed`; `echo '{"hook_event_name":"Notification","sessionId":"x","cwd":".","message":"m","notification_type":"permission_prompt"}' | hookbell hook --host copilot permission` with `hookbell test` channels configured delivers an alert with `App: Copilot`.
- [ ] Whole-branch review with review-code-loop (`sonnet`).

## Risks and open questions

- The Copilot app may not load user-level hooks (`~/.copilot/hooks/`); its docs only promise repo and plugin hooks. Mitigation: docs recommend the plugin for the app; `install --host copilot` is documented as CLI-proven.
- Copilot's real PermissionRequest/Notification input is unverified (no Copilot runtime here). Mitigation: the adapter accepts both spellings and string-wrapped tool input; failures degrade to plain alerts with fewer fields, never to a block (A2). First real-world test should be done by the user.
- Copilot might also load `.claude-plugin/plugin.json` + `hooks/hooks.json` when installing this repo; the root Agent Plugins `plugin.json` takes precedence per the docs. Risk: a Copilot version without Agent Plugins support would load the Claude hooks and alerts would lack `--host copilot`. Mitigation: documented; doctor can't detect it.
- Whether Claude Code tolerates a root `plugin.json` and a `com.github.copilot/` directory in its plugin repo is assumed (it reads `.claude-plugin/`). Mitigation: user checks the Claude plugin still installs after merge.
- Added beyond the agreed decisions, for you to accept or cut: the `tag.yml` version check for the root `plugin.json`; the Copilot install refusing to overwrite a foreign `hookbell.json`; skipping the Claude account line for Copilot alerts.

## Review

<!-- From Phase 6: the review-plan-loop report. One "Run" block per Phase 6 run, newest last; the Phase 8 gate reads the latest. -->

### Run 1

- **Rounds:** <N>/5 · **Reviewer:** `<opus / sonnet>`, agent ID `<id>` · **Verdict:** <APPROVED / CHANGES_REQUIRED>
- **Unresolved Critical/Important findings and disagreements:** <list, or "none">

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Important | <...> | Fixed / Rebutted: <why> / Deferred |

**Deferred Minor findings:** <list, or "none">
