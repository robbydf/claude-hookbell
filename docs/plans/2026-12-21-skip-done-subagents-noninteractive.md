---
plan-work-status: approved
---

# Skip ✅ Done for subagents and non-interactive runs: Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stop hookbell sending ✅ Done for turns nobody is waiting on (Claude Code `-p`/SDK/GitHub Action runs and subagents; Copilot subagents and cloud-agent runs), behind one default-on noise option.

**Architecture:** A pure `filter.Automated` decides from the host, the Stop hook input, a few environment variables and a state snapshot whether a Stop is "automated"; `hookParent` calls it for `finished` right after the background-task hold and returns early, touching no state. For Copilot, `SessionStart`/`UserPromptSubmit` hooks record which session ids are real top-level sessions, so a Stop from a never-started id (a Copilot subagent child session) is recognised.

**Tech stack:** Go 1.26 (standard library only), Claude Code and GitHub Copilot command hooks.

**Request:** "Will you be able to exclude `Done` being sent for subagents and non-interactive modes?"

## Goals, non-goals, anti-goals

**Goals:** the outcomes this work must deliver. Each one is checkable, and a task or verification step proves it.

- G1: Claude Code non-interactive runs (`CLAUDE_CODE_ENTRYPOINT` ∈ {`sdk-cli`, `sdk-ts`, `sdk-py`, `claude-code-github-action`} or `CLAUDE_CODE_SESSION_ATTENDED=0`) send no ✅ Done (proved by: Tasks 2, 4; Verification manual probe)
- G2: A Claude Code `Stop` carrying `agent_id` sends no Done; `agent_type` alone (a `--agent` main session) still does (proved by: Tasks 2, 4)
- G3: Copilot (CLI and desktop app): a `Stop` whose `session_id` never had a Copilot `SessionStart` sends no Done, while a Copilot `SessionStart` was recorded in the last 7 days (proved by: Tasks 1, 2, 4)
- G4: Copilot cloud coding agent runs (`COPILOT_AGENT_JOB_ID` set) send no Done (proved by: Tasks 2, 4)
- G5: One option `noise.skip_finished_automated` (default `true`, env `HOOKBELL_SKIP_FINISHED_AUTOMATED`) turns all of the above off (proved by: Tasks 3, 4)
- G6: `doctor` reports whether the Copilot subagent filter is active; docs updated; release 0.9.0 (proved by: Tasks 4, 5)

**Non-goals:** in scope for someone, some day, but not for this plan. An implementer who finds themselves doing one of these has drifted.

- N1: Suppressing permission, question, plan or idle alerts from automated runs (why: D4, those may need the user)
- N2: Detecting `copilot -p`, the Copilot SDK, ACP or desktop-app automations (why: D13, no hook-visible signal)
- N3: Wiring `SubagentStop` (or any new hook event) for either host (why: not needed; the probe shows Claude never fires `Stop` for Task subagents, and Copilot is handled via SessionStart)
- N4: A user-set marker env var (why: D13 chose `COPILOT_AGENT_JOB_ID` only)
- N5: Surfacing the option in `hookbell init` (why: `hold_finished_while_background` is not asked either; defaults are fine)

**Anti-goals:** what this work must actively avoid or must not make worse, even as a side effect. Each one is a constraint every task obeys and the reviewers check.

- A1: Hooks still always exit 0 and print nothing to stdout; a missing or odd env value, empty session id or unreadable state never errors and fails open (Done is sent) (checked by: `TestStdoutEmptyForEveryKind`, `TestRobustness` still pass; Task 2 table cases for empty/odd values; Task 4 state-read failure falls through)

## Delegation at a glance

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | State: Copilot started-session records | `sonnet` | `sonnet` | none | 1 |
| 3 | Config: `noise.skip_finished_automated` | `haiku` | `haiku` | none | 1 |
| 2 | `filter.Automated` + `HookInput.AgentID` | `sonnet` | `sonnet` | 1 | 2 |
| 4 | Wire into `hookParent`, doctor, cli tests | `sonnet` | `sonnet` | 1, 2, 3 | 3 |
| 5 | Docs and release 0.9.0 | `haiku` | `sonnet` | 4 | 4 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** 2 `haiku` · 3 `sonnet` · 0 `opus`. Tasks in the same wave run in parallel, and two tasks in a wave never touch the same file. Reviews always run in a separate subagent, never by the implementer reviewing its own work.

**Routing calls worth a second look:** Task 4 on `sonnet`: it edits the hot hook path, but every value is pinned here and the tests are exact; escalate to `opus` inline if it fails twice. Task 5 on `haiku`: docs wording is fixed below, reviewer is `sonnet` because user-facing text matters.

## Context

