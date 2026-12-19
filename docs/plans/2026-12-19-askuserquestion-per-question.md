---
plan-work-status: approved
---

# AskUserQuestion: one question per message, answerable from Slack/Telegram: Implementation Plan

> **For agentic workers:** implement this plan with the `orchestrate-with-subagents` skill, wave by wave, in the order **Delegation at a glance** gives: the tasks in a wave run in parallel, and each wave starts after the previous one is verified. Each task's **Delegate** line says which model implements it and which reviews it. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let hookbell users answer every AskUserQuestion prompt (several questions, multi-select, typed "Other") from Slack and Telegram, one question per message.

**Architecture:** One pending request per call carries a persisted `qflow.Flow`. A pure `qflow.Apply` turns taps and typed replies into state changes inside the existing state-file lock, and the waiting `respond` hook posts each next question to every channel. It prints one PermissionRequest decision with all answers once the flow is complete.

**Tech stack:** Go (standard library only), Telegram Bot API, Slack Web API plus Socket Mode, Claude Code `PermissionRequest` hook.

**Request:** "is there a way to have this asked individually so that i can answer in Slack/Telegram? These questions were asked during a planning stage with grilling" (with a screenshot of a Slack notification for an AskUserQuestion call carrying four questions joined by " / ", ending "Answer in the terminal").

## Goals, non-goals, anti-goals

**Goals:** the outcomes this work must deliver. Each one is checkable, and a task or verification step proves it.

- G1: An AskUserQuestion call with several questions can be answered from Slack and Telegram, one question at a time, and Claude receives every answer in one decision (proved by: Tasks 3, 5)
- G2: Multi-select questions can be answered from the phone with toggles and Done (proved by: Tasks 1, 4, 5)
- G3: Free text ("Other") can be answered from the phone by tapping Other and replying (proved by: Tasks 6, 7)
- G4: Question alerts (one-way and reply messages) show a numbered list, one question per line with header and option labels, instead of the `" / "` join (proved by: Tasks 2, 4)
- G5: Docs updated (replies, limitations, Slack manifest) and the release is 0.8.0 (proved by: Task 9)

**Non-goals:** in scope for someone, some day, but not for this plan. An implementer who finds themselves doing one of these has drifted.

- N1: A Back/undo button (why: D7)
- N2: Free text for permission or plan prompts (why: only questions have an "Other" answer)
- N3: Replies to MCP elicitation dialogs (why: not AskUserQuestion; separate hook path)
- N4: Replies to Copilot `ask_user` (why: Copilot has no PermissionRequest reply path)

**Anti-goals:** what this work must actively avoid or must not make worse, even as a side effect. Each one is a constraint every task obeys and the reviewers check.

- A1: Never send Claude a partial or guessed answer: a decision is printed only once every question has an accepted answer (checked by: `TestNeverCompleteEarly`, `TestDecisionAnswers`)
- A2: Nothing is ever allowed on a timeout (checked by: `TestFlowTimeoutDiscards`)
- A3: Permission and plan reply behaviour unchanged (checked by: existing tests pass unmodified)
- A4: With replies off, one-way question alerts keep being sent; only their text format changes (checked by: `internal/cli/hook_test.go` question tests, Task 2 tests)

## Delegation at a glance

Who does each task, under orchestrate-with-subagents routing. Opus orchestrates throughout: it briefs each subagent, verifies the result, and integrates.

| Task | Work | Implementer | Reviewer | Depends on | Wave |
| --- | --- | --- | --- | --- | --- |
| 1 | Pure `qflow` core: Apply, choices, never-early property | `sonnet` | `opus` | none | 1 |
| 2 | Numbered question text in one-way alerts | `haiku` | `sonnet` | none | 1 |
| 3 | Persisted `Flow`, `FlowOf`, `DecisionAnswers`, choice validation | `sonnet` | `sonnet` | 1 | 2 |
| 4 | Step rendering (`View`) and fit rule (`MarkFit`) | `sonnet` | `sonnet` | 1 | 2 |
| 5 | Tap flow end to end: dispatchers, waiter `advance`, respond | `opus` (inline) | `opus` (subagent) | 3, 4 | 3 |
| 6 | Telegram typed answers (`GetReplies`, force reply, `HandleText`) | `sonnet` | `opus` | 5 | 4 |
| 7 | Slack package: thread events, scopes, `PostThread`, doctor | `sonnet` | `opus` | 5 | 4 |
| 8 | Slack typed answers in the reply flow (`HandleThread`, `OtherOK`) | `sonnet` | `opus` | 6, 7 | 5 |
| 9 | Docs and release 0.8.0 | `haiku` | `sonnet` | 2, 8 | 6 |
| Final | Whole-branch review (review-code-loop) | n/a | `sonnet` | all | last |

**Totals (implementers):** 2 `haiku` · 6 `sonnet` · 1 `opus`.

**Routing calls worth a second look:** Task 1 is a `sonnet` implementation with an `opus` review, because the code is specified but carries A1. Tasks 6, 7 and 8 get `opus` reviews because typed text is new untrusted input that answers Claude.

## Context

- **Wiring.** `hooks/hooks.json:40` runs `hookbell hook question` (async, one-way alert) on `PreToolUse` for `AskUserQuestion`. `hooks/hooks.json:98-106` runs `hookbell hook respond` on `PermissionRequest` (matcher `*`). That hook posts the alert with buttons and blocks until a phone tap, a terminal answer or `replies.timeout` (default 30m, 30s to 55m; hook timeout 3600s).
- **One-way alert text.** `internal/event/event.go:157-177` (`toolPreview`) joins every `questions[].question` with `" / "`. That is the screenshot's text. Options, `header` and descriptions are never shown.
- **Answerable questions today.** `internal/reply/reply.go:306-334` `SingleQuestion` accepts only exactly one non-multiSelect question with 1 to `MaxOptions` (20) options. `Decision` (`reply.go:353-406`) answers it by returning `PermissionRequest` `allow` with `updatedInput` = the original input plus `answers: {<question text>: <option label>}`. So Claude Code already accepts phone answers for AskUserQuestion through `updatedInput.answers`; it only isn't built for several questions.
- **Fallback.** Anything else gets no buttons and the footer `footerTerminal` "Answer in the terminal" (`internal/cli/respond.go:394`, used at `:447`; Slack `respond_slack.go:88,163`). Documented in `docs/limitations.md:15` and the Roadmap (`:23`). No reason is given for the limit.
- **Request model.** `internal/state/state.go:145-160` `PendingRequest`: one message per request (`MessageID`, `Slack *SlackMessage`), `Options int`, one `Answer *Answer` with a single `Choice` string. Callback data is `hb:<6-char id>:<choice>`, choices `a`, `d`, `o<n>` (`reply.go:30-35,116-119`; Telegram cap 64 bytes). Dispatchers match taps: `internal/reply/dispatch.go:56` (Telegram), `dispatch_slack.go:82` (Slack). With both channels on, the first answer wins and the other message is edited.
- **Tests.** `internal/event/event_test.go:37` (expects `"Which database? / Use migrations?"`), `internal/reply/reply_test.go:102` `TestSingleQuestion`, `internal/cli/respond_test.go:280,305,608`, `internal/cli/respond_slack_test.go:371,391`, `internal/cli/respond_security_test.go:237-285`.

## Decisions

