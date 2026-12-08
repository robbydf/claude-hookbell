# Limitations and roadmap

[← Back to the README](../README.md)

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
