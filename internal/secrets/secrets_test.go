package secrets

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// fakeBackend is an in-memory keychain. If err is set, every call fails with it.
type fakeBackend struct {
	items  map[string]string
	err    error
	setErr error
}

func newFake() *fakeBackend { return &fakeBackend{items: map[string]string{}} }

func (f *fakeBackend) Get(service, key string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.items[service+"/"+key]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (f *fakeBackend) Set(service, key, value string) error {
	if f.err != nil {
		return f.err
	}
	if f.setErr != nil {
		return f.setErr
	}
	f.items[service+"/"+key] = value
	return nil
}

func (f *fakeBackend) Delete(service, key string) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.items[service+"/"+key]; !ok {
		return ErrNotFound
	}
	delete(f.items, service+"/"+key)
	return nil
}

func fakeEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestEnvName(t *testing.T) {
	cases := map[string]string{
		KeySlackBotToken:    "HOOKBELL_SLACK_BOT_TOKEN",
		KeySlackWebhookURL:  "HOOKBELL_SLACK_WEBHOOK_URL",
		KeyTelegramBotToken: "HOOKBELL_TELEGRAM_BOT_TOKEN",
		KeySlackAppToken:    "HOOKBELL_SLACK_APP_TOKEN",
	}
	for key, want := range cases {
		if got := EnvName(key); got != want {
			t.Errorf("EnvName(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestGetPrecedence(t *testing.T) {
	b := newFake()
	b.items[Service+"/"+KeySlackBotToken] = "keychain-value"

	s := NewWith(b, fakeEnv(map[string]string{"HOOKBELL_SLACK_BOT_TOKEN": "env-value"}))
	v, src, err := s.Get(KeySlackBotToken)
	if err != nil || v != "env-value" || src != SourceEnv {
		t.Fatalf("env should win: got (%q, %q, %v)", v, src, err)
	}

	s = NewWith(b, fakeEnv(nil))
	v, src, err = s.Get(KeySlackBotToken)
	if err != nil || v != "keychain-value" || src != SourceKeychain {
		t.Fatalf("keychain fallback: got (%q, %q, %v)", v, src, err)
	}
}

func TestGetEmptyEnvIgnored(t *testing.T) {
	b := newFake()
	b.items[Service+"/"+KeyTelegramBotToken] = "kc"
	s := NewWith(b, fakeEnv(map[string]string{"HOOKBELL_TELEGRAM_BOT_TOKEN": ""}))
	v, src, err := s.Get(KeyTelegramBotToken)
	if err != nil || v != "kc" || src != SourceKeychain {
		t.Fatalf("empty env must not win: got (%q, %q, %v)", v, src, err)
	}
}

func TestGetNotFound(t *testing.T) {
	s := NewWith(newFake(), fakeEnv(nil))
	v, src, err := s.Get(KeySlackWebhookURL)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("not-found must not be ErrUnavailable")
	}
	if v != "" || src != SourceNone {
		t.Errorf("got (%q, %q), want empty", v, src)
	}
}

func TestGetUnavailableMapping(t *testing.T) {
	cause := errors.New("org.freedesktop.secrets was not provided by any .service files")
	b := newFake()
	b.err = cause
	s := NewWith(b, fakeEnv(nil))

	_, src, err := s.Get(KeySlackBotToken)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("cause not wrapped: %v", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("unavailable must not be ErrNotFound")
	}
	if src != SourceNone {
		t.Errorf("src = %q", src)
	}
	if !strings.Contains(err.Error(), "HOOKBELL_SLACK_BOT_TOKEN") {
		t.Errorf("error should name the env var: %v", err)
	}

	// Env still wins even when the keychain is broken.
	s = NewWith(b, fakeEnv(map[string]string{"HOOKBELL_SLACK_BOT_TOKEN": "x"}))
	if _, src, err := s.Get(KeySlackBotToken); err != nil || src != SourceEnv {
		t.Errorf("env with broken keychain: src=%q err=%v", src, err)
	}
}

func TestSetUnavailableMessage(t *testing.T) {
	cause := errors.New("no secret service")
	b := newFake()
	b.setErr = cause
	s := NewWith(b, fakeEnv(nil))

	err := s.Set(KeySlackWebhookURL, "https://hooks.slack.com/services/T/B/SECRETPATH")
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, cause) {
		t.Errorf("error chain wrong: %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "HOOKBELL_SLACK_WEBHOOK_URL") {
		t.Errorf("message should tell user to use the env var: %s", msg)
	}
	if strings.Contains(msg, "SECRETPATH") {
		t.Errorf("message must not leak the secret value: %s", msg)
	}
	if len(b.items) != 0 {
		t.Errorf("nothing should be stored")
	}
}

func TestSetAndDelete(t *testing.T) {
	b := newFake()
	s := NewWith(b, fakeEnv(nil))
	if err := s.Set(KeyTelegramBotToken, "123:abc"); err != nil {
		t.Fatal(err)
	}
	if v, src, err := s.Get(KeyTelegramBotToken); err != nil || v != "123:abc" || src != SourceKeychain {
		t.Fatalf("after set: (%q, %q, %v)", v, src, err)
	}
	if err := s.Delete(KeyTelegramBotToken); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(KeyTelegramBotToken); err != nil {
		t.Errorf("deleting a missing key should be nil, got %v", err)
	}
	if _, _, err := s.Get(KeyTelegramBotToken); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: err = %v", err)
	}
}

func TestDeleteUnavailable(t *testing.T) {
	b := newFake()
	b.err = errors.New("boom")
	if err := NewWith(b, fakeEnv(nil)).Delete(KeySlackBotToken); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestAvailableOK(t *testing.T) {
	b := newFake()
	s := NewWith(b, fakeEnv(nil))
	if err := s.Available(); err != nil {
		t.Fatalf("Available() = %v", err)
	}
	if len(b.items) != 0 {
		t.Errorf("probe key must be removed, left %v", b.items)
	}
}

func TestAvailableLinuxHint(t *testing.T) {
	old := goos
	goos = "linux"
	t.Cleanup(func() { goos = old })

	b := newFake()
	b.err = errors.New("The name org.freedesktop.secrets was not provided")
	err := NewWith(b, fakeEnv(nil)).Available()
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"Secret Service", "gnome-keyring", "KWallet", "WSL", "HOOKBELL_"} {
		if !strings.Contains(msg, want) {
			t.Errorf("linux message missing %q: %s", want, msg)
		}
	}
}

func TestAvailableNonLinuxHint(t *testing.T) {
	old := goos
	goos = "darwin"
	t.Cleanup(func() { goos = old })

	b := newFake()
	b.setErr = errors.New("denied")
	err := NewWith(b, fakeEnv(nil)).Available()
	if err == nil || strings.Contains(err.Error(), "Secret Service") {
		t.Errorf("non-linux message should not mention Secret Service: %v", err)
	}
}

// The default backend wraps go-keyring. The mock keeps the real OS keychain untouched.
func TestDefaultBackendWithMock(t *testing.T) {
	for _, k := range []string{"HOOKBELL_SLACK_BOT_TOKEN", "HOOKBELL_SLACK_WEBHOOK_URL", "HOOKBELL_TELEGRAM_BOT_TOKEN"} {
		t.Setenv(k, "")
	}
	keyring.MockInit()
	s := New()
	if _, _, err := s.Get(KeySlackBotToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key: err = %v, want ErrNotFound", err)
	}
	if err := s.Set(KeySlackBotToken, "xoxb-test-token-value"); err != nil {
		t.Fatal(err)
	}
	if v, src, err := s.Get(KeySlackBotToken); err != nil || v != "xoxb-test-token-value" || src != SourceKeychain {
		t.Fatalf("got (%q, %q, %v)", v, src, err)
	}
	if err := s.Available(); err != nil {
		t.Fatalf("Available with mock: %v", err)
	}
	if err := s.Delete(KeySlackBotToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(KeySlackBotToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestMask(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", "(not set)"},
		{"short", "****"},
		{"elevenchars", "****"},
		{"xoxb-1234567890-abcdef", "xoxb…(22 chars)"},
		{"123456789:AAHfVeryLongTelegramTokenXYZ", "1234…(38 chars)"},
		{"https://hooks.slack.com/services/T000/B000/SUPERSECRETPATH", "https://hooks.slack.com/…"},
		{"http://example.test:8080/a/b?token=zzz", "http://example.test:8080/…"},
		{"https://", "****"},
	}
	for _, c := range cases {
		got := Mask(c.in)
		if got != c.want {
			t.Errorf("Mask(%q) = %q, want %q", c.in, got, c.want)
		}
		if strings.Contains(got, "SUPERSECRET") || strings.Contains(got, "XYZ") {
			t.Errorf("Mask leaked secret: %q", got)
		}
	}
}

func TestMaskMultibyte(t *testing.T) {
	in := strings.Repeat("é", 15)
	want := fmt.Sprintf("%s…(15 chars)", strings.Repeat("é", 4))
	if got := Mask(in); got != want {
		t.Errorf("Mask = %q, want %q", got, want)
	}
}
