// Package account reads which Claude account is signed in, from the local
// Claude Code config. Claude Code does not put the account in hook input, so
// hookbell looks it up itself. Nothing is sent anywhere by this package.
package account

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// maxFile bounds how far into the config file the stream is scanned (the file
// also holds per-project history and can grow to a few MiB). An oauthAccount
// key past this point is treated as not found.
const maxFile = 32 << 20

// Info is the signed-in account. Fields are empty when unknown.
type Info struct {
	Email string
	OrgID string
}

// Path returns the Claude Code global config file, honouring CLAUDE_CONFIG_DIR
// (a second account usually lives in its own config directory).
func Path() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}

// Read returns the signed-in account. It never fails: a missing, unreadable or
// unexpected file (API-key logins have no oauthAccount) yields an empty Info.
func Read() Info { return ReadFile(Path()) }

// ReadFile is Read for an explicit path. The file is streamed and every
// top-level value other than oauthAccount is skipped, so a large file (it also
// holds per-project history) is not decoded into memory as a whole.
func ReadFile(path string) Info {
	if path == "" {
		return Info{}
	}
	f, err := os.Open(path)
	if err != nil {
		return Info{}
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(io.LimitReader(f, maxFile))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return Info{}
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return Info{}
		}
		if key, _ := t.(string); key != "oauthAccount" {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return Info{}
			}
			continue
		}
		var acc struct {
			EmailAddress     string `json:"emailAddress"`
			OrganizationUUID string `json:"organizationUuid"`
		}
		if dec.Decode(&acc) != nil {
			return Info{}
		}
		return Info{Email: acc.EmailAddress, OrgID: acc.OrganizationUUID}
	}
	return Info{}
}

// For returns what to show for a show_account mode, reading the config file
// only when the mode asks for something ("off" and "" read nothing).
func For(mode string) string {
	if mode != "email" && mode != "org" {
		return ""
	}
	return Read().Label(mode)
}

// Label returns what to show for mode "email" or "org". When the wanted field
// is missing it returns "" rather than another field, so a setting never leaks
// something it did not name.
func (i Info) Label(mode string) string {
	switch mode {
	case "email":
		return i.Email
	case "org":
		return i.OrgID
	}
	return ""
}
