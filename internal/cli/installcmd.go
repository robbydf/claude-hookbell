package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/fsutil"
	"github.com/robbydf/claude-hookbell/internal/install"
)

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dry := fs.Bool("dry-run", false, "show the changes without writing")
	binary := fs.String("binary", "", "command used in the hooks (default \"hookbell\")")
	settings := fs.String("settings", "", "settings.json path (default: user settings)")
	host := fs.String("host", "claude", "app to install the hooks for: claude or copilot")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	h, ok := parseHostFlag("install", *host, stderr)
	if !ok {
		return 2
	}
	if h == event.HostCopilot {
		return installCopilot(fs, *dry, *binary, stdout, stderr)
	}
	path := *settings
	if path == "" {
		path = install.SettingsPath()
	} else {
		path = fsutil.ExpandCwd(path)
	}
	bin := *binary
	if bin == "" {
		bin = install.DefaultBinary
	}
	if *binary != "" {
		if err := install.CheckBinaryName(bin); err != nil {
			pf(stderr, "install: %v\n", err)
			return 1
		}
		abs, err := resolveBinary(expandBinary(bin), runtime.GOOS)
		if err != nil {
			pf(stderr, "install: %v\n", err)
			return 1
		}
		bin = abs
	}
	if err := install.Install(path, bin, *dry, stdout); err != nil {
		pf(stderr, "install: %v\n", err)
		return 1
	}
	if *binary == "" {
		if _, err := exec.LookPath("hookbell"); err != nil {
			pf(stdout, "warning: `hookbell` is not on PATH, so the hooks cannot run it. Put it on PATH or re-run with --binary /absolute/path/to/hookbell.\n")
		}
	}
	if data, err := os.ReadFile(path); err == nil && install.Inspect(data).PluginEnabled {
		pf(stdout, "warning: the hookbell plugin is also enabled; alerts would be sent twice. Disable the plugin or run `hookbell uninstall`.\n")
	}
	return 0
}

// resolveBinary turns a --binary value into the absolute path to write. goos
// is injectable for tests: on Windows a path without an extension that does
// not exist is retried with ".exe" (every Windows shell would run it).
func resolveBinary(bin, goos string) (string, error) {
	if !strings.ContainsAny(bin, `/\`) {
		p, err := exec.LookPath(bin)
		if err != nil {
			return "", fmt.Errorf("%s not found on PATH; pass an absolute path", bin)
		}
		return filepath.Abs(p)
	}
	abs, err := filepath.Abs(bin)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil && goos == "windows" && filepath.Ext(abs) == "" {
		if fi2, err2 := os.Stat(abs + ".exe"); err2 == nil {
			abs, fi, err = abs+".exe", fi2, nil
		}
	}
	if err != nil || fi.IsDir() {
		return "", fmt.Errorf("--binary %s is not an existing file", abs)
	}
	return abs, nil
}

// expandBinary expands ~ and relative paths in a --binary value but leaves a
// bare command name alone (it is looked up on PATH).
func expandBinary(bin string) string {
	if strings.ContainsAny(bin, `/\`) || strings.HasPrefix(bin, "~") {
		return fsutil.ExpandCwd(bin)
	}
	return bin
}

func runUninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dry := fs.Bool("dry-run", false, "show the changes without writing")
	settings := fs.String("settings", "", "settings.json path (default: user settings)")
	host := fs.String("host", "claude", "app to remove the hooks from: claude or copilot")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	h, ok := parseHostFlag("uninstall", *host, stderr)
	if !ok {
		return 2
	}
	if h == event.HostCopilot {
		return uninstallCopilot(fs, *dry, stdout, stderr)
	}
	path := *settings
	if path == "" {
		path = install.SettingsPath()
	} else {
		path = fsutil.ExpandCwd(path)
	}
	if err := install.Uninstall(path, *dry, stdout); err != nil {
		pf(stderr, "uninstall: %v\n", err)
		return 1
	}
	return 0
}

// parseHostFlag validates a --host value, printing the error for cmd.
func parseHostFlag(cmd, v string, stderr io.Writer) (event.Host, bool) {
	h, err := event.ParseHost(v)
	if err != nil {
		pf(stderr, "%s: unknown --host %q\n", cmd, v)
		return "", false
	}
	return h, true
}

// settingsGiven reports whether --settings was passed explicitly.
func settingsGiven(fs *flag.FlagSet) bool {
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "settings" {
			given = true
		}
	})
	return given
}

func installCopilot(fs *flag.FlagSet, dry bool, binary string, stdout, stderr io.Writer) int {
	if settingsGiven(fs) {
		pf(stderr, "install: --settings does not apply to --host copilot\n")
		return 2
	}
	bin := binary
	if bin == "" {
		bin = install.DefaultBinary
	} else {
		if err := install.CheckBinaryName(bin); err != nil {
			pf(stderr, "install: %v\n", err)
			return 1
		}
		abs, err := resolveBinary(expandBinary(bin), runtime.GOOS)
		if err != nil {
			pf(stderr, "install: %v\n", err)
			return 1
		}
		bin = abs
	}
	path, err := install.CopilotPath()
	if err != nil {
		pf(stderr, "install: %v\n", err)
		return 1
	}
	if err := install.InstallCopilot(path, bin, dry, stdout); err != nil {
		pf(stderr, "install: %v\n", err)
		return 1
	}
	if binary == "" {
		if _, err := exec.LookPath("hookbell"); err != nil {
			pf(stdout, "warning: `hookbell` is not on PATH, so the hooks cannot run it. Put it on PATH or re-run with --binary /absolute/path/to/hookbell.\n")
		}
	}
	if install.CopilotPluginInstalled() {
		pf(stdout, "warning: the hookbell Copilot plugin is also installed; alerts would be sent twice. Remove the plugin or run `hookbell uninstall --host copilot`.\n")
	}
	return 0
}

func uninstallCopilot(fs *flag.FlagSet, dry bool, stdout, stderr io.Writer) int {
	if settingsGiven(fs) {
		pf(stderr, "uninstall: --settings does not apply to --host copilot\n")
		return 2
	}
	path, err := install.CopilotPath()
	if err != nil {
		pf(stderr, "uninstall: %v\n", err)
		return 1
	}
	if err := install.UninstallCopilot(path, dry, stdout); err != nil {
		pf(stderr, "uninstall: %v\n", err)
		return 1
	}
	return 0
}
