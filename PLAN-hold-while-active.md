# Plan: hold alerts while the user is active, send when they go away

Status: draft for review. Nothing is implemented. Not to be committed to the repo.

## Problem

`noise.only_when_away` checks OS idle time exactly once, when the alert hook fires
(`filter.Away`, called from `deliver` in `internal/cli/hook.go:442` and from the
respond hook in `internal/cli/respond.go:91`). If the user is active at that moment
the alert is dropped as `user-active` and never reconsidered. If they walk away
10 seconds later, no alert is sent. Only the later `idle_prompt` (about 60s after
Claude stops) can still ping them, and it carries no question text.

## Goal

For every alert kind (permission, question, plan, idle, finished): if the alert
is suppressed only because the user is active, hold it, keep checking, and send it
once idle time reaches `away_idle_threshold`, unless it has become stale.
`only_when_away` and `away_idle_threshold` keep their current meaning and defaults.

## Non-goals

- No change to dedupe, rate limit, min task duration, `hold_finished_while_background`
  semantics, content levels, or the reply (buttons) protocol.
- No long-lived daemon. Holding happens in the existing detached per-alert child.
- No new Claude Code hook entries (see decision D3).

## Design

### D1. New setting

`noise.hold_while_active_timeout` (duration, default `10m`, env
`HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT`). `0` disables holding and restores today's
behaviour exactly. Validated `>= 0` next to the other noise durations in
`internal/config/config.go:655`. Documented in `docs/configuration.md`,
`config.example.toml`, and `hookbell init` (one extra prompt only when
`only_when_away` is on, default accepted). Poll interval is a constant (5s),
not configurable. Only meaningful when `only_when_away = true`.

### D2. Where the loop lives

`deliver` already runs in the detached child (`hookParent` has done the cheap
`filter.Check` and spawned it), so waiting there does not delay Claude Code.

In `deliver`, replace the single `filter.Away` call with `waitUntilAway`:

1. Call `filter.Away`. If it sends (idle enough, unknown idle fails open, or
   `only_when_away` off), proceed as today.
2. If it suppresses with `user-active` and `hold_while_active_timeout > 0`:
   loop every 5s up to the timeout. Each tick: re-check staleness (D3), then
   `filter.Away`. Exit on send, stale, or timeout. Log each outcome at debug
   (`held`, `released`, `stale`, `hold-timeout`).
3. The existing 20s `deliverDeadline` currently wraps the whole function. Split
   it: the hold phase uses its own context bound by the hold timeout, and the
   send phase (enrich, state update, send with retries) gets a fresh 20s
   deadline created after release. The 20s limit then still bounds delivery.

Dedupe and rate-limit slots are consumed only at release time (the existing
step 3 re-check and `Record` in `deliver`), never while holding, so held alerts
that die stale leave no trace. `now` used for `Record` and the `Check` re-check
is taken at release, not at hook time.

### D3. Staleness: when to cancel a held alert

A held alert must not fire after the user already dealt with it. Cancel when any of:

- **A newer turn started** for this session: `state.TurnStarts[session]` is after
  the alert time (the user typed a prompt; `UserPromptSubmit` already records this).
- **The turn finished** for this session (a later `finished` alert/state record).
  Needs a new small per-session `LastStop` timestamp written by the existing
  `finished` hook parent (cheap state update that runs even when the Done alert is
  filtered, but note `hold_finished_while_background` returns early and
  deliberately touches no state; only record when it did not return early).
- **The transcript advanced**: `sp.TranscriptPath` mtime is later than the alert
  time plus a 2s grace. Claude writes the transcript when a tool result or message
  lands, so this detects "user answered in the terminal and Claude carried on",
  which no installed hook reports (default hooks have no `PostToolUse`).
- **Superseded**: another alert for the same session was recorded after this one
  (`Dedupe[session|kind]` newer for any kind). Prevents ordering inversions
  (an old question arriving after the Done).