| # | Decision | Answer | Reason |
| --- | --- | --- | --- |
| D1 | How should a call with several questions appear in Slack/Telegram? | One at a time: post Q1 with buttons; once it is answered, mark it and post Q2, and so on. Claude gets all answers together after the last one. | Keeps the chat tidy and each question answerable on its own. |
| D2 | Can multi-select questions be answered from the phone? | Yes: a toggle button per option (☑/☐) plus a ✅ Done button. | |
| D3 | Can free text (the terminal's "Other") be answered from chat? | Yes, in this plan. | User chose this over the recommended "not now". |
| D4 | Should alerts show each question on its own line? | Yes: a numbered list with header and option labels, replacing the `" / "` join, in both the one-way alert and the reply message. | |
| D5 | What does `replies.timeout` measure for a sequence? | The whole call, from the first post. On timeout, answers so far are dropped and the terminal keeps waiting. | |
| D6 | What happens to phone answers when the call ends another way (terminal, timeout, turn end)? | Discarded. Every posted message is edited ("Answered in terminal" / "Timed out") and Claude gets only a complete set of answers. | A hook can't partly fill the terminal dialog. |
| D7 | Back button to change an earlier answer? | No. Each tapped answer is final; the terminal stays available. | |
| D8 | With Slack and Telegram both on? | Mirror both: each question goes to both, the first answer per question wins, the other copy is edited "Answered on X", and the next question goes to both. | Today's rule, applied per question. |
| D9 | Release | Ships as 0.8.0: bump `plugin.json`, `.claude-plugin/plugin.json` and `internal/install/install_test.go:351`. | User request. |
| D10 | How is free text entered? | Tap ✍️ Other. Telegram: the bot sends a "Type your answer" prompt with `force_reply`, and the reply to that prompt is the answer. Slack: the reply in the question message's thread is the answer. Only a reply after Other counts. | Stray chat messages are never taken as answers. |
| D11 | How is free text switched on? | On by default: the Other button always shows (no new setting). | User chose this over the recommended opt-in setting. |
| D12 | Checks on typed text | Only allowed users in the configured chat/channel (as for taps); `channel.Suspicious` text is refused with a reply saying why; more than 2000 characters is refused with a short error. A refused reply can be retried. No echo/confirm step. | |
| D13 | Multi-select plus typed text | Claude gets the ticked labels followed by the typed text, joined with ", ". Typing ends the question, like Done. | |
| D14 | Slack app without the history scopes | hookbell reads the bot's granted scopes from Slack's `X-OAuth-Scopes` response header (cached) and offers Other on Slack only when the history scopes are present. `doctor` names the scopes and events to add. Telegram always offers Other. | |
| D15 | Commit per task? | Yes: one commit per verified task, then one draft PR for 0.8.0. | |
| D16 | Telegram prompt cleanup after a typed answer | Keep the prompt and the reply; edit the question message to "✅ <text> (from phone HH:MM)". | |
| D17 | One question of several can't be shown as buttons (its text would be cut, or its labels become indistinguishable as buttons) | That question offers only ✍️ Other; its labels are still listed in the message body. If Other is unavailable too (Slack without history scopes and no Telegram), the whole call falls back to "Answer in the terminal" before anything is posted. | User chose this over the recommended "whole call to terminal". |
| D18 | Show option descriptions? | Yes at content level `full` ("1. Label: description"); labels only at `summary`. | |
| D19 | Shared understanding confirmed | Yes. | |

## Design alternatives

**Explored with design-alternatives:** yes, 3 designs (sonnet sub-agents), plus a hybrid that the user picked.

| Alternative | Lens / constraint | Shape in one line | Strengths | Weaknesses | Verdict |
| --- | --- | --- | --- | --- | --- |
| A: One request, shared transition | Minimal surface | One `PendingRequest` gains `Questions/Step/Picks/Done`; dispatchers apply taps under the lock; the waiter posts the next question to every channel | Local change; `Wait`/`finish` contract unchanged; toggles edited instantly by the dispatcher | Transition logic buried in `reply` next to I/O; message IDs reused per step | Runtime shape **chosen** (hybrid) |
| B: Waiter loops over sub-requests | Waiter owns the sequence, dumb dispatchers | Every step, and every toggle, is a fresh one-shot request with a new ID | Dispatchers nearly unchanged | Every ☑ re-keys the keyboard (lag, "Expired" on double taps); parent/child bookkeeping spread over tool-done/turn-start | Rejected: toggle UX and bookkeeping |
| C: Pure state machine | Ports and adapters | `qflow.Apply(spec, state, event) → (state, effects)`; adapters execute effects; repair tick | Exhaustively testable; "never partial" as a property | Both dispatchers rewritten as effect interpreters; biggest surface | Pure core **folded into** the hybrid; effect interpreter rejected |

**Chosen design:** Hybrid of A and C.
- **Runtime shape (from A).** One `state.PendingRequest` per AskUserQuestion call carries a new `Flow *qflow.Flow`: the questions (text, header, labels, descriptions, multi, other-only), the current `Step`, `Picks` (toggles), `Typing` plus the prompt anchors, the accepted answers so far, and `PostedStep`.
- **Pure core (from C).** The transition logic lives in a new pure package `internal/reply/qflow`. `Apply(f Flow, ev Event) (Flow, Result, error)` covers pick, toggle, Other, typed text and Done. It does no I/O and has no clock.
- **Dispatchers.** The Telegram and Slack dispatchers, including new typed-text entry points, call `Apply` inside `Store.Update` and then edit only the tapped message (refresh the toggles, show the answer, or send the force-reply prompt).
- **Answer.** `Answer` is set only after the last question, with `Choice` = `"q"`. The final decision is built from `Flow.Answers` by `reply.DecisionAnswers`. Partial answers never leave `Flow`, so a terminal answer, timeout or turn end discards them as a matter of course.
- **Waiter.** The waiting hook owns posting. Each tick it compares `Flow.Step` with `PostedStep`, and on a change (`Waiter.advance`) closes the other channel's copy of the answered question ("↩️ Answered on X") with `Channel.Edit` and posts the next question with `Channel.Post` on every channel. It records each posted message and then `PostedStep` inside `Store.Update`.
- **Callback choices.** `<step>o<n>` (pick), `<step>t<n>` (toggle), `<step>k` (Done) and `<step>x` (Other). The step prefix makes taps on stale buttons fail cheaply.
- **Unchanged paths.** Permission and plan requests keep `Flow == nil` and their current code paths. The single-question case also goes through `Flow`.

## Prototype

Skipped: the remaining unknowns (Slack `X-OAuth-Scopes`, `events_api` thread replies, Telegram `force_reply`/`reply_to_message`) are external API behaviour this container cannot reach (the Slack and Telegram hosts are not on the network allowlist). They are covered by documented API contracts plus fake-server tests, and listed under Risks for a manual check before release.

## Global constraints

- Go only, no new module dependency (`go.mod` unchanged). Run `go test ./...` and `go vet ./...` before every commit, plus `golangci-lint run` if it is installed (config `.golangci.yml`).
- Callback data stays `hb:<6-char id>:<choice>`, at most 64 bytes. New question choices: `<s>o<n>` (pick), `<s>t<n>` (toggle), `<s>k` (Done), `<s>x` (Other), where `<s>` is the 0-based step (0-3) and `<n>` the 0-based option (< `reply.MaxOptions` = 20). Today's `a`, `d` and `o<n>` stay valid for requests with `Flow == nil`, so a request created by an older binary still resolves.
- Slack `action_id` and `value` use the same choice strings as Telegram.
- Typed text: at most 2000 characters (runes after `strings.TrimSpace`). It is refused if empty or if `channel.Suspicious(text)` reports bad. Refusal replies: Telegram `"⚠️ Not accepted: <reason>. Reply to the prompt again."`, and Slack the same text posted in the thread.
- UI strings (exact): Other button `✍️ Other`; Done button `✅ Done`; toggles `☑ <label>` / `☐ <label>`; Telegram prompt `✍️ Type your answer to question <i>/<n> as a reply to this message.`; Slack after an Other tap, a thread message `✍️ Reply in this thread with your answer to question <i>/<n>.`; answered line `✅ <answer> (from phone HH:MM)`; step header `Question <i>/<n>` (only when n > 1).
- Slack free-text scopes: `channels:history`, `groups:history`, `im:history`, `mpim:history`. Bot events: `message.channels`, `message.groups`, `message.im`, `message.mpim`. Other is offered on Slack only when the bot's granted scopes (the `X-OAuth-Scopes` header of any Web API response) include the `*:history` scope matching the configured channel's type (`C…` → `channels:history`, `G…` → `groups:history`, `D…` → `im:history`). When unsure, require all four.
- Content level: questions stay answerable at `summary` and `full` (as today); `minimal` gets no buttons. Option descriptions only at `full` (D18).
- Release 0.8.0: `plugin.json`, `.claude-plugin/plugin.json` and the expected value in `internal/install/install_test.go:351`.

## File structure

| File | Create / Modify | Responsibility |
| --- | --- | --- |
| `internal/reply/qflow/qflow.go` | Create | Pure question-flow model: `Question`, `Flow`, `Event`, `Result`, `Apply`, choice encode/decode, answer assembly. No I/O and no imports outside the standard library. |
| `internal/reply/qflow/qflow_test.go` | Create | Table tests for `Apply`, plus the "never complete early" property |
| `internal/reply/qflow/view.go` | Create | Channel-neutral rendering of one step: `View(f Flow, step int, full, otherOK bool, maxText, maxLabel int) StepView` (body lines plus button rows) and the D17 fit check `MarkFit` |
| `internal/reply/qflow/view_test.go` | Create | Rendering and fit tests |
| `internal/event/event.go` | Modify `:157-177` | One-way alert text: a numbered list instead of the `" / "` join |
| `internal/event/event_test.go`, `internal/event/testdata/*` | Modify | Expected numbered text |
| `internal/state/state.go` | Modify | `PendingRequest.Flow *qflow.Flow` and `PostedMsg`; prune and `DropText` clear flow message bodies |
| `internal/reply/reply.go` | Modify | `FlowOf(raw) (qflow.Flow, bool)` replaces `SingleQuestion`; `DecisionAnswers`; `ValidChoice` and `ResultLine` learn the new choices |
| `internal/reply/channel.go` | Modify | `Channel` gains `Post`, `Edit` and `OtherOK`; Telegram `Lead` feeds typed replies (Task 6); Slack `Lead` sets `Socket.OnReply` (Task 8) |
| `internal/reply/wait.go` | Modify | `advance` step in `Wait`'s loop; cleanup edits every `Flow.Posted` message |
| `internal/reply/dispatch.go` | Modify | Telegram taps on flow requests via `qflow.Apply`; `HandleText` for typed replies |
| `internal/reply/dispatch_slack.go` | Modify | Slack taps on flow requests via `qflow.Apply`; `HandleThread` for thread replies |
| `internal/cli/respond.go`, `internal/cli/respond_slack.go` | Modify | Build the `Flow`, post step 0 through `Channel.Post`, print `DecisionAnswers` |
| `internal/channel/telegram/reply.go`, `telegram.go` | Modify | `EditMessageKeyboard` (Task 5); `GetCallbacks` → `GetReplies` (callbacks plus reply messages); `SendForceReply` (Task 6) |
| `internal/channel/slack/socket.go`, `slack.go`, `slacktest/slacktest.go` | Modify | `events_api` thread-message handling via `Socket.OnReply` (decoded text, `Run` unchanged); cached granted scopes from `X-OAuth-Scopes`; `PostThread`; `EscapeMrkdwn` |
| `internal/cli/doctor.go`, `internal/cli/initcmd.go` | Modify | Slack free-text scope check; `AuthTest` now also returns scopes |
| `docs/replies.md`, `docs/limitations.md`, `docs/slack.md`, `README.md` | Modify | New behaviour, manifest scopes and events, roadmap line removed |
| `plugin.json`, `.claude-plugin/plugin.json`, `internal/install/install_test.go` | Modify | 0.8.0 |

## Tasks

### Task 1: Pure question-flow core (`qflow`)

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` · wave 1. Why this model: well specified by the types and tables below. The reviewer is Opus because this package carries anti-goal A1.

**Files:**
- Create: `internal/reply/qflow/qflow.go`, `internal/reply/qflow/qflow_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `type Question struct { Text, Header string; Labels, Descs []string; Multi, OtherOnly, Cut bool }` (JSON tags `text, header, labels, descs, multi, other_only, cut`; `Descs[i]` may be ""). `Cut` (set by `MarkFit`) means the question text is too long to show in full.
  - `type PostedMsg struct { Step int; Channel, ChatID, MessageID, Text string; Blocks json.RawMessage; Prompt, Closed bool }` (JSON `step, channel, chat_id, message_id, text, blocks, prompt, closed`). `Prompt` marks a Telegram force-reply prompt or Slack thread hint. `Closed` means the message has already been edited to its final form (answered, or "Answered on X"); `Text`/`Blocks` then hold that final body.
  - `type Flow struct { Questions []Question; Step int; Picks []int; Typing bool; TypingVia string; Answers []string; AnsweredVia []string; PostedStep int; Posted []PostedMsg }` (JSON `questions, step, picks, typing, typing_via, answers, answered_via, posted_step, posted`). `AnsweredVia[i]` is the channel name (`"telegram"`/`"slack"`) that answered step i. `TypingVia` is the channel whose Other tap started typing. `Step == len(Questions)` means complete.
  - `type EventKind int` with constants `EvPick`, `EvToggle`, `EvDone`, `EvOther`, `EvText`.
  - `type Event struct { Kind EventKind; Step, Option int; Text, Via string }`. `Via` is the channel the event came from; `Apply` records it in `AnsweredVia`/`TypingVia`, and refuses `EvText` whose `Via != TypingVia` (`ErrInvalid`).
  - `type Result struct { Refresh, Prompt, Answered, Complete bool; Answer string }`. `Refresh`: redraw the toggles. `Prompt`: send the typing prompt. `Answered`: the step's answer was accepted (`Answer` holds it). `Complete`: every question is answered.
  - `var ErrStale = errors.New("stale step")`, `var ErrInvalid = errors.New("invalid event")`.
  - `func Apply(f Flow, ev Event) (Flow, Result, error)`: never mutates its input (copies slices).
  - `func (f Flow) Complete() bool`.
  - `func (f Flow) Clone() Flow`: a deep copy (new slices, `Blocks` cloned).
  - `func EncodeChoice(ev Event) string` / `func DecodeChoice(s string) (Event, bool)`. `EvText` has no encoding: `DecodeChoice` never returns it.

**Done when:** `go test ./internal/reply/qflow/` passes.

- [ ] **Step 1: Write the failing tests** in `qflow_test.go`:
  - `TestApplyPickAdvances`: 2 single-select questions; `Apply(EvPick{Step:0,Option:1})` → `Step==1`, `Answers==["B"]`, `Result{Answered:true, Answer:"B"}`, not Complete. Then `EvPick{Step:1,Option:0}` → `Complete:true`, `Answers==["B","X"]`.
  - `TestApplyStaleStep`: `EvPick{Step:0}` when `Step==1` → `ErrStale`, flow unchanged.
  - `TestApplyToggleAndDone`: multi question with labels A,B,C: toggle 0, toggle 2, toggle 0 again → `Picks==[2]`, each `Refresh:true`. Done → `Answer=="C"`. With Picks [2,0] the answer is in option order: `"A, C"`.
  - `TestApplyDoneWithNoPicks`: `ErrInvalid` (nothing chosen).
  - `TestApplyPickOnMultiInvalid` / `TestApplyToggleOnSingleInvalid`: `ErrInvalid`.
  - `TestApplyOptionOutOfRange`: `ErrInvalid`.
  - `TestApplyOtherThenText`: `EvOther` → `Typing:true`, `Prompt:true`. `EvText{Text:"my own"}` → `Answer=="my own"`, `Typing:false`, step advanced.
  - `TestApplyTextWithoutOther`: `EvText` while `!Typing` → `ErrInvalid`.
  - `TestApplyTextWrongChannel`: Other tapped via `"telegram"`, `EvText{Via:"slack"}` → `ErrInvalid`; `AnsweredVia` after a Telegram text answer is `["telegram"]`.
  - `TestApplyTextStaleStep`: `Typing` at step 1, `EvText{Step:0}` → `ErrStale`.
  - `TestApplyMultiPicksPlusText`: picks [0,2] then Other then Text "D" → `"A, C, D"`.
  - `TestApplyOtherOnlyQuestion`: a `OtherOnly` question refuses `EvPick`, `EvToggle` and `EvDone` (`ErrInvalid`) and accepts `EvOther` plus `EvText`.
  - `TestApplyAfterComplete`: any event → `ErrStale`.
  - `TestApplyDoesNotMutateInput`: the original flow's slices are unchanged after `Apply`.
  - `TestCloneIsDeep`: clearing `Clone().Posted[0].Text` and mutating its `Blocks` leaves the original intact.
  - `TestNeverCompleteEarly` (A1 property): for every sequence of up to 12 events drawn from all kinds, steps 0-3 and options 0-3 over a fixed 3-question flow (one single, one multi, one OtherOnly), `Complete` is true only when `len(Answers)==len(Questions)` and every answer is non-empty. Exhaustive enumeration, or `testing/quick` with a seeded generator and ≥ 10 000 cases.
  - `TestChoiceRoundTrip`: `EncodeChoice` ↔ `DecodeChoice` for every kind except `EvText`, steps 0-3, options 0-19. `len("hb:abcdef:"+choice) <= 64`. `DecodeChoice` rejects `"o1"`, `"9o1"` (step > 3), `"0o20"`, `"0t"`, `"0k1"`, `""`.
- [ ] **Step 2: Run** `go test ./internal/reply/qflow/`. Expected: FAIL (undefined names).
- [ ] **Step 3: Implement** `qflow.go` to the interfaces above. A Pick or Toggle on a `Typing` step cancels typing (the user changed their mind).
- [ ] **Step 4: Run** `go test ./internal/reply/qflow/`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(reply): add pure question-flow model`

### Task 2: Numbered question text in one-way alerts

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 1. Why this model: a small, fully specified formatting change.

**Files:**
- Modify: `internal/event/event.go:157-177` (`toolPreview`, AskUserQuestion case)
- Test: `internal/event/event_test.go` (table at `:37`)

**Interfaces:**
- Consumes: nothing. Produces: nothing used by other tasks.

**Done when:** `go test ./internal/event/` passes.

- [ ] **Step 1: Update tests.** For `testdata/pretooluse_askuserquestion.json` (two questions) the expected preview becomes `"1. Which database?\n2. Use migrations?"` when the fixture has no headers. Add a case with headers and options: `{"questions":[{"header":"DB","question":"Which database?","options":[{"label":"Postgres"},{"label":"SQLite"}]}]}` → `"DB: Which database?\n   Postgres · SQLite"`. A single question has no `"1. "` prefix. With several questions each line is `"<i>. [<header>: ]<question>"`, followed by an options line `"   <label> · <label>"` when there are options.
- [ ] **Step 2: Run** `go test ./internal/event/`. Expected: FAIL.
- [ ] **Step 3: Implement** in `toolPreview`. Keep the raw-input fallback when no question text is found.
- [ ] **Step 4: Run** `go test ./internal/event/ ./internal/cli/`. Expected: PASS. Update any cli test that asserted the `" / "` text.
- [ ] **Step 5: Commit** `feat(event): list each question on its own line`

### Task 3: Persisted flow, parsing and decision

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: well-specified glue between `qflow` and the existing types.

**Files:**
- Modify: `internal/state/state.go` (`PendingRequest` at `:134-160`, `DropText` at `:163`, `HasText` at `:171`, so `Prune` at `:317` also drops flow bodies)
- Modify: `internal/reply/reply.go` (`SingleQuestion` `:301-334`, `ValidChoice` `:145`, `Decision` `:353`, `ResultLine` `:411`, `Toast` `:429`)
- Test: `internal/reply/reply_test.go`, `internal/state/state_test.go`

**Interfaces:**
- Consumes: `qflow.Flow`, `qflow.Question`, `qflow.PostedMsg`, `qflow.DecodeChoice`.
- Produces:
  - `PendingRequest.Flow *qflow.Flow` (JSON `flow,omitempty`).
  - `ChoiceComplete = "q"`: the `Answer.Choice` written when a flow completes.
  - `func FlowOf(raw json.RawMessage) (qflow.Flow, bool)`: false unless there are 1 to 4 questions, every question text is non-empty and distinct (they key the `answers` map), and every question has 1 to `MaxOptions` (20) options, each with a non-empty label. Fills `Header`, `Labels`, `Descs` and `Multi`; `OtherOnly` is set only by `MarkFit` (Task 4).
  - `func DecisionAnswers(input json.RawMessage, f qflow.Flow) ([]byte, error)`: PermissionRequest `allow` with `updatedInput` = input plus `answers: {Questions[i].Text: Answers[i]}`. It returns an error unless `f.Complete()`.
  - `ValidChoice(kind, choice)` also accepts any choice that `qflow.DecodeChoice` accepts, for `KindQuestion`.
  - `ResultLine` and `Toast` for `ChoiceComplete`: `"✅ Answered from phone HH:MM"` / `"✅ Sent"`.

**Done when:** `go test ./internal/reply/ ./internal/state/` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestFlowOf`: two questions (one multi) → `len(Questions)==2`, `Questions[1].Multi`, headers and descriptions copied. Five questions → false. Empty question text → false. Two identical question texts → false. 0 options → false. 21 options → false.
  - `TestDecisionAnswers`: a complete 2-question flow → JSON containing `"behavior":"allow"`, `"answers":{"Q1":"B","Q2":"A, C"}`, with the original `questions` preserved. An incomplete flow → error, and nil bytes.
  - `TestValidChoiceFlow`: `"0o1"`, `"1t3"`, `"2k"`, `"3x"` valid for question; `"4o1"` invalid; `"o1"` still valid (legacy).
  - `TestStateFlowRoundTrip` (state_test): save and load a request with `Flow` set → equal. `DropText` clears `Flow.Posted[i].Text` and `Blocks` and keeps `Answers`. `TestHasTextFlow`: a request whose only text is in `Flow.Posted` → `HasText()` true; after `DropText` → false.
- [ ] **Step 2: Run** and confirm FAIL.
- [ ] **Step 3: Implement.** Leave `SingleQuestion` in place; Task 5 deletes it and its test once `respond.go` no longer calls it.
- [ ] **Step 4: Run** `go test ./internal/reply/ ./internal/state/`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(reply): persist question flows and build multi-answer decisions`

### Task 4: Step rendering and the fit rule

**Delegate:** implement `sonnet` (`general-purpose`) · review `sonnet` · wave 2. Why this model: specified output, with some care over the fit rules.

**Files:**
- Create: `internal/reply/qflow/view.go`, `internal/reply/qflow/view_test.go` (`view.go` may import `internal/channel` for `Sanitize`; `qflow.go` stays standard-library only)

**Interfaces:**
- Consumes: `Flow`, `Question` (Task 1).
- Produces:
  - `type Button struct { Text, Choice string }`.
  - `type StepView struct { Header string; Lines []string; Rows [][]Button; Fits bool }`. `Header` is `"Question i/n"`, or "" when n == 1.
  - `func View(f Flow, step int, full bool, otherOK bool, maxText, maxLabel int) StepView`. Every question text, label and description goes through `channel.Sanitize` (`internal/channel/channel.go:121`) first; `View` returns plain text, and each channel escapes it (Telegram `telegram.Escape`, Slack mrkdwn escaping) when rendering. A question with `Cut` set shows the text cut to `maxText` runes plus `" (question cut — full text in the terminal)"`. An OtherOnly question rendered with `otherOK=false` adds the line `"Answer this one on another channel or in the terminal."`. `View` is never called for content level `minimal` (see Task 5).
  - `func MarkFit(f *Flow, maxText, maxLabel int, otherOK bool) bool` (`maxText` = `channel.MessageLimit` = 1000 in production): sets `OtherOnly` (and `Cut` for the first reason) on each question whose text is longer than `maxText` runes, or whose labels, cut to `maxLabel`, collide. It returns false (meaning the whole call goes to the terminal) when any question is OtherOnly while `!otherOK` (D17). The caller passes `otherOK` = true if **any** channel that will receive the flow reports `OtherOK()`.

**Done when:** `go test ./internal/reply/qflow/` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestViewSingle`: 3 options, `full=true` → `Lines` = `["Which DB?", "1. Postgres: relational", "2. SQLite", "3. Mongo"]` (a description only when non-empty). Rows: one button per option `{"Postgres","0o0"}`…, then a last row `{"✍️ Other","0x"}`.
  - `TestViewSummaryNoDescriptions`: `full=false` → `"1. Postgres"`.
  - `TestViewMultiToggles`: Picks [1] → buttons `"☐ A"`/`"0t0"`, `"☑ B"`/`"0t1"`, then a row `{"✅ Done","0k"}`, `{"✍️ Other","0x"}`.
  - `TestViewOtherHidden`: `otherOK=false` → no Other button.
  - `TestViewOtherOnly`: an OtherOnly question → its lines still list every label; the only button is Other.
  - `TestViewHeader`: a 4-question flow at step 2 → `Header=="Question 3/4"`.
  - `TestMarkFit`: a label pair that collides when cut to 10 → that question is OtherOnly and the function returns true. The same with `otherOK=false` → false.
  - `TestViewCutQuestion`: question text longer than `maxText` → `MarkFit` sets OtherOnly and Cut; the first line ends with `"(question cut — full text in the terminal)"`.
  - `TestViewOtherOnlyNoOther`: OtherOnly with `otherOK=false` → no buttons, plus the line `"Answer this one on another channel or in the terminal."`.
  - `TestViewSanitizes`: a label containing U+202E and a newline comes out sanitized (same output as `channel.Sanitize`).
- [ ] **Step 2: Run** and confirm FAIL.
- [ ] **Step 3: Implement.** Copy the label-cutting and same-looking rule from `internal/cli/respond.go` (`maxButtonLabel = 40`, and the check near `:448-480`) into `view.go`. Do not edit `respond.go` here; Task 5 removes the old copy.
- [ ] **Step 4: Run** and confirm PASS.
- [ ] **Step 5: Commit** `feat(reply): render one question step at a time`

### Task 5: Tap flow end to end (dispatchers, waiter, respond)

**Delegate:** implement `opus` (inline) · review `opus` · wave 3. Why this model: cross-cutting integration across the waiter, both dispatchers and the multi-process locking. It is the riskiest task.

**Files:**
- Modify: `internal/reply/channel.go`, `internal/reply/wait.go`, `internal/reply/dispatch.go`, `internal/reply/dispatch_slack.go`, `internal/reply/reply.go` (delete `SingleQuestion`), `internal/cli/respond.go`, `internal/cli/respond_slack.go`, `internal/channel/telegram/reply.go` (`EditMessageKeyboard`)
- Test: `internal/reply/wait_test.go`, `internal/reply/slack_test.go`, `internal/cli/respond_test.go`, `internal/cli/respond_slack_test.go`

**Interfaces:**
- Consumes: Tasks 1, 3 and 4.
- Produces:
  - `Outcome` gains `Flow *qflow.Flow`: `Waiter.finish` sets it to `r.Flow.Clone()` (a deep copy, so `Posted` keeps its bodies) inside the same `Update`, **before** `DropText`. This clone is the **only** source for cleanup and for the decision; the waiter keeps no separate in-memory copy.
  - `Channel` interface additions (the old `Close` stays for permission and plan requests and is not called for flows):
    - `Post(ctx context.Context, a event.Alert, f qflow.Flow, step int) (qflow.PostedMsg, error)`: renders with the channel's own content level. At `minimal` it is never called (a channel at `minimal` gets today's one-way terminal alert for the question instead).
    - `Edit(ctx context.Context, m qflow.PostedMsg, line string) error`: removes the buttons and appends `line` (escaped by the channel).
    - `OtherOK() bool`: Telegram true; Slack returns false until Task 8.
  - `telegram.(*Notifier).EditMessageKeyboard(ctx, chatID, messageID, htmlText string, kb [][]Button) error`: like `EditMessage` but with the given keyboard; used for toggle refresh.
  - Toggle refresh lives in the dispatchers, which hold `TG`/`API` directly: after `Apply` returns `Refresh`, they call `qflow.View` on the new flow and edit the tapped message with the redrawn keyboard (`EditMessageKeyboard` / Slack `UpdateMessage` with rebuilt blocks).
  - Completion: the dispatcher whose event completes the flow writes `Answer{Choice: ChoiceComplete, By/ByID, At, Channel}` with the identity of that last answerer, so `AnswerAllowed()` passes (R1-3).
  - `func (w *Waiter) advance(ctx context.Context)`: called each tick and on wake. When `Flow.Step > Flow.PostedStep` and the flow is not complete:
    1. For every `Posted` message of step `PostedStep` whose channel is not `AnsweredVia[PostedStep]`, call `Edit` with `LineAnsweredOn(AnsweredVia[PostedStep])`.
    2. For each channel, unless a `Posted` entry for (step `Flow.Step`, that channel) already exists, call `Post`; record each success at once with its own `Store.Update` that appends to `Posted` only if no entry for (step, channel) exists.
    3. When every channel has an entry for `Flow.Step`, set `PostedStep = Flow.Step` (compare-and-set inside `Update`).
    4. A channel whose `Post` failed is retried on the next tick, at most 3 attempts per step. After 3 failures that channel is skipped for the rest of the call; if **no** channel could post the step, the waiter edits every `Posted` message with `"⚠️ Could not send the next question — answer in the terminal"` and stops advancing (the terminal dialog stays live).
    If the request has left the state file (`out.Flow == nil`), cleanup does nothing, as today for a vanished request.
  - Waiter cleanup for flows uses `out.Flow.Posted`, skips `Prompt` messages (D16), and skips messages already `Closed` (earlier answered steps keep their "✅ …" body):
    - terminal / turn end: every non-prompt message is edited `"↩️ Answered in terminal"`;
    - timeout: `"⌛ Timed out — answer in terminal"`;
    - phone completion: the last step's copies on channels other than `AnsweredVia[last]` are edited with `LineAnsweredOn`.
    No decision is printed except on phone completion.
  - Dispatchers: for a request with `Flow != nil`, decode the choice and run `qflow.Apply` (with `Via` set) inside `Store.Update`. `ErrStale` → toast "Already answered". `ErrInvalid` → toast "Not valid". On `Answered`, edit the tapped message with `"✅ " + escaped answer + " (from phone HH:MM)"`, and in the same `Update` store that final body in its `Posted` entry and set `Closed`. `advance` likewise marks the other channels' copies `Closed` after editing them with `LineAnsweredOn`. On `Prompt`, the Telegram dispatcher calls `sendForceReply` (a no-op until Task 6), the Slack one does nothing (until Task 8).
  - `respond.go`: for AskUserQuestion, `FlowOf` → `MarkFit(otherOK = any channel's OtherOK())` → if it fits, post step 0 through every non-minimal channel's `Post`, store the request with `Flow`, `PostedStep=0` and `Posted`. After `Wait`, when `out.Resolved == phone` and `out.Answer.Choice == ChoiceComplete`, print `DecisionAnswers(in.ToolInput, *out.Flow)`. When it does not fit, or every channel is `minimal`, the existing "Answer in the terminal" path runs. `telegramMessage` and `slackMessage` lose their question branch, and `reply.SingleQuestion` plus `TestSingleQuestion` are deleted.

