// Package state is a small file-locked JSON store shared by concurrent hook
// processes: turn start times, session titles, dedupe and rate-limit records,
// sent-message references, and pending two-way reply requests.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/robbydf/claude-hookbell/internal/fsutil"
)

// MaxAge is how long entries are kept before Prune removes them.
const MaxAge = 24 * time.Hour

// maxMessages is how many MessageRecords Prune keeps.
const maxMessages = 200

// maxEntries caps Pending, Dedupe, TurnStarts and Sends so a flood of distinct
// keys cannot grow the state file without bound; the oldest entries go first.
const maxEntries = 1000

// SessionTitle is a cached custom session title.
type SessionTitle struct {
	Title string    `json:"title"`
	Seen  time.Time `json:"seen"`
}

// MessageRecord maps a delivered message back to its session.
type MessageRecord struct {
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	Channel   string    `json:"channel"`
	ChatID    string    `json:"chat_id"`
	MessageID string    `json:"message_id"`
	Time      time.Time `json:"time"`
}

// Channel names used in Answer.Channel.
const (
	ChannelTelegram = "telegram"
	ChannelSlack    = "slack"
)

// Answer is a phone reply accepted for a pending request.
type Answer struct {
	Choice string    `json:"choice"`
	By     int64     `json:"by"`              // Telegram user ID (Channel telegram)
	ByID   string    `json:"by_id,omitempty"` // Slack user ID (Channel slack)
	At     time.Time `json:"at"`
	// Channel is where the answer came from: ChannelTelegram or ChannelSlack.
	// Empty means Telegram (answers written before Slack existed).
	Channel string `json:"channel,omitempty"`
}

// Via returns the channel the answer came from.
func (a Answer) Via() string {
	if a.Channel == "" {
		return ChannelTelegram
	}
	return a.Channel
}

// SlackMessage is the Slack half of a pending request: the message that was
// sent, and the authorization of the process that sent it. A tap is accepted
// only from a user in AllowedUsers, in AuthChannel, on the message Channel/TS.
// Blocks (the sent Block Kit message, kept so any process can edit it) and
// Fallback are cleared once the request is resolved.
type SlackMessage struct {
	Channel      string          `json:"channel"` // channel ID of the sent message (from the API response)
	TS           string          `json:"ts"`
	Blocks       json.RawMessage `json:"blocks,omitempty"`
	Fallback     string          `json:"fallback,omitempty"`
	AuthChannel  string          `json:"auth_channel"` // the configured channel
	AllowedUsers []string        `json:"allowed_users,omitempty"`
}

// Request resolutions.
const (
	ResolvedPhone    = "phone"
	ResolvedTerminal = "terminal"
	ResolvedExpired  = "expired"
)