- **Done path.** `hookbell hook finished` is the Claude Code `Stop` hook (`hooks/hooks.json`, `internal/install/install.go:43`; Copilot `internal/install/copilot.go:31`). `hookParent` (`internal/cli/hook.go:205`) parses stdin via `readHostInput`, resolves the session, checks `handledByRespond`, then for `finished` with `noise.hold_finished_while_background` returns early when `in.PendingBackground() > 0` (`hook.go:249-257`), then `filter.Check` (enabled, `min_task_duration`, dedupe, rate limit; `internal/filter/filter.go:51-83`) and `spawnDeliver`.
- **Hook input.** `event.HookInput` (`internal/event/event.go:56-87`) parses `session_id`, `transcript_path`, `cwd`, `hook_event_name`, `permission_mode` (parsed, never read), Stop fields `stop_hook_active`, `last_assistant_message`, `background_tasks`. It does **not** parse `agent_id` / `agent_type`; `internal/event/testdata/unknown_fields.json` carries `agent_id` as an ignored field.
- **No existing detection** of subagents (beyond `background_tasks`), `claude -p`, the Agent SDK, or `CLAUDE_CODE_ENTRYPOINT` anywhere in the repo. `docs/limitations.md:10` only notes that `claude -p` tears hooks down at exit.
- **Claude Code signals (docs, via claude-code-guide).** `Stop` fires when the main agent finishes; Task/Agent-tool subagents fire `SubagentStop`, which hookbell does not hook, so in-session subagents should already never send Done. Documented common input fields include `agent_id` and `agent_type`; `agent_type` is "present when the session uses `--agent` or the hook fires inside a subagent". No documented hook-input field marks print mode / SDK. `CLAUDE_CODE_ENTRYPOINT` is set in hook processes' environment (observed here: `remote_mobile`) but its values are not documented; commonly reported values are `cli` (interactive), `sdk-cli` (`claude -p`), `sdk-ts`, `sdk-py`, `claude-code-github-action`, `claude-vscode`, `claude-desktop`, unverified.
- **Noise option pattern.** Struct field `internal/config/config.go:196-208`; default `:380-391`; env override `:795-797` and env doc comment `:26-28`; docs `config.example.toml:87-90`, `docs/configuration.md:31-32`; `hookbell init` does not ask about `hold_finished_while_background` (`initcmd.go:449-466`); doctor does not print noise options. Tests: `internal/cli/hook_test.go` (`TestFinishedHeldWhileBackgroundPending` :285, `TestFinishedNotHeldWhenSettingOff` :323), `internal/event/event_test.go` (`TestPendingBackground` :185), `internal/config/config_test.go` (`TestHoldFinishedWhileBackgroundOverrides` :125).
- **Claude Code probe (Phase 4, run in this container, Claude Code 2.1.353).** A throwaway `--settings` file with `Stop` and `SubagentStop` hooks dumping stdin and env, run under `claude -p`:
  - Plain `claude -p`: `Stop` fired; env `CLAUDE_CODE_ENTRYPOINT=sdk-cli`, `CLAUDE_CODE_SESSION_ATTENDED=0`; stdin has no `agent_id`/`agent_type`.
  - `claude -p` that ran one foreground Task subagent: the subagent fired only `SubagentStop` (stdin carries `agent_id`, `agent_type`, `agent_transcript_path`); `Stop` fired once, for the main agent, without `agent_id`. So in Claude Code a settings-level `Stop` never fires for in-session subagents; Done alerts "from subagents" come from separate `-p`/SDK processes, which the entrypoint check covers.
  - The interactive cloud session this plan was written in has `CLAUDE_CODE_ENTRYPOINT=remote_mobile`, `CLAUDE_CODE_SESSION_ATTENDED=1`.
- **Copilot runtime (static read of `@github/copilot` 1.0.63 `app.js`, the last npm release with plain JS; current releases ship a packed binary; nothing executed).**
  - VS Code names map to native ones: `Stop`→`agentStop`, `SubagentStop`→`subagentStop`. Snake-case `Stop` stdin is `{hook_event_name, session_id, timestamp, cwd, transcript_path, stop_reason}`; `SubagentStop` adds `agent_name`, `agent_display_name`.
  - Each subagent runs as a child session (`subAgentDepth+1`, `agentId:e`, `interactionType:"conversation-subagent"`) that inherits the parent's hooks. Its `agentStop` is not gated on depth and sends `sessionId: this.agentId ?? this.sessionId`, so a Copilot subagent can fire hookbell's `Stop` with the subagent's id as `session_id`. `sessionStart` and `sessionEnd` are skipped when `isSubagentSession()` (`subAgentDepth>0`); `userPromptSubmitted` is not.
  - Hook env: `COPILOT_CLI=1` always; `COPILOT_AGENT_JOB_ID` (and other `COPILOT_AGENT_*`) passed through only for the cloud coding agent. Internal `clientKind` (`cli`/`sdk`/`acp`) and `runningInInteractiveMode` never reach hook stdin or env, so `copilot -p`, the SDK, ACP and the desktop app cannot be told apart from an interactive run.
- **Copilot.** The Copilot adapter (`internal/event/copilot.go`) has no background or subagent fields; Stop maps to finished.

## Decisions

| # | Decision | Answer | Reason |
| --- | --- | --- | --- |
| D1 | Which "subagent" Done alerts are seen? | User unsure: probably both `claude -p`/SDK children spawned by tools, and in-session Task/Agent subagents. | The probe (Phase 4) must confirm whether a settings-level `Stop` fires for Task subagents and what input it carries. |
| D2 | How to detect non-interactive runs | Read `CLAUDE_CODE_ENTRYPOINT` from the hook's environment; confirm the real values with a throwaway probe hook under interactive, `-p` and subagent runs first. | No hook-input field marks print mode; env values are undocumented. |
| D3 | Configuration shape | One noise bool, default on (covers both subagent and non-interactive). | User choice. |
| D4 | Which alerts the filter applies to | ✅ Done (`finished`) only. Permission, question, plan, idle are unchanged. | Those may need the user. |
| D5 | Do `claude --agent` main sessions (which carry `agent_type`) still send Done? | Yes. A subagent is identified by `agent_id` only; `agent_type` alone does not suppress. | The probe confirms which field a Task subagent's Stop carries. |
| D6 | Option name | `noise.skip_finished_automated`, env `HOOKBELL_SKIP_FINISHED_AUTOMATED`. | Covers both cases. |
| D7 | Unknown or empty `CLAUDE_CODE_ENTRYPOINT` | Allowlist the non-interactive values (`sdk-*`, `claude-code-github-action`, plus whatever the probe shows); unknown/empty still sends Done. | A new surface never goes silent. |
| D8 | Commits during implementation | One commit per task on `claude/peaceful-newton-sry53v`, push at the end, draft PR. | |
| D9 | Copilot | **Revised by user:** apply the same Done suppression to GitHub Copilot, the desktop app included, not just a docs note, if a signal exists. Evidence so far: Copilot has separate `agentStop` / `subagentStop` events, and hookbell wires only `Stop`→finished (`internal/install/copilot.go:31`). The current `@github/copilot` release ships a packed binary; 1.0.63 (the last with plain JS) is being inspected for hook payload keys and env vars that mark a subagent or non-interactive run. | User: "I need you to also do the same for the GitHub Copilot desktop app if possible, not just docs change." |
| D10 | Release | 0.9.0: bump `plugin.json`, `.claude-plugin/plugin.json` and the expected version in `internal/install/install_test.go`. | New default-on option changes which alerts users get. |
| D11 | Anti-goals | Only "hooks stay exit-0, no stdout; unreadable env or input never errors" was selected. Not selected (so allowed): new hook wiring such as `SubagentStop`, new dependencies. "Never drop interactive Done" was not selected, but D5 and D7 already keep interactive Done. | User choice. |
| D12 | Copilot subagent detection | "No-SessionStart rule": record Copilot session ids seen in `SessionStart`; a Copilot `Stop` whose `session_id` was never seen is a subagent's and its Done is skipped. Sessions already open at upgrade lose Done until restarted (documented). Verified only against CLI 1.0.63 code; the user checks once in the desktop app. | Copilot subagent child sessions skip `sessionStart` but fire `agentStop` with their own id. |
| D13 | Copilot non-interactive | Skip Done only when `COPILOT_AGENT_JOB_ID` is set (cloud coding agent). Docs state that `copilot -p`, the SDK, ACP and desktop-app automations cannot be detected. | Only hook-visible signal. |
| D14 | Claude Code non-interactive signal | Skip when `CLAUDE_CODE_ENTRYPOINT` ∈ {`sdk-cli`, `sdk-ts`, `sdk-py`, `claude-code-github-action`} **or** `CLAUDE_CODE_SESSION_ATTENDED` is exactly `0`. Supersedes D2's entrypoint-only rule. | Probe: `claude -p` sets both; both are undocumented, so either catching it is safer. |
| D15 | Claude Code `agent_id` guard | Keep: skip Done when a `Stop` carries `agent_id`. | Probe shows it never fires today; cheap guard against a future change. |
| D16 | Retention of Copilot started-session records | 48h, capped at 1000 entries; any Copilot hook event for an already-known id refreshes its timestamp (only `SessionStart` adds an id). | User chose 48h; the refresh rule came with the recommended option, listed under Risks to confirm. |
| D17 | Guard against missing Copilot SessionStart wiring | Apply the Copilot subagent rule only if hookbell recorded any Copilot `SessionStart` in the last 7 days; `doctor` reports it. | Until a 0.9.0+ binary has recorded a Copilot SessionStart (the hook has been wired since multi-host support, 356b442, but older binaries never recorded it), every Copilot id is unknown and the rule would otherwise mute all Copilot Done. |
| D18 | Shared understanding | Confirmed by the user. | |

