---
plan-work-status: approved
---

# Multi-host support (event adapters + GitHub Copilot app): Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let hookbell send one-way phone alerts for GitHub Copilot sessions as well as Claude Code, through a per-host input-adapter seam that OpenCode can later plug into.

**Architecture:** `internal/event` gains a `Host` type and an `Adapter` interface (claude adapter = today's parser, new copilot adapter); the hook CLI takes `--host copilot` and threads the host to parsing, the respond-suppression check and the alert renderers. Copilot gets no phone replies. Copilot install/plugin/doctor live in new per-host functions beside the untouched Claude code.

**Tech stack:** Go 1.26 standard library only; existing packages `internal/{event,cli,install,channel}`; GitHub Actions + GoReleaser.

**Request:** "/plan-work Do your suggested tasks 1 and 2" — (1) split internal/event into an app-neutral Alert plus one input adapter per app (claude, copilot, opencode-ready); (2) add GitHub Copilot app support: new hooks.json/plugin, field mapping, a different idle signal, a new install target, doctor checks.

## Goals, non-goals, anti-goals

**Goals:**

- G1: `internal/event` split into the app-neutral `Alert` plus per-host input adapters (claude, copilot), with no behaviour change for Claude (proved by: Task 1 tests + unchanged existing suite)
- G2: `hookbell hook --host copilot <kind>` produces correct one-way alerts from Copilot payloads (proved by: Task 1 fixture tests, Task 5 CLI tests)
- G4: `hookbell install/uninstall --host copilot` and a Copilot plugin in this repo (proved by: Task 2 tests incl. plugin hooks.json golden test, Task 4 CLI tests)
- G5: `hookbell doctor` covers Copilot (proved by: Task 4 tests)
- G6: Docs: README + `docs/copilot.md` (proved by: Task 6 review)

(G3, phone replies for Copilot permissions, was dropped when D4 was revised; see N7.)

**Non-goals:**

- N1: OpenCode adapter or plugin (why: separate follow-up; only the seam now)
- N2: Answering Copilot questions/plans from the phone (why: Copilot permissionRequest has no updatedInput)
- N3: Synthesized idle alerts for Copilot (why: D3)
- N4: Copilot cloud agent support (why: non-interactive, no user to alert)
- N5: Publishing the Copilot plugin to a marketplace (why: later)
- N6: Session names for Copilot (why: Copilot exposes no session title)
- N7: Any phone replies for Copilot, including permissions (why: D4 revised; Copilot's permissionRequest fires before its own rules/auto-allow, so it would intercept nearly every tool call)

**Anti-goals:**

- A1: Claude behaviour or hook output changes in any way; existing tests and `hooks/hooks.json` unchanged (checked by: `go test -race ./...` with no edits to existing test files; `git diff main -- hooks/hooks.json .claude-plugin/` empty)
- A2: A Copilot hook blocks, denies, prints to stdout, or exits non-zero (checked by: Task 5 `TestCopilotHookErrorsExitZero`)
- A3: Copilot traffic suppresses Claude alerts or vice versa via shared state (checked by: Task 5 `TestCopilotNotSuppressedByClaudeRespond`)
- A4: No new runtime dependencies, no cgo (checked by: `git diff main -- go.mod go.sum` empty; CGO_ENABLED=0 cross-builds)

## Delegation at a glance

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | `event.Host`, `Adapter`, claude + copilot adapters, Host on HookInput/Alert | `sonnet` | `sonnet` | none | 1 |
| 2 | `install/copilot.go`, Copilot plugin files, tag.yml version check | `sonnet` | `sonnet` | none | 1 |
| 3 | "App:" line in rendered alerts | `haiku` | `sonnet` | 1 | 2 |
| 4 | `install`/`uninstall --host copilot` + `doctorCopilot` | `sonnet` | `sonnet` | 1, 2 | 2 |
| 5 | `hookbell hook --host` wiring in hook.go/respond.go | `sonnet` | `opus` (subagent) | 1, 3 | 3 |
| 6 | Docs: README, `docs/copilot.md`, `docs/hooks.md` | `sonnet` | `sonnet` | 1-5 | 4 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** 1 `haiku` · 5 `sonnet` · 0 `opus`. Tasks in the same wave run in parallel, and two tasks in a wave never touch the same file. Reviews always run in a separate subagent, never by the implementer reviewing its own work.

**Routing calls worth a second look:** Task 5 reviewer is `opus` because it guards the cross-host suppression and never-block anti-goals (A2, A3) in the hook entry point.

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
| D4 | Phone replies on Copilot | **Revised after review:** none. Copilot alerts are one-way only (🔐 Permission alerts come from the `Notification permission_prompt` hook, which fires only when Copilot really prompts) | Copilot runs `permissionRequest` before its rules/session approvals/auto-allow, so a reply hook would intercept nearly every tool call and stall the agent while away; sandbox-bypass requests ignore a hook allow |
| D5 | Copilot install target | `~/.copilot/hooks/hookbell.json` (honours `COPILOT_HOME`), owned wholly by hookbell: install writes it, uninstall deletes it | No merge into user settings; user-level hooks dir is documented |
| D6 | Copilot plugin packaging | In this repo: root `plugin.json` (Agent Plugins 1.0 schema) + `com.github.copilot/hooks/hooks.json` | `copilot plugin install robbydf/claude-hookbell` works; Claude Code ignores these files |
| D7 | Doctor for Copilot | Check hook file present and current; warn on duplicate (hook file + plugin both active). No disableAllHooks check | User choice |
| D8 | OpenCode readiness | Adapter seam only: host type + per-host adapter, claude and copilot implementations; no OpenCode code | Keep scope tight |
| D9 | Copilot plugin detection for doctor (fact) | Best effort: look for an installed plugin named `hookbell` under `~/.copilot/installed-plugins/` (`config.json` holds metadata but is internal state) | Docs: cli-config-dir-reference |
| D10 | Copilot hook set (follows D3/D4, facts) | Notification permission_prompt→permission, Notification elicitation_dialog→question, PreToolUse AskUserQuestion→question, Stop→finished, UserPromptSubmit→turn-start, SessionStart→session-start, PostToolUse/PostToolUseFailure →tool-done with **no matcher** (Copilot compiles these matchers as native regex, where `*` is invalid; needed so a held question alert is dropped when answered in the terminal). No idle, no plan, no PermissionRequest. All timeoutSec 10 | Derived from docs + D4 |
| D11 | Commit per task? | Yes: one commit per verified task on `claude/inspiring-bell-pxaxl2`, push + draft PR at the end | User choice |
| D12 | Respond-seen suppression across hosts (follows A3, D4) | `handledByRespond` returns false for every non-Claude host, so Copilot one-way alerts are never silenced by Claude's `RespondSeen`; no state change | Copilot has no respond hook |
| D13 | Show which app sent an alert | Add an "App: Copilot" field line for non-Claude hosts only; Claude alerts byte-identical | User choice |
| D14 | When to push | Commit locally per task; push only when the work is done or CI verification is needed | User: conserve GitHub Actions minutes |
| D15 | Minimal test churn (follows A1) | Keep `readInput(r)` as the Claude wrapper and add `readHostInput(r, h)`; keep `enrichAlert`/`respond` signatures; only `hookParent`, `runToolDone`, `handledByRespond` gain `h`, and none is called from tests | Existing test files stay unedited |
| D16 | Version bump (added during implementation) | Bump `.claude-plugin/plugin.json`, root `plugin.json` and the `TestPluginManifest` pin from 0.5.0 to 0.6.0 (commit 8a2ef1d) | User asked mid-implementation: latest release is v0.5.0 and the version was not bumped. A deliberate exception to A1/D15 for these three lines only |

## Design alternatives

**Explored with design-alternatives:** yes, 3 designs (sonnet subagents); user picked the recommended hybrid

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: Minimal switches | minimal surface | Alias fields on HookInput + `Host` value; switches in parse, respond, Decision, state, install | ~8 files, tiny diffs | Switch sprawl per host; HookInput grows Alt fields; no real seam for OpenCode | Rejected: fails G1 in spirit; its proportion folded into Hybrid |
| B: Host interface | ports & adapters | New `internal/host{,/claude,/copilot,/hosts}`; 6-method `Host` + 4-method `Installer` | Callers never name a host; OpenCode = one package | 3 packages, cycle avoidance, pass-through Claude adapter, moving `doctorHooks` risks A1 | Rejected as a whole; parse-adapter seam folded into Hybrid |
| C: Data profiles | data-driven | One `Profile` per host (aliases, entries, caps, enums) read by a generic path | Host = table row | Aliases can't express transforms (needs `Normalize` escape hatch); god-struct risk | Rejected |
| **Hybrid** | real seam only where it varies | `event.Host` + `event.Adapter` (claude, copilot); `install/copilot.go`; new `doctorCopilot` | Real seam (2 adapters, OpenCode third); Claude paths untouched; no new packages | Install/doctor stay per-host functions, not abstracted | **Chosen** |

**Chosen design:** Parsing is the seam that varies, so it gets a real interface; everything else gets per-host functions beside the untouched Claude code.
- `internal/event/host.go`: `type Host string`; `HostClaude Host = "claude"`, `HostCopilot Host = "copilot"`; `ParseHost(s string) (Host, error)` ("" or "claude" → HostClaude, "copilot" → HostCopilot, anything else → error); `(h Host) Label() string` ("" for claude, "Copilot" for copilot); `(h Host) SupportsKind(k Kind) bool` (copilot: false for KindIdle and KindPlan; else true). `type Adapter interface { Host() Host; Parse(r io.Reader) (HookInput, error) }`; `AdapterFor(h Host) Adapter`.
- `internal/event/claude.go`: `claudeAdapter.Parse` calls today's `ParseInput`, which stays unchanged as the Claude entry point.
- `internal/event/copilot.go`: `copilotAdapter.Parse` decodes (same 1 MiB cap) into an intermediate struct accepting both spellings (`session_id`/`sessionId`, `tool_name`/`toolName`, `tool_input`/`toolInput`/`toolArgs`, `transcript_path`/`transcriptPath`, `hook_event_name`, `notification_type`, `message`, `title`, `cwd`, `prompt`); snake_case wins when both are present; a `tool_input` that is a JSON string holding an object is unwrapped to the object; Claude-only fields stay zero; sets `Host = HostCopilot`.
- `HookInput` gains `Host Host` (`json:"-"`); `Alert` gains `Host Host` (`json:"host,omitempty"`); `Build` copies `in.Host`. The claude adapter leaves Host "" so Claude alerts serialise byte-identically.
- `internal/channel`: `Rendered` gains `App string`, set by `Fields` from `a.Host.Label()`; each channel prints an `App: <label>` line only when non-empty.
- `internal/install/copilot.go`: `CopilotEntries() []Entry`, `CopilotHome() (string, error)`, `CopilotPath() (string, error)`, `RenderCopilot(binary string) ([]byte, error)`, `InstallCopilot(path, binary string, dryRun bool, w io.Writer) error`, `UninstallCopilot(path string, dryRun bool, w io.Writer) error`, `InspectCopilot(path string) (CopilotStatus, error)`, `CopilotPluginInstalled() bool`. Claude merge code untouched.
- `internal/cli`: `--host` parsed once in `runHook`, `runInstall`, `runUninstall`; under copilot, `respond` is a no-op (drain, exit 0) and `handledByRespond` is false; `doctorCopilot` added beside the unchanged `doctorHooks`.

## Prototype

Skipped: the only open question (the real PermissionRequest/Notification input the Copilot desktop app sends) needs a signed-in Copilot app, which this environment can't run; the adapter accepts both spellings instead (see Risks).

## Global constraints

- Go version floor stays as in `go.mod` (1.26); standard library only; `go.mod`/`go.sum` unchanged; builds with `CGO_ENABLED=0`.
- Every `hookbell hook` invocation exits 0. Under `--host copilot` nothing is ever printed to stdout. Claude behaviour (including `respond` decisions) is unchanged.
- Claude paths byte-identical: `hooks/hooks.json`, `.claude-plugin/`, `install.Entries`, `install.Merge/Unmerge/Inspect`, `event.ParseInput`, `reply.*`, `state.*`, `doctorHooks`, `respond`'s Claude flow. **No existing `_test.go` file is edited** (D15); all new tests go in new files.
- Host flag: `--host <claude|copilot>`; absent = claude. In `hookbell hook`: accepted anywhere in args; last occurrence wins; a trailing `--host` with no value counts as an unknown host; unknown host → log error, `drainInput(stdin)`, exit 0. In `install`/`uninstall`: unknown host → stderr message, exit 2.
- Copilot hook commands: shell form `hookbell hook --host copilot <kind>`; exec form `{"exec":"<abs path>","args":["hook","--host","copilot","<kind>"]}`. `timeoutSec` 10 everywhere. No `async` field.
- Label text: `Copilot`. Field line: `App: Copilot`, placed directly after the `Project:` line.
- Run `gofmt -l .` (empty), `go vet ./...`, `go test -race ./...` and `golangci-lint run` before every commit.
- Commit per task (D11) on `claude/inspiring-bell-pxaxl2`; do not push per task (D14); message `<type>: <summary>` ending with the session's Co-Authored-By/Claude-Session trailers.

## File structure

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `internal/event/host.go` | Create | `Host` type, `ParseHost`, `Label`, `SupportsKind`, `Adapter`, `AdapterFor` |
| `internal/event/claude.go` | Create | `claudeAdapter` (delegates to `ParseInput`) |
| `internal/event/copilot.go` | Create | `copilotAdapter`: Copilot payload → `HookInput` |
| `internal/event/event.go` | Modify | `Host` field on `HookInput` and `Alert`; `Build` copies it |
| `internal/event/host_test.go` | Create | Host/adapter tests |
| `internal/event/testdata/copilot_*.json` | Create | Copilot fixtures (listed in Task 1) |
| `internal/install/copilot.go` | Create | Copilot entries, path, render, install, uninstall, inspect, plugin detection |
| `internal/install/copilot_test.go` | Create | Tests incl. plugin hooks.json golden and manifest checks |
| `plugin.json` | Create | Copilot Agent Plugins 1.0 manifest |
| `com.github.copilot/hooks/hooks.json` | Create | Copilot plugin hooks (= `RenderCopilot("hookbell")`) |
| `.github/workflows/tag.yml` | Modify | Also check root `plugin.json` version |
| `internal/channel/channel.go` | Modify | `Rendered.App`; `Fields` sets it |
| `internal/channel/slack/slack.go`, `internal/channel/telegram/telegram.go` | Modify | Print `App:` line |
| `internal/channel/app_test.go`, `internal/channel/slack/app_test.go`, `internal/channel/telegram/app_test.go` | Create | App line tests |
| `internal/cli/installcmd.go`, `internal/cli/doctor.go` | Modify | `--host` for install/uninstall; `doctorCopilot` |
| `internal/cli/copilot_install_test.go` | Create | CLI install/uninstall/doctor tests for Copilot |
| `internal/cli/hook.go`, `internal/cli/respond.go` | Modify | `--host` parsing and threading |
| `internal/cli/copilot_hook_test.go` | Create | CLI hook tests for Copilot |
| `README.md`, `docs/copilot.md`, `docs/hooks.md` | Modify / Create / Modify | User docs |

## Tasks

### Task 1: Host type and input adapters

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: well-specified parsing with several edge cases.

**Files:**
- Create: `internal/event/host.go`, `internal/event/claude.go`, `internal/event/copilot.go`, `internal/event/host_test.go`
- Create fixtures in `internal/event/testdata/`: `copilot_notification_permission.json` (camelCase `sessionId`, numeric `timestamp`), `copilot_notification_elicitation.json`, `copilot_pretooluse_askuser.json` (snake_case, ISO-string `timestamp`), `copilot_stop.json`, `copilot_posttooluse.json` (snake_case, `tool_name "ask_user"`, `tool_result` object), `copilot_camel_toolargs.json` (`toolName "bash"`, `toolArgs` as a JSON *string* `"{\"command\":\"ls\"}"`, numeric `timestamp`, `toolResult` object)
- Modify: `internal/event/event.go` (`Alert` :31, `HookInput` :50, `Build` :126)

**Interfaces:**
- Consumes: existing `ParseInput(io.Reader) (HookInput, error)`, `Build`, `Kind*` consts.
- Produces: `type Host string`; `const HostClaude Host = "claude"`; `const HostCopilot Host = "copilot"`; `func ParseHost(s string) (Host, error)`; `func (h Host) Label() string`; `func (h Host) SupportsKind(k Kind) bool`; `type Adapter interface { Host() Host; Parse(r io.Reader) (HookInput, error) }`; `func AdapterFor(h Host) Adapter`; `HookInput.Host Host` (`json:"-"`); `Alert.Host Host` (`json:"host,omitempty"`).

**Done when:** `go test -race ./internal/event/...` passes; `event_test.go` unedited.

- [ ] **Step 1: Write failing tests** in `host_test.go`:
  - `TestParseHost`: `""`→HostClaude, `"claude"`→HostClaude, `"copilot"`→HostCopilot; `"Copilot"`, `"opencode"` → error.
  - `TestHostLabel`: HostClaude→`""`, HostCopilot→`"Copilot"`.
  - `TestHostSupportsKind`: HostClaude true for KindPermission, KindIdle, KindQuestion, KindPlan, KindFinished, KindTurnStart; HostCopilot false for KindIdle and KindPlan, true for the other four.
  - `TestClaudeAdapterMatchesParseInput`: for every `testdata/*.json` not prefixed `copilot_`, `AdapterFor(HostClaude).Parse` equals `ParseInput` (reflect.DeepEqual) and `.Host == ""`.
  - `TestCopilotAdapter` (table over the six fixtures): all → `Host == HostCopilot`, no error; notification_permission → `HookEventName "Notification"`, `NotificationType "permission_prompt"`, `SessionID` taken from `sessionId`, `Message` non-empty; notification_elicitation → `NotificationType "elicitation_dialog"`; pretooluse_askuser → `ToolName "AskUserQuestion"`, `ToolInput` contains `questions`; stop → `HookEventName "Stop"`, `TranscriptPath` non-empty, `LastAssistantMessage ""`, `BackgroundTasks` nil, `SessionTitle ""`; posttooluse → `ToolName "AskUserQuestion"` (mapped from `ask_user`); camel_toolargs → `ToolName "Bash"` (mapped from `bash`), compacted `ToolInput == {"command":"ls"}`.
  - `TestCopilotToolNameMapping`: table over every runtime name in the mapping plus `ask_user`→`AskUserQuestion` and an unknown `run_program`→`run_program`.
  - `TestCopilotAdapterSnakeWins`: `{"session_id":"a","sessionId":"b"}` → `SessionID "a"`.
  - `TestCopilotAdapterLimits`: input over 1 MiB → error; `not json` → error.
  - `TestBuildCopiesHost`: `Build(KindFinished, HookInput{Host: HostCopilot}, now).Host == HostCopilot`; `json.Marshal(Build(KindFinished, HookInput{}, now))` has no `"host"` key.
- [ ] **Step 2: Run** `go test ./internal/event/...` → FAIL (undefined: ParseHost, AdapterFor).
- [ ] **Step 3: Implement.** Copilot parse: same 1 MiB cap; decode into an intermediate struct holding both spellings (`session_id`/`sessionId`, `hook_event_name`, `cwd`, `transcript_path`/`transcriptPath`, `message`, `title`, `notification_type`, `tool_name`/`toolName`, `tool_input`/`toolInput`/`toolArgs` as `json.RawMessage`, `tool_use_id`/`toolUseId`, `prompt`); do **not** declare `timestamp`, `tool_result`/`toolResult`, `error` or any other field (their types differ between formats); snake_case wins; when the chosen tool input is a JSON string whose content is a valid JSON object, use that object; map Copilot runtime tool names to Claude names (`bash`/`powershell`→`Bash`, `view`→`Read`, `create`→`Write`, `edit`/`str_replace_editor`/`apply_patch`→`Edit`, `grep`/`rg`→`Grep`, `glob`→`Glob`, `web_fetch`→`WebFetch`, `web_search`→`WebSearch`, `ask_user`→`AskUserQuestion`, `update_todo`→`TodoWrite`, `task`→`Agent`; unknown names unchanged), because only PascalCase PreToolUse payloads are documented to use Claude names. `ParseInput` itself is not modified.
- [ ] **Step 4: Run** `go test -race ./internal/event/...` → PASS.
- [ ] **Step 5: Commit** `feat(event): add host type and per-host input adapters`.

### Task 2: Copilot install functions and plugin files

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: file-ownership rules and exec-form rendering need care.

**Files:**
- Create: `internal/install/copilot.go`, `internal/install/copilot_test.go`, `plugin.json`, `com.github.copilot/hooks/hooks.json`
- Modify: `.github/workflows/tag.yml` (beside the version check at :57)

**Interfaces:**
- Consumes: `Entry` (`install.go`), `DefaultBinary`, `KindToolDone`, `writeAtomic(path string, data []byte, existed bool) error` (`install.go:722`; it creates dirs with 0755, keeps an existing file's mode, new files 0600).
- Produces:
  - `func CopilotEntries() []Entry`, in order: `{"Notification","permission_prompt","permission"}`, `{"Notification","elicitation_dialog","question"}`, `{"PreToolUse","AskUserQuestion","question"}`, `{"Stop","","finished"}`, `{"UserPromptSubmit","","turn-start"}`, `{"SessionStart","","session-start"}`, `{"PostToolUse","",KindToolDone}`, `{"PostToolUseFailure","",KindToolDone}` (empty matcher: Copilot treats PostToolUse matchers as native regex and `*` is invalid).
  - `func CopilotHome() (string, error)`: `$COPILOT_HOME` if set, else `<os.UserHomeDir()>/.copilot`.
  - `func CopilotPath() (string, error)`: `<CopilotHome>/hooks/hookbell.json`.
  - `func RenderCopilot(binary string) ([]byte, error)`: `{"version":1,"hooks":{<Event>:[<handler>,…]}}`, events in first-appearance order of `CopilotEntries`, handlers in entry order, 2-space indent, trailing newline. Handler keys in order: `"type":"command"`; then `"command":"hookbell hook --host copilot <kind>"` when `binary == DefaultBinary`, else `"exec":<binary>,"args":["hook","--host","copilot",<kind>]`; `"timeoutSec":10`; `"matcher"` only when non-empty.
  - `type CopilotStatus int` with `CopilotMissing`, `CopilotCurrent`, `CopilotStale`, `CopilotForeign`.
  - `func InspectCopilot(path string) (CopilotStatus, error)`: Missing if absent; Foreign if it doesn't parse or holds any handler that isn't a hookbell Copilot handler (shell form whose command is exactly `<dir/>hookbell hook --host copilot <kind>` or `hookbell hook --host copilot <kind>`, or exec whose base name is `hookbell`/`hookbell.exe` with args `["hook","--host","copilot",<kind>]`); Current if its (event, matcher, kind, timeoutSec) multiset equals `CopilotEntries` with timeoutSec 10; else Stale. Read errors other than not-exist are returned.
  - `func InstallCopilot(path, binary string, dryRun bool, w io.Writer) error`: Foreign → error `"<path> exists and is not a hookbell hook file; not overwriting"`; bytes already equal `RenderCopilot(binary)` → print `"hookbell: <path> is already up to date\n"`, no write; else print `"hookbell: writing <path>\n"`, with dryRun also print the rendered file and stop; otherwise `os.MkdirAll(filepath.Dir(path), 0o700)` then `writeAtomic(path, data, existed)`.
  - `func UninstallCopilot(path string, dryRun bool, w io.Writer) error`: Missing → print `"hookbell: nothing to remove at <path>\n"`; Foreign → error as above, file untouched; else print `"hookbell: removing <path>\n"` and delete unless dryRun.
  - `func CopilotPluginInstalled() bool`: true if any `plugin.json` within 4 directory levels under `<CopilotHome>/installed-plugins/` has `"name":"hookbell"`; false on any error or if the dir is missing.
- `plugin.json` (root): `{"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json","name":"hookbell","version":<same as .claude-plugin/plugin.json>,"description":"Phone alerts via Slack and/or Telegram when GitHub Copilot needs you. Requires the hookbell binary on PATH.","author":{"name":"Robenie Fernandez"},"homepage":"https://github.com/robbydf/claude-hookbell","repository":"https://github.com/robbydf/claude-hookbell","license":"MIT","keywords":["notifications","slack","telegram","hooks","copilot"]}`.
- `com.github.copilot/hooks/hooks.json` = `RenderCopilot("hookbell")` byte for byte.
- `tag.yml`: add the same version check for `plugin.json` as for `.claude-plugin/plugin.json`.

**Done when:** `go test -race ./internal/install/...` passes; `git diff main -- hooks/hooks.json internal/install/install.go internal/install/install_test.go` is empty.

- [ ] **Step 1: Write failing tests** in `copilot_test.go`: `TestRenderCopilotDefault` (equals `../../com.github.copilot/hooks/hooks.json`); `TestRenderCopilotExec` (binary `/opt/bin/hookbell` → every handler has `exec` `/opt/bin/hookbell`, `args` `["hook","--host","copilot",<kind>]`, no `command`); `TestRenderCopilotShape` (`version` 1; every `timeoutSec` 10; no `async`; no `PermissionRequest` key; event order as listed; no `matcher` on PostToolUse/PostToolUseFailure/Stop/UserPromptSubmit/SessionStart); `TestRenderCopilotMatchersCompile` (every emitted matcher on events other than `PreToolUse` compiles with `regexp.Compile("^(?:" + m + ")$")`); `TestCopilotPath` (`COPILOT_HOME=/x` → `/x/hooks/hookbell.json`; unset with `HOME` temp → `<HOME>/.copilot/hooks/hookbell.json`); `TestInstallCopilotFresh` (temp path in a non-existent dir → file created, mode 0600, parent dir mode 0700, content = render); `TestInstallCopilotIdempotent` (second install prints "already up to date", file unchanged); `TestInstallCopilotRefusesForeign` (pre-existing file with a user `bash` hook → error, bytes unchanged); `TestInstallCopilotDryRun` (no file created, output contains `"version": 1`); `TestInspectCopilot` (Missing / Current / Stale (one handler with `timeoutSec` 30) / Foreign / exec form with `/usr/local/bin/hookbell` → Current); `TestUninstallCopilot` (removes current file; refuses foreign; missing prints "nothing to remove"; dry run keeps the file); `TestCopilotPluginInstalled` (temp `COPILOT_HOME` with `installed-plugins/m/hookbell/plugin.json` name hookbell → true; name other → false; no dir → false); `TestCopilotPluginManifest` (root `plugin.json` parses; `$schema` as above; `name` "hookbell"; `version` equals `.claude-plugin/plugin.json` version; only Agent Plugins 1.0 keys).
- [ ] **Step 2: Run** `go test ./internal/install/...` → FAIL (undefined RenderCopilot).
- [ ] **Step 3: Implement** the functions, the two plugin files, and the tag.yml check.
- [ ] **Step 4: Run** `go test -race ./internal/install/...` → PASS.
- [ ] **Step 5: Commit** `feat(install): add Copilot hook file and plugin`.

### Task 3: "App:" line in alerts

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 2. Why this model: one field and one line applied in three files.

**Files:** Modify `internal/channel/channel.go` (`Rendered` struct, `Fields` :93), `internal/channel/slack/slack.go` (`render` :345), `internal/channel/telegram/telegram.go` (`render` :440). Create `internal/channel/app_test.go`, `internal/channel/slack/app_test.go`, `internal/channel/telegram/app_test.go`.

**Interfaces:**
- Consumes: `Alert.Host`, `Host.Label()` (Task 1).
- Produces: `Rendered.App string`, set by `Fields` at every level to `a.Host.Label()`.

**Done when:** `go test -race ./internal/channel/...` passes; existing channel test files unedited.

- [ ] **Step 1: Write failing tests:** `TestFieldsApp`: Host copilot → `App == "Copilot"` at minimal, summary and full; Host `""` → `App == ""`. Slack `TestRenderApp` and Telegram `TestRenderApp`: copilot alert with Project `p` and Branch `b` → text contains `"Project: p\nApp: Copilot\nBranch: b"`; Claude alert → no `"App:"`; Slack fallback text identical for both.
- [ ] **Step 2: Run** `go test ./internal/channel/...` → FAIL.
- [ ] **Step 3: Implement:** in both `render` funcs, right after the Project line: `if r.App != "" { b.WriteString("\nApp: " + esc(r.App)) }`.
- [ ] **Step 4: Run** `go test -race ./internal/channel/...` → PASS.
- [ ] **Step 5: Commit** `feat(channel): show the app for non-Claude alerts`.

### Task 4: Install/uninstall `--host` and doctor for Copilot

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: CLI wiring with exact messages.

**Files:** Modify `internal/cli/installcmd.go` (`runInstall` :17, `runUninstall` :99), `internal/cli/doctor.go` (call after `doctorHooks(r)` at :49; new func after `doctorHooks`). Create `internal/cli/copilot_install_test.go`.

**Interfaces:**
- Consumes: Task 2 functions; `event.ParseHost` (Task 1); existing `report` (`doctor.go:29`, methods `ok/warn/fail`), `resolveBinary`, `expandBinary`, `install.CheckBinaryName`.
- Produces: `--host` flag on `install`/`uninstall`; `func doctorCopilot(r *report)`.

**Done when:** `go test -race ./internal/cli/...` passes; existing cli test files unedited.

- [ ] **Step 1: Write failing tests** (`t.Setenv("COPILOT_HOME", t.TempDir())`, `CLAUDE_CONFIG_DIR` temp):
  - `TestInstallHostCopilot`: `install --host copilot` → exit 0, `CopilotPath()` bytes = `RenderCopilot("hookbell")`, Claude settings file not created; `install --host copilot --binary <temp>/hookbell` → exec form with that absolute path.
  - `TestInstallHostCopilotRejectsSettings`: `install --host copilot --settings x` and `uninstall --host copilot --settings x` → exit 2, stderr contains `--settings`.
  - `TestInstallUnknownHost`: `install --host opencode` and `uninstall --host opencode` → exit 2.
  - `TestInstallHostCopilotWarnsPlugin`: fake installed plugin → stdout contains `"the hookbell Copilot plugin is also installed"`.
  - `TestUninstallHostCopilot`: file removed, exit 0.
  - `TestDoctorCopilot` (table; asserts lines in doctor output): copilot home absent → no line containing `"copilot:"`; current → `"✓ copilot: hooks installed ("`; stale → `"! copilot: "` and `"out of date"` and `"hookbell install --host copilot"`; foreign → `"! copilot: "` and `"not a hookbell hook file"`; missing + plugin → `"✓ copilot: hooks provided by the hookbell plugin"`; missing, no plugin → `"! copilot: no hookbell hooks found"`; current + plugin → `"! copilot: both the hook file and the hookbell plugin are active"`.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'Copilot|UnknownHost'` → FAIL.
- [ ] **Step 3: Implement:** `fs.String("host", "claude", "app to install the hooks for: claude or copilot")`; validate with `event.ParseHost` (error → stderr `install: unknown --host "<v>"`, exit 2). Copilot branch (both commands): `--settings` given → stderr `<install|uninstall>: --settings does not apply to --host copilot`, exit 2; binary resolution identical to the Claude branch; `InstallCopilot(path, bin, *dry, stdout)`; same PATH warning; plugin warning `warning: the hookbell Copilot plugin is also installed; alerts would be sent twice. Remove the plugin or run \`hookbell uninstall --host copilot\`.` when `CopilotPluginInstalled()`. Claude branch byte-identical. `doctorCopilot`: return silently unless `CopilotHome()` exists as a directory; then emit exactly one line per the table (the both-active warning replaces the installed line).
- [ ] **Step 4: Run** `go test -race ./internal/cli/...` → PASS.
- [ ] **Step 5: Commit** `feat(cli): install and doctor for GitHub Copilot`.

### Task 5: `hookbell hook --host` wiring

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` (subagent) · wave 3. Why this model: specified wiring; the review guards A2/A3 at the hook entry point.

**Files:** Modify `internal/cli/hook.go` (`runHook` :129, `hookParent` :187, `handledByRespond` :283, `readInput` :308, `enrichAlert` :613), `internal/cli/respond.go` (`runToolDone` :536 and its `readInput` call :543). Create `internal/cli/copilot_hook_test.go`.

**Interfaces:**
- Consumes: Task 1 (`ParseHost`, `AdapterFor`, `SupportsKind`, `Alert.Host`), Task 3 (App line, for assertions).
- Produces (D15): `func readHostInput(r io.Reader, h event.Host) (event.HookInput, error)` (the body of today's `readInput`, calling `event.AdapterFor(h).Parse`); `readInput(r)` becomes `return readHostInput(r, event.HostClaude)`; `hookParent(cfg, log, h event.Host, kind string, stdin io.Reader)`; `runToolDone(cfg, log, h event.Host, stdin io.Reader)`; `handledByRespond(cfg, log, h event.Host, kind string, in event.HookInput, now time.Time) bool`. `respond`, `runRespond`, `enrichAlert` signatures unchanged.

**Done when:** `go test -race ./...` passes; `git diff main --stat -- 'internal/cli/*_test.go'` lists only `copilot_hook_test.go` and `copilot_install_test.go`.

- [ ] **Step 1: Write failing tests** in `copilot_hook_test.go` (reuse existing helpers for temp config, state and fake channels):
  - `TestHookHostFlagParsing`: `hook --host copilot permission`, `hook permission --host copilot`, `hook --host claude --host copilot permission` all run as host copilot kind permission; `hook permission --host` (no value) → unknown host: nothing sent, exit 0, stdout empty.
  - `TestHookUnknownHost`: `hook --host nope permission` → exit 0, stdout empty, nothing sent, error logged, stdin drained.
  - `TestCopilotPermissionAlert`: `copilot_notification_permission.json` → one alert of kind permission whose rendered text contains `"App: Copilot"`.
  - `TestCopilotIdleAndPlanIgnored`: `hook --host copilot idle` / `plan` → nothing sent, exit 0, stdout empty.
  - `TestCopilotRespondNoop`: `hook --host copilot respond` with a permission payload and replies active → exit 0, stdout empty, nothing sent, `state.RespondSeen` still zero.
  - `TestCopilotFinishedNoClaudeExtras`: `copilot_stop.json` with `general.show_account` on → alert sent, `Account ""`, `SessionName ""`.
  - `TestCopilotNotSuppressedByClaudeRespond` (A3): replies active and `state.RespondSeen = now` (Claude respond fresh) → a copilot `permission` alert and a copilot PreToolUse `question` alert are both sent; a Claude `permission` alert is still suppressed as today.
  - `TestCopilotHeldQuestionCancelledByToolDone`: with holding on, a held copilot PreToolUse question alert is dropped after `hook --host copilot tool-done` with `tool_name "ask_user"` for the same session.
  - `TestCopilotToolDoneNoStateWrite`: replies active, nothing held → after `hook --host copilot tool-done` with `tool_name "bash"` (maps to `Bash`; `AskUserQuestion`/`ExitPlanMode` always record by design), the state file's mtime and bytes are unchanged.
  - `TestCopilotDeliverCarriesHost`: a detached delivery (`--deliver` spool written by a copilot `finished` hook) renders `"App: Copilot"` and no account line.
  - `TestCopilotHookErrorsExitZero` (A2): for each copilot kind (permission, question, finished, turn-start, session-start, tool-done, respond), invalid JSON and empty stdin → exit 0, stdout empty.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'Copilot|HookHost|UnknownHost'` → FAIL.
- [ ] **Step 3: Implement:**
  - `runHook`: parse `--host <v>` anywhere (last wins; missing value → invalid); `event.ParseHost` error → log `"unknown host"`, `drainInput(stdin)`, return 0. Before `config.LoadLenient`. Under copilot, kind `respond` → `drainInput(stdin)`, return 0 (no config, no state write). Pass `h` to `hookParent` and `runToolDone`. The `--deliver` path is unchanged: the spool's `Alert.Host` is the host carrier (do not add `--host` to the deliver re-exec).
  - `hookParent`: after the kind switch, `if !h.SupportsKind(event.Kind(kind)) { log.Debug("suppressed", "kind", kind, "reason", "unsupported by host"); drainInput(stdin); return }`; use `readHostInput(stdin, h)`; pass `h` to `handledByRespond`.
  - `handledByRespond`: `if h != event.HostClaude { return false }` first; rest unchanged.
  - `runToolDone`: use `readHostInput(stdin, h)`; for a non-Claude host run only `recordToolDone` (skip the replies/`MarkTerminal` branch: Copilot has no pending requests and its hooks are synchronous).
  - `enrichAlert`: when `a.Host != ""`, leave `Account` empty and skip `TranscriptTitle`.
- [ ] **Step 4: Run** `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(cli): hookbell hook --host copilot`.

### Task 6: Documentation

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 4. Why this model: user-facing prose that must match behaviour exactly.

**Files:** Create `docs/copilot.md`; Modify `README.md` (intro sentence, a "GitHub Copilot" section, Documentation list), `docs/hooks.md` (a Copilot hooks table).

**Done when:** every command, path, flag and message quoted in the docs matches the code (reviewer checks against Tasks 2, 4, 5); README links resolve.

- [ ] **Step 1:** `docs/copilot.md` covers: surfaces (Copilot CLI documented; Copilot app via the plugin, user-level hooks unverified there); the two install paths (`copilot plugin install robbydf/claude-hookbell` or `hookbell install --host copilot`, never both); the hook table (D10); differences from Claude (no 💤 Waiting, no 📋 Plan, no phone replies at all and why, no session names or account line, the `App: Copilot` line, possible duplicate ❓ Question alerts and `noise.dedupe_window`); minimum hookbell binary version for the plugin (the release that ships this change); `COPILOT_HOME`; that a repo's `.claude/settings.json` hookbell hooks also run under Copilot (avoid `hookbell install --settings .claude/settings.json` in repos used with Copilot); `hookbell doctor` lines; uninstall.
- [ ] **Step 2:** README: one intro sentence that Copilot is supported (one-way alerts), a short "GitHub Copilot" section linking `docs/copilot.md`, the Documentation list entry. `docs/hooks.md`: Copilot hooks table.
- [ ] **Step 3: Commit** `docs: GitHub Copilot support`.

## Review focus

1. Copilot camelCase payloads with numeric `timestamp` and `toolResult` objects decode without error (fixture in Task 1).
2. `tool_input` delivered as a JSON string → unwrapped to the object so the question preview works (test in Task 1).
3. A user's own `~/.copilot/hooks/hookbell.json` → install/uninstall refuse and leave it alone (test in Task 2).
4. Claude's fresh `RespondSeen` must not silence Copilot alerts (test in Task 5).
5. A plugin pointing a copilot `respond`/unknown kind at the binary, or `--host` misplaced/missing its value → exit 0, no output (tests in Task 5).

## Verification

- [ ] Full test suite: `go test -race ./...` all PASS; `go vet ./...`, `golangci-lint run`, `gofmt -l .` clean.
- [ ] Cross-builds: `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` and `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./...` succeed.
- [ ] G1: Task 1 tests; `git diff main -- internal/event/event.go` shows only the two `Host` fields and the `Build` copy.
- [ ] G2: Task 1 fixtures + Task 5 tests. G4: Task 2 + Task 4 tests and the hooks.json golden test. G5: `TestDoctorCopilot`. G6: Task 6 review.
- [ ] A1: `git diff main --stat -- hooks/hooks.json .claude-plugin/ internal/reply internal/state` empty; `git diff main --name-only -- '*_test.go'` lists only new files (`host_test.go`, `copilot_test.go`, `app_test.go` ×3, `copilot_install_test.go`, `copilot_hook_test.go`). A2: `TestCopilotHookErrorsExitZero`, `TestCopilotRespondNoop`. A3: `TestCopilotNotSuppressedByClaudeRespond`. A4: `git diff main -- go.mod go.sum` empty.
- [ ] Manual check: `COPILOT_HOME=$(mktemp -d) hookbell install --host copilot --dry-run` prints the file; after a real install `hookbell doctor` shows `✓ copilot: hooks installed`; piping `{"hook_event_name":"Notification","sessionId":"x","cwd":".","message":"m","notification_type":"permission_prompt"}` into `hookbell hook --host copilot permission` with a configured channel delivers an alert containing `App: Copilot`.
- [ ] Whole-branch review with review-code-loop (`sonnet`).

## Risks and open questions

- The Copilot app may not load user-level hooks (`~/.copilot/hooks/`); its docs only promise repo and plugin hooks. Mitigation: docs recommend the plugin for the app; `install --host copilot` is documented as proven for Copilot CLI.
- Copilot's real Notification/PreToolUse input in the app is unverified (no Copilot runtime here). Mitigation: the adapter accepts both spellings and string-wrapped tool input and ignores type-varying fields; a mismatch degrades to an alert with fewer fields, never a block (A2). The user should run a real Copilot session once after merge.
- Copilot may fire `elicitation_dialog` for `ask_user` as well as `PreToolUse AskUserQuestion`, giving two ❓ Question alerts per question unless `noise.dedupe_window` is set. Mitigation: documented; drop one entry after real-world testing if needed.
- A repo's `.claude/settings.json` hookbell hooks (from `hookbell install --settings .claude/settings.json`) also run under Copilot, as Claude-host hooks. Mitigation: documented; doctor can't see every repo.
- A Copilot version without Agent Plugins support could load `.claude-plugin/` + `hooks/hooks.json` instead of the root manifest, running Claude-host hooks. Mitigation: documented; low likelihood per current docs.
- Plugin newer than the binary: an old binary treats `--host` as the kind and logs "unknown hook kind" (still exit 0, no output). Mitigation: docs state the minimum binary version.
- Whether Claude Code tolerates a root `plugin.json` and a `com.github.copilot/` directory in this repo is assumed (it reads `.claude-plugin/`). Mitigation: the user checks the Claude plugin still installs after merge.
- Copilot's `permission_prompt` message text won't match `alertTool`'s Claude pattern (`hook.go:88`), so with holding on any finished tool in the session drops a held Copilot permission alert (fails safe: the alert is dropped, not sent late). Mitigation: accepted for now; refine after seeing real Copilot message text.
- Added beyond the agreed decisions, for you to accept or cut: the `tag.yml` version check for the root `plugin.json`; refusing to overwrite a foreign `hookbell.json`; skipping the Claude account line for Copilot alerts; keeping the `tool-done` hooks for Copilot (needed by alert holding).

## Review

<!-- From Phase 6: the review-plan-loop report. One "Run" block per Phase 6 run, newest last; the Phase 8 gate reads the latest. -->

### Run 1

- **Rounds:** 3/5 · **Reviewer:** `opus`, agent ID `a253830f5b925919c` · **Verdict:** APPROVED
- **Unresolved Critical/Important findings and disagreements:** none

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Critical | Copilot `permissionRequest` fires before its rules/auto-allow; reply hook would intercept nearly every tool call, hold would block, 7-day suppression could hide prompts | Fixed: user revised D4 → no Copilot phone replies (N7); respond no-op; `handledByRespond` false for non-Claude |
| R1-2 | Important | respond's "Claude needs…" strings for Copilot | Fixed (moot after D4) |
| R1-3 | Important | Task 7 (now 5) too risky for "well-specified" sonnet | Fixed: now plain wiring; opus reviews |
| R1-4 | Important | `InspectCopilot` signature mismatch; `respond` signature change unlisted | Fixed: one signature; D15 keeps test-called signatures |
| R1-5 | Important | `writeAtomic` perms vs 0700/0600 requirement | Fixed: MkdirAll 0700 then writeAtomic |
| R1-6..R1-12 | Minor | version skew, repo `.claude/settings.json`, timestamp types, duplicate question alerts, flag edge cases, spool carrier test, A1 check list | Fixed |
| R2-1 | Important | `"matcher":"*"` invalid regex on Copilot PostToolUse | Fixed: empty matcher + compile test |
| R2-2 | Important | Copilot PostToolUse uses runtime tool names; hold-cancel broken | Fixed: adapter maps names; tests |
| R2-3..R2-5 | Minor | tool-done state write, uninstall --settings, alertTool regex | Fixed / R2-5 recorded in Risks |
| R3-1, R3-2 | Minor | test payload tool name; snake PostToolUse mapping fixture | Fixed |

**Deferred Minor findings:** none