**Done when:** `go test ./...` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestFlowTwoQuestionsTelegram` (wait_test): fake TG; Q1 tap `0o1` → the Q1 message is edited to `"✅ B"`, Q2 is posted (a second sendMessage carrying `"Question 2/2"`), and `Wait` has not returned. Q2 taps `1t0`, `1t2`, `1k` → `Wait` returns with phone and `ChoiceComplete`, and `Flow.Answers==["B","A, C"]`.
  - `TestFlowMirrorsBothChannels` (slack_test): Telegram plus Slack fakes. A Q1 tap on Slack → the Telegram Q1 copy is edited with `"↩️ Answered on Slack"` and Q2 is posted to both. A late Telegram tap `0o0` → toast "Already answered".
  - `TestFlowTerminalDiscards` (wait_test): after Q1 is answered on Telegram, `MarkTerminal` → `Wait` returns terminal; only the open step-1 messages are edited `"↩️ Answered in terminal"`, with non-empty text that contains the original question body; the closed Q1 messages are not edited again; nothing is printed.
  - `TestFlowTimeoutDiscards`: same, with expiry → `"⌛ Timed out — answer in terminal"`, and no decision (A2).
  - `TestRespondQuestionFlowDecision` (cli respond_test): a 2-question AskUserQuestion with scripted taps → stdout is the `DecisionAnswers` JSON with both answers (this fails if the decision is built from the local `req`).
  - `TestFlowCompleteResolvesPhone` (wait_test): a completed flow resolves as phone, not terminal, and `out.Flow.Answers` holds both answers.
  - `TestFlowToggleRefreshKeyboard` (wait_test): tap `0t1` → an `editMessageText` whose `reply_markup` has `"☑ B"`.
  - `TestFlowAdvancePostFailure` (wait_test): Slack `Post` fails once → retried next tick, Telegram not re-posted (exactly one Telegram message for step 1). Both channels fail 3 times → messages edited with the "Could not send" line, no decision.
  - `TestFlowMinimalChannel`: Telegram at `full`, Slack at `minimal` → only Telegram gets the question flow; Slack gets the one-way alert.
  - `TestFlowEscapesAnswerEcho`: an option label `a<b & c` → the Telegram edit text contains `a&lt;b &amp; c`.
  - `TestRespondQuestionNotFitTerminal`: an OtherOnly question with `OtherOK=false` (Slack-only setup) → no buttons, footer "Answer in the terminal".
  - Existing permission and plan tests pass **unmodified** (A3). Update `TestRespondQuestionButtonsOnePerRowTruncated`, `TestRespondQuestionNotAnswerable`, `TestSlackQuestionButtons` and `TestSlackQuestionWithoutButtons` to the new choice strings and texts, and say in the commit message which ones changed and why.
- [ ] **Step 2: Run** `go test ./internal/reply/ ./internal/cli/` and confirm the new tests FAIL.
- [ ] **Step 3: Implement** per the Interfaces. Concurrency rule: all flow mutations happen inside `Store.Update`, and only `advance` posts the next step.
- [ ] **Step 4: Run** `go test -race ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(reply): answer multi-question and multi-select prompts from the phone`

### Task 6: Telegram typed answers

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` · wave 4. Why this model: a specified API extension. It is reviewed by Opus because typed text is new untrusted input that answers Claude.

