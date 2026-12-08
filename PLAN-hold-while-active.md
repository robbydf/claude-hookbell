# Plan: hold alerts while the user is active, send when they go away

Status: draft v2 (after review round 1). Nothing is implemented. This file is a
working document on the development branch; delete it before merging the feature.

## Problem

`noise.only_when_away` checks OS idle time exactly once, when the alert hook fires
(`filter.Away`, from `deliver` in `internal/cli/hook.go` and from `respond` in
`internal/cli/respond.go`). If the user is active at that moment the alert is
dropped as `user-active` and never reconsidered. If they walk away seconds later,
no alert is sent. Only the later `idle_prompt` (about 60s after Claude stops) can
still ping them, and it carries no question text.

## Goal

For every alert kind (permission, question, plan, idle, finished): if the alert is
suppressed only because the user is active, hold it, keep checking, and send it
once idle time reaches `away_idle_threshold`, unless it has become stale or the
hold timeout passes. `only_when_away` and `away_idle_threshold` keep their meaning
and defaults.

## Non-goals

- No change to dedupe, rate limit, min task duration, `hold_finished_while_background`
  semantics, content levels, or the reply protocol.
- No long-lived daemon. Holding happens in the existing detached per-alert child
  (legacy alerts) or in the respond hook process (reply alerts).
- No new Claude Code hook entries. The existing `PostToolUse`/`PostToolUseFailure`
  `tool-done` hook (already installed, `hooks/hooks.json`, `install.go:47-48`) is reused.
- Transcript-mtime staleness is NOT part of v1 (unverified; see "Deferred").

## Design

### D1. New setting

`noise.hold_while_active_timeout` (duration, default `10m`, env
`HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT`). `0` disables holding and restores today's
behaviour exactly. Validated `0 <= x <= 55m` (same ceiling style as
`MaxRepliesTimeout`) next to the other noise durations in
`internal/config/config.go:655`. Documented in `docs/configuration.md` and
`config.example.toml`; no `hookbell init` prompt. Poll interval is a constant (5s).
Only meaningful when `only_when_away = true`. Config is read once at process start;
edits during a hold are ignored.

Deviation from "always send": a hold that reaches the timeout is dropped. This is
documented in `docs/configuration.md` and `docs/limitations.md` (alerts still lost
after the timeout), and logged at **info** level (`hold-timeout`) so it is visible
in the log. Other outcomes log at debug (`held`, `released`, `stale`, `superseded`).

### D2. Legacy path (replies off, or elicitation questions, idle, finished)

`deliver` runs in the detached child via `deliverFromFile`, but also synchronously
in `hookParent` on `HOOKBELL_NO_DETACH=1` and on `errSpoolUnavailable`. Those hooks
are async with `timeout: 10`, so a hold there would be killed. Therefore:

- `deliver(cfg, log, sp, hold bool)`. Only `deliverFromFile` passes `hold=true`.
  The synchronous fallbacks keep today's single check.
- In `deliver`, when `hold` and `filter.Away` returns `user-active` and the timeout
  is `> 0`: call `waitUntilAway`. Loop every 5s up to the timeout. Each tick: refresh
  the staleness inputs from state (D3), then run `filter.Away` with its own 10s probe
  timeout (so a hung probe cannot eat the hold). Exit on send, stale, superseded, or
  timeout.
- Deadlines: the hold phase has its own context; the existing 20s `deliverDeadline`
  context is created after release and covers enrich, state update and send.
- `a.Time` stays the hook time (staleness compares against it); only the `now` passed
  to `filter.Check`/`filter.Record` moves to release time. Enrichment (session title,
  project, branch, account) runs after release, as today.
- Dedupe and rate-limit slots are consumed only at release (the existing re-check and
  `Record` step in `deliver`). Held alerts that die stale leave no trace there.

### D3. Staleness, supersede and holder bookkeeping (legacy path)

Separate per-session signals (no single overwritten record, so write order and the 5s
poll gap cannot lose a cancel). All under the state lock; added to `State.init`,
`Prune`, `maxEntries` caps:

- `TurnStarts[S]` (existing; written by `turn-start`).
- `LastFinished map[string]time.Time`: written when a `finished` alert is handled.
- `LastAlert map[string]AlertRecord` (`{Time, Kind}`): newest handled alert of S.
- `ToolDone map[string][]ToolDoneRecord` keyed by session, bounded to the last 16
  (`{Time, Tool}`).
