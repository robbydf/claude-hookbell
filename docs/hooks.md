# Hooks and internals

[← Back to the README](../README.md)

## Hooks wired

All entries are `async: true` with `timeout: 10` (seconds), except `respond`. The alert hooks print nothing to stdout, never block or deny a tool, and always exit 0. The three reply hooks (`respond` and the two `tool-done` rows) do nothing unless replies are active: `replies.enabled` is on, Telegram is enabled with a `chat_id`, and at least one user is allowed to answer.

| Event | Matcher | Command | Kind |
|---|---|---|---|
| `Notification` | `permission_prompt` | `hookbell hook permission` | 🔐 Permission |
| `Notification` | `idle_prompt` | `hookbell hook idle` | 💤 Waiting |
| `Notification` | `elicitation_dialog` | `hookbell hook question` | ❓ Question |
| `PreToolUse` | `AskUserQuestion` | `hookbell hook question` | ❓ Question |
| `PreToolUse` | `ExitPlanMode` | `hookbell hook plan` | 📋 Plan |
| `Stop` | none | `hookbell hook finished` | ✅ Done |
| `UserPromptSubmit` | none | `hookbell hook turn-start` | internal: records turn start and session name, no alert |
| `SessionStart` | none | `hookbell hook session-start` | internal: caches session name, no alert |
| `PermissionRequest` | `*` | `hookbell hook respond` | 🔐 / ❓ / 📋 with buttons when replies are on. **Not async, `timeout: 3600`**: it waits for your answer |
| `PostToolUse` | `*` | `hookbell hook tool-done` | internal: tells a waiting `respond` hook that you answered in the terminal |
| `PostToolUseFailure` | `*` | `hookbell hook tool-done` | internal: the same, when the tool you approved then fails |

When replies are active, `respond` sends the permission, question and plan alerts on every enabled channel (a channel that is not set up for replies gets the normal plain alert; Slack gets interactive messages in bot mode with Slack replies set up), and the legacy `permission` hook and the `PreToolUse` `question`/`plan` hooks stay silent so nothing is sent twice. They stay silent only while `respond` has actually run within the last 7 days (it records that in the state file whenever it runs with replies active, even if it then exits early); until then the one-way alerts keep working, so nothing is lost if the hook is not installed. Elicitation questions (`Notification`) still use the legacy hook. After upgrading, re-run `hookbell install` (or update the plugin) so the new entries exist (the plugin needs version 0.2.0 or newer). For settings.json installs `hookbell doctor` checks the entries; for the plugin it only reports that the hooks are provided by the plugin, without inspecting them. Do not use both the plugin and `hookbell install` with replies on: two `respond` hooks would each post their own message, and dedupe does not apply to them. `doctor` flags this.

## Copilot hooks

For GitHub Copilot (see [GitHub Copilot](copilot.md)) hookbell wires these hooks, all as `hookbell hook --host copilot <kind>` with `timeoutSec: 10` and no `async` field (or the equivalent exec form with `--binary`). Copilot alerts are one-way: there is no `respond`, idle or plan hook, and nothing is ever printed to stdout.

| Event | Matcher | Kind |
|---|---|---|
| `Notification` | `permission_prompt` | 🔐 Permission |
| `Notification` | `elicitation_dialog` | ❓ Question |
| `PreToolUse` | `AskUserQuestion` | ❓ Question |
| `Stop` | none | ✅ Done |
| `UserPromptSubmit` | none | internal: `turn-start`, no alert |
| `SessionStart` | none | internal: `session-start`, no alert |
| `PostToolUse` | none | internal: `tool-done`, so a held alert is dropped when you answer in the terminal |
| `PostToolUseFailure` | none | internal: the same, when the tool fails |

The two `PostToolUse` rows have no matcher because Copilot compiles matchers as regular expressions, where `*` is invalid. Under `--host copilot` a stray `respond` hook is drained and does nothing, and an unknown `--host` value is logged and ignored (exit 0).

## How it works

- `hookbell hook <kind>` reads the hook JSON from stdin, applies the filters, then re-executes itself as a detached child to deliver. The hook returns in milliseconds, and delivery survives Claude Code's teardown (including `claude -p`).
- Per-request HTTP timeout is `http_timeout` (3s). The detached delivery retries transient failures (network errors, timeouts, HTTP 5xx and 429) up to `general.retries` times (default 2), waiting about 1s, then 3s, plus a little jitter, or the server's rate-limit hint (Slack `Retry-After`, Telegram `retry_after`), each wait capped at 10s. Slack and Telegram retry independently. Other errors (4xx, bad token, Slack `ok:false` other than rate limiting) are not retried. Each retry is a debug log line. Retries apply only to this detached alert delivery, not to `hookbell hook respond`, `hookbell test` or replies. There is no spool: if every attempt fails, the alert is lost and a line goes to the log. A retry after a timeout can produce a duplicate alert if the first request actually reached the server; this is accepted.
- Holding (`noise.hold_while_active_timeout`): the `tool-done` hook (`PostToolUse`/`PostToolUseFailure`) also records finished tool calls of a session while one of its alerts is held (always for `AskUserQuestion` and `ExitPlanMode`), the alert hooks record the newest alert and the last Done per session, and held alerts are tracked in the state file (`holding`). With holding off none of this is written.
- The hooks always exit 0 and, except `respond`, print nothing, so they cannot affect Claude Code. The exception: with replies on, `hookbell hook respond` runs synchronously in the hook process (no detached child), may block for up to `replies.timeout` waiting for a phone answer, and is the only code path that prints to stdout, and only a decision JSON for a phone answer. On any error it prints nothing and exits 0.
- Log file (JSON lines, rotated at 1 MiB): `os.UserCacheDir()/hookbell/hookbell.log`, i.e. `~/.cache/hookbell/` on Linux, `~/Library/Caches/hookbell/` on macOS, `%LocalAppData%\hookbell\` on Windows. Override with `general.log_file`. Set `HOOKBELL_DEBUG=1` for debug lines (for example the idle-detection fallback).
- State (turn start times, dedupe and rate-limit records, session names, sent-message references) is a small locked JSON file in `os.UserCacheDir()/hookbell/state/`. `doctor` prints the exact paths.
- State, the hand-off files passed to the detached delivery, and the log live only in your per-user cache directory, never in the shared temporary directory. Without a cache directory alerts are still sent (synchronously), but without dedupe, rate limiting or a log. These directories must be real directories (not symlinks) owned by you and are tightened to 0700; hand-off files must be regular files you own. The log is never written through a symlink, and rotation is skipped if the log or `hookbell.log.1` is a symlink.
- The full session ID is used internally only and never appears in an alert.
