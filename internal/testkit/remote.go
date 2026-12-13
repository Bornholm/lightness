package testkit

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/netguard"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	xwebdav "golang.org/x/net/webdav"
)

// WebDAV is a WebDAV server over HTTPS on the loopback interface, with Basic
// authentication. It records the Authorization headers it receives, so a
// test can tell which secret reached it.
type WebDAV struct {
	URL      string
	Dir      string
	Username string
	Password string
	server   *httptest.Server

	mu       sync.Mutex
	requests int
}

// NewWebDAV starts a WebDAV server on an empty directory.
func NewWebDAV(t *testing.T, username, password string) *WebDAV {
	t.Helper()

	dav := &WebDAV{Dir: t.TempDir(), Username: username, Password: password}
	handler := &xwebdav.Handler{FileSystem: xwebdav.Dir(dav.Dir), LockSystem: xwebdav.NewMemLS()}

	dav.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dav.mu.Lock()
		dav.requests++
		dav.mu.Unlock()

		u, p, ok := r.BasicAuth()
		if !ok || u != dav.Username || p != dav.Password {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(dav.server.Close)

	dav.URL = dav.server.URL + "/lightness/"

	return dav
}

// Requests returns how many requests the server received.
func (d *WebDAV) Requests() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.requests
}

// TLS returns a configuration that trusts the test certificate, the same
// for every server httptest starts.
func (d *WebDAV) TLS() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(d.server.Certificate())

	return &tls.Config{RootCAs: pool}
}

// S3 is an S3 service over HTTPS on the loopback interface, holding one
// empty bucket named "lightness".
type S3 struct {
	// Endpoint is the host and port, without scheme.
	Endpoint string
	Backend  *s3mem.Backend
	server   *httptest.Server
}

// NewS3 starts an S3 service in memory.
func NewS3(t *testing.T) *S3 {
	t.Helper()

	backend := s3mem.New()
	if err := backend.CreateBucket("lightness"); err != nil {
		t.Fatalf("%+v", err)
	}

	server := httptest.NewTLSServer(gofakes3.New(backend).Server())
	t.Cleanup(server.Close)

	return &S3{Endpoint: strings.TrimPrefix(server.URL, "https://"), Backend: backend, server: server}
}

// TLS returns a configuration that trusts the test certificate.
func (s *S3) TLS() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(s.server.Certificate())

	return &tls.Config{RootCAs: pool}
}

// LoopbackGuard is the network guard of a test: it admits the loopback
// address the fake services listen on, as LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS
// would, and trusts their certificate.
func LoopbackGuard(config *tls.Config) *netguard.Guard {
	return &netguard.Guard{AllowedHosts: []string{"127.0.0.1"}, TLS: config}
}
