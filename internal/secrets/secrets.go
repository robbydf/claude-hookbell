// Package secrets resolves hookbell's credentials. A secret comes from an
// environment variable (HOOKBELL_*) when one is set, otherwise from the OS
// keychain (macOS Keychain, Windows Credential Manager, Linux Secret Service).
// hookbell never writes secrets to a plaintext file.
package secrets

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"
)

// Service is the keychain service name under which all secrets are stored.
const Service = "hookbell"

// Keychain keys.
const (
	KeySlackBotToken    = "slack-bot-token"
	KeySlackAppToken    = "slack-app-token" // app-level token (xapp-...) for Socket Mode replies
	KeySlackWebhookURL  = "slack-webhook-url"
	KeyTelegramBotToken = "telegram-bot-token"
)

// ErrNotFound means the secret is in neither the environment nor the keychain.
var ErrNotFound = errors.New("secret not found")

// ErrUnavailable means the keychain could not be used (for example, no Secret
// Service on Linux). It is distinct from ErrNotFound. The cause is wrapped.
var ErrUnavailable = errors.New("OS keychain unavailable")

// probeKey is the throwaway keychain entry used by Available.
const probeKey = "hookbell-probe"

// goos is a variable so tests can exercise the Linux-specific hint.
var goos = runtime.GOOS

// Source says where a resolved secret came from.
type Source string

const (
	SourceEnv      Source = "env"
	SourceKeychain Source = "keychain"
	SourceNone     Source = ""
)

// Backend is the keychain used by Store. Implementations must return
// ErrNotFound (this package's) when a key is absent.
type Backend interface {
	Get(service, key string) (string, error)
	Set(service, key, value string) error
	Delete(service, key string) error
}

// goKeyring is the default Backend, backed by github.com/zalando/go-keyring.
type goKeyring struct{}

func (goKeyring) Get(service, key string) (string, error) {
	v, err := keyring.Get(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	return v, err
}

func (goKeyring) Set(service, key, value string) error {
	return keyring.Set(service, key, value)
}

func (goKeyring) Delete(service, key string) error {
	err := keyring.Delete(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// Store resolves secrets from the environment and the keychain.
type Store struct {
	backend Backend
	getenv  func(string) string
}

// New returns a Store that uses the real OS keychain and os.Getenv.
func New() *Store {
	return NewWith(goKeyring{}, os.Getenv)
}

// NewWith returns a Store with an injected keychain and environment lookup.
func NewWith(b Backend, getenv func(string) string) *Store {
	return &Store{backend: b, getenv: getenv}
}

// EnvName returns the environment variable that overrides key, for example
// slack-bot-token -> HOOKBELL_SLACK_BOT_TOKEN.
func EnvName(key string) string {
	return "HOOKBELL_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// Get returns the secret for key. A non-empty environment variable wins.
// Otherwise the keychain is consulted. A missing secret returns ErrNotFound,
// and an unusable keychain returns an error wrapping ErrUnavailable.
func (s *Store) Get(key string) (string, Source, error) {
	if v := s.getenv(EnvName(key)); v != "" {
		return v, SourceEnv, nil
	}
	v, err := s.backend.Get(Service, key)
	switch {
	case errors.Is(err, ErrNotFound):
		return "", SourceNone, ErrNotFound
	case err != nil:
		return "", SourceNone, fmt.Errorf("%w: reading %s: %w. %s",
			ErrUnavailable, key, err, keychainHint(EnvName(key)))
	case v == "":
		return "", SourceNone, ErrNotFound
	}
	return v, SourceKeychain, nil
}

// Set stores value in the keychain only. If the keychain is unavailable it
// returns an error that tells the user to use the environment variable. It
// never falls back to a file.
func (s *Store) Set(key, value string) error {
	if err := s.backend.Set(Service, key, value); err != nil {
		return fmt.Errorf("%w: cannot save %s to the keychain: %w. %s",
			ErrUnavailable, key, err, keychainHint(EnvName(key)))
	}
	return nil
}

// Delete removes key from the keychain. Deleting a missing key is not an error.
func (s *Store) Delete(key string) error {
	err := s.backend.Delete(Service, key)
	switch {
	case err == nil, errors.Is(err, ErrNotFound):
		return nil
	default:
		return fmt.Errorf("%w: cannot delete %s from the keychain: %w",
			ErrUnavailable, key, err)
	}
}

// Available probes the keychain by setting, reading and deleting a throwaway
// entry. It returns nil when the keychain works.
func (s *Store) Available() error {
	const probeValue = "hookbell-probe-value"
	if err := s.backend.Set(Service, probeKey, probeValue); err != nil {
		return unavailableProbe(err)
	}
	got, gerr := s.backend.Get(Service, probeKey)
	derr := s.backend.Delete(Service, probeKey)
	if gerr != nil {
		return unavailableProbe(gerr)
	}
	if got != probeValue {
		return fmt.Errorf("%w: keychain returned unexpected data during the probe. %s",
			ErrUnavailable, keychainHint("HOOKBELL_* variables"))
	}
	if derr != nil && !errors.Is(derr, ErrNotFound) {
		return unavailableProbe(derr)
	}
	return nil
}

func unavailableProbe(cause error) error {
	return fmt.Errorf("%w: %w. %s", ErrUnavailable, cause, keychainHint("HOOKBELL_* variables"))
}

// keychainHint tells the user what to do when the keychain is unusable.
func keychainHint(envVars string) string {
	if goos == "linux" {
		return "On Linux this usually means Secret Service (gnome-keyring or KWallet) is missing " +
			"or not running, which is common on WSL and headless systems. Set " + envVars +
			" in the environment instead."
	}
	return "Set " + envVars + " in the environment instead."
}

// Mask returns a redacted form of s for display, such as doctor output.
// An empty value is "(not set)". A webhook URL shows only scheme and host.
// Values shorter than 12 characters show only "****". Otherwise the first
// four characters and the length are shown.
func Mask(s string) string {
	if s == "" {
		return "(not set)"
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return "****"
		}
		return u.Scheme + "://" + u.Host + "/…"
	}
	r := []rune(s)
	if len(r) < 12 {
		return "****"
	}
	return fmt.Sprintf("%s…(%d chars)", string(r[:4]), len(r))
}