- `Holding map[string]HoldRecord` keyed `session|kind`: `{Start, T, Owner, Held bool}`.

**Writers, in `hookParent` code order:** `turn-start` branch writes `TurnStarts` (as
today). `LastFinished`/`LastAlert` are written only AFTER `handledByRespond` returns
false and AFTER the `hold_finished_while_background` early return (so respond-owned
prompts, whose follow-up `permission_prompt` Notification is suppressed, never cancel
their own hold, and background-held Dones touch nothing). `session-start` writes
none. The timestamp is taken once and used both for the write and as `a.Time` (`T`).
`runToolDone` always appends `AskUserQuestion` and `ExitPlanMode` entries to `ToolDone`
(rare tools, so an answer before the child's first probe is still seen), and appends
other tools only when `only_when_away` and
`hold_while_active_timeout > 0` AND a record with `Held == true` exists for the
session (it uses `state.OpenDefault()` when replies are off).

**Holding lifecycle:** the child (not `hookParent`) manages it. At hold start (after the
first `Away` says `user-active`) it writes `Holding[S|K] = {Start, T, Owner: its token,
Held: true}` under the lock, claiming only if its `T` >= the stored `T` (see Takeover). On every exit
(send, stale, timeout, superseded) it deletes the record only if `Owner` still matches.
A record is **live** iff `Held` and `Start + hold_while_active_timeout + 30s > now`; that
single definition feeds the cap, takeover, the idle-vs-finished rule and pruning (dead
records are pruned by this bound, not by `MaxAge`). Alerts that send immediately never
write a record. The cap (20 live records) only turns holding off for that child: it
runs with `hold=false` (one `Away` check as today) and the spawn is never skipped;
info log `hold-cap`.

**A held legacy alert (session S, kind K, hook time T) is cancelled when:**

- `TurnStarts[S] > T` (user sent a prompt; cancels everything held for S).
- `LastFinished[S] > T` (cancels held `permission`/`question`/`plan`/`idle`; a held
  `finished` is its own event and is handled by takeover).
- `LastAlert[S].Time > T` with kind `permission`/`question`/`plan` and a kind different
  from the held alert's (a newer prompt of another kind supersedes older held alerts of
  S; same kind is decided by takeover above).
- `ToolDone[S]` has an entry after `T` with `Tool` equal to the held alert's tool, for
  `permission`/`question`/`plan` only (`idle`/`finished` ignore tool-done). Because a
  `Notification` `permission_prompt` alert has no `a.Tool` (`event.Build` sets it only
  for `PreToolUse`/`PermissionRequest`), the hook parent derives the tool from the
  message with a strict pattern `^Claude needs your permission to use (.+)$` and stores
  it in the spool (`spool.Tool`). `question`/`plan` from `PreToolUse` already carry
  `AskUserQuestion`/`ExitPlanMode`. The expected `permission_prompt` message is pinned
  in a test fixture, and a non-match is logged at debug so wording changes show up. If
  the pattern does not match, cancel on any
  tool-done after `T` (documented: widens false cancels).
- Idle vs finished (one turn): a held `idle` is dropped only if the Done was or will be
  delivered this turn: a live `Holding[S|finished]` exists, or `Dedupe[S|finished]`
  (written only when a Done was actually sent) is after `TurnStarts[S]`; if
  `TurnStarts[S]` is missing, fall back to "`Dedupe[S|finished]` within the hold window
  before T". `LastFinished` is NOT used for this (it is written even when the Done is
  disabled or suppressed as a short turn, which would drop every idle alert). A held `finished` is not cancelled by the same turn's `idle`.

**Takeover is decided by hook time, not write order:** `HoldRecord` stores the alert's
hook time `T`. A child claims `Holding[S|K]` only if its `T` is >= the stored `T`;
otherwise it exits as `superseded` without sending. A holder exits as soon as it sees a
record with a newer `T` or a different owner. A newer same-kind alert never cancels via
`LastAlert` (that rule applies only to a *different* kind); ownership alone decides, so
exactly the newest alert of (S,K) is sent. At most one holder per session and kind.

Known limitations (documented in `docs/limitations.md`):
- Legacy path, replies off: user approves a permission prompt in the terminal and the
  tool runs long; no hook fires until it ends, so the held alert can be released
  (false send, the safe direction).