**Files:**
- Modify: `internal/channel/telegram/reply.go` (`GetCallbacks` `:30`), `internal/channel/telegram/telegram.go`
- Modify: `internal/reply/dispatch.go`, `internal/reply/channel.go` (Telegram `Lead` loop at `:70-141` only)
- Test: `internal/channel/telegram/telegram_test.go` (add the cases there), `internal/reply/wait_test.go`

**Interfaces:**
- Consumes: Task 5's flow dispatch and `Posted` with `Prompt:true`.
- Produces:
  - `type ReplyMessage struct { UpdateID, ChatID, MessageID, FromID, ReplyTo int64; Text string }`.
  - `func (n *Notifier) GetReplies(ctx, offset int64, timeoutSec int) (cbs []Callback, msgs []ReplyMessage, next int64, err error)` with `allowed_updates: ["callback_query","message"]`. It parses `message.reply_to_message.message_id`. `GetCallbacks` is removed and its callers are moved over.
  - `func (n *Notifier) SendForceReply(ctx, chatID, text string) (messageID string, err error)`: `reply_markup: {"force_reply":true,"input_field_placeholder":"Your answer"}`.
  - `func (d *Dispatcher) HandleText(ctx context.Context, m telegram.ReplyMessage) bool`: finds the pending request whose `Flow.Posted` has a `Prompt` message with `MessageID == m.ReplyTo` in chat `m.ChatID`. It applies the same user and chat checks as taps, then the length and `channel.Suspicious` checks (on failure it sends a refusal reply and leaves the state unchanged). Then it runs `qflow.Apply(Event{Kind: EvText, Step: prompt.Step, Text, Via: "telegram"})`: `ErrStale` or `ErrInvalid` is ignored silently, and success edits the question message as for an answered tap, with the text through `telegram.Escape`.
  - Prompt recording: on a `Prompt` result the dispatcher calls `SendForceReply` after its `Update`, then a second `Store.Update` appends `Posted{Step, Channel:"telegram", ChatID, MessageID, Prompt:true}` **only if** the flow is still `Typing` at that step (otherwise it does nothing; the stray prompt stays harmless because `Apply` will report it stale).