## Design alternatives

**Explored with design-alternatives:** Skipped: grilling and the probe left one obvious shape (a pure predicate called at the existing `finished` early-return point, mirroring `hold_finished_while_background`); the remaining choices were values, decided in D12-D17.

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: Pure predicate in `filter`, early return in `hookParent` | minimal surface, testable | `filter.Automated(host, input, getenv, snapshot, now) string`, checked right after the background hold | Pure and table-testable; touches no state on skip, like the existing hold; one call site | Copilot rule needs a state snapshot read on every `finished` | **Chosen** |
| B: Fold into `filter.Check` | one filter entry point | Add the env/agent checks to `filter.Check` | Single place for all suppression | `Check` records dedupe/rate-limit state and its callers include held alerts; env reading there breaks its purity | Rejected: mixes env into a state filter |
| C: Wire `SubagentStop`/`subagentStart` hooks to tag subagents | explicit events | Record subagent ids from `subagentStart` and skip their Stop | Explicit signal for Copilot | whether Copilot's `subagentStart` `sessionId` equals the child's later Stop id is not provable from the 1.0.63 bundle; Claude doesn't need it; needs a hook reinstall | Rejected: unproven link, more wiring |
| D: User marker env var only | explicit, manual | Skip when `HOOKBELL_SKIP_FINISHED=1` | No guessing | Manual; doesn't cover subagents or the desktop app | Rejected (D2, D13) |

**Chosen design:** `internal/filter/automated.go` exports `Automated(h event.Host, in event.HookInput, getenv func(string) string, st state.State, now time.Time) string`, returning `""` (not automated) or a reason: `"subagent"`, `"non-interactive"`, `"copilot-cloud-agent"`, `"copilot-subagent"`. Claude host (`h != event.HostCopilot`): `in.AgentID != ""` → `subagent`; lower-cased trimmed `CLAUDE_CODE_ENTRYPOINT` in {`sdk-cli`,`sdk-ts`,`sdk-py`,`claude-code-github-action`} → `non-interactive`; trimmed `CLAUDE_CODE_SESSION_ATTENDED` == `"0"` → `non-interactive`. Copilot host: non-empty trimmed `COPILOT_AGENT_JOB_ID` → `copilot-cloud-agent`; else if `st.CopilotSessionStartSeen` is within `state.CopilotStartFresh` (7 days) of `now`, `in.SessionID != ""`, and `st.CopilotSessions` has no entry for it → `copilot-subagent`. State gains `CopilotSessions map[string]time.Time` (added only by a Copilot `SessionStart`, refreshed by a Copilot `UserPromptSubmit` for a known id, pruned after `state.CopilotSessionMaxAge` = 48h, capped at 1000) and `CopilotSessionStartSeen time.Time` (not pruned). `hookParent` records these in its existing turn-start/session-start state update, and for `finished` with `cfg.Noise.SkipFinishedAutomated` reads a state snapshot (on read error: treat as empty state, i.e. fail open for the Copilot subagent rule) and returns early with a debug log when `Automated` gives a reason.

## Prototype

- **Question:** What do `CLAUDE_CODE_ENTRYPOINT` and the Stop input actually look like under `claude -p`, and does a settings-level `Stop` fire for Task subagents? What do Copilot's stop hooks receive?
- **Verdict:** `claude -p` → `sdk-cli` and `CLAUDE_CODE_SESSION_ATTENDED=0`; Task subagents fire only `SubagentStop` (with `agent_id`), never `Stop`. Copilot 1.0.63 code: subagent child sessions fire `agentStop` with their own id and skip `sessionStart`; only the cloud agent is visible via `COPILOT_AGENT_JOB_ID`. Details in **Context**.
- **Where it lives:** throwaway, in the session scratchpad (`probe/` hook script + settings; `copilot-pkg/v63` extracted JS); not in the repo.
- **Changed:** D14 (add `CLAUDE_CODE_SESSION_ATTENDED`), D15 (keep `agent_id` only as a guard), D12/D13/D16/D17 (Copilot rules).

## Global constraints

