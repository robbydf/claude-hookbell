# Replies

[← Back to the README](../README.md)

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
| ❓ Question (`AskUserQuestion`) | one option button per option; ☑/☐ toggles plus ✅ Done for multi-select; ✍️ Other to type an answer | Questions are asked one at a time, each in its own message, and the answers go to Claude together after the last one. A question whose text is too long, or whose option labels look the same once cut to fit a button, offers only ✍️ Other; if no channel can take a typed answer (for example Slack without the history scopes), the call is answered in the terminal. A call with more than 4 questions, more than 20 options in a question, or two identical question texts has no buttons: answer it in the terminal. Buttons need a content level of `summary` or `full`. The whole call has one `replies.timeout`; partial answers are discarded |
| 📋 Plan (`ExitPlanMode`) | ✅ Approve (only at `full`), ✏️ Keep planning | Approve leaves plan mode (to `default` mode, for this session). Keep planning stays in plan mode and tells Claude to ask what to change |

**Questions from the phone.** ✍️ Other is typed as a reply: on Telegram, reply to the prompt the bot sends; on Slack, reply in the question message's thread. Typed answers are up to 2000 characters. Text with hidden or unusual characters, or very long or padded lines, is refused with a message in the chat or thread. Only plain thread replies count (a reply with a file attached is ignored). A question whose text is too long is cut on the phone, with "(question cut — full text in the app/terminal)", and can only be answered by typing. There is no Back button; each tapped answer is final.

**Only `full` can approve from the phone.** Approving means you have seen what you approve, so Allow and Approve appear only when the content level for Telegram is `full` and the whole thing fits one message without cutting:

