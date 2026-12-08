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

New state (only under the state lock; added to `State.init`, `Prune`, `maxEntries` caps):

- `LastEvent map[string]EventRecord` (`{Time, Kind, Tool}`): per session, the most
  recent event that means "the session moved on or a newer alert exists".
- `Holding map[string]HoldRecord` keyed `session|kind`: `{Start, Owner}` (`Owner` is a
  random token). A record is **live** iff `Start + hold_while_active_timeout + 30s > now`.
  That one definition is used for the global cap, takeover, the idle-vs-finished rule
  and pruning (dead records are pruned by this bound, not by `MaxAge`).

**LastEvent writers, with exact insertion points (code order in `hookParent`):**

1. `turn-start` branch (existing state update): write `{turn-start}`.
2. After `handledByRespond` returns false AND after the `hold_finished_while_background`
   early return: write `{kind}` for `permission`, `question`, `plan`, `idle`, `finished`.
   Never before `handledByRespond`: with replies on, the follow-up `Notification`
   (`permission_prompt`, about 6s after the dialog) must not cancel the respond hook's
   own hold of the same prompt. `session-start` never writes.
3. `tool-done` (`runToolDone`): when replies are off it has no reply store, so it uses
   `state.OpenDefault()`. Gated: write only when `only_when_away` and
   `hold_while_active_timeout > 0` AND a live `Holding` record exists for the session
   (so ordinary tool calls do not take the lock/rewrite state). Stores `{tool-done,
   Tool: tool_name}`.

The timestamp is taken once in `hookParent` and used both for the `LastEvent` write
and as the alert's `a.Time` (`T`), so an alert's own write is never "newer" than itself.

**A held legacy alert (session S, kind K, hook time T) is cancelled when:**

- `LastEvent[S]` is strictly after `T` and the event is one of:
  - `turn-start` (cancels everything held for S);
  - `finished` (cancels held `permission`/`question`/`plan`/`idle`; does not cancel a
    held `finished`, which is itself, see takeover);
  - a newer `permission`/`question`/`plan` alert (supersedes older held ones of S, but
    a held alert of the same kind is handled by takeover);
  - `tool-done` whose `Tool` equals the held permission alert's tool (alert carries
    the tool name; the Notification lacks tool input, so tool name only). `question`
    and `plan` alerts from `PreToolUse` carry `AskUserQuestion`/`ExitPlanMode` as the
    tool and are matched the same way. `idle`/`finished` ignore `tool-done` (an
    unrelated parallel tool finishing must not cancel them, or a held permission).
- Idle vs finished (one turn, both held): a held `idle` is dropped if a live
  `Holding[S|finished]` exists, or `Dedupe[S|finished]` is after `TurnStarts[S]`; if
  `TurnStarts[S]` is missing, fall back to "`Dedupe[S|finished]` within the hold
  window before T". A held `finished` is not cancelled by the same turn's `idle`.

**Takeover (replaces skip-spawn):** when `hookParent` spawns a hold child for (S,K) it
overwrites `Holding[S|K]` with the new `Owner` under the lock. Each holder checks every
tick that it still owns the record and exits otherwise, so the newest alert text wins
and nothing is lost. At most one holder per session and kind, plus a global cap of 20
live records (new holds beyond it are skipped with an info log; alert is then
dropped as today).

Known limitations (documented in `docs/limitations.md`):
- Legacy path, replies off: user approves a permission prompt in the terminal and the
  tool runs long; no hook fires until it ends, so the held alert can be released
  (false send, the safe direction).
- A different tool with the same name finishing during a held permission alert can
  cancel it (false cancel).

### D4. Respond (replies) path

The respond hook is synchronous but does NOT block the terminal dialog
(`docs/replies.md:38`); SIGINT/SIGTERM/SIGHUP cancel `ctx` when the terminal answers.
So hold in-process:

- In `respond`, where it currently returns on `user-active`: if holding is enabled,
  loop 5s ticks (own 10s idle probe timeout) until away, or the hold bound, or `ctx`
  cancelled. Stale signals here are only: `ctx` cancel, `MarkTerminal` resolving this
  request (exact session/tool/input-hash match), `turn-start`, `finished` for the
  session. General `tool-done` and `LastEvent` of permission alerts are NOT used (the
  follow-up `permission_prompt` Notification would otherwise cancel it).
- Respond holds do not write `Holding` records and do not count toward the global cap
  (they live in the hook process, bounded by the hook timeout and one per request).
  Respond does not write `LastEvent` (it never cancels itself); the legacy hooks it
  suppresses via `handledByRespond` do not write either (insertion point 2 above).
- On release: `CheckRate`/`RecordSend`, `ReserveID` run at release time. Runtime cap:
  `Expires = min(release + replies.timeout, hookStart + RespondTimeout - 60s)`, and the
  hold stops early so that at least `min(replies.timeout, 5m)` remains; if less would
  remain, it gives up holding (info log, same as hold-timeout). So the process never
  outlives the 3600s `PermissionRequest` hook timeout.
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

## Files touched

- `internal/config/config.go` (+ tests): field, default, validation, env, TOML.
- `internal/filter/filter.go` (+ tests): pure `Stale(st, session, kind, hookTime)`.
- `internal/state/state.go`: `LastEvent`, `Holding`, init, prune, caps.
- `internal/cli/hook.go` (+ tests): `deliver(..., hold)`, `waitUntilAway`, LastEvent
  writes, Holding marker and spawn skip, global cap.
- `internal/cli/respond.go` (+ tests): in-process hold with runtime cap, `runToolDone`
  writes `LastEvent` (via `OpenDefault` when replies are off) when a live hold exists.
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
- Takeover: second hook of same session+kind spawns, overwrites `Holding`, the older
  holder exits, the new alert is sent; global cap honoured; a dead `Holding` record
  (older than timeout+30s) is ignored by cap/takeover/idle rule and pruned.
- Parallel tools: unrelated `tool-done` does not cancel a held permission; matching tool does.
- Replies on: respond holds, then the `permission_prompt` Notification hook fires; the
  alert is still sent with buttons after the user goes idle.
- Respond runtime cap: `Expires` never exceeds hook start + 3600s - 60s; hold gives up
  when too little time remains.
- Age suffix lives outside `Message`; a long question still fits/falls back as before.
- `tool-done` without a live `Holding` record writes no state.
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

- R1. Held children: one per session+kind (takeover) plus a global cap; dead records expire by the liveness bound (D3).
- R2. Detached child lifetime when Claude Code exits or the machine reboots: held
  alert is lost; documented.
- R3. False sends/cancels from the tool-done signal (D3, documented).

## Open questions

- O1. Does `PostToolUse` fire for a subagent's tools with the parent's session ID?
  Tool-name matching limits the damage either way; verify against Claude Code behaviour.
- O2. Is a global cap of 20 reasonable?