- Go standard library only; `gofmt`, `go vet ./...` and `golangci-lint` (`.golangci.yml`) clean.
- Exact names: option `skip_finished_automated` (TOML, under `[noise]`), Go field `Noise.SkipFinishedAutomated`, env `HOOKBELL_SKIP_FINISHED_AUTOMATED`, default `true`.
- Exact env inputs read: `CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_SESSION_ATTENDED`, `COPILOT_AGENT_JOB_ID`. Non-interactive entrypoints: `sdk-cli`, `sdk-ts`, `sdk-py`, `claude-code-github-action` (compare lower-cased, trimmed).
- Exact constants in `internal/state`: `CopilotSessionMaxAge = 48 * time.Hour`, `CopilotStartFresh = 7 * 24 * time.Hour`; cap `maxEntries` (1000).
- JSON tags: `copilot_sessions`, `copilot_session_start_seen`; `HookInput.AgentID` tag `agent_id`.
- Debug log on skip: `log.Debug("suppressed", "kind", kind, "reason", "automated", "detail", <reason>)`.
- Version `0.9.0` everywhere the version appears.
- Commit after each task (D8), message style `<area>: <summary>` ending with the session's attribution lines.

## File structure

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `internal/state/state.go` | Modify | `CopilotSessions`, `CopilotSessionStartSeen`, constants, init, prune/cap, three helper methods |
| `internal/state/state_test.go` | Modify | Tests for the helpers and pruning |
| `internal/event/event.go` | Modify | `HookInput.AgentID` |
| `internal/filter/automated.go` | Create | Pure `Automated` predicate |
| `internal/filter/automated_test.go` | Create | Table tests for `Automated` |
| `internal/config/config.go` | Modify | `Noise.SkipFinishedAutomated`, default, env override, env doc comment |
| `internal/config/config_test.go` | Modify | Default and override test |
| `internal/cli/hook.go` | Modify | Record Copilot sessions; skip automated `finished` |
| `internal/cli/doctor.go` | Modify | `doctorAutomated` line for Copilot |
| `internal/cli/main_test.go` | Modify | `TestMain` also unsets the three detection env vars |
| `internal/cli/automated_test.go` | Create | End-to-end hook tests for both hosts and doctor |
| `config.example.toml`, `docs/configuration.md`, `README.md`, `docs/copilot.md`, `docs/limitations.md` | Modify | User docs |
| `plugin.json`, `.claude-plugin/plugin.json`, `internal/install/install_test.go` | Modify | Version 0.9.0 |

## Tasks

### Task 1: State records for Copilot sessions

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: small but touches pruning invariants of a shared state file.