- Everything you approve is shown. Bash shows the `command` itself, Claude's own `description` (labelled "Claude's description:", collapsed to one line and capped at 200 characters, never presented as the command), `Timeout: Ns` when a timeout is set, "Runs in background", and, in bold above the command, "⚠️ Runs OUTSIDE the sandbox" when `dangerouslyDisableSandbox` is set. A plan shows the full plan text and, when the plan asks for permissions (`allowedPrompts`), an "Also grants:" list with one `<tool>: <prompt>` line each. Any other tool shows its full pretty-printed `tool_input`, and so does a Bash or plan request with any field hookbell does not know, so nothing that gets approved can stay hidden.
- Content longer than about 3000 characters (or that does not fit Telegram's limit of 4096 UTF-16 code units once escaped; an emoji counts as two) is never cut. The message then says "Too long to review here — approve in the app/terminal" and offers only ❌ Deny / ✏️ Keep planning.
- The review must not be able to mislead. If the command, plan, Claude's description or any "Also grants" line contains hidden or look-alike characters, the message says "Contains hidden or unusual characters — approve in the app/terminal" and offers only ❌ Deny / ✏️ Keep planning. That covers control and bidi characters, zero-width and other invisible format characters, variation selectors, blank-rendering letters, non-ASCII spaces, line and paragraph separators, and words that mix Latin with Cyrillic, Greek, Armenian or Cherokee letters. Ordinary emoji and accented text are fine. In the same way, a line longer than 200 characters or a run of 16 or more spaces or tabs gives "Contains very long or padded lines — approve in the app/terminal".
- A plan with a `planFilePath` shows it as "Plan file: …".
- At `minimal` and `summary` the command or plan is not shown, so the message offers only ❌ Deny / ✏️ Keep planning with the line `Set content_level = "full" for Telegram to approve from your phone`. `summary` is not "informed": it names the tool but not what it will do. `hookbell doctor` warns about any level below `full`.

How the race with the terminal works:

- The terminal dialog stays fully live. The `respond` hook runs at the same time, and whichever answer comes first wins.
- Answer in the terminal: pressing No or Esc terminates the hook, which edits the Telegram message to "↩️ Answered in app/terminal" and removes the buttons. Pressing Yes lets the tool run; the `PostToolUse` hook (`tool-done`), or `PostToolUseFailure` if the tool fails, then tells the waiting hook, which does the same cleanup. As a fallback, the `finished` and `turn-start` hooks resolve every open request of their session, so a stale request never outlives the turn.
- Answer on the phone: the message is edited ("✅ Allowed from phone 14:02"), the buttons disappear and the dialog in the terminal is dismissed.
- Nobody answers within `replies.timeout`: the message is edited ("⌛ Timed out — answer in app/terminal") and hookbell makes no decision, so the terminal dialog keeps waiting. **hookbell never allows anything on a timeout.**
- Nothing is printed on any error (Telegram down, bad config, rate limit, you are at the keyboard with `only_when_away`), so the terminal dialog is simply the only way to answer.
- Several sessions can wait at once. Whichever waiting hook currently holds a lock file in the state directory long-polls Telegram for all of them and hands over when it finishes; the poll offset is kept in the state file (together with the ID of the bot it belongs to, so switching bots starts afresh) so no tap is lost or replayed.
- With `noise.only_when_away` and `noise.hold_while_active_timeout` (default `10m`), a request made while you are at the keyboard is held by the `respond` hook, which keeps checking and sends the buttons once you go away. A terminal answer (or the turn moving on) ends the hold. The terminal dialog stays live the whole time, and the request never outlives the hook's one-hour timeout.
- `noise.only_when_away` and the rate limit apply as for alerts; the dedupe window and minimum task duration do not, because a request blocks Claude.

Security:

- Only the Telegram users in `channels.telegram.allowed_user_ids` can answer, and only from the configured chat. For a private chat the default is the chat ID itself (your own user ID). **For a group chat (negative `chat_id`) replies are off until you list the allowed user IDs.** `doctor` warns about this. `channels.telegram.chat_id` must be the numeric chat ID (not `@name`): with anything else replies are off, the one-way alerts keep working, and `doctor` warns.
- Every request has a random ID, can be answered once (a second tap says "Already answered"), expires after `replies.timeout` and is refused once the terminal has answered ("Expired").
- Each request stores the allowed user IDs and chat of the configuration that created it, and a tap is accepted only if it satisfies both that and the configuration of the process that happens to be polling Telegram (per-project environments can differ). An answer in the state file from a user the request did not allow is ignored.
- Each accepted answer writes an audit line `reply` to the log with the request ID, kind, tool name, choice, Telegram user ID, the first 8 characters of the session ID, the first 12 hex characters of the input hash and the Telegram message ID, never any content. The decision that is printed back to Claude Code is logged as `decision emitted` with the request ID and choice. The log therefore contains tool names.
- Replies keep their state in a directory that must be a real directory (not a symlink) owned by you; on Linux and macOS it is tightened to mode 0700 and the lock file is never followed through a symlink. If the per-user cache directory cannot be determined, or the directory belongs to someone else, replies are inactive (logged, and `doctor` says so) instead of falling back to a shared temporary directory. On Windows the symlink checks apply too (the directory and the lock files must not be symlinks or junctions), but the ownership and permission checks are unix-only; there the per-user profile directory's ACLs apply.
- `HOOKBELL_TELEGRAM_API_URL` and `HOOKBELL_SLACK_API_URL` are test overrides that a repository's `.claude/settings.json` could set to capture your bot token. They are honoured only for loopback hosts (`127.0.0.0/8`, `::1`, `localhost`); anything else is ignored, logged and reported by `doctor`. For the same reason the chat, channel, allowed-user, content-level and replies variables are ignored unless `general.env_overrides = true` (see [Configuration](configuration.md#configuration)).
- HTTP redirects are never followed, so the bot token (in Telegram's URL path) or the webhook URL cannot be re-sent elsewhere. The Slack webhook URL must be `https://hooks.slack.com/...`. A CA bundle (`ca_bundle`, `HOOKBELL_CA_BUNDLE` or `NODE_EXTRA_CA_CERTS`) inside the project directory is ignored, and `doctor` says so.
- The bot token can read what the bot sends. Anyone who can message your bot cannot answer unless their user ID is allowed, but treat the Telegram account that owns the chat as having approval power over your sessions.
- This is effectively remote control. If your organisation has disabled remote control, get IT/security approval before turning replies on.

## Slack replies

Slack replies work in bot mode through [Socket Mode](https://api.slack.com/apis/socket-mode): hookbell opens an outbound WebSocket to Slack, so no public URL is needed. Everything in [Replies](#replies) applies (buttons for permission, question and plan alerts; whichever of terminal and phone answers first wins; nothing is allowed on a timeout) except where noted here.

1. Use this manifest (it adds interactivity, Socket Mode, and the history scopes and message events that typed "Other" answers need):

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
         - channels:history
         - groups:history
         - im:history
         - mpim:history
   settings:
     event_subscriptions:
       bot_events:
         - message.channels
         - message.groups
         - message.im
         - message.mpim
     interactivity:
       is_enabled: true
     org_deploy_enabled: false
     socket_mode_enabled: true
     token_rotation_enabled: false
   ```

   For an existing app, enable "Interactivity & Shortcuts" and "Socket Mode" in its settings, add the four `*:history` scopes under "OAuth & Permissions" and the four `message.*` bot events under "Event Subscriptions", then reinstall the app (your workspace admin may have to approve it again). Without the scopes, Other is hidden on Slack and `hookbell doctor` warns about it. hookbell cannot see whether the `message.*` events are subscribed: with the scopes but without the events, Other is offered but a thread reply never arrives. After changing the manifest, try Other once.
2. Create an app-level token: "Basic Information", "App-Level Tokens", "Generate Token and Scopes", scope `connections:write`. Copy the `xapp-...` token.
3. `hookbell init`, choose Slack bot mode and answer yes to "Enable phone replies via Slack?". It asks for the `xapp-` token, stores it in the keychain (`slack-app-token`, or set `HOOKBELL_SLACK_APP_TOKEN`) and stores who may answer: for a DM, your member ID; for a channel, the member IDs you list. Or set `replies.enabled = true`, `channels.slack.allowed_user_ids` and `channels.slack.content_level = "full"` by hand.
4. Re-run `hookbell install` if needed, then `hookbell doctor`. Its Slack replies section checks the token (it only opens a connection URL and does not connect), the allowed users and the content level, and reminds you that Interactivity and Socket Mode must be on.

What differs from Telegram:

- Allow and Approve appear only at content level `full` and only when the whole command or plan fits. The command, plan or JSON is shown in a preformatted block exactly as it is (nothing in it is interpreted as Slack markup); other text has `&`, `<` and `>` escaped. Otherwise the message offers Deny / Keep planning only, with the same explanation as on Telegram.
- Other is a reply in the question message's thread. Only thread replies that are plain messages, or that are also sent to the channel, count.
- After a tap the message is edited to show the result and the buttons are removed. A refused tap (expired, already answered, not allowed) gets a short message visible only to the person who tapped, with no content.
- With both Telegram and Slack set up, every request goes to both. The first answer wins, and the other message is edited to "Answered on Slack" or "Answered on Telegram" and loses its buttons. Terminal answers, timeouts and finished turns update both.
- Security: a tap counts only if the user is in `channels.slack.allowed_user_ids` of both the request's configuration and the process that receives the tap, comes from the configured channel, and is on the exact message hookbell posted for that request. Anyone else is refused. The audit log line records the Slack user ID, never content. The app-level token and the temporary socket URL are redacted from logs and errors. In a channel, only the listed users can answer; other members see the buttons but are refused. Replies are inactive (and `doctor` shows a failure) for a channel without an explicit list. The `*:history` scopes let the bot read every message in the channels it is in; hookbell only acts on thread replies to its own open question messages and ignores the rest. A typed answer counts only under the same conditions as a tap, and its text is never logged.
- The waiting hook holds a separate lock, `slack-poller.lock`, so one process keeps the socket open for all waiting sessions.