- A different call of the same tool finishing during a held permission alert can
  cancel it (false cancel).

### D4. Respond (replies) path

The respond hook is synchronous but does NOT block the terminal dialog
(`docs/replies.md:38`); SIGINT/SIGTERM/SIGHUP cancel `ctx` when the terminal answers,
but on Windows only `os.Interrupt` is caught, so the signal alone is not relied on.

- At hold start `respond` writes a hold placeholder in `Pending` (via `ReserveID`'s ID,
  but with `Resolved == ""`, `Expires = hold bound`, and SessionID, Kind, Tool,
  InputHash, Created filled in; no ChatID/Slack message). Then today's `MarkTerminal`
  (from `tool-done`, matched by exact session/tool/input hash) and `ResolveSession`
  (`finished`/`turn-start`) resolve it unchanged, and each tick the hold checks
  `Pending[id].Resolved`. The code that reads `Pending`
  (`reply.Dispatcher.Handle`, `reply.SlackDispatcher.Handle`, `reply.Waiter.check`,
  `Prune`, and the cleanup edits in `respond.go`) must skip or tolerate a request with no
  ChatID/MessageID and `Resolved == ""` without calling Telegram or Slack; verified by
  tests per function (it already holds briefly today for the `ReserveID` placeholder).
- Loop 5s ticks (own 10s idle probe timeout) until away, hold bound, `ctx` cancelled, or
  the placeholder resolved. Respond holds write no `Holding` record and do not count
  toward the cap (one per request, bounded by the hook timeout). Respond writes no
  `LastAlert`/`LastFinished`. The suppressed legacy hooks write none (D3 insertion point).
- On release: fill the placeholder as the real request (message refs), then
  `CheckRate`/`RecordSend` at release time. Runtime cap:
  `Expires = min(release + replies.timeout, hookStart + RespondTimeout - 60s)`, and the
  hold stops early so at least `min(replies.timeout, 5m)` remains; otherwise it gives
  up (info log, like hold-timeout) and removes the placeholder (resolves it expired).
- Legacy `handledByRespond` suppression is unchanged. Dedupe/min-duration still do not
  apply to respond.

### D5. Alert content for held alerts

Message text and question text are unchanged. When the hold lasted longer than
`away_idle_threshold`, the age ("held 3m") goes in the alert header/footer line, never
in `Message` or the question text, so it cannot change `Strict` message fitting
(`ErrTooLong`) or the Allow/Deny decision. Applies to legacy and respond alerts.

### D6. Security notes

Held-child inputs come from the spool in the trusted 0700 state directory (already
checked by `CheckTrustedDir`). All new state is read/written through `state.Store`
(trusted dir, lock, caps). Respond reads signals from `replyStore`. No new files, no
new network calls, no secrets in new state.

## Implementation workflow

1. Implement in this order, committing each step on `ccr-8df3016f-cfur8e`:
   config (D1) -> state fields and prune -> `filter`/staleness helpers -> legacy hold in
   `deliver` (D2, D3) -> respond hold (D4) -> docs. Run `go vet ./...` and
   `go test ./...` after each step.
2. When implementation (or a meaningful chunk of it) is done, run `/review-code-loop`
   on the branch diff before opening the pull request. The loop reviews with an
   independent model, fixes findings, and repeats until clean. Do not open the PR
   until it finishes; report its rounds and any unresolved findings.
3. After the loop: delete `PLAN-hold-while-active.md`, run the manual verification
   steps below, then open a draft PR.

## Files touched

- `internal/config/config.go` (+ tests): field, default, validation, env, TOML.
- `internal/filter/filter.go` (+ tests): pure `Stale(st, session, kind, hookTime)`.
- `internal/state/state.go`: `LastFinished`, `LastAlert`, `ToolDone`, `Holding`, init,
  prune, caps.
- `internal/cli/hook.go` (+ tests): `deliver(..., hold)`, `waitUntilAway`, signal
  writes, Holding lifecycle (child-owned), global cap (disables hold only).
- `internal/cli/respond.go` (+ tests): in-process hold with runtime cap, `runToolDone`
  appends `ToolDone` (via `OpenDefault` when replies are off) when a held record exists; respond writes the hold placeholder.
- `config.example.toml`, `docs/configuration.md`, `docs/limitations.md`,
  `docs/hooks.md`, `docs/replies.md`, `README.md` noise mention.

## Test seams

