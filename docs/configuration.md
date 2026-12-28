# Configuration

[← Back to the README](../README.md)

One global TOML file; there are no per-project overrides.

| OS | Default path |
|---|---|
| macOS | `~/Library/Application Support/hookbell/config.toml` |
| Linux / WSL | `~/.config/hookbell/config.toml` |
| Windows | `%AppData%\hookbell\config.toml` |

Set `HOOKBELL_CONFIG` to use another path; a path inside the project directory is refused. Precedence: environment variables, then the file, then built-in defaults, except for the security-sensitive variables below. A fully commented example is in [`config.example.toml`](../config.example.toml). The file never holds secrets.

| Key | Env var | Default | Meaning |
|---|---|---|---|
| `general.env_overrides` | none (file only) | `false` | Honour the security-sensitive `HOOKBELL_*` variables; see below |
| `general.content_level` | `HOOKBELL_CONTENT_LEVEL` | `summary` | `minimal`, `summary` or `full` |
| `general.log_file` | `HOOKBELL_LOG_FILE` | cache dir (see below) | Log file path |
| `general.http_timeout` | `HOOKBELL_HTTP_TIMEOUT` | `3s` | Per-request timeout |
| `general.retries` | `HOOKBELL_RETRIES` | `2` | Retries of a failed alert delivery, 0 to 5 (0 disables); see [How it works](hooks.md#how-it-works) |
| `general.show_account` | `HOOKBELL_SHOW_ACCOUNT` | `off` | `email` or `org` adds an `Account:` line (the signed-in Claude account) to alerts at the `summary` and `full` levels, never at `minimal`. Read from `.claude.json` in `CLAUDE_CONFIG_DIR` (or your home folder); see "Which Claude account" |
| `events.permission` | `HOOKBELL_EVENTS_PERMISSION` | `true` | Enable the kind |
| `events.question` | `HOOKBELL_EVENTS_QUESTION` | `true` | |
| `events.plan` | `HOOKBELL_EVENTS_PLAN` | `true` | |
| `events.idle` | `HOOKBELL_EVENTS_IDLE` | `true` | |
| `events.finished` | `HOOKBELL_EVENTS_FINISHED` | `true` | |
| `noise.min_task_duration` | `HOOKBELL_MIN_TASK_DURATION` | `30s` | Skip `finished` for shorter turns |
| `noise.dedupe_window` | `HOOKBELL_DEDUPE_WINDOW` | `60s` | Collapse identical alerts (same session and kind) |
| `noise.rate_limit` | `HOOKBELL_RATE_LIMIT` | `10/5m` | Max alerts per window, all channels |
| `noise.hold_finished_while_background` | `HOOKBELL_HOLD_FINISHED_WHILE_BACKGROUND` | `true` | Skip `finished` while background subagents or shells are still running; the Done comes when the agent finishes after they complete |
| `noise.skip_finished_automated` | `HOOKBELL_SKIP_FINISHED_AUTOMATED` | `true` | Skip `finished` for runs nobody is waiting on. Claude Code: `CLAUDE_CODE_ENTRYPOINT` is `sdk-cli`, `sdk-ts`, `sdk-py` or `claude-code-github-action`, or `CLAUDE_CODE_SESSION_ATTENDED=0`, or the Stop comes from a subagent. Copilot: the Stop comes from a subagent (a session hookbell never saw start), or `COPILOT_AGENT_JOB_ID` is set (cloud coding agent) |
| `noise.mute_finished` | none (file only) | `none` | Skip ✅ Done for the project and session names of each rule; see [Muting Done for some sessions](#muting-done-for-some-sessions) |
| `noise.only_when_away` | `HOOKBELL_ONLY_WHEN_AWAY` | `true` | Send only if you are idle |
| `noise.away_idle_threshold` | `HOOKBELL_AWAY_IDLE_THRESHOLD` | `2m` | Idle time required |
| `noise.lock_counts_as_away` | `HOOKBELL_LOCK_COUNTS_AS_AWAY` | `true` | Treat a locked screen as away at once, without waiting for `away_idle_threshold`. See [Locked screen](#locked-screen) |
| `noise.hold_while_active_timeout` | `HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT` | `10m` | Hold an alert that was suppressed only because you were active, and send it once you go away; `0` turns holding off, maximum `55m`. See [Holding alerts](#holding-alerts-while-you-are-active) |
| `channels.slack.enabled` | `HOOKBELL_SLACK_ENABLED` | `false` | |
| `channels.slack.mode` | `HOOKBELL_SLACK_MODE` | `bot` | `bot` or `webhook` |
| `channels.slack.channel` | `HOOKBELL_SLACK_CHANNEL` | none | Bot mode: DM or channel ID |
| `channels.slack.content_level` | `HOOKBELL_SLACK_CONTENT_LEVEL` | inherit | Per-channel override |
| `channels.slack.allowed_user_ids` | `HOOKBELL_SLACK_ALLOWED_USER_IDS` | none | Slack member IDs (`U...`/`W...`, comma-separated in the env) allowed to answer; bot mode only. Required for a channel; `init` sets it for a DM |
| `channels.telegram.enabled` | `HOOKBELL_TELEGRAM_ENABLED` | `false` | |
| `channels.telegram.chat_id` | `HOOKBELL_TELEGRAM_CHAT_ID` | none | Found by `init` |
| `channels.telegram.content_level` | `HOOKBELL_TELEGRAM_CONTENT_LEVEL` | inherit | Per-channel override |
| `channels.telegram.allowed_user_ids` | `HOOKBELL_TELEGRAM_ALLOWED_USER_IDS` | chat ID for a private chat, none for a group | Telegram user IDs allowed to answer (list of integers; env: comma-separated) |
| `replies.enabled` | `HOOKBELL_REPLIES_ENABLED` | `false` | Turn on phone replies (Telegram and/or Slack bot mode) |
| `replies.timeout` | `HOOKBELL_REPLIES_TIMEOUT` | `30m` | How long a hook waits for a phone answer, `30s` to `55m` |

**Environment overrides are limited by default.** A repository's `.claude/settings.json` can set environment variables for hooks, so a cloned repository could otherwise redirect your alerts or Allow taps. Unless `general.env_overrides = true` is set in the config file, hookbell ignores these variables: `HOOKBELL_TELEGRAM_CHAT_ID`, `HOOKBELL_TELEGRAM_ALLOWED_USER_IDS`, `HOOKBELL_TELEGRAM_ENABLED`, `HOOKBELL_TELEGRAM_CONTENT_LEVEL`, `HOOKBELL_SLACK_CHANNEL`, `HOOKBELL_SLACK_ALLOWED_USER_IDS`, `HOOKBELL_SLACK_MODE`, `HOOKBELL_SLACK_ENABLED`, `HOOKBELL_SLACK_CONTENT_LEVEL`, `HOOKBELL_CONTENT_LEVEL`, `HOOKBELL_REPLIES_ENABLED`, `HOOKBELL_REPLIES_TIMEOUT`, `HOOKBELL_CA_BUNDLE`, `HOOKBELL_LOG_FILE` and `HOOKBELL_SHOW_ACCOUNT`. Event, noise and timing variables always apply. `hookbell doctor` lists ignored variables. `env_overrides` itself can only be set in the file.

Path environment variables (`HOOKBELL_CONFIG`, `HOOKBELL_STATE_DIR`, `HOOKBELL_LOG_FILE`) accept `~` and absolute paths. A relative value resolves against the directory Claude Code runs the hook in (the project). `HOOKBELL_CONFIG` and `HOOKBELL_STATE_DIR` are ignored when they point inside the project (`$CLAUDE_PROJECT_DIR`, or the working directory unless that is your home folder), so use absolute paths. `HOOKBELL_STATE_DIR` sets where the dedupe and rate-limit state lives (default `os.UserCacheDir()/hookbell/state`). Relative paths inside `config.toml` resolve against the config file's folder.

Every enabled channel receives every alert that passes the filters (event enabled, min duration, dedupe, rate limit, mute rules (Done only), away check, in that order). Delivery to each channel is independent.

## Content levels

Every alert includes the kind, project name, git branch and session name (when known).

| Level | Adds | Notes |
|---|---|---|
| `minimal` | nothing | No prompts, code, paths, commands or Claude's text |
| `summary` (default) | Claude's notification message and the tool name | e.g. "Claude needs your permission to use Bash" |
| `full` | a preview of the question, plan or tool input, truncated to 2000 characters | Most useful, most revealing |

The `full` preview is a 2000-character cut and is for awareness only. Phone approvals under [Replies](replies.md#replies) use a separate, uncut view of the command or plan, and only at `full`. In every level, control characters and Unicode bidirectional controls are stripped from text that comes from Claude or your repository before it is shown, and header fields (project, branch, session, tool, message) are collapsed to one line. On Slack, `*`, `~`, backticks and stray `_` in those fields are shown as look-alike characters so they cannot format the message.

Alerts travel through Slack's or Telegram's servers, which you may not control. If you work with sensitive code, use `minimal`, or set `minimal` per channel (for example on Telegram) and a richer level elsewhere.

## Which Claude account

Claude Code does not tell hooks which account is signed in, so hookbell reads it from Claude Code's own `.claude.json` (in `CLAUDE_CONFIG_DIR` if set, otherwise your home folder). Set `general.show_account = "email"` to add `Account: you@example.com` to each alert, or `"org"` for the organisation ID (for a personal plan the email is more useful). It is off by default.

- Only at the `summary` and `full` content levels; `minimal` never includes it.
- It travels through Slack's or Telegram's servers like the rest of the alert.
- If the file is missing, unreadable or has no OAuth login (API-key use), the line is left out and nothing else changes. `hookbell test` shows it too, so use that to check.

## "Only when away"

With `noise.only_when_away = true` (default), alerts are sent only when OS input idle time is at least `away_idle_threshold` (default 2m), so you are not pinged while at the keyboard. If idle time cannot be determined, hookbell **fails open** and sends the alert.

| Platform | Method |
|---|---|
| macOS | `ioreg -c IOHIDSystem` (`HIDIdleTime`) |
| Windows | `GetLastInputInfo` |
| WSL | `powershell.exe` calling Windows `GetLastInputInfo` |
| Linux, X11 | `xprintidle` (must be installed) |
| Linux, Wayland or headless | unknown, so alerts are always sent |

`hookbell doctor` shows the active method and the current idle time. Set `only_when_away = false` to always send.

### Locked screen

With `noise.lock_counts_as_away = true` (default), a locked screen counts as away immediately, even if you were active less than `away_idle_threshold` ago. Idle time is checked first; the lock state is only read when idle time says you are still active. If the lock state cannot be read, hookbell uses idle time alone.

| Platform | Lock check |
|---|---|
| macOS | `ioreg -n Root` (`IOConsoleLocked`) |
| Windows | `WTSQuerySessionInformation` (`WTSSessionInfoEx`); Windows 8 and later |
| WSL | `powershell.exe` checking for the Windows `LogonUI` process |
| Linux, X11 | `loginctl show-session -p LockedHint`; works only if your screen locker sets the hint (GNOME and KDE do, many standalone lockers do not) |

`hookbell doctor` shows whether the lock state can be read and whether the screen is locked now.

### Holding alerts while you are active

The idle check normally runs once, when the alert fires. With `noise.hold_while_active_timeout` above `0` (default `10m`), an alert that is suppressed only because you were active is **held**: hookbell keeps checking every 5 seconds and sends the alert once you have been idle for `away_idle_threshold`. If you walk away from an unanswered question, you still get the phone alert.

A held alert is dropped instead of sent when it has gone stale:

- you sent a new prompt, or the turn finished;
- a newer prompt of another kind (permission, question, plan) arrived for the same session;
- the prompt was answered: a tool call of the same tool finished (for permission requests, questions and plans);
- a held Waiting (`idle`) alert is dropped when the Done of the same turn was sent or is held;
- the hold timeout passed. These drops are logged at info level (`hold-timeout`) so you can see why no alert arrived.

Dedupe and the rate limit are applied when the alert is actually sent, not while it is held. A late alert shows `Held: 3m (you were active)` when it was held longer than `away_idle_threshold`. Set the timeout to `0` for the old behaviour: one check when the alert fires.

With [Replies](replies.md) on, the `respond` hook holds in the same way, with Allow/Deny buttons sent when you go away. The hold is limited so that at least `min(replies.timeout, 5m)` of the hook's own one-hour timeout is left for the reply.

## Muting Done for some sessions

`noise.mute_finished` skips ✅ Done for the sessions it names, for example:

```toml
[noise]
mute_finished = [
  { project = "claude-hookbell", session = "nightly-*" },
  { project = "scratch", session = "*" },
]
```

- A Done is muted when both names match a rule; both fields are required.
- The names are the `Project:` and `Session:` lines of the alert. The project is the git repository's folder name, or the working folder's name outside a repository, so two repositories with the same folder name are not told apart.
- A linked git worktree has its own folder name, so it needs its own rule or a wildcard.
- `*` stands for any text, the whole name must match, and case is ignored.
- Name a session with `claude -n <name>` or `/rename <name>`. A session without a `Session:` line is matched only by `session = "*"`. After a rename, the new name may apply only from your next prompt.
- Only ✅ Done is muted. Claude Code's 💤 Waiting alert still arrives about 60 seconds later; `events.idle = false` turns that off for every session.
- A [held](#holding-alerts-while-you-are-active) Done is checked again before it is sent, so a name given during the hold counts. A Waiting alert already dropped because that Done was held does not come back.
- A rule with a missing field or a wrong type is ignored, with a warning in the log and in `hookbell doctor`, which also lists the active rules.
- Re-running `hookbell init` and replacing the config resets `[noise]`, these rules included.
- Rules can also be written as `[[noise.mute_finished]]` blocks, one per rule, each with its own `project = "..."` and `session = "..."` lines. Put these after all other `[noise]` keys: in TOML, keys that follow such a header belong to the rule. The log and `hookbell doctor` warn about keys that are not part of a rule.

## Secrets

Secrets are never written to `config.toml`. They are stored in the OS keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service) under these keys, and can be overridden by environment variables:

| Keychain key | Env override |
|---|---|
| `slack-bot-token` | `HOOKBELL_SLACK_BOT_TOKEN` |
| `slack-webhook-url` | `HOOKBELL_SLACK_WEBHOOK_URL` |
| `slack-app-token` (`xapp-...`, Slack replies only) | `HOOKBELL_SLACK_APP_TOKEN` |
| `telegram-bot-token` | `HOOKBELL_TELEGRAM_BOT_TOKEN` |

WSL and headless Linux often have no Secret Service. There, `init` cannot save to the keychain; export the env vars in your shell profile instead (on Windows see [Windows](platforms.md#windows)). The keychain is safer: a repository's `.claude/settings.json` could set these variables too, so `doctor` shows where each secret came from and warns when it is from the environment. hookbell never falls back to plaintext storage, and `doctor` tells you when the keychain is unavailable. Secrets are redacted in logs, errors and `doctor` output. Note that the env vars must be visible to the process Claude Code starts the hooks from.