**Done when:** `go test ./internal/channel/telegram/ ./internal/reply/` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestGetRepliesParsesBoth` (fake server): one callback_query and one message with `reply_to_message` → one of each, and the offset advances past both.
  - `TestTypedAnswerTelegram` (wait_test): a tap on `0x` → a sendMessage with `force_reply` and text `"✍️ Type your answer to question 1/1 as a reply to this message."`. A reply to that prompt with "Use Redis" → `Answers==["Use Redis"]` and complete.
  - `TestTypedAnswerRejected`: a reply from a non-allowed user → ignored, no state change. A reply containing U+202E → the refusal message, then a valid retry succeeds. 2001 characters → refused.
  - `TestTypedReplyToNonPrompt`: a reply to the question message itself, not the prompt → ignored.
  - `TestTypedReplyToOldPrompt`: a reply to the step-0 prompt while step 1 is Typing → ignored silently, step 1 unchanged.
  - `TestTypedAnswerEscaped`: typed `a<b & c` → `Answers==["a<b & c"]` (raw) and the edit text contains `a&lt;b &amp; c`.
- [ ] **Step 2: Run** and confirm FAIL.
- [ ] **Step 3: Implement.** Non-reply messages and replies to unknown messages are skipped silently (no log content beyond IDs).
- [ ] **Step 4: Run** `go test -race ./internal/channel/telegram/ ./internal/reply/`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(telegram): accept typed answers to questions`

