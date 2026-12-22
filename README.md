# hookbell

Phone alerts for [Claude Code](https://code.claude.com) via Slack and/or Telegram.

hookbell is a small, static Go binary that plugs into Claude Code's hooks and pushes a short message to your phone when Claude needs a permission decision, asks a question, presents a plan, sits idle, or finishes a turn. It is meant for setups where Claude Code remote control and mobile access are unavailable, for example if your organisation disables them. Alerts are one-way by default: the alert hooks run asynchronously, never block or deny anything, and always exit 0, so hookbell cannot slow down or break a session. Optionally, [Replies](docs/replies.md) (Telegram, or Slack bot mode) lets you answer permission prompts, questions and plans from your phone. [GitHub Copilot](docs/copilot.md) sessions are supported too, with one-way alerts only.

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
| ✅ Done | `finished` | The turn completed (held back while background subagents or shells are still running, see `noise.hold_finished_while_background`; skipped for non-interactive runs and subagents, see `noise.skip_finished_automated`). Can be muted per project and session, see `noise.mute_finished` |

## Install the binary

Pick one:

- On Windows, install with [Scoop](docs/platforms.md#windows): `scoop bucket add robbydf_scoop-extras https://github.com/robbydf/scoop-extras` then `scoop install robbydf_scoop-extras/claude-hookbell`.
- Download the archive for your platform from [GitHub Releases](https://github.com/robbydf/claude-hookbell/releases) (darwin, windows, linux; amd64 and arm64; `.tar.gz`, `.zip` on Windows), verify it against `checksums.txt`, and extract `hookbell`.
- With Go 1.26 or newer:
  ```sh
  go install github.com/robbydf/claude-hookbell/cmd/hookbell@latest
  ```
  The binary is named `hookbell` and lands in `$(go env GOPATH)/bin` (or `GOBIN`).

`hookbell` must be on your `PATH`, because the default hooks call it by name (check with `hookbell version`), or pass `--binary` to `hookbell install`. On Windows see [Windows](docs/platforms.md#windows).

To check a downloaded release against its signature, see [Verifying releases](docs/verifying-releases.md) (it also covers running unsigned binaries on macOS and Windows).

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

Next, set up at least one channel: [Slack setup](docs/slack.md) or [Telegram setup](docs/telegram.md). `hookbell init` walks you through it.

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

## GitHub Copilot

hookbell also alerts for GitHub Copilot, one-way only (no phone replies, no 💤 Waiting or 📋 Plan alerts). Alerts carry an `App: Copilot` line. Use either the plugin (recommended for the Copilot app; needs hookbell 0.6.0 or newer) or `hookbell install --host copilot` (documented for Copilot CLI), never both:

```sh
copilot plugin install robbydf/claude-hookbell
hookbell install --host copilot
```

Details, differences from Claude Code and caveats: [GitHub Copilot](docs/copilot.md).

## Documentation

- [Slack setup](docs/slack.md): create the Slack app (webhook or bot mode) and get its credentials.
- [Telegram setup](docs/telegram.md): create the Telegram bot and find your chat ID.
- [Configuration](docs/configuration.md): config file location, every setting, content levels, account display, "only when away" filtering (and holding alerts until you are away), and secrets.
- [Replies](docs/replies.md): answer permission prompts, questions and plans from your phone (Telegram, or Slack in bot mode).
- [GitHub Copilot](docs/copilot.md): one-way alerts for Copilot (plugin or `install --host copilot`), differences from Claude Code and caveats.
- [Hooks and internals](docs/hooks.md): which Claude Code hooks are wired and how hookbell works.
- [Platforms](docs/platforms.md): Windows install and behaviour, and restricted environments.
- [Verifying releases](docs/verifying-releases.md): cosign signatures, checksums, and unsigned binaries.
- [Limitations and roadmap](docs/limitations.md): known limitations and planned work.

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