**Files:**
- Modify: `internal/state/state.go` (struct `State` ~:211, `init` ~:247, `Prune` ~:311)
- Test: `internal/state/state_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces:
  - `const CopilotSessionMaxAge = 48 * time.Hour`, `const CopilotStartFresh = 7 * 24 * time.Hour`
  - `State.CopilotSessions map[string]time.Time` (`json:"copilot_sessions"`), `State.CopilotSessionStartSeen time.Time` (`json:"copilot_session_start_seen"`)
  - `func (s *State) RecordCopilotSessionStart(id string, now time.Time)`: no-op for empty id; sets `CopilotSessions[id] = now` and `CopilotSessionStartSeen = now`
  - `func (s *State) TouchCopilotSession(id string, now time.Time)`: sets `CopilotSessions[id] = now` only if `id` is already present
  - `func (s State) CopilotSessionKnown(id string) bool`
  - Both mutating methods call `s.init()` first (as `AddToolDone` does), so they are safe on a zero `State`.

**Done when:** `go test ./internal/state/` passes.

- [ ] **Step 1: Write failing tests** in `state_test.go`:
  - `TestCopilotSessionRecords`: on a fresh `State` (after `init` via a helper the file already uses, or `var s State; s.Prune(now, MaxAge)`), `RecordCopilotSessionStart("", now)` leaves `CopilotSessions` empty and `CopilotSessionStartSeen` zero; `RecordCopilotSessionStart("c1", now)` → `CopilotSessionKnown("c1")` true and `CopilotSessionStartSeen == now`; `TouchCopilotSession("sub", now)` → `CopilotSessionKnown("sub")` false; `TouchCopilotSession("c1", now.Add(time.Hour))` → `CopilotSessions["c1"] == now.Add(time.Hour)`.
  - `TestCopilotSessionsPrune`: entries at `now-47h` kept and `now-49h` removed by `Prune(now, MaxAge)` (MaxAge is 24h: the map uses its own 48h); `CopilotSessionStartSeen` at `now-30*24h` is unchanged by `Prune`; with 1005 entries, `Prune` leaves 1000, keeping the newest.
  - `TestCopilotSessionRecordsZeroState`: `var s State; s.RecordCopilotSessionStart("c1", now)` does not panic and `CopilotSessionKnown("c1")` is true; same for `TouchCopilotSession` on a zero `State` (no panic, nothing added).
  - `TestCopilotSessionPrunedNotRevived` (pins the documented 48h-idle behaviour, D16): record `"c1"` at `now-49h`, `Prune(now, MaxAge)`, then `TouchCopilotSession("c1", now)` → `CopilotSessionKnown("c1")` false.
  - `TestCopilotSessionsRoundTrip`: `st := Open(t.TempDir())` (or the package's existing store constructor), write via `Update` using the real `time.Now()` (Update prunes with the wall clock, so a fixed old time would vanish), read back via `Read`, map and timestamp survive JSON.
  - `TestCopilotSessionsLegacyState`: decoding a state document `{}` (as written by 0.8.0) through the package's read path yields an empty, non-nil `CopilotSessions` after `init` and zero `CopilotSessionStartSeen`, no error.
- [ ] **Step 2: Run and see them fail.** `go test ./internal/state/ -run Copilot` → FAIL (undefined).
- [ ] **Step 3: Implement** fields, constants, `init` (nil map → empty map), `Prune` (delete entries older than `now-CopilotSessionMaxAge`, then `capMap(s.CopilotSessions, maxEntries, func(t time.Time) time.Time { return t })`), and the three methods. Do not prune `CopilotSessionStartSeen` (document beside `RespondSeen`). Update the `maxEntries` comment to list `CopilotSessions`.
- [ ] **Step 4: Run and see them pass.** `go test ./internal/state/` → ok.
- [ ] **Step 5: Commit** `state: record Copilot top-level sessions`.

### Task 2: `filter.Automated` and `HookInput.AgentID`

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: pure function, fully pinned by the table below.

**Files:**
- Modify: `internal/event/event.go` (`HookInput`, after `PermissionMode` ~:62)
- Create: `internal/filter/automated.go`, `internal/filter/automated_test.go`
- Modify: `internal/event/event_test.go`

**Interfaces:**
- Consumes: Task 1 `state.State.CopilotSessions`, `CopilotSessionStartSeen`, `CopilotSessionKnown`, `state.CopilotStartFresh`.
- Produces:
  - `HookInput.AgentID string` (`json:"agent_id"`, comment: "Set by Claude Code when the hook fires inside a subagent.")
  - `func Automated(h event.Host, in event.HookInput, getenv func(string) string, st state.State, now time.Time) string` returning `""`, `"subagent"`, `"non-interactive"`, `"copilot-cloud-agent"` or `"copilot-subagent"`, evaluated in that order per host as in **Chosen design**. A nil `getenv` is treated as returning `""` for every key.

**Done when:** `go test ./internal/filter/ ./internal/event/` passes.

- [ ] **Step 1: Write failing tests.**
  - `internal/event/event_test.go` `TestParseAgentID`: `ParseInput` of `{"session_id":"s","hook_event_name":"Stop","agent_id":"a2c4","agent_type":"general-purpose"}` → `AgentID == "a2c4"`; `internal/event/testdata/stop.json` → `AgentID == ""`.
  - `internal/filter/automated_test.go` `TestAutomated`, table over (host, input, env map, state, want). Let `now` be fixed; `fresh` = state with `CopilotSessionStartSeen = now-time.Hour` and `CopilotSessions{"top": now}`; `stale` = same but `CopilotSessionStartSeen = now-8*24*time.Hour`:
    | host | input | env | state | want |
    |---|---|---|---|---|
    | claude | `{SessionID:"s"}` | none | empty | `""` |
    | claude | `{AgentID:"a1"}` | none | empty | `"subagent"` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT=sdk-cli` | empty | `"non-interactive"` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT= SDK-TS ` | empty | `"non-interactive"` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT=sdk-py` | empty | `"non-interactive"` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT=claude-code-github-action` | empty | `"non-interactive"` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT=cli` | empty | `""` |
    | claude | `{}` | `CLAUDE_CODE_ENTRYPOINT=remote_mobile`, `CLAUDE_CODE_SESSION_ATTENDED=1` | empty | `""` |
    | claude | `{}` | `CLAUDE_CODE_SESSION_ATTENDED=0` | empty | `"non-interactive"` |
    | claude | `{}` | `CLAUDE_CODE_SESSION_ATTENDED=false` | empty | `""` |
    | claude | `{}` | `COPILOT_AGENT_JOB_ID=j1` | empty | `""` |
    | claude | `{SessionID:"never"}` | none | fresh | `""` |
    | copilot | `{SessionID:"top"}` | none | fresh | `""` |
    | copilot | `{SessionID:"child"}` | none | fresh | `"copilot-subagent"` |
    | copilot | `{SessionID:""}` | none | fresh | `""` |
    | copilot | `{SessionID:"child"}` | none | stale | `""` |
    | copilot | `{SessionID:"child"}` | none | empty | `""` |
    | copilot | `{SessionID:"top"}` | `COPILOT_AGENT_JOB_ID=j1` | fresh | `"copilot-cloud-agent"` |
    | copilot | `{SessionID:"top"}` | `COPILOT_AGENT_JOB_ID=  ` | fresh | `""` |
    | copilot | `{AgentID:"a1", SessionID:"top"}` | `CLAUDE_CODE_ENTRYPOINT=sdk-cli` | fresh | `""` |
  - `TestAutomatedNilGetenv`: `Automated(event.HostClaude, event.HookInput{}, nil, state.State{}, now) == ""`.
- [ ] **Step 2: Run and see them fail.** `go test ./internal/filter/ ./internal/event/` → FAIL (undefined `Automated`, `AgentID`).
- [ ] **Step 3: Implement** the field and `Automated` in `internal/filter/automated.go` (doc comment lists the reasons and the env vars, and notes the values are undocumented and verified on Claude Code 2.1.x and Copilot CLI 1.0.63).
- [ ] **Step 4: Run and see them pass.** Same command → ok.
- [ ] **Step 5: Commit** `filter: recognise automated Stop hooks`.

### Task 3: Config option `noise.skip_finished_automated`

**Delegate:** implement `haiku` (`general-purpose`) · review `haiku` · wave 1. Why this model: applies the existing `HoldFinishedWhileBackground` pattern line for line.

**Files:**
- Modify: `internal/config/config.go` (env doc comment ~:28, `Noise` ~:205, `Defaults` ~:388, env overrides ~:797)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `config.Noise.SkipFinishedAutomated bool` (`toml:"skip_finished_automated"`), default `true`, env `HOOKBELL_SKIP_FINISHED_AUTOMATED`.

**Done when:** `go test ./internal/config/` passes.

- [ ] **Step 1: Write failing test** `TestSkipFinishedAutomatedOverrides`, copying `TestHoldFinishedWhileBackgroundOverrides` (:125): default is `true`; a config file with `[noise]\nskip_finished_automated = false` gives `false`; then env `HOOKBELL_SKIP_FINISHED_AUTOMATED=true` overrides the file to `true`.
- [ ] **Step 2: Run and see it fail.** `go test ./internal/config/ -run SkipFinishedAutomated` → FAIL.
- [ ] **Step 3: Implement**: field with comment "SkipFinishedAutomated skips "finished" for turns nobody is waiting on: Claude Code non-interactive runs and subagents, Copilot subagents and cloud-agent runs."; default `true`; `boolean("HOOKBELL_SKIP_FINISHED_AUTOMATED", &c.Noise.SkipFinishedAutomated)`; env doc line `//	HOOKBELL_SKIP_FINISHED_AUTOMATED  true/false`.
- [ ] **Step 4: Run and see it pass.** `go test ./internal/config/` → ok.
- [ ] **Step 5: Commit** `config: add noise.skip_finished_automated`.