- Injectable hold sleep/tick (like `retrySleep`) and the existing `idleDetector()` seam.
- Injectable clock for timeout.

## Testing

- `Stale`: newer event, turn-start, tool-done, own-write not newer, idle vs finished
  rules, no-op when nothing newer.
- Config: default, bounds (negative, over 55m), env, TOML, 0 disables.
- `deliver` with fake detector (active N polls then idle): sent after release; dedupe
  and rate slot consumed once at release time; `a.Time` is hook time; age suffix.
- Held then stale (turn-start / finished / newer prompt / matching-tool tool-done): nothing
  sent, no dedupe or rate state recorded. A tool-done of the matching tool followed by
  an unrelated tool-done within one 5s poll still cancels (separate `ToolDone` list).
  Real `Notification` `permission_prompt` input shape: tool derived from the message;
  unmatched message cancels on any tool-done. Held `idle` + held `finished` for one
  turn: exactly one alert, the Done.
- Timeout: nothing sent, info log. Timeout 0: identical to today.
- Idle unknown: fails open immediately (no hold).
- Synchronous fallbacks (`HOOKBELL_NO_DETACH=1`, spool unavailable): no hold.
- Takeover: second hook of same session+kind spawns, overwrites `Holding`, the older
  holder exits, the new alert is sent. An alert that sends immediately leaves no
  `Holding` record; a record is deleted on every exit only if `Owner` matches; a dead
  record (older than timeout+30s) is ignored by cap/takeover/idle rule and pruned.
- Cap: with 20 live records a new alert is still sent when the user is away (one
  `Away` check, no hold), never skipped.
- Tool-done gate: no state write for ordinary tools when no `Held` record exists for the
  session; `AskUserQuestion`/`ExitPlanMode` always recorded; `ToolDone` capped at 16
  entries per session.
- Takeover order: the newer alert's child claims `Holding` first, the older claims
  second: the older exits `superseded`, the newer sends.
- Respond: a placeholder and a real request of the same tool in one session: `finished`/`turn-start` resolves both (`ResolveSession`); a single tool-done may resolve only the oldest (documented in `docs/limitations.md`).
- Idle vs finished: `finished` disabled, or suppressed as a short turn, then a held `idle`
  is sent; Done sent, then a held `idle` is dropped; both held: one alert, the Done.
- Parallel tools: unrelated `tool-done` does not cancel a held permission; matching tool does.
- Replies on: respond holds, then the `permission_prompt` Notification hook fires; the
  alert is still sent with buttons after the user goes idle.
- Respond runtime cap: `Expires` never exceeds hook start + 3600s - 60s; hold gives up
  when too little time remains.
- Age suffix lives outside `Message`; a long question still fits/falls back as before.
- Respond: user-active holds in-process, releases to a buttons alert with `Expires`
  from release time; cancelled by `ctx`, and (without any signal, Windows-style) by
  `tool-done`/`MarkTerminal` or `finished`/`turn-start` resolving the placeholder;
  honours `replies.timeout`; rate limit applied at release; placeholder with no
  message is ignored by dispatcher/edit/expiry code and does not linger after exit.
- Prune: `LastFinished`, `LastAlert`, `ToolDone` and `Holding` pruned and capped.
- `go vet`, `go test ./...`, Windows build compiles.

## Manual verification (before release)

- Windows: start a hold, close Claude Code, confirm whether the alert still sends
  (`detach_windows.go` uses `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP`, no
  `CREATE_BREAKAWAY_FROM_JOB`); record the result in `docs/platforms.md`.
- Linux/macOS: held child survives the hook's 10s timeout and the parent exit.

## Deferred

- Transcript-mtime staleness: needs measured mtime behaviour during a waiting prompt,
  long tool run, background subagent and after Stop, per Claude Code version.
- Using the PermissionRequest hook as holder when replies are off.

## Risks

- R1. Held children: one per session+kind (takeover) plus a global cap; dead records expire by the liveness bound (D3).
- R2. Detached child lifetime when Claude Code exits or the machine reboots: held
  alert is lost; documented.
- R3. False sends/cancels from the tool-done signal (D3, documented).

## Open questions

- O1. Does `PostToolUse` fire for a subagent's tools with the parent's session ID?
  The R3 tool-name matching limits the damage either way; verify against Claude Code behaviour.
- O2. Is a global cap of 20 reasonable?
