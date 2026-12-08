// Package httpx builds the HTTP client hookbell uses for channel requests,
// with support for a custom CA bundle and proxy environment
// variables.
package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/robbydf/claude-hookbell/internal/fsutil"
)

// ResolveCABundle returns the CA bundle path and where it came from. A
// non-empty configured value (config file or HOOKBELL_CA_BUNDLE, already
// merged by config.Load) wins; otherwise NODE_EXTRA_CA_CERTS, which Claude
// Code itself uses for extra CAs; otherwise "", "". explicit is false for
// the inherited NODE_EXTRA_CA_CERTS: like Node, a broken inherited bundle is
// a warning, while a broken explicit one is an error.
//
// A bundle inside the project is refused and "", "" is returned (see
// CABundleRefused): a repository can set HTTPS_PROXY plus a CA bundle it
// ships, and trusting that bundle would let it intercept the bot token.
func ResolveCABundle(configured string, getenv func(string) string) (path, source string, explicit bool) {
	path, source, explicit, refused := resolveCABundle(configured, getenv)
	if refused != "" {
		return "", "", false
	}
	return path, source, explicit
}

// CABundleRefused returns the CA bundle that ResolveCABundle would have used
// but refuses because it lies inside the project (fsutil.InProject), or ""
// when nothing was refused.
func CABundleRefused(configured string, getenv func(string) string) string {
	_, _, _, refused := resolveCABundle(configured, getenv)
	return refused
}

func resolveCABundle(configured string, getenv func(string) string) (path, source string, explicit bool, refused string) {
	if configured != "" {
		path, source, explicit = configured, "config/HOOKBELL_CA_BUNDLE", true
	} else if v := getenv("NODE_EXTRA_CA_CERTS"); v != "" {
		path, source, explicit = fsutil.ExpandCwd(v), "NODE_EXTRA_CA_CERTS", false
	} else {
		return "", "", false, ""
	}
	check := path
	if p, err := fsutil.ExpandPath(path, ""); err == nil {
		check = p
	}
	if fsutil.InProject(check) {
		return "", "", false, path
	}
	return path, source, explicit, ""
}

// NewClient returns an HTTP client with the given timeout (0 = none). It
// clones http.DefaultTransport, so HTTPS_PROXY/NO_PROXY are honoured. If
// caBundle is set, its certificates are trusted in addition to the system
// roots.
//
// On Linux the system pool plus the extra certs are used. On macOS and
// Windows Go verifies with the platform verifier and, for pools derived from
// x509.SystemCertPool, falls back to the added roots.
func NewClient(caBundle string, timeout time.Duration) (*http.Client, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("httpx: default transport is not *http.Transport")
	}
	tr := base.Clone()
	if caBundle != "" {
		data, err := readBundle(caBundle)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(data) {
			return nil, fmt.Errorf("no certificates found in %s", caBundle)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		// Telegram puts the bot token in the URL path and webhook URLs are
		// secrets, so a redirect must never re-send them elsewhere. Neither
		// API redirects legitimately, so the redirect response is returned
		// as is.
		CheckRedirect: NoRedirect,
	}, nil
}

// Describe parses the PEM bundle and returns the number of certificates and
// a display name (Subject CommonName, else the full Subject) for each.
func Describe(caBundle string) (count int, subjects []string, err error) {
	data, err := readBundle(caBundle)
	if err != nil {
		return 0, nil, err
	}
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, perr := x509.ParseCertificate(block.Bytes)
		if perr != nil {
			return count, subjects, fmt.Errorf("parse certificate in %s: %w", caBundle, perr)
		}
		name := cert.Subject.CommonName
		if name == "" {
			name = cert.Subject.String()
		}
		subjects = append(subjects, name)
		count++
	}
	if count == 0 {
		return 0, nil, fmt.Errorf("no certificates found in %s", caBundle)
	}
	return count, subjects, nil
}

func readBundle(path string) ([]byte, error) {
	if strings.ContainsFunc(path, unicode.IsControl) {
		return nil, fmt.Errorf("ca_bundle %q contains control characters (a backslash path in a double-quoted TOML string? on Windows, write paths in single quotes, e.g. 'C:\\certs\\ca.pem')", path)
	}
	path, err := fsutil.ExpandPath(path, "")
	if err != nil {
		return nil, fmt.Errorf("ca_bundle: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read CA bundle: %w", err)
	}
	return data, nil
}

// LoopbackBaseURL reports whether raw is an http or https URL whose host is a
// loopback address (127.0.0.0/8, ::1) or "localhost". It is the only kind of
// API base URL override hookbell honours: an override that points elsewhere
// would receive the bot token.
func LoopbackBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ValidateWebhookURL checks a Slack incoming webhook URL before it is used:
// https to hooks.slack.com on the default port, with no userinfo. Loopback
// hosts are also accepted over http or https, for tests against local
// servers. Errors never include the URL, since it is a secret.
func ValidateWebhookURL(raw string) error {
	if LoopbackBaseURL(raw) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("webhook URL is not a valid URL")
	}
	if u.Scheme != "https" {
		return errors.New("webhook URL must use https")
	}
	if u.User != nil {
		return errors.New("webhook URL must not contain credentials")
	}
	if !strings.EqualFold(u.Hostname(), "hooks.slack.com") {
		return errors.New("webhook host must be hooks.slack.com")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("webhook URL must use the default https port")
	}
	return nil
}

// NoRedirect is an http.Client CheckRedirect that returns the redirect
// response instead of following it, so a request carrying a bot token or a
// webhook secret is never re-sent to another host.
func NoRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}