### Task 7: Slack package: thread events, scopes, doctor

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` · wave 4. Why this model: specified protocol work in the Slack package only. Opus reviews because it parses untrusted input. It runs in parallel with Task 6 (no shared files).

**Files:**
- Modify: `internal/channel/slack/slack.go` (`call` `:97-146`, `AuthTest` `:216`), `internal/channel/slack/socket.go` (`session` `:304-329`, `Run` `:163`)
- Modify: `internal/channel/slack/slacktest/slacktest.go` (send `events_api` envelopes; set `X-OAuth-Scopes`)
- Modify: `internal/cli/doctor.go`, `internal/cli/initcmd.go` (`AuthTest` caller at `:275`)
- Test: `internal/channel/slack/socket_test.go`, `internal/channel/slack/slack_test.go`, and the existing Slack doctor test file in `internal/cli` (find it with `grep -l "AuthTest\|slack" internal/cli/doctor*_test.go`; create `internal/cli/doctor_slack_test.go` if none exists)

**Interfaces:**
- Consumes: nothing from Tasks 5-6.
- Produces:
  - `func (a *API) Scopes() (scopes []string, known bool)`: taken from the last `X-OAuth-Scopes` header seen by `call`; `known` is false before any call.
  - The package function `AuthTest` also returns scopes: `func AuthTest(ctx, token string, opts ...Option) (userID, teamName string, scopes []string, err error)`; update its callers (`doctor.go:192`, `initcmd.go:275`). The method `(*API).AuthTest(ctx)` (`slack.go:152`) keeps its signature; it goes through `call`, so `Scopes()` is filled after it.
  - `func HasHistoryScope(scopes []string, channelID string) bool`, per the Global constraints mapping.
  - `func MissingHistoryScopes(scopes []string, channelID string) []string`, for doctor.
  - `type ThreadReply struct { UserID, ChannelID, ThreadTS, TS, Text string }`. `Text` is already decoded: `&amp;`, `&lt;` and `&gt;` are unescaped, `<@U…>` becomes `@U…`, `<url|label>` becomes `label`, and `<url>` becomes `url`.
  - `Socket` gains the field `OnReply func(ctx context.Context, r ThreadReply)`; `Socket.Run`'s signature is unchanged. `events_api` payloads with `event.type == "message"`, a `thread_ts`, no `subtype`, no `bot_id`, and `RetryAttempt == 0` call `OnReply` when it is non-nil; everything else is acked and ignored. This task does not touch `internal/reply/`.
  - `func (a *API) PostThread(ctx context.Context, channelID, threadTS, text string) (ts string, err error)`.
  - `func EscapeMrkdwn(s string) string`: escapes `&`, `<` and `>` for echoing typed text.
  - Doctor: with Slack replies configured, a warning line `replies: Slack free-text answers need scopes <missing> and bot events message.channels, message.groups, message.im, message.mpim; update the app manifest (docs/replies.md#slack-replies) and reinstall`.

**Done when:** `go test -race ./internal/channel/slack/... ./internal/cli/` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestScopesFromHeader`: a fake response with `X-OAuth-Scopes: chat:write,im:write,channels:history` → `Scopes()` returns 3 scopes, known.
  - `TestHasHistoryScope`: `C123` with `channels:history` → true; `G1` with it → false; `D1` with `im:history` → true.
  - `TestSocketThreadReply`: an `events_api` envelope with a threaded message → `OnReply` called with fields set and text `"a<b & c @U1 label"` from `"a&lt;b &amp; c <@U1> <https://x|label>"`. A message with `bot_id` → ignored; one without `thread_ts` → ignored; a retried envelope → ignored; all still acked.
  - `TestDoctorSlackFreeTextScopes`: the warning appears with missing scopes and not when they are present.
- [ ] **Step 2: Run** and confirm FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** and confirm PASS.
- [ ] **Step 5: Commit** `feat(slack): receive thread replies and report granted scopes`

### Task 8: Slack typed answers in the reply flow

**Delegate:** implement `sonnet` (`general-purpose`) · review `opus` · wave 5. Why this model: wiring along the pattern Task 6 sets; Opus reviews because it accepts untrusted text. It runs after Task 6 because both touch `internal/reply/channel.go`.

**Files:**
- Modify: `internal/reply/dispatch_slack.go`, `internal/reply/channel.go` (Slack `Lead` sets `Sock.OnReply`, and `OtherOK`), `internal/cli/respond_slack.go` (scope probe)
- Test: `internal/reply/slack_test.go`, `internal/cli/respond_slack_test.go`

**Interfaces:**
- Consumes: Task 5 (flow dispatch), Task 6 (pattern of `HandleText`, prompt recording), Task 7 (`Socket.OnReply`, `ThreadReply`, `Scopes`, `HasHistoryScope`, `PostThread`, `EscapeMrkdwn`).
- Produces:
  - `func (d *SlackDispatcher) HandleThread(ctx context.Context, r slack.ThreadReply) bool`: the request must have a `Posted` Slack question message (not a prompt) with `MessageID == r.ThreadTS` and `ChatID == r.ChannelID`. Checks: allowed user and channel as for taps, then length and `channel.Suspicious` (refusal posted in the thread with `PostThread`). Then `qflow.Apply(Event{Kind: EvText, Step: thatMessage.Step, Text: r.Text, Via: "slack"})`. Stale or invalid results are ignored silently. On success the question message is edited with `EscapeMrkdwn` of the answer.
  - On a Slack Other tap (`Result.Prompt`), the dispatcher posts the hint with `PostThread` and records it as `Posted{Prompt:true}` (same conditional second `Update` as Task 6).
  - `SlackChannel.OtherOK()` = `known && HasHistoryScope(scopes, channel)`. `respond` calls `api.AuthTest(ctx)` then `api.Scopes()` once before `MarkFit` when no scopes are known yet; on error `OtherOK()` is false.

**Done when:** `go test -race ./internal/reply/ ./internal/cli/` passes.

- [ ] **Step 1: Write failing tests:**
  - `TestTypedAnswerSlack`: an Other tap → the thread hint `"✍️ Reply in this thread with your answer to question 1/1."` is posted; a thread reply "Use Redis" from an allowed user → complete with that answer.
  - `TestTypedAnswerSlackWithoutOther`: a thread reply without a prior Other tap → ignored.
  - `TestTypedAnswerSlackAfterTelegramOther`: Other tapped on Telegram, reply in the Slack thread → ignored (`TypingVia`).
  - `TestSlackOtherHiddenWithoutScopes`: scopes lack history → the posted blocks have no Other button.
- [ ] **Step 2: Run** and confirm FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** and confirm PASS.
- [ ] **Step 5: Commit** `feat(slack): accept typed answers in threads when history scopes are granted`

### Task 9: Docs and release 0.8.0

**Delegate:** implement `haiku` (`general-purpose`) · review `sonnet` · wave 6. Why this model: mechanical doc and version edits from the decisions table.

**Files:**
- Modify: `docs/replies.md` (the question row at `:25`, the Slack manifest at `:63-81` adds the scopes and `event_subscriptions.bot_events` from the Global constraints), `docs/limitations.md` (`:15` and the Roadmap `:23`), `docs/slack.md` (pointer to the replies manifest), `README.md` (question row if it mentions limits), `plugin.json`, `.claude-plugin/plugin.json`, `internal/install/install_test.go:351`

**Interfaces:** consumes the final behaviour of Tasks 2 to 8. Produces nothing.

**Done when:** `go test ./internal/install/` passes and `grep -rn "0.7.0" plugin.json .claude-plugin internal/install` is empty.

- [ ] **Step 1:** Rewrite the question row of `docs/replies.md`: one question at a time; multi-select toggles plus Done; ✍️ Other then reply (a Telegram reply to the prompt, or a Slack thread reply); Slack needs the history scopes and events, otherwise Other is hidden; a question that cannot be shown as buttons offers only Other; whole-call timeout; partial answers are discarded.
- [ ] **Step 2:** `docs/limitations.md`: replace `:15` with the remaining limits (no Back button; typed text up to 2000 characters; with Slack, the scopes are required for Other) and delete the multi-question roadmap sentence.
- [ ] **Step 3:** Bump the versions to `0.8.0` in the three files.
- [ ] **Step 4: Run** `go test ./internal/install/ ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `docs: phone answers for every AskUserQuestion; release 0.8.0`

## Review focus

1. A tap on both channels for the same step within milliseconds → exactly one is accepted, the other gets "Already answered", and `Answers` has one entry for that step (test added in Task 5: `TestFlowMirrorsBothChannels`, with both taps fed before `advance` runs).
2. The waiter process is not the poller lead: the next question must still be posted within one `Timing.Tick` (test in Task 5: a waiter with no lead, which asserts the post happens after one tick).
3. A request written by the old binary (`Flow == nil`, choice `o1`) is tapped while the new binary polls → resolved as before (test in Task 3: `TestValidChoiceFlow` legacy case, plus a Task 5 dispatcher test with `Flow == nil`).
4. A Telegram typed reply arrives while the step has moved on (Typing false) → ignored without a refusal message (test in Task 6).
5. A 4-question flow where Q3 is OtherOnly on Telegram plus Slack-without-scopes → Telegram shows Other for Q3, while Slack's Q3 copy has no Other button and only lists the options (test in Task 8).

## Verification

- [ ] Full test suite: `go test -race ./... && go vet ./...`, expected all ok.
- [ ] G1: `TestFlowTwoQuestionsTelegram`, `TestFlowMirrorsBothChannels`, `TestRespondQuestionFlowDecision`.
- [ ] G2: `TestApplyToggleAndDone`, plus the Q2 taps in `TestFlowTwoQuestionsTelegram`.
- [ ] G3: `TestTypedAnswerTelegram`, `TestTypedAnswerSlack`, `TestTypedAnswerEscaped`, `TestSocketThreadReply`.
- [ ] G4: `internal/event` tests and Task 4 view tests.
- [ ] G5: Task 9 done-criteria.
- [ ] A1: `TestNeverCompleteEarly`, `TestDecisionAnswers` (incomplete → error).
- [ ] A2: `TestFlowTimeoutDiscards`.
- [ ] A3: the permission and plan tests in `internal/cli/respond_test.go`, `respond_security_test.go` and `internal/reply/*_test.go` pass without edits. Check with `git diff --stat main -- internal/cli/respond_security_test.go` showing only question-related hunks.
- [ ] A4: with `replies.enabled = false`, `internal/cli/hook_test.go` question alert tests pass (one-way alert sent, numbered text).
- [ ] Manual check (user, before tagging 0.8.0): run a `/plan-work` grilling round with replies on. On Telegram, answer Q1 by button, Q2 by toggles plus Done, and Q3 via Other then a typed reply. Expect Claude to continue with all three answers. Repeat on Slack after updating the app manifest.
- [ ] Whole-branch review with review-code-loop (`sonnet`).

## Risks and open questions

- **External API behaviour not prototyped.** `X-OAuth-Scopes` on Slack Web API responses, `events_api` message events over Socket Mode, and Telegram `force_reply` plus `reply_to_message` follow the documented contracts but were not exercised live (no network to those hosts here). Mitigation: fake-server tests plus the manual check before tagging.
- **D17 lets a question whose text would be cut be answered by typing.** The user then answers a question they cannot read in full on the phone. Mitigation (implemented in Task 4): the message keeps as much text as fits and adds `(question cut — full text in the terminal)`. **User to accept or ask for "terminal only" for cut text** (labels-only collisions are unaffected).
- **Slack history scopes let the bot read channel messages.** It only acts on thread replies to its own pending questions, but the scope is broader. Mitigation: documented in `docs/replies.md` security notes. Added beyond the decisions: the doctor warning text.
- **Next-question latency** is up to one `Timing.Tick` when the waiting process is not the poller lead. Accepted by the design choice.
- **Removing `GetCallbacks`** (renamed `GetReplies`) is internal API only; no external callers.
- **Mixed versions during upgrade.** While a 0.7 process holds the Telegram poller lock it polls only `callback_query`, so typed replies sent then are dropped by Telegram's offset; the user re-sends after the 0.7 session ends. Slack event retries are ignored (`RetryAttempt > 0`) to avoid double answers.
- **Waves 4 and 5 are serial** (Task 7 runs in parallel with Task 6 in wave 4) because Tasks 6 and 8 both touch `internal/reply/channel.go` (different functions); this is slower but avoids a merge conflict.

## Review

### Run 1

- **Rounds:** 3/5 · **Reviewer:** `opus`, agent ID `a72a847d913243671` · **Verdict:** APPROVED
- **Unresolved Critical/Important findings and disagreements:** none

| ID | Severity | Summary | Action |
| --- | --- | --- | --- |
| R1-1 | Important | Decision built from local `req` whose Flow has no answers | Fixed: `Outcome.Flow`, test |
| R1-2 | Important | Cleanup used in-memory step-0 refs and text already dropped | Fixed: cleanup from `Outcome.Flow.Posted` |
| R1-3 | Important | No record of answering channel; completion Answer lacked identity → resolved as terminal | Fixed: `AnsweredVia`, `Event.Via`, Answer identity, test |
| R1-4 | Important | Typed reply to an old prompt could answer the current step | Fixed: `Step = prompt.Step`, conditional prompt record, test |
| R1-5 | Important | Toggle refresh had no API (EditMessage clears keyboard) | Fixed: `EditMessageKeyboard`, refresh in dispatchers |
| R1-6 | Important | `advance` partial post failure → duplicates / stuck flow | Fixed: per-(step,channel) records, 3 retries, failure line, test |
| R1-7 | Important | `minimal` level, sanitising, alert context unspecified | Fixed: `Post` takes alert and level; `View` sanitizes; tests |
| R1-8 | Important | Typed text echoed unescaped; Slack entities not decoded | Fixed: escaping and decoding, tests |
| R1-9 | Important | `otherOK` across channels undefined; cut-question line unimplemented | Fixed: any-channel rule; Task 4 tests |
| R1-10..R1-18 | Minor | TypingVia, HasText, AuthTest scopes, test file names, SingleQuestion deletion, wording, FlowOf rule, upgrade risks, Task 7 split | Fixed |
| R1-2a | Important | `Outcome.Flow` could share `Posted` with `DropText` | Fixed: `Flow.Clone()`, single source of truth, tests |
| R1-19..R1-23 | Minor | View `maxText`/`Cut`, stale prose, `initcmd.go`/`AuthTest` method, wave wording, closed messages re-edited | Fixed |
| R1-24 | Minor | Request vanished from state → flow messages not edited | Deferred |
| R1-25 | Minor | `Closed` set before the edit; failed edit leaves live buttons skipped by cleanup | Deferred |

**Deferred Minor findings:** R1-24 (vanished request leaves flow messages unedited; stale taps get "Expired"), R1-25 (failed "✅" edit leaves live buttons; stale taps get "Already answered"). Both are harmless to Claude; the implementer of Task 5 may clear `Closed` on a failed edit if it is a one-line change.
