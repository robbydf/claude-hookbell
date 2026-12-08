# hookbell

Phone alerts for [Claude Code](https://code.claude.com) via Slack and/or Telegram.

hookbell is a small, static Go binary that plugs into Claude Code's hooks and pushes a short message to your phone when Claude needs a permission decision, asks a question, presents a plan, sits idle, or finishes a turn. It is meant for setups where Claude Code remote control and mobile access are unavailable, for example if your organisation disables them. Alerts are one-way by default: the alert hooks run asynchronously, never block or deny anything, and always exit 0, so hookbell cannot slow down or break a session. Optionally, [Replies](#replies) (Telegram, or Slack bot mode) lets you answer permission prompts, questions and plans from your phone.

Example alert (Slack or Telegram):

```
🔐 Permission
Project: claude-hookbell
Branch: main
Session: refactor-config
Claude needs your permission to use Bash
```

Every alert kind has a fixed prefix so you can scan a lock screen:

| Prefix | Kind | Meaning |
|---|---|---|
| 🔐 Permission | `permission` | Claude needs approval for a tool |
| ❓ Question | `question` | Claude asks you a question (`AskUserQuestion` or an MCP elicitation) |
| 📋 Plan | `plan` | A plan is waiting for approval (`ExitPlanMode`) |
| 💤 Waiting | `idle` | Claude is waiting for your next prompt |
| ✅ Done | `finished` | The turn completed |

## Install the binary

Pick one:

- On Windows, install with [Scoop](#windows): `scoop bucket add robbydf_scoop-extras https://github.com/robbydf/scoop-extras` then `scoop install robbydf_scoop-extras/claude-hookbell`.
- Download the archive for your platform from [GitHub Releases](https://github.com/robbydf/claude-hookbell/releases) (darwin, windows, linux; amd64 and arm64; `.tar.gz`, `.zip` on Windows), verify it against `checksums.txt`, and extract `hookbell`.
- With Go 1.26 or newer:
  ```sh
  go install github.com/robbydf/claude-hookbell/cmd/hookbell@latest
  ```
  The binary is named `hookbell` and lands in `$(go env GOPATH)/bin` (or `GOBIN`).

`hookbell` must be on your `PATH`, because the default hooks call it by name (check with `hookbell version`), or pass `--binary` to `hookbell install`. On Windows see [Windows](#windows).

### Unsigned binaries

Release binaries are not code-signed yet. Signing is deferred until a team rollout. Until then:

- **macOS:** remove the quarantine flag: `xattr -d com.apple.quarantine /path/to/hookbell`
- **Windows:** in the SmartScreen dialog choose "More info", then "Run anyway". Or right-click the file, Properties, tick "Unblock". Or in PowerShell: `Unblock-File .\hookbell.exe`
- Building from source with `go install` avoids both.

## Quick start

```sh
hookbell init      # wizard: channels, secrets, content level, noise defaults; writes config.toml
hookbell test      # sends a test alert to each enabled channel
# choose ONE Claude Code integration path (see below):
hookbell install   #   (a) merge hooks into ~/.claude/settings.json
#                  #   (b) or install the plugin from inside Claude Code
hookbell doctor    # checks config, secrets, connectivity, idle detection and installed hooks
```

`hookbell test --channel slack|telegram` sends to one channel only. Test alerts bypass all filters.

## Slack setup

Bot mode (recommended; the only Slack mode that supports [replies](#slack-replies)):

1. Go to <https://api.slack.com/apps>, choose "Create New App", then "From an app manifest", pick your workspace and paste:

   ```yaml
   display_information:
     name: hookbell
   features:
     bot_user:
       display_name: hookbell
       always_online: false
   oauth_config:
     scopes:
       bot:
         - chat:write
         - im:write
   settings:
     org_deploy_enabled: false
     socket_mode_enabled: false   # set true, and add interactivity, for replies (see Slack replies)
     token_rotation_enabled: false
   ```

   There are no event subscriptions. For phone replies use the manifest under [Slack replies](#slack-replies) instead.
2. Install the app to your workspace and copy the Bot User OAuth Token (`xoxb-...`). Your workspace may require admin approval for the app.
3. Run `hookbell init`, choose Slack, paste the token. Then choose where alerts go:
   - **DM to yourself:** enter your Slack member ID (Profile, then "...", then "Copy member ID"). `init` opens the DM through `conversations.open`, which is why `im:write` is needed, and stores the resulting DM ID.
   - **A channel:** enter the channel ID (`C...`) and invite the bot to that channel first (`/invite @hookbell`).

Webhook mode (alternative): create an app with "Incoming Webhooks" enabled, add a webhook to a channel, and give `init` the URL. This is send-only and does not need a bot token or scopes. The `channel` setting is ignored.

## Telegram setup

1. In Telegram, message [@BotFather](https://t.me/BotFather), send `/newbot`, follow the prompts and copy the token.
2. Run `hookbell init`, choose Telegram, paste the token.
3. When asked, open your new bot in Telegram and send `/start`. `init` polls the Bot API, discovers your `chat_id`, and asks you to confirm it.

Check that your organisation's policy allows Telegram on a work machine before using it.

## Claude Code integration

Use exactly one of the two paths.

**Do not enable both. Every alert would be sent twice.** `hookbell doctor` detects this and warns.

### (a) Plugin

In Claude Code:

```
/plugin marketplace add robbydf/claude-plugins
/plugin install hookbell@robbydf-plugins
```

The plugin only wires the hooks. The `hookbell` binary still has to be on `PATH` and configured (`hookbell init`).

### (b) `hookbell install`

```sh
hookbell install [--dry-run] [--binary PATH] [--settings PATH]
hookbell uninstall [--dry-run] [--settings PATH]
```

- Merges hook entries into `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`), preserving every other key and hook.
- Writes a timestamped backup (`settings.json.hookbell-backup-<time>`) before changing anything.
- Idempotent: running it again changes nothing.
- `--dry-run` shows what would change. `--binary` sets the executable used in the hooks (default `hookbell`, which is looked up on `PATH`). The path is made absolute and must exist (on Windows `.exe` is added if you leave it off), and the hooks then use Claude Code's exec form (`"command": "<path>", "args": ["hook", "<kind>"]`), which involves no shell, so spaces, backslashes and UNC paths work in Git Bash, PowerShell and cmd. The binary must be named `hookbell` (or `hookbell.exe`), so rename it or copy it to a file with that name (a symlink works on Linux and macOS; on Windows creating one needs Developer Mode or admin rights). `--settings` targets another settings file. `--settings` and `--binary` accept `~` and relative paths on every shell.
- `uninstall` removes only hookbell's own entries (either the exec form above or a command that is exactly `<path>/hookbell hook <kind>`; compound or hand-written commands are left untouched). Re-running `install` with or without `--binary` replaces the old form instead of adding to it.

### Hooks wired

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

## Configuration

One global TOML file; there are no per-project overrides.

| OS | Default path |
|---|---|
| macOS | `~/Library/Application Support/hookbell/config.toml` |
| Linux / WSL | `~/.config/hookbell/config.toml` |
| Windows | `%AppData%\hookbell\config.toml` |

Set `HOOKBELL_CONFIG` to use another path; a path inside the project directory is refused. Precedence: environment variables, then the file, then built-in defaults, except for the security-sensitive variables below. A fully commented example is in [`config.example.toml`](config.example.toml). The file never holds secrets.

| Key | Env var | Default | Meaning |
|---|---|---|---|
| `general.env_overrides` | none (file only) | `false` | Honour the security-sensitive `HOOKBELL_*` variables; see below |
| `general.content_level` | `HOOKBELL_CONTENT_LEVEL` | `summary` | `minimal`, `summary` or `full` |
| `general.log_file` | `HOOKBELL_LOG_FILE` | cache dir (see below) | Log file path |
| `general.http_timeout` | `HOOKBELL_HTTP_TIMEOUT` | `3s` | Per-request timeout |
| `general.retries` | `HOOKBELL_RETRIES` | `2` | Retries of a failed alert delivery, 0 to 5 (0 disables); see "How it works" |
| `general.show_account` | `HOOKBELL_SHOW_ACCOUNT` | `off` | `email` or `org` adds an `Account:` line (the signed-in Claude account) to alerts at the `summary` and `full` levels, never at `minimal`. Read from `.claude.json` in `CLAUDE_CONFIG_DIR` (or your home folder); see "Which Claude account" |
| `events.permission` | `HOOKBELL_EVENTS_PERMISSION` | `true` | Enable the kind |
| `events.question` | `HOOKBELL_EVENTS_QUESTION` | `true` | |
| `events.plan` | `HOOKBELL_EVENTS_PLAN` | `true` | |
| `events.idle` | `HOOKBELL_EVENTS_IDLE` | `true` | |
| `events.finished` | `HOOKBELL_EVENTS_FINISHED` | `true` | |
| `noise.min_task_duration` | `HOOKBELL_MIN_TASK_DURATION` | `30s` | Skip `finished` for shorter turns |
| `noise.dedupe_window` | `HOOKBELL_DEDUPE_WINDOW` | `60s` | Collapse identical alerts (same session and kind) |
| `noise.rate_limit` | `HOOKBELL_RATE_LIMIT` | `10/5m` | Max alerts per window, all channels |
| `noise.only_when_away` | `HOOKBELL_ONLY_WHEN_AWAY` | `true` | Send only if you are idle |
| `noise.away_idle_threshold` | `HOOKBELL_AWAY_IDLE_THRESHOLD` | `2m` | Idle time required |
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

Every enabled channel receives every alert that passes the filters (event enabled, min duration, dedupe, rate limit, away check, in that order). Delivery to each channel is independent.

### Content levels

Every alert includes the kind, project name, git branch and session name (when known).

| Level | Adds | Notes |
|---|---|---|
| `minimal` | nothing | No prompts, code, paths, commands or Claude's text |
| `summary` (default) | Claude's notification message and the tool name | e.g. "Claude needs your permission to use Bash" |
| `full` | a preview of the question, plan or tool input, truncated to 300 characters | Most useful, most revealing |

The `full` preview is a compact, 300-character cut and is for awareness only. Phone approvals under [Replies](#replies) use a separate, uncut view of the command or plan, and only at `full`. In every level, control characters and Unicode bidirectional controls are stripped from text that comes from Claude or your repository before it is shown, and header fields (project, branch, session, tool, message) are collapsed to one line. On Slack, `*`, `~`, backticks and stray `_` in those fields are shown as look-alike characters so they cannot format the message.

Alerts travel through Slack's or Telegram's servers, which you may not control. If you work with sensitive code, use `minimal`, or set `minimal` per channel (for example on Telegram) and a richer level elsewhere.

### Which Claude account

Claude Code does not tell hooks which account is signed in, so hookbell reads it from Claude Code's own `.claude.json` (in `CLAUDE_CONFIG_DIR` if set, otherwise your home folder). Set `general.show_account = "email"` to add `Account: you@example.com` to each alert, or `"org"` for the organisation ID (for a personal plan the email is more useful). It is off by default.

- Only at the `summary` and `full` content levels; `minimal` never includes it.
- It travels through Slack's or Telegram's servers like the rest of the alert.
- If the file is missing, unreadable or has no OAuth login (API-key use), the line is left out and nothing else changes. `hookbell test` shows it too, so use that to check.

## Replies

This section describes Telegram; Slack works the same way, see [Slack replies](#slack-replies) for what differs.

With `replies.enabled = true`, Telegram alerts for permission prompts, questions and plans carry buttons, and a tap answers Claude Code directly. It uses Claude Code's `PermissionRequest` hook.

```toml
[replies]
enabled = true
timeout = "30m"

[channels.telegram]
content_level = "full"      # required to approve from the phone; see below
```

Then re-run `hookbell install` (or update the plugin) and `hookbell doctor`.

What you can do from the phone:

| Kind | Buttons | Result |
|---|---|---|
| 🔐 Permission | ✅ Allow, ❌ Deny (Allow only at `full`, see below) | Allow runs the tool. Deny blocks it and Claude is told "Denied from phone via hookbell." |
| ❓ Question (`AskUserQuestion`) | one button per option | Claude receives that option as the answer. Only for exactly one single-select question and a content level of `summary` or `full`; the message also lists every option in full. If the question text would have to be cut, or option labels cut to fit a button become indistinguishable, there are no buttons and the alert says "Answer in the terminal" |
| 📋 Plan (`ExitPlanMode`) | ✅ Approve (only at `full`), ✏️ Keep planning | Approve leaves plan mode (to `default` mode, for this session). Keep planning stays in plan mode and tells Claude to ask what to change |

**Only `full` can approve from the phone.** Approving means you have seen what you approve, so Allow and Approve appear only when the content level for Telegram is `full` and the whole thing fits one message without cutting:

- Everything you approve is shown. Bash shows the `command` itself, Claude's own `description` (labelled "Claude's description:", collapsed to one line and capped at 200 characters, never presented as the command), `Timeout: Ns` when a timeout is set, "Runs in background", and, in bold above the command, "⚠️ Runs OUTSIDE the sandbox" when `dangerouslyDisableSandbox` is set. A plan shows the full plan text and, when the plan asks for permissions (`allowedPrompts`), an "Also grants:" list with one `<tool>: <prompt>` line each. Any other tool shows its full pretty-printed `tool_input`, and so does a Bash or plan request with any field hookbell does not know, so nothing that gets approved can stay hidden.
- Content longer than about 3000 characters (or that does not fit Telegram's limit of 4096 UTF-16 code units once escaped; an emoji counts as two) is never cut. The message then says "Too long to review here — approve in the terminal" and offers only ❌ Deny / ✏️ Keep planning.
- The review must not be able to mislead. If the command, plan, Claude's description or any "Also grants" line contains hidden or look-alike characters, the message says "Contains hidden or unusual characters — approve in the terminal" and offers only ❌ Deny / ✏️ Keep planning. That covers control and bidi characters, zero-width and other invisible format characters, variation selectors, blank-rendering letters, non-ASCII spaces, line and paragraph separators, and words that mix Latin with Cyrillic, Greek, Armenian or Cherokee letters. Ordinary emoji and accented text are fine. In the same way, a line longer than 200 characters or a run of 16 or more spaces or tabs gives "Contains very long or padded lines — approve in the terminal".
- A plan with a `planFilePath` shows it as "Plan file: …".
- At `minimal` and `summary` the command or plan is not shown, so the message offers only ❌ Deny / ✏️ Keep planning with the line `Set content_level = "full" for Telegram to approve from your phone`. `summary` is not "informed": it names the tool but not what it will do. `hookbell doctor` warns about any level below `full`.

How the race with the terminal works:

- The terminal dialog stays fully live. The `respond` hook runs at the same time, and whichever answer comes first wins.
- Answer in the terminal: pressing No or Esc terminates the hook, which edits the Telegram message to "↩️ Answered in terminal" and removes the buttons. Pressing Yes lets the tool run; the `PostToolUse` hook (`tool-done`), or `PostToolUseFailure` if the tool fails, then tells the waiting hook, which does the same cleanup. As a fallback, the `finished` and `turn-start` hooks resolve every open request of their session, so a stale request never outlives the turn.
- Answer on the phone: the message is edited ("✅ Allowed from phone 14:02"), the buttons disappear and the dialog in the terminal is dismissed.
- Nobody answers within `replies.timeout`: the message is edited ("⌛ Timed out — answer in terminal") and hookbell makes no decision, so the terminal dialog keeps waiting. **hookbell never allows anything on a timeout.**
- Nothing is printed on any error (Telegram down, bad config, rate limit, you are at the keyboard with `only_when_away`), so the terminal dialog is simply the only way to answer.
- Several sessions can wait at once. Whichever waiting hook currently holds a lock file in the state directory long-polls Telegram for all of them and hands over when it finishes; the poll offset is kept in the state file (together with the ID of the bot it belongs to, so switching bots starts afresh) so no tap is lost or replayed.
- `noise.only_when_away` and the rate limit apply as for alerts; the dedupe window and minimum task duration do not, because a request blocks Claude.

Security:

- Only the Telegram users in `channels.telegram.allowed_user_ids` can answer, and only from the configured chat. For a private chat the default is the chat ID itself (your own user ID). **For a group chat (negative `chat_id`) replies are off until you list the allowed user IDs.** `doctor` warns about this. `channels.telegram.chat_id` must be the numeric chat ID (not `@name`): with anything else replies are off, the one-way alerts keep working, and `doctor` warns.
- Every request has a random ID, can be answered once (a second tap says "Already answered"), expires after `replies.timeout` and is refused once the terminal has answered ("Expired").
- Each request stores the allowed user IDs and chat of the configuration that created it, and a tap is accepted only if it satisfies both that and the configuration of the process that happens to be polling Telegram (per-project environments can differ). An answer in the state file from a user the request did not allow is ignored.
- Each accepted answer writes an audit line `reply` to the log with the request ID, kind, tool name, choice, Telegram user ID, the first 8 characters of the session ID, the first 12 hex characters of the input hash and the Telegram message ID, never any content. The decision that is printed back to Claude Code is logged as `decision emitted` with the request ID and choice. The log therefore contains tool names.
- Replies keep their state in a directory that must be a real directory (not a symlink) owned by you; on Linux and macOS it is tightened to mode 0700 and the lock file is never followed through a symlink. If the per-user cache directory cannot be determined, or the directory belongs to someone else, replies are inactive (logged, and `doctor` says so) instead of falling back to a shared temporary directory. On Windows the symlink checks apply too (the directory and the lock files must not be symlinks or junctions), but the ownership and permission checks are unix-only; there the per-user profile directory's ACLs apply.
- `HOOKBELL_TELEGRAM_API_URL` and `HOOKBELL_SLACK_API_URL` are test overrides that a repository's `.claude/settings.json` could set to capture your bot token. They are honoured only for loopback hosts (`127.0.0.0/8`, `::1`, `localhost`); anything else is ignored, logged and reported by `doctor`. For the same reason the chat, channel, allowed-user, content-level and replies variables are ignored unless `general.env_overrides = true` (see [Configuration](#configuration)).
- HTTP redirects are never followed, so the bot token (in Telegram's URL path) or the webhook URL cannot be re-sent elsewhere. The Slack webhook URL must be `https://hooks.slack.com/...`. A CA bundle (`ca_bundle`, `HOOKBELL_CA_BUNDLE` or `NODE_EXTRA_CA_CERTS`) inside the project directory is ignored, and `doctor` says so.
- The bot token can read what the bot sends. Anyone who can message your bot cannot answer unless their user ID is allowed, but treat the Telegram account that owns the chat as having approval power over your sessions.
- This is effectively remote control. If your organisation has disabled remote control, get IT/security approval before turning replies on.

### Slack replies

Slack replies work in bot mode through [Socket Mode](https://api.slack.com/apis/socket-mode): hookbell opens an outbound WebSocket to Slack, so no public URL is needed. Everything in [Replies](#replies) applies (buttons for permission, question and plan alerts; whichever of terminal and phone answers first wins; nothing is allowed on a timeout) except where noted here.

1. Use this manifest (it adds interactivity and Socket Mode; no new bot scopes):

   ```yaml
   display_information:
     name: hookbell
   features:
     bot_user:
       display_name: hookbell
       always_online: false
   oauth_config:
     scopes:
       bot:
         - chat:write
         - im:write
   settings:
     interactivity:
       is_enabled: true
     org_deploy_enabled: false
     socket_mode_enabled: true
     token_rotation_enabled: false
   ```

   For an existing app, enable "Interactivity & Shortcuts" and "Socket Mode" in its settings and reinstall the app (your workspace admin may have to approve it again).
2. Create an app-level token: "Basic Information", "App-Level Tokens", "Generate Token and Scopes", scope `connections:write`. Copy the `xapp-...` token.
3. `hookbell init`, choose Slack bot mode and answer yes to "Enable phone replies via Slack?". It asks for the `xapp-` token, stores it in the keychain (`slack-app-token`, or set `HOOKBELL_SLACK_APP_TOKEN`) and stores who may answer: for a DM, your member ID; for a channel, the member IDs you list. Or set `replies.enabled = true`, `channels.slack.allowed_user_ids` and `channels.slack.content_level = "full"` by hand.
4. Re-run `hookbell install` if needed, then `hookbell doctor`. Its Slack replies section checks the token (it only opens a connection URL and does not connect), the allowed users and the content level, and reminds you that Interactivity and Socket Mode must be on.

What differs from Telegram:

- Allow and Approve appear only at content level `full` and only when the whole command or plan fits. The command, plan or JSON is shown in a preformatted block exactly as it is (nothing in it is interpreted as Slack markup); other text has `&`, `<` and `>` escaped. Otherwise the message offers Deny / Keep planning only, with the same explanation as on Telegram.
- After a tap the message is edited to show the result and the buttons are removed. A refused tap (expired, already answered, not allowed) gets a short message visible only to the person who tapped, with no content.
- With both Telegram and Slack set up, every request goes to both. The first answer wins, and the other message is edited to "Answered on Slack" or "Answered on Telegram" and loses its buttons. Terminal answers, timeouts and finished turns update both.
- Security: a tap counts only if the user is in `channels.slack.allowed_user_ids` of both the request's configuration and the process that receives the tap, comes from the configured channel, and is on the exact message hookbell posted for that request. Anyone else is refused. The audit log line records the Slack user ID, never content. The app-level token and the temporary socket URL are redacted from logs and errors. In a channel, only the listed users can answer; other members see the buttons but are refused. Replies are inactive (and `doctor` shows a failure) for a channel without an explicit list.
- The waiting hook holds a separate lock, `slack-poller.lock`, so one process keeps the socket open for all waiting sessions.

## Secrets

Secrets are never written to `config.toml`. They are stored in the OS keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service) under these keys, and can be overridden by environment variables:

| Keychain key | Env override |
|---|---|
| `slack-bot-token` | `HOOKBELL_SLACK_BOT_TOKEN` |
| `slack-webhook-url` | `HOOKBELL_SLACK_WEBHOOK_URL` |
| `slack-app-token` (`xapp-...`, Slack replies only) | `HOOKBELL_SLACK_APP_TOKEN` |
| `telegram-bot-token` | `HOOKBELL_TELEGRAM_BOT_TOKEN` |

WSL and headless Linux often have no Secret Service. There, `init` cannot save to the keychain; export the env vars in your shell profile instead (on Windows see [Windows](#windows)). The keychain is safer: a repository's `.claude/settings.json` could set these variables too, so `doctor` shows where each secret came from and warns when it is from the environment. hookbell never falls back to plaintext storage, and `doctor` tells you when the keychain is unavailable. Secrets are redacted in logs, errors and `doctor` output. Note that the env vars must be visible to the process Claude Code starts the hooks from.

## Windows

Windows is a first-class platform; everything below is PowerShell.

- **Install with Scoop (easiest).** The binary is available from the [robbydf/scoop-extras](https://github.com/robbydf/scoop-extras) bucket, which puts `hookbell` on your `PATH` and updates with `scoop update`:
  ```powershell
  scoop bucket add robbydf_scoop-extras https://github.com/robbydf/scoop-extras
  scoop install robbydf_scoop-extras/claude-hookbell
  ```
  With Scoop you can skip the manual copy and `PATH` steps below.
- **Where to put it.** Copy `hookbell.exe` to `%LOCALAPPDATA%\Programs\hookbell` and unblock it:
  ```powershell
  $dir = "$env:LOCALAPPDATA\Programs\hookbell"
  New-Item -ItemType Directory -Force $dir | Out-Null
  Copy-Item .\hookbell.exe "$dir\hookbell.exe"
  Unblock-File "$dir\hookbell.exe"
  ```
  **Option A — add the folder to your user `PATH`** (recommended; needed for the plugin route):
  ```powershell
  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ";$dir", 'User')
  ```
  Avoid `setx PATH "%PATH%;..."`: it copies the machine PATH into your user PATH and truncates at 1024 characters. Open a new terminal afterwards. After that, `hookbell init`, `hookbell test`, `hookbell doctor` work by name.
  **Option B — no `PATH`:** call it by full path everywhere (`install`, `init`, `test`, `doctor`):
  ```powershell
  $hb = "$env:LOCALAPPDATA\Programs\hookbell\hookbell.exe"
  & $hb install --binary $hb
  & $hb init; & $hb test; & $hb doctor
  ```
  If you accept `init`'s offer to install the hooks, it keeps the binary already used by your hooks; otherwise it uses the bare `hookbell` when it is on `PATH`, or the path of the running executable when it is not (the file must be named `hookbell.exe`). The plugin route needs `hookbell` on `PATH`; without `PATH` use `install --binary`.
- **Environment variables** (needed only when the Credential Manager is unavailable, or for `HOOKBELL_CONFIG`, `HOOKBELL_DEBUG`). For the current session: `$env:HOOKBELL_TELEGRAM_BOT_TOKEN = '...'`. Persistent: `[Environment]::SetEnvironmentVariable('HOOKBELL_TELEGRAM_BOT_TOKEN', '...', 'User')`. After changing user environment variables, close and reopen your terminal (and fully quit and restart VS Code or your IDE if Claude Code runs inside it) so Claude Code inherits them; it passes its own environment to hooks, and a Git Bash profile export is not seen.
- **Locations.** Config `%AppData%\hookbell\config.toml`, log `%LocalAppData%\hookbell\hookbell.log`. Secrets go to the Windows Credential Manager. Idle detection uses `GetLastInputInfo`.
- **Paths in `config.toml`** use single quotes (`'C:\Users\you\hookbell.log'`) or forward slashes: in a double-quoted TOML string `\U` is an escape and the file fails to load.

## Restricted environments

- **Proxies:** `HTTPS_PROXY` and `NO_PROXY` are honoured.
- **Managed settings can block hooks.** `allowManagedHooksOnly` in managed settings stops user hooks and non-force-enabled plugin hooks from running, and `disableAllHooks` disables hooks entirely. If alerts never arrive, run `hookbell doctor`: it reads user and managed settings and explains which of these applies.
- Telegram may not be permitted by policy on work machines. Check first.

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

## How it works

- `hookbell hook <kind>` reads the hook JSON from stdin, applies the filters, then re-executes itself as a detached child to deliver. The hook returns in milliseconds, and delivery survives Claude Code's teardown (including `claude -p`).
- Per-request HTTP timeout is `http_timeout` (3s). The detached delivery retries transient failures (network errors, timeouts, HTTP 5xx and 429) up to `general.retries` times (default 2), waiting about 1s, then 3s, plus a little jitter, or the server's rate-limit hint (Slack `Retry-After`, Telegram `retry_after`), each wait capped at 10s. Slack and Telegram retry independently. Other errors (4xx, bad token, Slack `ok:false` other than rate limiting) are not retried. Each retry is a debug log line. Retries apply only to this detached alert delivery, not to `hookbell hook respond`, `hookbell test` or replies. There is no spool: if every attempt fails, the alert is lost and a line goes to the log. A retry after a timeout can produce a duplicate alert if the first request actually reached the server; this is accepted.
- The hooks always exit 0 and, except `respond`, print nothing, so they cannot affect Claude Code. The exception: with replies on, `hookbell hook respond` runs synchronously in the hook process (no detached child), may block for up to `replies.timeout` waiting for a phone answer, and is the only code path that prints to stdout, and only a decision JSON for a phone answer. On any error it prints nothing and exits 0.
- Log file (JSON lines, rotated at 1 MiB): `os.UserCacheDir()/hookbell/hookbell.log`, i.e. `~/.cache/hookbell/` on Linux, `~/Library/Caches/hookbell/` on macOS, `%LocalAppData%\hookbell\` on Windows. Override with `general.log_file`. Set `HOOKBELL_DEBUG=1` for debug lines (for example the idle-detection fallback).
- State (turn start times, dedupe and rate-limit records, session names, sent-message references) is a small locked JSON file in `os.UserCacheDir()/hookbell/state/`. `doctor` prints the exact paths.
- State, the hand-off files passed to the detached delivery, and the log live only in your per-user cache directory, never in the shared temporary directory. Without a cache directory alerts are still sent (synchronously), but without dedupe, rate limiting or a log. These directories must be real directories (not symlinks) owned by you and are tightened to 0700; hand-off files must be regular files you own. The log is never written through a symlink, and rotation is skipped if the log or `hookbell.log.1` is a symlink.
- The full session ID is used internally only and never appears in an alert.

## Known limitations

- **Session name.** It is shown only when you set one with `/rename` or `--name`; otherwise the field is omitted. The name comes from `session_title` in the `UserPromptSubmit` and `SessionStart` hook input (documented), with a fallback that reads the transcript's `custom-title` record. That record is undocumented and may change. Auto-generated titles are not exposed to hooks. The session ID is never shown as a substitute.
- **Permission alerts are delayed.** They use the `Notification` event with `permission_prompt`, which Claude Code fires only after the prompt has waited about 6 seconds. `idle_prompt` fires about 60 seconds after Claude finishes.
- **`claude -p` (non-interactive).** Hooks run, but Claude Code tears them down at exit. hookbell detaches its delivery to cope; very short runs may still be missed.
- **Bounded retries, no spool.** Transient delivery failures are retried a couple of times (`general.retries`), but nothing is queued: if all attempts fail, or the 20s delivery deadline passes, the alert is lost and logged. A retry can duplicate an alert whose first attempt timed out after the server received it.
- **Slack replies need bot mode and Socket Mode.** Slack webhook mode is send-only. If the socket cannot connect (wrong or revoked app-level token, Socket Mode or Interactivity off, no network), the buttons stay on the message until the timeout and the terminal dialog is the only way to answer; `doctor` checks the token. Slack spreads interactions over all open connections of an app, so run hookbell for one app on one machine only: with two machines, taps can arrive at the machine whose request it is not and are then refused.
- **Slack content size.** Allow/Approve needs the whole command or plan in one message: more than 3000 characters (or Slack's block limits) means Deny only. Slack may collapse long messages behind "Show more"; the content is still all there. Slack's documented limits for `rich_text` blocks could not be verified when this was written, so hookbell keeps preformatted content to 3000 characters.
- **Windows and the terminal answer.** On Windows only `os.Interrupt` can be caught, so a `respond` hook that Claude Code terminates (you pressed No or Esc) cannot clean up. Its Telegram message may keep its buttons until the next hook or the request times out; a late tap answers "Expired" and does nothing. A Yes in the terminal is still detected by the `PostToolUse` and `PostToolUseFailure` hooks.
- **Questions.** Multi-select questions and messages with several questions cannot be answered from the phone (the alert says so); neither can the free-text "Other" answer. Answer those in the terminal.
- **Plans.** Approving from the phone always switches to `default` permission mode for the session, whatever mode you would pick in the terminal. Plan text is shown only at content level `full`, in full up to the 3000-character review limit; a longer plan offers only Deny / Keep planning and must be approved in the terminal. The 300-character cut applies only to the one-way alert previews.
- **Terminal answer detection.** For ordinary tools the `PostToolUse` and `PostToolUseFailure` hooks match the waiting request by session, tool name and a hash of the tool input. If Claude Code ever changes the input between the two hooks, the buttons stay until the timeout (a late tap is still harmless: the dialog is gone, and the decision is ignored).
- **Wiring.** Replies need the new `PermissionRequest`, `PostToolUse` and `PostToolUseFailure` entries. With replies on but the entries missing, replies cannot work; the one-way permission, question and plan alerts keep being sent until `respond` has run (and again if it has not run for 7 days). For settings.json installs `doctor` reports a missing entry as a failure and says when `respond` last ran; for the plugin it cannot inspect the hooks.
- Hook events and the notification message text are Claude Code's, and can change between versions.

## Roadmap

Answering multi-select or multi-question prompts from the phone are not implemented. Slack webhook mode will stay send-only.


## Development

```sh
go test -race ./...
golangci-lint run
goreleaser release --snapshot --clean   # local snapshot build
```

CI runs vet, tests with the race detector, lint and cross-compilation for all six targets. Idle detection and keychain access avoid cgo; releases are built with `CGO_ENABLED=0`. Automatic Homebrew and Scoop publishing from GoReleaser is stubbed and disabled until binaries are signed; the Scoop bucket above is maintained separately and tracks new releases.

Troubleshooting: run `hookbell doctor` first. It checks the config, secrets, connectivity to each channel, idle detection, installed hooks (duplicates, `disableAllHooks`, managed settings), and prints the log and state locations. If replies never arrive, `doctor` also asks Telegram whether a webhook is set on the bot: a webhook makes `getUpdates` fail with a 409 conflict, so remove it with the Bot API `deleteWebhook` method. Then read the log, with `HOOKBELL_DEBUG=1` if needed.

## License

MIT. Copyright (c) Robenie Fernandez. See [LICENSE](LICENSE).
