---
plan-work-status: grilling
---

# Multi-host support (event adapters + GitHub Copilot app): Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

<!-- Header: title and Request in Phase 0; the rest in Phase 5. -->

**Goal:** <one sentence: what this builds and for whom>

**Architecture:** <2-3 sentences: the chosen approach>

**Tech stack:** <key languages, frameworks, libraries>

**Request:** "/plan-work Do your suggested tasks 1 and 2" — (1) split internal/event into an app-neutral Alert plus one input adapter per app (claude, copilot, opencode-ready); (2) add GitHub Copilot app support: new hooks.json/plugin, field mapping, a different idle signal, a new install target, doctor checks.

## Goals, non-goals, anti-goals

<!-- Filled in Phase 2 (grilling). -->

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

<!-- Filled in Phase 5. -->

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | <short summary> | `sonnet` | `sonnet` | none | 1 |
| 2 | <short summary> | `haiku` | `sonnet` | 1 | 2 |
| 3 | <short summary> | `opus` (inline) | `opus` (subagent) | 1 | 2 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** <n> `haiku` · <n> `sonnet` · <n> `opus`. Tasks in the same wave run in parallel, and two tasks in a wave never touch the same file. Reviews always run in a separate subagent, never by the implementer reviewing its own work.

**Routing calls worth a second look:** <any task whose model choice is a judgment call, and why; or "none">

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

<!-- From Phase 2 (grilling). One row per settled decision. -->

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
