---
plan-work-status: grilling
---

# Skip ✅ Done for subagents and non-interactive runs: Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

<!-- Header: title and Request in Phase 0; the rest in Phase 5. -->

**Goal:** <one sentence: what this builds and for whom>

**Architecture:** <2-3 sentences: the chosen approach>

**Tech stack:** <key languages, frameworks, libraries>

**Request:** "Will you be able to exclude `Done` being sent for subagents and non-interactive modes?"

## Goals, non-goals, anti-goals

<!-- Filled in Phase 2 (grilling). -->

**Goals:** the outcomes this work must deliver. Each one is checkable, and a task or verification step proves it.

- G1: <outcome> (proved by: <task / verification step>)

**Non-goals:** in scope for someone, some day, but not for this plan. An implementer who finds themselves doing one of these has drifted.

- N1: <thing we are deliberately not doing now> (why: <reason>)

**Anti-goals:** what this work must actively avoid or must not make worse, even as a side effect. Each one is a constraint every task obeys and the reviewers check.

- A1: <thing that must not happen, e.g. "no new runtime dependency", "public API of `X` unchanged", "cold start no slower than today"> (checked by: <how>)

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

- **Done path.** `hookbell hook finished` is the Claude Code `Stop` hook (`hooks/hooks.json`, `internal/install/install.go:43`; Copilot `internal/install/copilot.go:31`). `hookParent` (`internal/cli/hook.go:205`) parses stdin via `readHostInput`, resolves the session, checks `handledByRespond`, then for `finished` with `noise.hold_finished_while_background` returns early when `in.PendingBackground() > 0` (`hook.go:249-257`), then `filter.Check` (enabled, `min_task_duration`, dedupe, rate limit; `internal/filter/filter.go:51-83`) and `spawnDeliver`.
- **Hook input.** `event.HookInput` (`internal/event/event.go:56-87`) parses `session_id`, `transcript_path`, `cwd`, `hook_event_name`, `permission_mode` (parsed, never read), Stop fields `stop_hook_active`, `last_assistant_message`, `background_tasks`. It does **not** parse `agent_id` / `agent_type`; `internal/event/testdata/unknown_fields.json` carries `agent_id` as an ignored field.
- **No existing detection** of subagents (beyond `background_tasks`), `claude -p`, the Agent SDK, or `CLAUDE_CODE_ENTRYPOINT` anywhere in the repo. `docs/limitations.md:10` only notes that `claude -p` tears hooks down at exit.
- **Claude Code signals (docs, via claude-code-guide).** `Stop` fires when the main agent finishes; Task/Agent-tool subagents fire `SubagentStop`, which hookbell does not hook, so in-session subagents should already never send Done. Documented common input fields include `agent_id` and `agent_type`; `agent_type` is "present when the session uses `--agent` or the hook fires inside a subagent". No documented hook-input field marks print mode / SDK. `CLAUDE_CODE_ENTRYPOINT` is set in hook processes' environment (observed here: `remote_mobile`) but its values are not documented; commonly reported values are `cli` (interactive), `sdk-cli` (`claude -p`), `sdk-ts`, `sdk-py`, `claude-code-github-action`, `claude-vscode`, `claude-desktop`, unverified.
- **Noise option pattern.** Struct field `internal/config/config.go:196-208`; default `:380-391`; env override `:795-797` and env doc comment `:26-28`; docs `config.example.toml:87-90`, `docs/configuration.md:31-32`; `hookbell init` does not ask about `hold_finished_while_background` (`initcmd.go:449-466`); doctor does not print noise options. Tests: `internal/cli/hook_test.go` (`TestFinishedHeldWhileBackgroundPending` :285, `TestFinishedNotHeldWhenSettingOff` :323), `internal/event/event_test.go` (`TestPendingBackground` :185), `internal/config/config_test.go` (`TestHoldFinishedWhileBackgroundOverrides` :125).
- **Copilot.** The Copilot adapter (`internal/event/copilot.go`) has no background or subagent fields; Stop maps to finished.

## Decisions

<!-- From Phase 2 (grilling). One row per settled decision. -->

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
| D9 | Copilot | Investigated (haiku research; docs.github.com unreachable here, so from search snippets and the github/copilot-cli CHANGELOG): Copilot has separate `agentStop` (main agent) and `subagentStop` events; hookbell wires only `Stop`→finished (`internal/install/copilot.go:31`), so Copilot subagents already send no Done. No documented non-interactive signal for Copilot (only `COPILOT_HOOK_DEPTH`, `COPILOT_HOOK_DIR`). So: no Copilot code change; docs state that the option applies to Claude Code only, and why. | User asked to investigate; nothing to detect. |
| D10 | Release | 0.9.0: bump `plugin.json`, `.claude-plugin/plugin.json` and the expected version in `internal/install/install_test.go`. | New default-on option changes which alerts users get. |
| D11 | Anti-goals | Only "hooks stay exit-0, no stdout; unreadable env or input never errors" was selected. Not selected (so allowed): new hook wiring such as `SubagentStop`, new dependencies. "Never drop interactive Done" was not selected, but D5 and D7 already keep interactive Done. | User choice. |

