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

### D3. Staleness and supersede (state-based, no transcript)

New state (written only under the state lock, pruned, capped by `maxEntries`, added
to `State.init`/`Prune`):

- `LastEvent map[string]EventRecord` (`{Time, Kind}`): per session, the most recent
  hookbell-visible event. Written by: every `hookParent` kind (turn-start,
  session-start, permission, question, plan, idle, finished) at the top of
  `hookParent`, before `filter.Check` and the channel-enabled check; `tool-done`
  (always, not only when replies are active, and only when holding is enabled);
  and `respond`. NOT written on the `hold_finished_while_background` early return
  (that path deliberately touches no state), and NOT written by session-start.
- `Holding map[string]HoldRecord` keyed `session|kind`: `{Start, Owner}` where `Owner`
  is a random token. Written when a hold starts, removed on exit (and pruned by age
  as a safety net).

A held alert (session S, kind K, hook time T) is stale/cancelled when:

- **Newer event:** `LastEvent[S] > T` (strict). The alert's own `LastEvent`
  write must not count as newer: `hookParent` takes the timestamp once, writes it
  to `LastEvent`, and uses that same value as the alert's `a.Time` (`T`). Covers: user typed a prompt (`turn-start`), the turn finished, a tool
  finished (`tool-done`, the "user answered in the terminal and Claude moved on"
  signal), or a newer alert for the session arrived.
- **Per-kind rules** (checked against held records for the session):
  - `turn-start` cancels everything held for the session (falls out of the rule above).
  - An older held `permission`/`question`/`plan` is cancelled by any newer event of
    the session (rule above).
  - `idle` does not supersede a held `finished` of the same turn, and a held `idle`
    is dropped if a `finished` for the same turn is held or was sent. Implemented as:
    `finished` writes `LastEvent` as usual; a held `idle` checks
    `Holding[S|finished]` exists or `Dedupe[S|finished]` is after the turn start.
    A held `finished` ignores `LastEvent` writes made by an `idle` hook of the
    same turn (the `idle` hook writes `LastEvent` but records the kind; stale check
    for `finished` skips events of kind `idle`). Simplest implementation: store
    `LastEvent` as `{Time, Kind}`.
- **Pile-up control:** when `hookParent` is about to spawn a child and
  `Holding[S|K]` is a live record, it skips spawning (the existing holder already
  covers that session and kind within the window). Each holder checks each tick
  that `Holding[S|K].Owner` is still its token and exits if not. A global cap (20
  concurrent held children, counted from `Holding`) causes new holds to be skipped
  with an info log.

Known false-send: on the legacy path (replies off), if the user approves a
permission prompt in the terminal and the tool then runs for a long time while they
walk away, no hook fires until the tool finishes, so the held "needs your permission"
alert can be released. Documented in `docs/limitations.md`. (A false send is the
safe direction.) Conversely, `tool-done` from an unrelated concurrent subagent
tool of the same session can cancel a held alert (false cancel); documented.

### D4. Respond (replies) path

The respond hook is synchronous but does NOT block the terminal dialog (the dialog
stays live; `docs/replies.md:38`; SIGINT/SIGTERM/SIGHUP cancel `ctx` when the terminal
answers; hook timeout is 3600s). So hold in-process:

- In `respond`, where it currently calls `filter.Away` and returns on `user-active`:
  if holding is enabled, loop 5s ticks on the existing signal `ctx` until away,
  timeout, or `ctx` cancelled (terminal answered), or stale (`LastEvent[S] > T`, via
  `replyStore`, which is the trusted store). Then continue down the normal respond
  path with buttons.
- On release: `CheckRate`/`RecordSend`, `ReserveID`, and `Expires` are computed from
  release time, not hook time. Dedupe and min-duration still do not apply to respond
  (unchanged).
- `respond` writes `LastEvent` as described in D3.
- The legacy `handledByRespond` suppression is unchanged, so there are no duplicates.
- Holding is bounded by `min(hold_while_active_timeout, replies.timeout)`.

The earlier plan of spawning a one-way no-button child is dropped.

### D5. Alert content for held alerts

Text unchanged. When the hold lasted longer than `away_idle_threshold`, append an age
suffix ("held 3m") so a late notification is explained. Applies to legacy and respond
alerts.

### D6. Security notes

Held-child inputs come from the spool in the trusted 0700 state directory (already
checked by `CheckTrustedDir`). All new state is read/written through `state.Store`
(trusted dir, lock, caps). Respond reads signals from `replyStore`. No new files, no
new network calls, no secrets in new state.

## Files touched

- `internal/config/config.go` (+ tests): field, default, validation, env, TOML.
- `internal/filter/filter.go` (+ tests): pure `Stale(st, session, kind, hookTime)`.
- `internal/state/state.go`: `LastEvent`, `Holding`, init, prune, caps.
- `internal/cli/hook.go` (+ tests): `deliver(..., hold)`, `waitUntilAway`, LastEvent
  writes, Holding marker and spawn skip, global cap.
- `internal/cli/respond.go` (+ tests): in-process hold, `runToolDone` writes
  `LastEvent` regardless of replies.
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
- Held then stale (turn-start / tool-done / newer alert): nothing sent, no dedupe or
  rate state recorded. Held `idle` + held `finished` for one turn: one alert.
- Timeout: nothing sent, info log. Timeout 0: identical to today.
- Idle unknown: fails open immediately (no hold).
- Synchronous fallbacks (`HOOKBELL_NO_DETACH=1`, spool unavailable): no hold.
- Pile-up: second hook of same session+kind skips spawn; older holder exits when
  superseded; global cap honoured.
- Respond: user-active holds in-process, releases to a buttons alert with `Expires`
  from release time; cancelled by `ctx` and by tool-done; honours `replies.timeout`;
  rate limit applied at release.
- Prune: `LastEvent` and `Holding` pruned and capped.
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

- R1. Held children: bounded by `Holding` skip-spawn and the global cap (D3).
- R2. Detached child lifetime when Claude Code exits or the machine reboots: held
  alert is lost; documented.
- R3. False sends/cancels from the tool-done signal (D3, documented).

## Open questions

- O1. Does `PostToolUse` fire for a subagent's tools with the parent's session ID
  (false cancels)? Verify against Claude Code docs/behaviour.
- O2. Is a global cap of 20 reasonable?