// PendingRequest is a permission, question or plan prompt whose hook process
// is waiting for a phone answer. Text (the sent message, kept so any process
// can edit it) is cleared once the request is resolved.
type PendingRequest struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	Tool      string    `json:"tool"`
	InputHash string    `json:"input_hash"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	ChatID    string    `json:"chat_id"`
	MessageID string    `json:"message_id"`
	Text      string    `json:"text,omitempty"`
	Options   int       `json:"options,omitempty"` // number of answer buttons of a question

	// AllowedUsers and AuthChatID are the authorization of this request, taken
	// from the configuration of the process that created it. Whichever process
	// polls Telegram accepts a tap only from a user in both its own list and
	// this one, in the chat both name.
	AllowedUsers []int64 `json:"allowed_users,omitempty"`
	AuthChatID   int64   `json:"auth_chat_id,omitempty"`
	Answer       *Answer `json:"answer,omitempty"`
	Resolved     string  `json:"resolved,omitempty"` // "", phone, terminal or expired

	// Slack is the request's Slack message; nil when it was not sent there.
	// The Telegram fields above are empty when it was not sent to Telegram.
	Slack *SlackMessage `json:"slack,omitempty"`
}

// DropText forgets the stored message bodies, which are kept only while a tap
// can still be accepted.
func (r *PendingRequest) DropText() {
	r.Text = ""
	if r.Slack != nil {
		r.Slack.Blocks, r.Slack.Fallback = nil, ""
	}
}

// HasText reports whether any message body is still stored.
func (r PendingRequest) HasText() bool {
	return r.Text != "" || (r.Slack != nil && (len(r.Slack.Blocks) > 0 || r.Slack.Fallback != ""))
}

// AnswerAllowed reports whether the stored answer comes from a user that the
// request itself allows. Only the dispatcher writes answers, and it checks the
// request's own list; anything else was written by hand.
func (r PendingRequest) AnswerAllowed() bool {
	a := r.Answer
	if a == nil {
		return false
	}
	switch a.Via() {
	case ChannelTelegram:
		return slices.Contains(r.AllowedUsers, a.By)
	case ChannelSlack:
		return r.Slack != nil && a.ByID != "" && slices.Contains(r.Slack.AllowedUsers, a.ByID)
	}
	return false
}

// State is the persisted document.
type State struct {
	TurnStarts    map[string]time.Time    `json:"turn_starts"`
	SessionTitles map[string]SessionTitle `json:"session_titles"`
	Dedupe        map[string]time.Time    `json:"dedupe"`
	Sends         []time.Time             `json:"sends"`
	Messages      []MessageRecord         `json:"messages"`

	// Two-way replies.
	Pending        map[string]PendingRequest `json:"pending"`
	TelegramOffset int64                     `json:"telegram_offset"` // next getUpdates offset
	TelegramBotID  string                    `json:"telegram_bot_id"` // bot the offset belongs to

	// RespondSeen is when the PermissionRequest respond hook last ran with
	// replies active. It proves the hook is wired up, which decides whether
	// the legacy permission, question and plan alerts may be suppressed. It
	// is not pruned.
	RespondSeen time.Time `json:"respond_seen"`
}

// RespondFresh is how recently the respond hook must have run for the legacy
// alerts to stay suppressed.
const RespondFresh = 7 * 24 * time.Hour

// RespondActive reports whether the respond hook ran within RespondFresh of now.
func (s State) RespondActive(now time.Time) bool {
	return !s.RespondSeen.IsZero() && now.Sub(s.RespondSeen) < RespondFresh
}

func (s *State) init() {
	if s.TurnStarts == nil {
		s.TurnStarts = map[string]time.Time{}
	}
	if s.SessionTitles == nil {
		s.SessionTitles = map[string]SessionTitle{}
	}
	if s.Dedupe == nil {
		s.Dedupe = map[string]time.Time{}
	}
	if s.Pending == nil {
		s.Pending = map[string]PendingRequest{}
	}
}

// Prune drops entries older than maxAge (use MaxAge for the default) and
// keeps only the most recent 200 messages.
func (s *State) Prune(now time.Time, maxAge time.Duration) {
	s.init()
	cutoff := now.Add(-maxAge)
	for k, t := range s.TurnStarts {
		if t.Before(cutoff) {
			delete(s.TurnStarts, k)
		}
	}
	for k, v := range s.SessionTitles {
		if v.Seen.Before(cutoff) {
			delete(s.SessionTitles, k)
		}
	}
	for k, t := range s.Dedupe {
		if t.Before(cutoff) {
			delete(s.Dedupe, k)
		}
	}
	for k, p := range s.Pending {
		if p.Created.Before(cutoff) {
			delete(s.Pending, k)
			continue
		}
		// The message text is kept only while a tap can still be accepted; a
		// request whose hook was killed before it cleaned up must not keep it.
		if p.HasText() && (p.Resolved != "" || !now.Before(p.Expires)) {
			p.DropText()
			s.Pending[k] = p
		}
	}
	s.Sends = filterTimes(s.Sends, cutoff)
	if len(s.Sends) > maxEntries {
		s.Sends = s.Sends[len(s.Sends)-maxEntries:]
	}
	capMap(s.TurnStarts, maxEntries, func(t time.Time) time.Time { return t })
	capMap(s.Dedupe, maxEntries, func(t time.Time) time.Time { return t })
	capMap(s.Pending, maxEntries, func(p PendingRequest) time.Time { return p.Created })
	var msgs []MessageRecord
	for _, m := range s.Messages {
		if !m.Time.Before(cutoff) {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	s.Messages = msgs
}

// capMap deletes the entries with the oldest age until at most n remain.
func capMap[V any](m map[string]V, n int, age func(V) time.Time) {
	if len(m) <= n {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return age(m[a]).Compare(age(m[b])) })
	for _, k := range keys[:len(keys)-n] {
		delete(m, k)
	}
}

func filterTimes(ts []time.Time, cutoff time.Time) []time.Time {
	var out []time.Time
	for _, t := range ts {
		if !t.Before(cutoff) {
			out = append(out, t)
		}
	}
	return out
}

// Store is a file-backed State guarded by a lock file.
type Store struct {
	dir string
}

// ErrNoCacheDir means there is no per-user cache directory to keep state in.
var ErrNoCacheDir = errors.New("no per-user cache directory (os.UserCacheDir failed)")

// ResolveDir returns the state directory: $HOOKBELL_STATE_DIR, else
// os.UserCacheDir()/hookbell/state. It never falls back to the shared
// temporary directory: without a per-user cache directory (and without a
// usable HOOKBELL_STATE_DIR) it returns ErrNoCacheDir.
//
// A repository's .claude/settings.json can set environment variables for hook
// processes, so a HOOKBELL_STATE_DIR that lies inside the project is ignored
// (the default is used instead) and ignored describes why; it is "" otherwise.
func ResolveDir() (dir, ignored string, err error) {
	if d := os.Getenv("HOOKBELL_STATE_DIR"); d != "" {
		d = fsutil.ExpandCwd(d)
		if !fsutil.InProject(d) {
			return d, "", nil
		}
		ignored = "HOOKBELL_STATE_DIR points into the project directory and is ignored"
	}
	base, cerr := os.UserCacheDir()
	if cerr != nil || base == "" {
		return "", ignored, ErrNoCacheDir
	}
	return filepath.Join(base, "hookbell", "state"), ignored, nil
}

// Dir returns the default state directory (see ResolveDir), or "" when there
// is none. A Store opened on "" fails every operation with ErrNoCacheDir.
func Dir() string {
	d, _, _ := ResolveDir()
	return d
}

// IgnoredEnvReason is the reason HOOKBELL_STATE_DIR was ignored, or "".
func IgnoredEnvReason() string {
	_, ignored, _ := ResolveDir()
	return ignored
}

// ReplyStore opens the state directory for two-way replies, which need a
// directory only this user controls. It refuses a directory that fails
// CheckTrusted.
func ReplyStore() (*Store, error) {
	dir, _, err := ResolveDir()
	if err != nil {
		return nil, err
	}
	st := Open(dir)
	if err := st.CheckTrusted(); err != nil {
		return nil, err
	}
	return st, nil
}

// Path returns the directory of the store.
func (s *Store) Path() string { return s.dir }

// Lock is an advisory file lock (the methods of *flock.Flock that hookbell
// uses). A lock created by NewLock refuses to operate through a symlink.
type Lock interface {
	Lock() error
	RLock() error
	TryLock() (bool, error)
	Unlock() error
}

// NewLock returns a lock on path that refuses to follow a symlink at path: on
// unix the file is opened with O_NOFOLLOW, on Windows the path is checked with
// Lstat before every acquisition (a small race remains there).
func NewLock(path string) Lock { return newLock(path) }

// checkRealDir fails when dir is a symlink or other reparse point, or is not a
// directory. It is the part of the state directory trust check that applies on
// every platform.
func checkRealDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.IsDir() {
		return fmt.Errorf("directory %s is not a real directory (symlink or file)", filepath.Base(dir))
	}
	return nil
}

// Open returns a Store rooted at dir (use Dir() for the default). The
// directory is created lazily.
func Open(dir string) *Store { return &Store{dir: dir} }

// OpenDefault is Open(Dir()); without a state directory the store reports
// ErrNoCacheDir from Update and Read.
func OpenDefault() *Store { return Open(Dir()) }

func (s *Store) file() string { return filepath.Join(s.dir, "state.json") }

// Update locks the store, loads the state, calls fn, and (if fn returns nil)
// prunes and atomically writes it back. A corrupt file is treated as empty.
func (s *Store) Update(fn func(*State) error) error {
	if s.dir == "" {
		return ErrNoCacheDir
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	lock := newLock(filepath.Join(s.dir, "state.lock"))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()

	st := s.load()
	if err := fn(&st); err != nil {
		return err
	}
	st.Prune(time.Now(), MaxAge)
	return s.save(st)
}

// Read returns a snapshot of the state without modifying it.
func (s *Store) Read() (State, error) {
	if s.dir == "" {
		return State{}, ErrNoCacheDir
	}
	if _, err := os.Stat(s.dir); errors.Is(err, fs.ErrNotExist) {
		var st State
		st.init()
		return st, nil
	}
	lock := newLock(filepath.Join(s.dir, "state.lock"))
	if err := lock.RLock(); err != nil {
		return State{}, err
	}
	defer func() { _ = lock.Unlock() }()
	return s.load(), nil
}

func (s *Store) load() State {
	var st State
	if data, err := os.ReadFile(s.file()); err == nil {
		if json.Unmarshal(data, &st) != nil {
			st = State{} // corrupt: start fresh
		}
	}
	st.init()
	return st
}

func (s *Store) save(st State) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "state-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsutil.Rename(tmp.Name(), s.file())
}
