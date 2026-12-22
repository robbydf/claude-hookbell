---
plan-work-status: reviewed
---

# Filter ✅ Done per project and session (0.10.0): Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a hookbell user silence ✅ Done alerts for chosen project + session combinations through rules in `config.toml`.

**Architecture:** `noise.mute_finished` is a list of `{ project, session }` wildcard rules. A pure `filter.Muted` matches them against the project and session names, and `deliver` (the detached delivery process, the first place those names are known) drops a matching Done before the away check, the hold and any state write. `doctor` lists the rules and reports broken ones.

**Tech stack:** Go 1.26, `github.com/BurntSushi/toml` v1.6.0 (already a dependency).

**Request:** "i want to have some configurable filter on the `Done` notifications. Specifically, i want to filter out per Project+Session combination. This will be release 0.10.0"

## Goals, non-goals, anti-goals

**Goals:** the outcomes this work must deliver. Each one is checkable, and a task or verification step proves it.

- G1: A Done whose project and session names both match a `noise.mute_finished` rule is not sent; every other Done is (proved by: Tasks 2, 3)
- G2: Matching covers the whole name, ignores case and treats `*` as any text; an unnamed session (every Copilot session included) matches only a pattern that also matches the empty name, such as `"*"` (proved by: Tasks 2, 3)
- G3: A broken rule (a missing field or a wrong type) is skipped with a warning in the log and in `doctor`; the other rules keep working (proved by: Tasks 1, 2, 3, 4)
- G4: `doctor` lists each active rule and prints nothing about rules when there are none (proved by: Task 4)
- G5: Docs describe the option, and the version is 0.10.0 everywhere (proved by: Task 5)

**Non-goals:** in scope for someone, some day, but not for this plan. An implementer who finds themselves doing one of these has drifted.