## Design alternatives

<!-- From Phase 3. List the alternatives even when the phase was skipped: then give the ones you weighed informally, and why one shape was obvious. -->

**Explored with design-alternatives:** <yes, N designs / Skipped: reason>

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: <name> | <e.g. minimal surface> | <...> | <...> | <...> | **Chosen** |
| B: <name> | <e.g. max flexibility> | <...> | <...> | <...> | Rejected: <why> |
| C: <name> | <e.g. common case first> | <...> | <...> | <...> | Rejected: <why> / parts folded into A |

**Chosen design:** <a paragraph describing the design the tasks implement: its interfaces, data shapes, and what it hides. If it is a hybrid, say what came from which alternative.>

## Prototype

<!-- From Phase 4. -->

- **Question:** <what the prototype had to answer>
- **Verdict:** <the answer, in a sentence or two>
- **Where it lives:** <path, or branch `prototype/<name>`>
- **Changed:** <decisions or design updated because of it, or "nothing">

<!-- Or replace the list with one line: `Skipped: <reason>` -->

## Global constraints

<!-- Phase 5. Requirements every task inherits, one line each with exact values: version floors, dependency limits, naming and copy rules, platform requirements. Anti-goals are already implied; repeat one here only if it needs an exact value. -->

## File structure

<!-- Phase 5. Every file created or modified, and what it is responsible for. This is where the decomposition gets locked in. -->

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `exact/path/to/file.ext` | Create | <one responsibility> |

## Tasks

<!-- Phase 5. One block per task, numbered to match Delegation at a glance. -->

### Task 1: <Component name>

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: <one line>

**Files:**
- Create: `exact/path/to/file.ext`
- Modify: `exact/path/to/existing.ext:123-145`
- Test: `tests/exact/path/to/test.ext`

**Interfaces:**
- Consumes: <what this task uses from earlier tasks: exact signatures>
- Produces: <what later tasks rely on: exact names, parameter and return types>

**Done when:** <the command and the expected result>

- [ ] **Step 1: Write the failing test** `<test name>`, asserting <exact values>

```<lang>
<test code: name and assertions only>
```

- [ ] **Step 2: Run it and confirm it fails**

Run: `<command>`
Expected: FAIL with "<message>"

- [ ] **Step 3: Implement `<name>(<params>) -> <return>` in `<file>`**

<One line on the approach when the signature and the test leave a choice. A code block only for an algorithm they don't determine.>

- [ ] **Step 4: Run it and confirm it passes**

Run: `<command>`
Expected: PASS

- [ ] **Step 5: Commit** (only if **Decisions** says to commit per task; otherwise delete this step)

```bash
git add <files>
git commit -m "<type>: <message>"
```

### Task 2: ...

## Review focus

<!-- Phase 5. Up to five inputs or failure modes that the requirements imply but no task's tests exercise, most likely to bite first. One line each: the input or condition, and the behavior a reasonable person would expect. Add a test for each line to the task that owns the code. An empty list means you checked and found none. -->

1. <input / condition> → <expected behavior> (test added in Task <n>)

## Verification

<!-- Phase 5. End-to-end checks beyond each task's done-criteria. -->

- [ ] Full test suite: `<command>`, expected <result>
- [ ] Each goal G1..Gn proved: <how>
- [ ] Each anti-goal A1..An held: <how>
- [ ] Manual check: <what to try, and what you should see>
- [ ] Whole-branch review with review-code-loop (`sonnet`)

## Risks and open questions

<!-- Phase 5. Anything added beyond the agreed decisions, for the user to accept or cut. Risks, each with a mitigation. Questions still open. -->

- <risk or question> (mitigation / who decides)

## Review

<!-- From Phase 6: the review-plan-loop report. One "Run" block per Phase 6 run, newest last; the Phase 8 gate reads the latest. -->

### Run 1

- **Rounds:** <N>/5 · **Reviewer:** `<opus / sonnet>`, agent ID `<id>` · **Verdict:** <APPROVED / CHANGES_REQUIRED>
- **Unresolved Critical/Important findings and disagreements:** <list, or "none">

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Important | <...> | Fixed / Rebutted: <why> / Deferred |

**Deferred Minor findings:** <list, or "none">
