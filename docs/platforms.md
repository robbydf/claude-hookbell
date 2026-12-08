# Platforms

[← Back to the README](../README.md)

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