- N1: A `hookbell mute` command, or mutes stored in state (why: D3)
- N2: An only-send (allow) list (why: D2)
- N3: Muting any kind other than `finished`, including 💤 Waiting (why: D5)
- N4: Matching by session ID or branch, or reading Claude Code's auto-generated `ai-title` (why: D1; rules match the names alerts show)
- N5: A `HOOKBELL_*` variable for the rules (why: D11; a repository's settings could otherwise mute alerts)
- N6: `hookbell init` asking about, keeping or announcing the rules (why: D12)

**Anti-goals:** what this work must actively avoid or must not make worse, even as a side effect. Each one is a constraint every task obeys and the reviewers check.

- A1: Never lose a Done when something is unclear: a project lookup that timed out or a broken rule means the Done is sent (checked by: Task 3 `TestMuteRuleForFailsOpen`, `TestBrokenMuteRuleSkipped`, `TestWrongTypeMuteRuleKeepsAlerts`)
- A2: With no rules set, behaviour is unchanged and there is no extra git call, state read or transcript read (checked by: existing tests pass unmodified, except the version assertion in Task 5; reviewer confirms the early return in `muteRuleFor`)
- A3: A muted Done uses no dedupe or rate-limit slot, creates no hold, and does not stop a Waiting alert (checked by: Task 3 `TestMutedDoneTouchesNoSlots`, `TestMutedDoneNeverHolds`, `TestMutedDoneDoesNotDropHeldWaiting`)
- A4: No new dependency (checked by: `git diff --stat` shows no `go.mod` or `go.sum` change)
- A5: Hooks still always exit 0 and print nothing to stdout (checked by: `TestStdoutEmptyForEveryKind`; Task 3 asserts code and stdout)

## Delegation at a glance

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, commits, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | Config: `MuteRule`, `noise.mute_finished`, warnings | `sonnet` | `sonnet` | none | 1 |
| 2 | `filter.Muted` wildcard matcher | `sonnet` | `sonnet` | 1 | 2 |
| 4 | `doctor` lists rules and problems | `haiku` | `sonnet` | 1 | 2 |
| 3 | Drop muted Done in `deliver` | `sonnet` | `sonnet` | 1, 2 | 3 |
| 5 | Docs and release 0.10.0 | `haiku` | `sonnet` | 3, 4 | 4 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** 2 `haiku` · 3 `sonnet` · 0 `opus`. Tasks in the same wave run in parallel, and two tasks in a wave never touch the same file. Reviews always run in a separate subagent, never by the implementer reviewing its own work.

**Routing calls worth a second look:** Task 3 on `sonnet`: it edits the delivery path, but the placement and tests are pinned here; take it inline if it fails twice. Task 5 on `haiku` with a `sonnet` reviewer, because the text is user-facing.

## Context

- **Done path.** `hookParent` (`internal/cli/hook.go:207`) parses stdin, then for `finished`: background hold (`noise.hold_finished_while_background`), automated skip (`filter.Automated`, `noise.skip_finished_automated`), enabled channels, `event.Build`, `filter.Check` (`internal/filter/filter.go:51`: enabled, short turn, dedupe, rate limit), then `spawnDeliver` hands a spool to a detached child, which enriches, holds while the user is active, and sends.
- **Project and session name are only known in the child.** `enrichAlert` (`internal/cli/hook.go:667-685`) sets `Project`/`Branch` from `event.ProjectAndBranch(cwd)` and `SessionName` from `state.SessionTitles[session_id]` (recorded from the hook input's `SessionTitle` on turn-start/session-start), falling back to `event.TranscriptTitle` (last `custom-title` record in the transcript, `internal/event/transcript.go:20`; Claude only). Auto-generated `ai-title` transcript records exist but are not read, so an unnamed session has `SessionName == ""`.
- **Rendering.** Channels show `Project` and a `Session: <name>` line at every content level (`internal/channel/channel.go:76-100`). `SessionID` and `Cwd` are internal and never rendered.
- **Config.** `internal/config/config.go`: `Config` :112, `Events` :170, `Noise` :197, defaults :381, `loadFrom` :474 (unknown keys silently ignored; hook path is lenient and falls back to defaults with a warning), `validate` :646, `applyEnv` :741. No table arrays or globs exist yet. `hookbell init` rewrites the file from the struct (`Write` :616): known fields survive, comments do not.
- **CLI.** `Run` switch and `usageText` in `internal/cli/cli.go`. `doctor` shows no event settings except the Copilot filter status (`internal/cli/doctor.go:350`).
- **Tests.** `internal/cli/hook_test.go`: `setup(t, extra)` :138, `hook(t, kind, stdin)` :181, fakes `f.slack`/`f.tg`; `internal/cli/automated_test.go`: `stopJSON` :16, `sentCount` :20. `internal/config/config_test.go`: `envMap` :13, `writeTOML` :305.
- **Release.** Version in `.claude-plugin/plugin.json` and root `plugin.json` (checked by `.github/workflows/tag.yml:48-65`); no changelog. Done docs: `README.md:25`, `docs/configuration.md:27-32`, `config.example.toml`, `docs/copilot.md:24`. CI: `go vet ./...`, `go test -race ./...`, golangci-lint, 6-target cross-compile.

## Decisions

| # | Decision | Answer | Reason |
| --- | --- | --- | --- |
| D1 | How does a rule identify a session? | Project + session name, as shown in the alert | Readable, and keeps working for later sessions of the same name; user accepted that unnamed sessions need a name to be targeted specifically. |
| D2 | What does a rule do? | Mutes matching Done alerts; everything else is sent as today | User choice (recommended). |
| D3 | Where are rules set? | `config.toml` only, no new command | User choice (recommended); smallest change. |
| D4 | Commit per task? | Yes, one commit per finished and tested task on `claude/brave-hamilton-kn3n1z` | User choice. |
| D5 | Does a rule also mute the 💤 Waiting alert that Claude Code triggers ~60s after finishing? | No, Done only; Waiting is still sent | User choice (recommended). So a muted Done must not count as "done-held" or "done-sent" in `filter.Stale`. |
| D6 | How are names compared? | Whole name, `*` = any text, case-insensitive | User choice (recommended). |
| D7 | Are both rule fields required? | Yes; a whole project is `session = "*"` | A misspelled key must not silently widen a rule (unknown TOML keys are ignored today). |
| D8 | How do unnamed sessions match? | Only a session pattern that matches everything (`"*"`) matches them; Copilot sessions are always unnamed | User choice (recommended). |
| D9 | Config form | List of tables: `mute_finished = [ { project = "…", session = "…" }, … ]` under `[noise]` | Nothing is ambiguous when a name contains spaces or slashes. |
| D10 | Broken rule | Skip that rule, warn in the log and in `doctor`; other rules still apply | User choice (recommended). |
| D11 | Scope | As listed under Goals and Non-goals; no environment variable | User confirmed. |
| D12 | `hookbell init` re-run | Resets the rules with the rest of `[noise]`, as today | User chose this over keeping them. The scope text they confirmed in the same round still said "keep them across init"; the specific answer wins. Documented in Task 5. |
| D13 | `doctor` | Lists active rules, one line each; silent when there are none | User choice (recommended). |
| D14 | When unclear | Send the Done | User confirmed the anti-goals. |

## Design alternatives

**Explored with design-alternatives:** Skipped: the user picked the config form during grilling (D9), and only one placement of the check meets the anti-goals.

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: Tables + check at the start of `deliver` | Names known, nothing touched yet | `filter.Muted` called after the enabled-channels check, before `probeAway` | Covers detached and synchronous delivery; no hold, no slot used | A second git call when rules exist | **Chosen** |
| B: Check in `hookParent` | Decide earliest | Resolve names in the hook process | Spawns no child for a muted Done | Adds up to `gitTimeout` to the hook process | Rejected: slows the hook |
| C: Check inside `filter.Check` | Reuse the existing gate | Add names to `Alert` before `Check` | One gate for everything | Runs after the hold, so a held muted Done takes a hold slot and drops the Waiting alert (`done-held`) | Rejected: breaks A3 and D5 |
| D: `"project/session"` strings | Shortest config | List of strings | Less typing | Ambiguous when a name contains `/` | Rejected: D9 |
| E: Table keyed by project | Compact | `project = ["session", …]` | Short for many sessions | Names become TOML keys that need quoting | Rejected: D9 |

**Chosen design:** `config.Noise.MuteFinished MuteRules` (a `[]MuteRule` with a tolerant decoder) holds the rules as written. `MuteRule.Problem()` says what is wrong with a rule, and `Noise.MuteProblems()` renders those problems for the log and `doctor`; broken rules never fail a load. `filter.Muted(rules, project, session)` returns the first valid rule that matches. In `internal/cli/hook.go`, `muteRuleFor` resolves the names exactly as `enrichAlert` does (sharing a new `sessionName` helper) and `deliver` returns early on a match, logging `reason=muted`.

## Prototype

Skipped: no open question needed building. One library behaviour was checked with a throwaway program outside the repo (toml v1.6.0): an inline array of tables and `[[noise.mute_finished]]` decode to the same `[]struct`; a missing or misspelled field decodes to `""` with no error; `omitempty` omits an empty list; the encoder writes `[[noise.mute_finished]]` after the scalar `[noise]` keys. A wrong type (`session = 5`, or a single `[noise.mute_finished]` table) is by default a decode error for the whole file, which would stop every alert, so Task 1 decodes the list with its own `UnmarshalTOML`.

## Global constraints

- Go 1.26 language level; no change to `go.mod` or `go.sum`.
- TOML key: `noise.mute_finished`; rule fields: `project`, `session`. No `HOOKBELL_*` variable.
- Rules apply to `event.KindFinished` only.
- Debug-log reason for a muted Done: `muted`.
- `Alert.SessionID` and `Alert.Cwd` stay internal: never render or log them.
- Before a task is done: `gofmt -l .` prints nothing, and `go vet` and `go test` pass for the packages the task touches. After each wave the orchestrator runs both on `./...` plus `golangci-lint run ./...`.
- Outside package `config`, write rules with keyed fields (`config.MuteRule{Project: …, Session: …}`); `go vet` rejects unkeyed ones. `{"p","x"}` in this plan is shorthand for project, session.
- Implementers do not commit. The orchestrator runs each task's commit step after verifying and reviewing it, on `claude/brave-hamilton-kn3n1z`.

## File structure

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `internal/config/config.go` | Modify | `MuteRule`, `MuteRules`, `Noise.MuteFinished`, problem reporting, lenient-load warnings |
| `internal/config/config_test.go` | Modify | Decode, round-trip and problem tests |
| `internal/filter/mute.go` | Create | `Muted` and its wildcard matcher |
| `internal/filter/mute_test.go` | Create | Matching table |
| `internal/cli/hook.go` | Modify | `sessionName`, `muteRuleFor`, early return in `deliver` |
| `internal/cli/mute_test.go` | Create | End-to-end mute tests |
| `internal/cli/doctor.go` | Modify | `doctorMutes` |
| `internal/cli/doctor_mute_test.go` | Create | `doctorMutes` output |
| `config.example.toml`, `docs/configuration.md`, `docs/copilot.md`, `README.md` | Modify | User docs |
| `plugin.json`, `.claude-plugin/plugin.json`, `internal/install/install_test.go` | Modify | Version 0.10.0 |

## Tasks

### Task 1: Config rules

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 1. Why this model: well specified, but it touches the lenient-load path every hook uses.

**Files:**
- Modify: `internal/config/config.go` (`Noise` struct ~:197, `loadFrom` lenient block ~:500-540)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Consumes: nothing
- Produces:
  - `type MuteRule struct { Project string; Session string; bad string }` with tags `toml:"project"`, `toml:"session"`; the unexported `bad` holds a wrong-type problem found while decoding
  - `type MuteRules []MuteRule` with `func (m *MuteRules) UnmarshalTOML(v any) error`, which never returns an error
  - `Noise.MuteFinished MuteRules` with tag `toml:"mute_finished,omitempty"`
  - `func (r MuteRule) Problem() string`: `""` when valid
  - `func (n Noise) MuteProblems() []string`: one line per broken rule, in order; nil when there are none

**Done when:** `go test ./internal/config/` passes.

- [ ] **Step 1: Write the failing tests**
  - `TestMuteFinishedDecode`: both forms below, loaded with `LoadFrom`, give `MuteRules{{Project: "hookbell", Session: "nightly-*"}, {Project: "scratch", Session: "*"}}`; with no file, `len(cfg.Noise.MuteFinished) == 0`.

```toml
[noise]
mute_finished = [
  { project = "hookbell", session = "nightly-*" },
  { project = "scratch", session = "*" },
]
```

```toml
[[noise.mute_finished]]
project = "hookbell"
session = "nightly-*"
[[noise.mute_finished]]
project = "scratch"
session = "*"
```

  - `TestMuteFinishedRoundTrip`: `Defaults()` plus those two rules, through `Write` then `LoadFrom`, is `reflect.DeepEqual` to the original.
  - `TestMuteRuleProblem` (values are project, session): `{"p","s"}` → `""`; `{"","s"}` → `"project is missing"`; `{"p","  "}` → `"session is missing"`; `{"",""}` → `"project and session are missing"`.
  - `TestMuteFinishedBrokenRule`: the file has rule 1 `{ project = "a", session = "*" }` and rule 2 `{ project = "b", sesion = "x" }`. `LoadFrom` returns no error. `loadFrom(path, env, true)` returns no error, a warnings slice containing exactly `noise.mute_finished rule 2: session is missing; rule ignored`, and both rules still in `cfg.Noise.MuteFinished`.
  - `TestMuteFinishedWrongTypes`: for each `[noise]` value below, `LoadFrom` returns no error, a `min_task_duration = "45s"` written before it in `[noise]` still loads, and `MuteProblems()` is exactly as given (prefix `noise.mute_finished `, suffix `; rule ignored`):

| `mute_finished` | Problems (between prefix and suffix) |
| --- | --- |
| `[{ project = "a", session = 5 }, { project = "b", session = "*" }]` | `rule 1: session must be a string` |
| `[{ project = 1, session = 5 }]` | `rule 1: project and session must be strings` |
| `[{ project = 1 }]` | `rule 1: project must be a string` |
| `["a/b"]` | `rule 1: want a table with project and session` |
| `"a"` | `rule 1: want a list of tables with project and session` |
| a `[noise.mute_finished]` table (single brackets) with project `a`, session `*` | none; loads as one rule |
| `[{ Project = "a", Session = "*" }]` | none; loads as project `a`, session `*` |

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./internal/config/ -run Mute`
Expected: build failure, `undefined: MuteRule`

- [ ] **Step 3: Implement the type, field and methods in `internal/config/config.go`**

`UnmarshalTOML` follows `UserIDs.UnmarshalTOML` (`config.go:256`). It gets the raw map, so look keys up with `strings.EqualFold`, because the default decoder also ignores key case. toml v1.6.0 passes `[]any` for an inline list, `[]map[string]any` for `[[...]]` and `map[string]any` for a single table (taken as one rule). Anything of the wrong type becomes a rule with `bad` set, so one mistake never fails the file, which would stop every alert. `Problem` returns `bad` when set; otherwise a field is missing when it is empty after `strings.TrimSpace`. `MuteProblems` numbers rules from 1 and formats `noise.mute_finished rule %d: %s; rule ignored`. In `loadFrom`, append `cfg.Noise.MuteProblems()` to `warnings` in lenient mode only. Do not touch `validate`, `applyEnv` or `Defaults`. The field comment says that rules are file-only and match the names shown in alerts.

- [ ] **Step 4: Run them and confirm they pass**

Run: `go test ./internal/config/`
Expected: `ok`

- [ ] **Step 5: Commit**

```bash
git add internal/config
git commit -m "Add noise.mute_finished rules to the config"
```

### Task 2: Wildcard matcher

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: a small algorithm with edge cases.

**Files:**
- Create: `internal/filter/mute.go`
- Test: `internal/filter/mute_test.go`

**Interfaces:**
- Consumes: `config.MuteRule`, `MuteRule.Problem()` (Task 1)
- Produces: `func Muted(rules []config.MuteRule, project, session string) (config.MuteRule, bool)`: the first valid matching rule as written, or the zero rule and false

**Done when:** `go test ./internal/filter/` passes.

- [ ] **Step 1: Write the failing test** `TestMuted`, table-driven, one rule per row:

| rule project | rule session | project | session | muted |
| --- | --- | --- | --- | --- |
| `hookbell` | `docs` | `hookbell` | `docs` | yes |
| `HookBell` | `DOCS` | `hookbell` | `Docs` | yes |
| `hookbell` | `docs` | `hookbell` | `docs2` | no |
| `hookbell` | `docs` | `other` | `docs` | no |
| `hookbell` | `nightly-*` | `hookbell` | `nightly-` | yes |
| `hookbell` | `nightly-*` | `hookbell` | `my nightly-1` | no |
| `hookbell` | `*fix*` | `hookbell` | `bug fix 2` | yes |
| `hookbell` | `a*b*c` | `hookbell` | `a-b-b-c` | yes |
| `hookbell` | `a*a` | `hookbell` | `a` | no |
| `*` | `docs` | `anything` | `docs` | yes |
| `hookbell` | `feat/*` | `hookbell` | `feat/a/b` | yes |
| `hookbell` | `v[1].?` | `hookbell` | `v[1].?` | yes |
| `hookbell` | `v[1].?` | `hookbell` | `v1.0` | no |
| `hookbell` | ` my  task ` | `hookbell` | `my task` | yes |
| `hookbell` | `*` | `hookbell` | (empty) | yes |
| `hookbell` | `**` | `hookbell` | (empty) | yes |
| `hookbell` | `docs*` | `hookbell` | (empty) | no |
| `hookbell` | (empty) | `hookbell` | (empty) | no |
| (empty) | `*` | (empty) | `docs` | no |

  And `TestMutedFirstValidRule`: rules `{"p",""}`, `{"P","*"}`, `{"p","x"}` with names `p`, `x` return `{"P","*"}` and true; nil rules return false.

- [ ] **Step 2: Run it and confirm it fails**

Run: `go test ./internal/filter/ -run Muted`
Expected: build failure, `undefined: Muted`

- [ ] **Step 3: Implement `Muted` in `internal/filter/mute.go`**

Skip rules whose `Problem()` is not empty. Normalise pattern and name alike: lower-case with `strings.ToLower`, then collapse whitespace with `strings.Fields` and a single-space join. Only `*` is special, so do not use `path.Match` or `filepath.Match` (they treat `/`, `?` and `[` specially). An unexported `wildcard(pattern, name string) bool` splits the pattern on `*`, anchors the first and last parts, and finds the middle parts left to right in what remains between them.

- [ ] **Step 4: Run it and confirm it passes**

Run: `go test ./internal/filter/`
Expected: `ok`

- [ ] **Step 5: Commit**

```bash
git add internal/filter
git commit -m "Match project and session names against mute rules"
```

### Task 3: Drop muted Done alerts

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 3. Why this model: a delivery-path edit with the placement and tests pinned.

**Files:**
- Modify: `internal/cli/hook.go` (`deliver` ~:571, `enrichAlert` ~:669)
- Test: `internal/cli/mute_test.go` (create)

**Interfaces:**
- Consumes: `cfg.Noise.MuteFinished` (Task 1); `filter.Muted(rules, project, session) (config.MuteRule, bool)` (Task 2)
- Produces:
  - `func sessionName(st *state.Store, a event.Alert, transcriptPath string) string`
  - `func muteRuleFor(ctx context.Context, st *state.Store, cfg config.Config, a event.Alert, transcriptPath string) (config.MuteRule, bool)`

**Done when:** `go test ./internal/cli/` passes.

- [ ] **Step 1: Write the failing tests** in `internal/cli/mute_test.go`, using the existing `setup`, `hook`, `hookArgs`, `permIn`, `sentCount` and `newHoldEnvX`. Stop payloads need a `cwd`: use `"cwd":"/tmp/proj"` through `stopJSON`'s `extra` argument, which gives project `proj`. Name a session by first sending a `turn-start` hook with `"session_title":"Nightly 1"`; set `min_task_duration = "0s"` through `HOOKBELL_MIN_TASK_DURATION` so the turn is not too short. Rules go in through `setup`'s `extra`. Every test that expects 0 sent also asserts that the log has one `"muted"` line per muted Done, so that another filter cannot make it pass. In the `newHoldEnvX` tests, `e.deliver` logs to the default per-user log, so there load the config with `config.LoadLenient()` and call `deliver(cfg, logger(cfg.General.LogFile), sp, true)` directly.
  - `TestMutedDoneNotSent`: rule `{proj, nightly*}`. The Done of the session titled `Nightly 1` sends 0 with code 0 and empty stdout, and the log contains `"muted"`. A Done of a session titled `Docs`, and one of an unnamed session, each send 2 (Slack and Telegram).
  - `TestMutedDoneTranscriptTitle`: no `turn-start`; `transcript_path` points to a temp file with one line, `{"type":"custom-title","customTitle":"Nightly 1","sessionId":"<id>"}`. Same rule, 0 sent.
  - `TestMuteWholeProject`: rule `{proj, *}` mutes an unnamed Claude session and a Copilot `Stop` (send a Copilot `session-start` for its id first; `copilotStop` sends no `cwd`, so call `hookArgs(t, stopJSON(id, cwdExtra), "--host", "copilot", "finished")`); a Done with cwd `/tmp/other` sends 2.
  - `TestMuteOnlyAffectsDone`: rule `{*, *}`. `permIn` sends 2, and an `idle` hook (`Notification` with `notification_type` `idle_prompt`) for the session whose Done was just muted sends 2.
  - `TestMutedDoneDoesNotDropHeldWaiting`: `newHoldEnvX` with rule `{*, *}`. Deliver `finished` with `hold=true` (0 sent), then set `e.probes = 0`, `e.activeFor = 2` and `e.clock = e.clock.Add(time.Minute)`, build the `idle` alert and deliver it with `hold=true`: `e.sleeps == 2` and it sends 2. Without the clock step the test cannot catch a wrongly recorded dedupe entry.
  - `TestMutedDoneTouchesNoSlots`: after a muted Done, state has empty `Dedupe`, `Sends`, `Holding` and `Messages`.
  - `TestMutedDoneNeverHolds`: `newHoldEnvX` with an active user and rule `{*, *}`; delivering a `finished` alert with `hold=true` leaves `e.sleeps == 0`, `e.probes == 0` and no `Holding` record, and sends 0.
  - `TestBrokenMuteRuleSkipped`: rules `{ project = "proj" }` and `{ project = "other", session = "*" }`. A Done from `/tmp/proj` sends 2, one from `/tmp/other` sends 0, and the log contains `noise.mute_finished rule 1: session is missing; rule ignored`.
  - `TestWrongTypeMuteRuleKeepsAlerts`: rule `{ project = "proj", session = 5 }`. `permIn` sends 2, and a Done from `/tmp/proj` sends 2.
  - `TestMuteRuleForFailsOpen`: with rule `{*, *}` and a `finished` alert, `muteRuleFor` returns true for a live context and false for an already cancelled one.

- [ ] **Step 2: Run them and confirm they fail**

Run: `go test ./internal/cli/ -run Mute`
Expected: build failure, `undefined: muteRuleFor`

- [ ] **Step 3: Implement in `internal/cli/hook.go`**
  - Move the session-name lookup out of `enrichAlert` into `sessionName` unchanged: the recorded title first, then `event.TranscriptTitle` for Claude alerts with a transcript path. `enrichAlert` calls it.
  - `muteRuleFor` returns false at once unless `a.Kind` is `event.KindFinished` and `len(cfg.Noise.MuteFinished) > 0`. Otherwise it resolves the project with `event.ProjectAndBranch` under a `gitTimeout` context derived from `ctx`, and returns false if that context has an error afterwards (use `defer cancel()`: `enrichAlert` cancels straight after its lookup, and copying that would make the error always set), because a cut-off lookup falls back to the folder name and could match the wrong rule. It then calls `filter.Muted` with both names passed through `channel.OneLine(name, 0)`, so rules see what the alert shows.
  - `deliver` calls it with `context.Background()` right after the `len(names) == 0` return and before `idleDetector()`. On a match it logs `log.Debug("suppressed", "kind", string(a.Kind), "reason", "muted", "rule_project", r.Project, "rule_session", r.Session)` and returns.

- [ ] **Step 4: Run them and confirm they pass**

Run: `go test ./internal/cli/`
Expected: `ok`

- [ ] **Step 5: Commit**

```bash
git add internal/cli/hook.go internal/cli/mute_test.go
git commit -m "Skip Done alerts that match a mute rule"
```

### Task 4: Show rules in doctor

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 2. Why this model: a few lines following the `doctorAutomated` pattern, with exact output given.

**Files:**
- Modify: `internal/cli/doctor.go` (`runDoctor` ~:37, new function next to `doctorAutomated` ~:350)
- Test: `internal/cli/doctor_mute_test.go` (create)

**Interfaces:**
- Consumes: `cfg.Noise.MuteFinished`, `MuteRule.Problem()`, `Noise.MuteProblems()` (Task 1)
- Produces: `func doctorMutes(r *report, cfg config.Config)`

**Done when:** `go test ./internal/cli/ -run Doctor` passes.

- [ ] **Step 1: Write the failing test** `TestDoctorMutes`, calling `doctorMutes(&report{w: &buf}, cfg)` as `TestDoctorAutomated` does:
  - No rules: output is `""`.
  - Rules `{"hookbell","nightly-*"}`, `{"b",""}`, `{"scratch","*"}`: output is exactly the text below, and `report.failed` is false.

```text
✓ muted ✅ Done: project "hookbell", session "nightly-*"
✓ muted ✅ Done: project "scratch", session "*"
! noise.mute_finished rule 2: session is missing; rule ignored
```

- [ ] **Step 2: Run it and confirm it fails**

Run: `go test ./internal/cli/ -run DoctorMutes`
Expected: build failure, `undefined: doctorMutes`

- [ ] **Step 3: Implement `doctorMutes`** and call it in `runDoctor` right after `doctorAutomated`

`r.ok("muted ✅ Done: project %q, session %q", …)` for each valid rule in order, then `r.warn("%s", …)` for each entry of `MuteProblems()`.

- [ ] **Step 4: Run it and confirm it passes**

Run: `go test ./internal/cli/ -run Doctor`
Expected: `ok`

- [ ] **Step 5: Commit**

```bash
git add internal/cli/doctor.go internal/cli/doctor_mute_test.go
git commit -m "List mute rules in doctor"
```

### Task 5: Docs and release 0.10.0

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 4. Why this model: the content is pinned below; the reviewer checks user-facing wording.

**Files:**
- Modify: `config.example.toml`, `docs/configuration.md`, `docs/copilot.md`, `README.md`
- Modify: `plugin.json:4`, `.claude-plugin/plugin.json:3`, `internal/install/install_test.go:351`

**Interfaces:**
- Consumes: the behaviour of Tasks 1 to 4
- Produces: nothing later tasks use

**Done when:** `go test ./...` passes and `grep -rnI '0\.9\.0' . --exclude-dir=.git --exclude-dir=plans` lists only `docs/copilot.md` and `internal/cli/doctor.go` (both state the version that introduced the Copilot filter, and stay).

- [ ] **Step 1: Change the version** from `0.9.0` to `0.10.0` in the two `plugin.json` files and the `install_test.go` assertion
- [ ] **Step 2: `config.example.toml`**: after `skip_finished_automated`, add a comment and this commented-out example. Change the header sentence "Every key below has a HOOKBELL_* override" to except `general.env_overrides` and `noise.mute_finished`.

```toml
# mute_finished = [
#   { project = "claude-hookbell", session = "nightly-*" },
#   { project = "scratch", session = "*" },
# ]
```

- [ ] **Step 3: `docs/configuration.md`**: add a table row after `noise.skip_finished_automated` (env var `none (file only)`, default `none`, linking to the new section), and a section `## Muting Done for some sessions` before `## Secrets`, with the example above uncommented and these facts:
  - A Done is muted when both names match a rule; both fields are required.
  - The names are the `Project:` and `Session:` lines of the alert. The project is the git repository's folder name, or the working folder's name outside a repository, so two repositories with the same folder name are not told apart.
  - A linked git worktree has its own folder name, so it needs its own rule or a wildcard.
  - `*` stands for any text, the whole name must match, and case is ignored.
  - Name a session with `claude -n <name>` or `/rename <name>`. A session without a `Session:` line is matched only by `session = "*"`. After a rename, the new name may apply only from your next prompt.
  - Only ✅ Done is muted. Claude Code's 💤 Waiting alert still arrives about 60 seconds later; `events.idle = false` turns that off for every session.
  - A rule with a missing field or a wrong type is ignored, with a warning in the log and in `hookbell doctor`, which also lists the active rules.
  - Re-running `hookbell init` and replacing the config resets `[noise]`, these rules included.
  - With the `[[noise.mute_finished]]` form, put the rules after all other `[noise]` keys: in TOML, keys that follow such a header belong to the rule.
  Also add the mute rules (Done only) just before the away check in that file's sentence listing the filters in order ("event enabled, min duration, dedupe, rate limit, away check, in that order").
- [ ] **Step 4: `docs/copilot.md`**: extend the "No session name and no account line" bullet: Copilot sessions can be muted only per project, with `session = "*"`.
- [ ] **Step 5: `README.md`**: in the ✅ Done table row, add that it can be muted per project and session, see `noise.mute_finished`.
- [ ] **Step 6: Verify**

Run: `go test ./... && gofmt -l .`
Expected: every package `ok` or `no test files`, and nothing from `gofmt`

- [ ] **Step 7: Commit**

```bash
git add config.example.toml docs README.md plugin.json .claude-plugin/plugin.json internal/install/install_test.go
git commit -m "Document mute rules and release 0.10.0"
```

## Review focus

1. A name containing `/`, `[` or `?` → compared literally (test added in Task 2)
2. A name with extra spaces, or a pattern with stray spaces around it → still matches (test added in Task 2)
3. A Done muted while the user is active → no hold is created, so Waiting is unaffected (test added in Task 3)
4. The project lookup is cut off and falls back to a folder name that matches another rule → the Done is sent (test added in Task 3)
5. One broken rule beside a valid one → the valid one still mutes (test added in Task 3)

## Verification

- [ ] Full suite: `go vet ./... && go test -race ./... && gofmt -l .`, expected all `ok` and no `gofmt` output
- [ ] Lint: `golangci-lint run ./...`, expected `0 issues`
- [ ] Cross-compile: `GOOS=windows GOARCH=amd64 go build ./...` and `GOOS=darwin GOARCH=arm64 go build ./...` succeed
- [ ] Goals: G1, G2 by the Task 2 table and the Task 3 tests; G3 by `TestMuteFinishedBrokenRule`, `TestMuteFinishedWrongTypes`, `TestWrongTypeMuteRuleKeepsAlerts`, `TestBrokenMuteRuleSkipped` and `TestDoctorMutes`; G4 by `TestDoctorMutes`; G5 by Task 5's grep and the version assertion at `internal/install/install_test.go:351`
- [ ] Anti-goals: A1, A3 by the Task 3 tests; A2 by the unmodified existing tests and a read of `muteRuleFor`; A4 by `git diff --stat` against the default branch; A5 by `TestStdoutEmptyForEveryKind`
- [ ] Manual check: with a scratch `HOOKBELL_CONFIG` outside the repo holding one valid and one broken rule, `go run ./cmd/hookbell doctor` prints one `muted ✅ Done` line and one `!` line
- [ ] Whole-branch review with review-code-loop (`sonnet`)

## Risks and open questions

- **`init` resets the rules** (D12). A user who re-runs the wizard loses them. (Mitigation: documented in Task 5. The user decides whether to revisit.)
- **Muted sessions can still ping** through 💤 Waiting about a minute later (D5). (Mitigation: documented, with `events.idle` as the global switch.)
- **Same-named repositories share rules**, because the project is only a folder name. (Mitigation: documented.)
- **A name that changes during a hold is not re-checked.** Rules are matched once, before a Done is held (up to 10 minutes by default), so a session renamed in that window can send a Done whose name matches a rule. (Accepted: rare, and it errs towards sending.)
- **A TOML syntax error still fails the whole file**, as today. (Mitigation: `doctor` reports it. Wrong types inside `mute_finished` do not.)
- **Added beyond the agreed decisions:** whitespace in names is collapsed before comparing, because alerts show names that way. The user can cut this.

## Review

### Run 1

- **Rounds:** 2/5 · **Reviewer:** `opus`, agent ID `a0219e547c7ef3012` · **Verdict:** APPROVED
- **Unresolved Critical/Important findings and disagreements:** none

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Important | A wrong type in a rule failed the whole config and stopped every alert | Fixed: tolerant decoder in Task 1, tests in Tasks 1 and 3 |
| R1-2 | Minor | Unkeyed `MuteRule` literals fail `go vet` outside `config` | Fixed |
| R1-3 | Minor | The filter-order sentence in the docs would be out of date | Fixed in Task 5 |
| R1-4 | Minor | A linked worktree has a different project name | Fixed in Task 5 |
| R1-5 | Minor | The Waiting test did not cover the hold path | Fixed: new test |
| R1-6 | Minor | Tests expecting 0 sent could pass because of another filter | Fixed: assert the `muted` log line |
| R1-7 | Minor | A rename during a hold is not re-checked | Accepted, listed in Risks |
| R1-8 | Minor | Copying `gcancel()` would break the timeout check | Fixed |
| R1-9 | Minor | No lint step | Fixed |
| R1-10 | Minor | Whole-repo checks clash between parallel tasks | Fixed |
| R2-1 | Minor | Hold tests log to the default log, not the test log | Fixed after the verdict |
| R2-2 | Minor | The held-Waiting test missed a `done-sent` regression | Fixed after the verdict |
| R2-3 | Minor | The custom decoder was case-sensitive on keys | Fixed after the verdict |
| R2-4 | Minor | `UserIDs.UnmarshalTOML` line reference said to be wrong | Rebutted: `grep` shows it at `config.go:256`, as the plan had it |

The three R2 fixes apply the reviewer's own suggestions. The reviewer said none needs another round, so they were not re-reviewed.

**Deferred Minor findings:** none