### Task 4: Wire into the hook path and doctor

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 3. Why this model: integration on the hot path, but every behaviour is pinned by the tests below.

**Files:**
- Modify: `internal/cli/hook.go` (`hookParent` :205-300)
- Modify: `internal/cli/doctor.go` (call site :50; new func after `doctorCopilot` ~:340)
- Modify: `internal/cli/main_test.go` (`TestMain`)
- Create: `internal/cli/automated_test.go`

**Interfaces:**
- Consumes: Task 1 `RecordCopilotSessionStart`, `TouchCopilotSession`, `CopilotStartFresh`; Task 2 `filter.Automated`; Task 3 `cfg.Noise.SkipFinishedAutomated`.
- Produces: `func doctorAutomated(r *report, cfg config.Config, snap state.State, now time.Time)`.

**Done when:** `go test ./...` passes and `go vet ./...` is clean.

- [ ] **Step 1: `TestMain`** also unsets `CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_SESSION_ATTENDED`, `COPILOT_AGENT_JOB_ID` (so the suite passes when run from inside Claude Code or a Copilot cloud agent). Comment why.
- [ ] **Step 2: Write failing tests** in `internal/cli/automated_test.go`, using `setup`, `hook`, `hookArgs` and `stopInput`-style JSON from the existing test files; each sub-case uses a distinct session id so dedupe never interferes:
  - `TestFinishedSkippedClaudeNonInteractive`: `t.Setenv("CLAUDE_CODE_ENTRYPOINT","sdk-cli")`, `hook(t,"finished",{"session_id":"n1","hook_event_name":"Stop","last_assistant_message":"done"})` → `len(f.slack)+len(f.tg)==0`, exit 0, empty stdout, log file (as in `TestFinishedHeldWhileBackgroundPending`) contains `automated` and `non-interactive`, and state has no `Dedupe` entries and no `Sends`.
  - `TestFinishedSkippedClaudeUnattended`: `CLAUDE_CODE_SESSION_ATTENDED=0` → no send.
  - `TestFinishedSentClaudeInteractive`: entrypoint `cli` → 1 Slack message; entrypoint `remote_mobile` with attended `1`, new session → 2.
  - `TestFinishedSkippedClaudeAgentID`: Stop with `"agent_id":"a1"` → no send; Stop with only `"agent_type":"reviewer"`, new session → sent.
  - `TestFinishedAutomatedSettingOff`: `setup(t, "skip_finished_automated = false")` (same `extra` mechanism as `TestFinishedNotHeldWhenSettingOff`), entrypoint `sdk-cli` → sent.
  - `TestPermissionStillSentNonInteractive`: entrypoint `sdk-cli`, `hook(t,"permission", …)` with the same stdin JSON `TestPermissionDeliveredToBoth` uses → delivered to both channels as in that test.
  - `TestCopilotSubagentFinishedSkipped`: `hookArgs(t, {"sessionId":"top","hook_event_name":"SessionStart","cwd":"/x"}, "--host","copilot","session-start")`; then Copilot Stop for `"top"` → `len(f.slack)==1 && len(f.tg)==1`; Copilot Stop for `"child"` → still `len(f.slack)==1 && len(f.tg)==1`; state `CopilotSessionKnown("top")` true, `CopilotSessionKnown("child")` false. Repeat with a snake_case SessionStart (`{"session_id":"top2","hook_event_name":"SessionStart"}`) → `"top2"` known and its Stop sent.
  - `TestCopilotTurnStartDoesNotAddUnknown`: after a Copilot SessionStart for `"top"`, a Copilot `turn-start` (`{"sessionId":"child","prompt":"x"}`) leaves `"child"` unknown; a Copilot turn-start for `"top"` moves `CopilotSessions["top"]` forward.
  - `TestCopilotNoSessionStartEvidence`: with no Copilot SessionStart ever recorded, Copilot Stop for `"child"` → sent (guard D17). With `CopilotSessionStartSeen` set to 8 days ago via `state.OpenDefault().Update` → sent.
  - `TestCopilotCloudAgentSkipped`: `COPILOT_AGENT_JOB_ID=j1`, Copilot Stop → no send.
  - `TestClaudeSessionStartNotRecordedAsCopilot`: a Claude `session-start` for `"cs"` leaves `CopilotSessions` empty and `CopilotSessionStartSeen` zero.
  - `TestDoctorAutomated`: call `doctorAutomated` directly with a `report{w:&buf}`, using `t.Setenv("COPILOT_HOME", t.TempDir())` so the Copilot home exists: snapshot with `CopilotSessionStartSeen = now-time.Hour` → output contains `✓ copilot: subagent Done filter active`; zero → contains `! copilot: no Copilot SessionStart recorded in the last 7 days`; `cfg.Noise.SkipFinishedAutomated=false` → no `copilot:` line; `COPILOT_HOME` pointing at a missing dir → no output; Copilot home exists but holds no hookbell hooks (and no plugin) → no output. For the active cases write a current hook file into the temp home (the install package's renderer or `hookbell install --host copilot` against it).
- [ ] **Step 3: Run and see them fail.** `go test ./internal/cli/ -run 'Automated|NonInteractive|Unattended|AgentID|Copilot(Subagent|TurnStart|NoSession|Cloud)|ClaudeSessionStart|ClaudeInteractive'` → FAIL.
- [ ] **Step 4: Implement in `hookParent`:**
  - In the `case "turn-start", kindSessionStart:` `st.Update` closure: `if h == event.HostCopilot && in.SessionID != "" { if kind == kindSessionStart { s.RecordCopilotSessionStart(in.SessionID, now) } else { s.TouchCopilotSession(in.SessionID, now) } }`.
  - Right after the background-hold block: `if kind == "finished" && cfg.Noise.SkipFinishedAutomated { var snap state.State; if h == event.HostCopilot { if s, err := st.Read(); err != nil { log.Debug("read state", "err", err) } else { snap = s } }; if r := filter.Automated(h, in, os.Getenv, snap, now); r != "" { log.Debug("suppressed", "kind", kind, "reason", "automated", "detail", r); return } }`. Log a failed Copilot SessionStart/turn-start state update at Error with `hint="Copilot ✅ Done may be skipped for this session"`. Read the state only for Copilot: no Claude rule uses it, and the Claude Done path is perf-tested by `TestBuiltBinaryHotPathFast`. Touch no state on this path. (Use the existing `st` and `now`; if `Read` returns a value type other than `state.State`, adapt the snapshot accordingly.)
- [ ] **Step 5: Implement `doctorAutomated`** and call it from `doctor.go` right after `doctorCopilot(r)` with the loaded config, a state snapshot (on read error use an empty `state.State`) and `time.Now()`. It prints nothing unless `cfg.Noise.SkipFinishedAutomated`, the Copilot home (via `install.CopilotHome()`) is an existing directory, and hookbell's Copilot hooks are active (`install.InspectCopilot(path) == install.CopilotCurrent` for `install.CopilotPath()`, or `install.CopilotPluginInstalled()`), mirroring `doctorCopilot`. Then: within `state.CopilotStartFresh` → `r.ok("copilot: subagent Done filter active (last SessionStart %s)", snap.CopilotSessionStartSeen.Local().Format(time.RFC3339))`; else `r.warn("copilot: no Copilot SessionStart recorded in the last 7 days: subagent Done filter inactive until a Copilot session starts with hookbell 0.9.0 or newer")`.
- [ ] **Step 6: Run** `go test ./...` → all ok; `go vet ./...` → clean; `gofmt -l .` → empty.
- [ ] **Step 7: Commit** `hook: skip Done for automated runs`.

### Task 5: Docs and release 0.9.0

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 4 (after Task 4, so docs and the 0.9.0 bump land last and match the shipped behaviour). Why this model: wording and values are fixed here; mechanical edits.

**Files:**
- Modify: `config.example.toml` (after `hold_finished_while_background` ~:90), `docs/configuration.md` (table row after :31), `README.md` (:25), `docs/copilot.md` (limitations list ~:19-23), `docs/limitations.md` (near :10)
- Modify: `plugin.json:4`, `.claude-plugin/plugin.json:3`, `internal/install/install_test.go:351`

**Interfaces:**
- Consumes: the names in **Global constraints** (no code dependency).
- Produces: nothing for other tasks.

**Done when:** `go test ./internal/install/` passes and `grep -rn "0.8.0" plugin.json .claude-plugin/plugin.json internal/install/install_test.go` prints nothing.

- [ ] **Step 1: `config.example.toml`**, under `[noise]` after `hold_finished_while_background = true`:
  ```toml
  # Skip "finished" for turns nobody is waiting on: Claude Code `claude -p`, Agent SDK and
  # GitHub Action runs and subagents; Copilot subagents and cloud coding agent runs.
  skip_finished_automated = true
  ```
- [ ] **Step 2: `docs/configuration.md`** row: `| \`noise.skip_finished_automated\` | \`HOOKBELL_SKIP_FINISHED_AUTOMATED\` | \`true\` | Skip \`finished\` for runs nobody is waiting on. Claude Code: \`CLAUDE_CODE_ENTRYPOINT\` is \`sdk-cli\`, \`sdk-ts\`, \`sdk-py\` or \`claude-code-github-action\`, or \`CLAUDE_CODE_SESSION_ATTENDED=0\`, or the Stop comes from a subagent. Copilot: the Stop comes from a subagent (a session hookbell never saw start), or \`COPILOT_AGENT_JOB_ID\` is set (cloud coding agent) |`
- [ ] **Step 3: `README.md:25`** Done row meaning becomes: `The turn completed (held back while background subagents or shells are still running, see \`noise.hold_finished_while_background\`; skipped for non-interactive runs and subagents, see \`noise.skip_finished_automated\`)`.
- [ ] **Step 4: `docs/copilot.md`** add a bullet to the limitations list: `**✅ Done for subagents and automated runs.** hookbell skips Done when a Copilot subagent finishes (Copilot runs each subagent as its own session, which never fires SessionStart) and for the cloud coding agent (\`COPILOT_AGENT_JOB_ID\`). This needs hookbell 0.9.0 or newer (no hook reinstall: the SessionStart hook is already wired) and works only once a Copilot session has started with it. Copilot sessions already open when you upgrade stop sending ✅ Done once any new Copilot session starts: restart them. A Copilot session idle for more than 48 hours also stops sending ✅ Done until it is restarted or resumed. \`copilot -p\`, the SDK, ACP and desktop-app automations cannot be told apart from an interactive session, so their Done is still sent. Turn the whole filter off with \`noise.skip_finished_automated = false\`.`
- [ ] **Step 5: `docs/limitations.md`** extend the `claude -p` bullet: `With \`noise.skip_finished_automated\` (default on) \`claude -p\`, Agent SDK and GitHub Action runs send no ✅ Done; other alerts still arrive.` Add a bullet: `**Long-idle Copilot sessions.** hookbell forgets a Copilot session after 48 hours without a prompt; after that the session sends no ✅ Done until it is restarted or resumed (Copilot runs SessionStart only once per session).` Add a bullet: `**Undocumented signals.** Detecting non-interactive Claude Code runs relies on \`CLAUDE_CODE_ENTRYPOINT\` and \`CLAUDE_CODE_SESSION_ATTENDED\`, and Copilot subagents on Copilot not firing SessionStart for them. None of these are documented; if a release changes them, Done may be sent again. For Claude Code a change can only make Done arrive again; for Copilot, a change in how it reports session ids could suppress Done for interactive sessions too: run \`hookbell doctor\` and set \`noise.skip_finished_automated = false\` if Done stops arriving.`
- [ ] **Step 6:** Bump `0.8.0` → `0.9.0` in the three files.
- [ ] **Step 7: Run** `go test ./internal/install/` → ok.
- [ ] **Step 8: Commit** `docs: document skip_finished_automated; release 0.9.0`.

## Review focus

1. Copilot `SessionStart` arrives with camelCase `sessionId` (native) or `session_id` (VS Code names) → recorded either way, because the adapter maps both (covered: `TestCopilotSubagentFinishedSkipped` uses both spellings).
2. State file written by hookbell 0.8.0 (no `copilot_sessions` key) → loads with an empty map, no error (test added in Task 1 `TestCopilotSessionsLegacyState`).
3. A skipped Done must not record `LastFinished`/dedupe/turn data, so a later real Done in the same session is not deduped (asserted in `TestFinishedSkippedClaudeNonInteractive`).
4. Claude Code `--agent` main session (`agent_type` without `agent_id`) → Done sent (`TestFinishedSkippedClaudeAgentID`).
5. Running the test suite inside Claude Code (`CLAUDE_CODE_SESSION_ATTENDED=0` in a `-p` run) must not break existing finished tests (Task 4 Step 1 `TestMain`).

## Verification

- [ ] Full test suite: `go test ./...`, expected all `ok`; `go vet ./...` clean; `golangci-lint run` clean if available.
- [ ] G1/G2/G5: Task 4 tests; plus manual: build `go build -o /tmp/hb ./cmd/hookbell`, and with `HOOKBELL_NO_DETACH=1 HOOKBELL_DEBUG=1` pipe a Stop JSON into `/tmp/hb hook finished` with `CLAUDE_CODE_ENTRYPOINT=sdk-cli` → debug log shows `reason=automated detail=non-interactive`.
- [ ] **Release gate for D14 (G1):** before tagging 0.9.0, the user dumps the hook env (`CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_SESSION_ATTENDED`) from a Stop hook in a local terminal `claude`, the VS Code extension, and the Claude desktop app if used (a throwaway `--settings`/settings hook that writes `env` to a file, as in the Prototype probe). Expected: attended is `1` or unset on all. Record the values in Context. If any interactive surface shows `ATTENDED=0`, stop and return to the user (e.g. apply the attended rule only when the entrypoint is empty or `cli`).
- [ ] G3/G4: Task 4 Copilot tests. Manual (user, on their machine): in the Copilot desktop app with hookbell 0.9.0 installed, run a prompt that uses a subagent; expect one Done for the main turn and none for the subagent; `hookbell doctor` shows `✓ copilot: subagent Done filter active`.
- [ ] G6: `TestDoctorAutomated`; docs diff reviewed; version grep clean.
- [ ] A1: `TestStdoutEmptyForEveryKind`, `TestRobustness`, `TestBadSecretsStillExitZero` still pass.
- [ ] Whole-branch review with review-code-loop (`sonnet`).

## Risks and open questions

- **Undocumented signals** (`CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_SESSION_ATTENDED`, Copilot skipping SessionStart for subagents) may change. Mitigation: the Claude Code rules and the Copilot cloud-agent rule fail open (Done sent); the Copilot subagent rule can fail closed (see the bullets below and the desktop-app manual check); documented in `docs/limitations.md`.
- **Copilot rule verified only statically** against CLI 1.0.63 (current releases are packed binaries) and not against the desktop app. Mitigation: D17 guard + doctor line + the user's manual check above. If the app's main session ids differ between SessionStart and Stop, all app Done would be skipped: the manual check catches that before release.
- **Sessions open at upgrade** lose every Copilot ✅ Done (main turn included) once any new Copilot session records a SessionStart, until restarted (D12; documented).
- **Copilot sessions idle >48h** lose every ✅ Done until restarted or resumed: the record is pruned (every `Store.Update`, Claude's included, prunes with the wall clock), `TouchCopilotSession` refreshes only ids still present, and Copilot fires `sessionStart` once per Session object (`_sessionStartHooksFired` in CLI 1.0.63), not per prompt. This follows from the user's 48h choice (D16); documented in `docs/copilot.md` and `docs/limitations.md`, pinned by `TestCopilotSessionPrunedNotRevived`.
- **SessionStart write failure fails closed:** if the Copilot SessionStart `st.Update` fails (lock or disk error) while the D17 guard is fresh, that session's main Done is skipped for its life. Mitigation: log that failure at Error level with `hint="Copilot ✅ Done may be skipped for this session"` (Task 4 Step 4).
- **`CLAUDE_CODE_SESSION_ATTENDED` on other interactive surfaces** (VS Code / JetBrains extensions, desktop app) is unprobed: if any reports `0`, the OR rule (D14) drops Done there. Gate: Verification probe below must pass before release.
- **D16 refresh rule:** the user chose "48h, capped at 1000"; the plan refreshes a known id on Copilot `UserPromptSubmit` (a subset of "any event", enough because every turn starts with one). Confirm at approval.
- **Added beyond decisions:** `doctorAutomated` output wording, the `TestMain` env clearing, and the specific doc wording. Accept or cut.

## Review

<!-- From Phase 6: the review-plan-loop report. One "Run" block per Phase 6 run, newest last; the Phase 8 gate reads the latest. -->

### Run 1

- **Rounds:** 2/5 · **Reviewer:** `opus`, agent ID `a4d8bd28158e029ee` · **Verdict:** APPROVED
- **Unresolved Critical/Important findings and disagreements:** none

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Important | Upgrade-time doc said open sessions only lose subagent filtering; they lose every Copilot Done once a new session starts | Fixed (docs/copilot.md, Risks) |
| R1-2 | Important | Risks claimed 48h-idle loss cannot happen; pruned ids are never revived and sessionStart fires once per Session | Fixed (Risks, docs, `TestCopilotSessionPrunedNotRevived`) |
| R1-3 | Important | `CLAUDE_CODE_SESSION_ATTENDED` unprobed on VS Code / desktop surfaces | Fixed (Verification release gate, Risks) |
| R1-4 | Minor | doctor warned for Copilot homes without hookbell hooks | Fixed (gate on InspectCopilot / plugin, test case) |
| R1-5 | Minor | "0.9.0 hooks" wording; SessionStart wired since 356b442 | Fixed |
| R1-6 | Minor | nil-map panic risk; round-trip test pruned by wall clock | Fixed (`s.init()`, zero-state test, `time.Now()`) |
| R1-7 | Minor | Extra state read on Claude Done hot path | Fixed (read only for Copilot) |
| R1-8 | Minor | SessionStart write failure fails closed | Fixed (Risks, Error log with hint) |
| R1-9 | Minor | Docs and version bump landed before feature code | Fixed (Task 5 to wave 4) |
| R1-10 | Minor | Ambiguous send-count assertions | Fixed (both channels) |
| R1-11 | Minor | "Never lost / every rule fails open" contradicted Copilot fail-closed cases | Fixed (limitations doc text, Risks) |

**Deferred Minor findings:** none