- Not applicable to a missing/unreadable transcript path: skip that check only.

Rejected alternative: add a `PostToolUse` hook that records "tool finished".
It spawns a process per tool call for the whole session, which is a large cost
for a niche signal, and existing installs would need `hookbell install` re-run.
Transcript mtime needs no wiring. Open question O1 covers its reliability.

### D4. Respond (replies) path

When replies are on, permission/question/plan alerts come from
`hookbell hook respond` (`respond.go`), which runs synchronously and whose
`PermissionRequest` hook blocks the terminal dialog. Holding there would block
the user's own dialog, so it must not wait in-process. Instead, on `user-active`
with holding enabled, respond spawns the same detached child used for legacy
alerts to deliver a one-way (no buttons) alert later, and returns immediately
(no decision, so the terminal dialog proceeds as now). The held alert is built
with the same text the respond hook would have used. Because it has no buttons,
the answer path is the terminal, which matches the user-is-at-the-keyboard case.
Legacy `handledByRespond` suppression stays unchanged, so there are no
duplicates: respond owns the alert either way.

### D5. Alert content for held alerts

Unchanged text. Optionally append an age suffix (for example "· 3m ago") when it
was held longer than 30s so a stale-looking notification is explained. Decision
deferred to review (O2); default is no suffix to keep the change small.

## Files touched

- `internal/config/config.go` (+ tests): field, default, validation, env, TOML.
- `internal/filter/filter.go` (+ tests): `Stale(st, a, transcriptMtime, now)`
  pure function; keep `Away` as is.
- `internal/state/state.go`: `LastStop map[string]time.Time`, init and prune.
- `internal/cli/hook.go` (+ tests): `waitUntilAway`, split deadlines, record
  `LastStop` in `finished`.
- `internal/cli/respond.go` (+ tests): spawn held one-way delivery on `user-active`.
- `internal/cli/initcmd.go`, `config.example.toml`, `docs/configuration.md`,
  `docs/limitations.md`, `docs/hooks.md`, `README.md` (noise table mention).

## Testing

- Unit: `Stale` for each cancel condition and for none; config validation;
  prune of `LastStop`.
- `deliver` with a fake `idle.Detector` that is active for N polls then idle:
  alert sent after release, dedupe/rate slot consumed once, at release time.
  Fake clock/sleep injected (as `retrySleep` already is) so tests do not sleep.
- Held then stale (turn start / transcript touched / newer alert): nothing sent,
  no state recorded.
- Timeout: nothing sent. Timeout 0: behaviour identical to today.
- Idle detection unknown: still fails open immediately (no hold).
- Respond path: user-active spawns held delivery, returns with no stdout, does
  not block; held alert has no buttons.
- Race: two held alerts for one session release together; dedupe lets one through.
- `go vet`, `go test ./...` on linux; Windows build still compiles (no new
  platform-specific code expected).

## Risks

- R1. Process pile-up: each held alert is a child alive up to the timeout. Bounded
  by dedupe-before-spawn in `hookParent` (same session+kind within 60s collapse)
  and the rate limit, but the rate limit is applied at release, not at spawn. Cap
  concurrent held children per session via a state marker, or accept. See O3.
- R2. Detached child lifetime on Windows and when Claude Code exits (existing
  limitation for `claude -p`). A held alert dies with a reboot; acceptable.
- R3. Stale sends if the transcript heuristic misses an answer; the 10m cap and
  the other cancel signals bound the damage.

## Open questions for the reviewer

- O1. Is transcript mtime a sound "user moved on" signal, or do background
  subagents/shell output touch the transcript while Claude is waiting on a
  question (false cancels)? Is there a better existing signal?
- O2. Age suffix on held alerts: worth it?
- O3. Per-session cap on concurrent held children: needed?
- O4. Should `finished` and `idle` be held at all? A late Done after the user
  returned is probably noise. The user asked for all kinds; stale rules (D3) are
  meant to make that safe. Flag if a kind-specific rule is better.
