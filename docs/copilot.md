# GitHub Copilot

[← Back to the README](../README.md)

hookbell can send phone alerts for GitHub Copilot sessions as well as Claude Code. Copilot alerts are **one-way only**: you get the alert, you answer in Copilot.

## What you get

| Prefix | Kind | Copilot trigger |
|---|---|---|
| 🔐 Permission | `permission` | `Notification` with `permission_prompt` |
| ❓ Question | `question` | `Notification` with `elicitation_dialog`, or `PreToolUse` for `AskUserQuestion` |
| ✅ Done | `finished` | `Stop` |

Copilot alerts carry an extra `App: Copilot` line right after `Project:`, so you can tell them from Claude Code alerts. Claude Code alerts have no such line.

Differences from Claude Code:

- **No phone replies.** Buttons are never offered for Copilot, not even for permissions. Per GitHub's hooks reference, Copilot runs its `permissionRequest` hook before its own rules, session approvals and auto-allow, so a reply hook would intercept nearly every tool call and stall the agent while you are away. Its hook output also cannot carry an answer for a question or plan. The permission alert comes from the `permission_prompt` notification instead, which fires only when Copilot really prompts. [Replies](replies.md) never applies to Copilot.
- **No 💤 Waiting alert.** Per GitHub's hooks reference, Copilot has no idle notification for the main agent, and hookbell does not synthesize one. ✅ Done covers it.
- **No 📋 Plan alert.** GitHub's hooks reference documents no plan-mode tool.
- **No session name and no account line.** GitHub's documentation lists no session title. Copilot sessions can be muted only per project, with `session = "*"` (see [Muting Done for some sessions](configuration.md#muting-done-for-some-sessions)).
- **Possible duplicate ❓ Question alerts.** Copilot may fire `elicitation_dialog` for a question and also run the `PreToolUse` hook for the same question, giving two alerts. Setting `noise.dedupe_window` collapses identical alerts of one session within the window (default `60s`; see [Configuration](configuration.md)). If duplicates still show up, raise it.
- **✅ Done for subagents and automated runs.** hookbell skips Done when a Copilot subagent finishes (Copilot runs each subagent as its own session, which never fires SessionStart) and for the cloud coding agent (`COPILOT_AGENT_JOB_ID`). This needs hookbell 0.9.0 or newer and works only once a Copilot session has started with it. The plugin and current hook files already wire SessionStart; if `hookbell doctor` says your Copilot hook file is out of date, run `hookbell install --host copilot`, or every Copilot ✅ Done may be skipped. Copilot sessions already open when you upgrade stop sending ✅ Done once any new Copilot session starts: restart them. A Copilot session idle for more than 48 hours also stops sending ✅ Done until it is restarted or resumed. `copilot -p`, the SDK, ACP and desktop-app automations cannot be told apart from an interactive session, so their Done is still sent. Turn the whole filter off with `noise.skip_finished_automated = false`.
- Alert holding and the other [noise settings](configuration.md) work as for Claude Code. Copilot's `permission_prompt` text does not match Claude's wording, so with holding on (`noise.hold_while_active_timeout` above 0, the default of `10m`), any tool finishing in that session cancels a held Copilot permission alert. This fails safe: the alert is dropped, never sent late.

Copilot hooks never block, deny or print anything, and always exit 0.

## Where it works

- **Copilot CLI:** documented by GitHub, and the supported target of `hookbell install --host copilot`.
- **Copilot app:** GitHub documents only repository hooks and plugin hooks for the app, not user-level hooks. Use the plugin there. `install --host copilot` writes a user-level hook file, which the app may not load.

The payloads the app sends could not be checked against a live Copilot session. hookbell accepts both spellings of the session, transcript and tool fields (camelCase and snake_case; snake_case wins if both appear); if a field is missing the alert simply has fewer details, and a hook never blocks Copilot. Run one real Copilot session after setup to confirm your alerts arrive.

## Install

Use exactly one of the two paths. **Do not enable both: every alert would be sent twice.** `hookbell doctor` detects this and warns.

First set up the binary and a channel as in the [README](../README.md#quick-start) (`hookbell init`, `hookbell test`).

### (a) Plugin (recommended for the Copilot app)

```sh
copilot plugin install robbydf/claude-hookbell
```

The plugin only wires the hooks; the `hookbell` binary must be on `PATH`. **The plugin needs hookbell 0.6.0 or newer.** An older binary does not know `--host`: it logs `unknown hook kind` and sends nothing (it still exits 0). The plugin files live in this repository (`plugin.json` and `com.github.copilot/hooks/hooks.json`); Claude Code ignores them.

### (b) `hookbell install --host copilot` (documented for Copilot CLI)

```sh
hookbell install --host copilot [--dry-run] [--binary PATH]
hookbell uninstall --host copilot [--dry-run]
```

- Writes `~/.copilot/hooks/hookbell.json`, or `$COPILOT_HOME/hooks/hookbell.json` when `COPILOT_HOME` is set. hookbell owns this file entirely: install writes it (creating the `hooks/` directory if needed), uninstall deletes it; with no file to remove, uninstall prints `hookbell: nothing to remove at <path>`. There is no merge and no backup.
- If a `hookbell.json` that hookbell did not write already exists, install and uninstall refuse to touch it and say so.
- Idempotent: re-running changes nothing. `--dry-run` prints the file.
- `--binary` works as for Claude Code (absolute path, must exist, named `hookbell`); the hooks then use Copilot's `exec` form instead of a shell command. `--settings` does not apply and is an error.
- Warns if `hookbell` is not on `PATH` (without `--binary`) or if the plugin is also installed.

Default output (shortened):

```json
{
  "version": 1,
  "hooks": {
    "Notification": [
      {
        "type": "command",
        "command": "hookbell hook --host copilot permission",
        "timeoutSec": 10,
        "matcher": "permission_prompt"
      },
      ...
```

The hooks wired are listed in [Hooks and internals](hooks.md#copilot-hooks).

## A repository's Claude hooks also run under Copilot

GitHub documents that Copilot also reads a repository's `.claude/settings.json`. If you ran `hookbell install --settings .claude/settings.json` in a repo, those hookbell hooks would run under Copilot too, as Claude-host hooks (without `--host copilot`). That includes hookbell's synchronous `respond` PermissionRequest hook if replies were installed there; under Copilot it could wait up to an hour for a phone reply and print a Claude-shaped decision. Do not install hookbell into a repository's `.claude/settings.json` in repositories you also use with Copilot, and use `hookbell install` (user-level Claude settings) or the Claude plugin instead. `hookbell doctor` cannot see every repository.

Similarly, a Copilot version without Agent Plugins support might load the legacy `.claude-plugin/` files instead of the root `plugin.json` and run the Claude hooks. This is unlikely with current Copilot.

## Check and remove

`hookbell doctor` reports on Copilot when the Copilot home directory exists:

- `✓ copilot: hooks installed (<path>)`
- `✓ copilot: hooks provided by the hookbell plugin`
- `! copilot: <path> is out of date (run `hookbell install --host copilot`)`
- `! copilot: <path> is not a hookbell hook file`
- `! copilot: no hookbell hooks found (run `hookbell install --host copilot` or install the plugin)`
- `! copilot: both the hook file and the hookbell plugin are active: alerts would be sent twice (remove one)`
- `! copilot: cannot read <path>: <error>`

Plugin detection is best effort: it looks for a plugin named `hookbell` under `~/.copilot/installed-plugins/` (or `$COPILOT_HOME/installed-plugins/`).

To remove: `hookbell uninstall --host copilot`, or uninstall the plugin from Copilot.
