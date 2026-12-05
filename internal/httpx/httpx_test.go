package httpx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newServerAndCA(t *testing.T) (url, caPath string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	caPath = filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return srv.URL, caPath
}

func TestNewClientWithBundle(t *testing.T) {
	url, ca := newServerAndCA(t)
	c, err := NewClient(ca, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout != 5*time.Second {
		t.Errorf("timeout %v", c.Timeout)
	}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET with bundle: %v", err)
	}
	_ = resp.Body.Close()
}

func TestNewClientWithoutBundleFails(t *testing.T) {
	url, _ := newServerAndCA(t)
	c, err := NewClient("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(url)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected x509 error")
	}
	var ua x509.UnknownAuthorityError
	if !strings.Contains(err.Error(), "x509") && !strings.Contains(err.Error(), ua.Error()) {
		t.Errorf("want x509 unknown authority error, got %v", err)
	}
}

func TestNewClientBadBundles(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("not a pem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClient(empty, 0); err == nil || !strings.Contains(err.Error(), "no certificates found in "+empty) {
		t.Errorf("empty bundle: %v", err)
	}
	if _, err := NewClient(filepath.Join(t.TempDir(), "missing.pem"), 0); err == nil {
		t.Error("missing file: want error")
	}
}

func TestProxyFromEnvironmentKept(t *testing.T) {
	_, ca := newServerAndCA(t)
	for _, bundle := range []string{"", ca} {
		c, err := NewClient(bundle, 0)
		if err != nil {
			t.Fatal(err)
		}
		tr, ok := c.Transport.(*http.Transport)
		if !ok || tr.Proxy == nil {
			t.Errorf("bundle %q: proxy not preserved", bundle)
		}
		if c.Timeout != 0 {
			t.Errorf("timeout %v", c.Timeout)
		}
	}
}

func TestResolveCABundle(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	a, n := filepath.Join(t.TempDir(), "a.pem"), filepath.Join(t.TempDir(), "n.pem")
	if p, s, ex := ResolveCABundle(a, env(map[string]string{"NODE_EXTRA_CA_CERTS": n})); p != a || s != "config/HOOKBELL_CA_BUNDLE" || !ex {
		t.Errorf("configured: %q %q %v", p, s, ex)
	}
	if p, s, ex := ResolveCABundle("", env(map[string]string{"NODE_EXTRA_CA_CERTS": n})); p != n || s != "NODE_EXTRA_CA_CERTS" || ex {
		t.Errorf("node: %q %q %v", p, s, ex)
	}
	if p, s, ex := ResolveCABundle("", env(nil)); p != "" || s != "" || ex {
		t.Errorf("none: %q %q %v", p, s, ex)
	}
}

func TestDescribe(t *testing.T) {
	_, ca := newServerAndCA(t)
	n, subj, err := Describe(ca)
	if err != nil || n != 1 || len(subj) != 1 || subj[0] != "Test Root CA" {
		t.Errorf("got %d %v %v", n, subj, err)
	}
	if _, _, err := Describe(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Error("missing: want error")
	}
}

func TestTildeExpansion(t *testing.T) {
	_, ca := newServerAndCA(t)
	home := filepath.Dir(ca)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := NewClient("~/"+filepath.Base(ca), 0); err != nil {
		t.Errorf("tilde: %v", err)
	}
}

func TestTildeBackslashExpansion(t *testing.T) {
	_, ca := newServerAndCA(t)
	home := filepath.Dir(ca)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := NewClient(`~\`+filepath.Base(ca), 0); err != nil {
		t.Errorf("tilde-backslash: %v", err)
	}
}

func TestControlCharactersInBundlePathRejected(t *testing.T) {
	// "C:\tools\new.pem" in a double-quoted TOML string decodes with a tab.
	_, err := NewClient("C:\tools\new.pem", 0)
	if err == nil || !strings.Contains(err.Error(), "control characters") || !strings.Contains(err.Error(), "single quotes") {
		t.Errorf("err = %v", err)
	}
}

func TestLoopbackBaseURL(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:8080":          true,
		"http://127.1.2.3/x":             true,
		"http://[::1]:9":                 true,
		"https://localhost:1":            true,
		"http://LOCALHOST":               true,
		"https://api.telegram.org":       false,
		"https://evil.example.net":       false,
		"http://127.0.0.1.evil.example/": false,
		"http://localhost.evil.example/": false,
		"http://127.0.0.1@evil.example/": false,
		"http://user:pw@127.0.0.1/":      false,
		"http://10.0.0.1/":               false,
		"http://0.0.0.0/":                false,
		"ftp://127.0.0.1/":               false,
		"127.0.0.1:8080":                 false,
		"":                               false,
	} {
		if got := LoopbackBaseURL(u); got != want {
			t.Errorf("LoopbackBaseURL(%q) = %v, want %v", u, got, want)
		}
	}
}
