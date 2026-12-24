// Package netguard keeps outgoing connections to addresses users give away
// from the network of the server. Without it, a user who types the address
// of a storage service could make lightness reach its loopback interface,
// the private network it sits in, or the metadata service of its cloud.
//
// The check applies when the connection opens, to the address actually
// dialled: the name is resolved, every address it gives is checked, and the
// connection goes to a checked address, which the dialer checks once more
// before connecting. A name that answers with a public address when a form
// is saved and with a private one when the connection opens (DNS rebinding)
// is therefore refused.
package netguard

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	sdknetguard "github.com/bornholm/lightness/sdk/plugin/netguard"
)

// ErrForbiddenAddress is returned for a connection to an address the guard
// refuses.
var ErrForbiddenAddress = sdknetguard.ErrForbiddenAddress

// Check returns ErrForbiddenAddress for an address outside the public
// Internet, see the netguard package of the SDK.
func Check(addr netip.Addr) error {
	return sdknetguard.Check(addr)
}

// Guard builds the HTTP client of connections to addresses users give. Its
// zero value refuses every address outside the public Internet.
type Guard struct {
	// AllowedHosts are host names or IP addresses the operator admits even
	// when they resolve to an internal address. They are compared without
	// case and without port.
	AllowedHosts []string
	// Lookup resolves a host name. Nil uses the resolver of the system.
	// Tests replace it to play a name that changes its answer.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// TLS configures the TLS client, nil for the system defaults. Tests
	// give the certificate of their server here.
	TLS *tls.Config
	// PlainHTTP admits requests without TLS to the allowed hosts, and to
	// them only: a service inside the network of the operator may not
	// have a certificate. Every other host still needs HTTPS.
	PlainHTTP bool

	// dial replaces the dialer of checked addresses, in the tests of this
	// package.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)

	once      sync.Once
	transport *http.Transport
}

func (g *Guard) dialer() *sdknetguard.Dialer {
	return &sdknetguard.Dialer{AllowedHosts: g.AllowedHosts, Lookup: g.Lookup, Dial: g.dial}
}

func (g *Guard) allowed(host string) bool {
	return g.dialer().Allowed(host)
}

// DialContext opens a connection to addr, "host:port", if the host is
// admitted or if every address it resolves to is public.
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return g.dialer().DialContext(ctx, network, addr)
}

// Transport returns the transport of guarded connections, shared by every
// client of the guard. It never goes through a proxy: the address checked
// must be the one connected to. It refuses any request that is not HTTPS.
func (g *Guard) Transport() http.RoundTripper {
	g.once.Do(func() {
		g.transport = &http.Transport{
			Proxy:             nil,
			DialContext:       g.DialContext,
			TLSClientConfig:   g.tlsConfig(),
			ForceAttemptHTTP2: true,
			MaxIdleConns:      100,
			// As many as a scan of a WebDAV location sends at once, scanRequests
			// in the webdav connector.
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
		}
	})

	return httpsOnly{next: g.transport, guard: g}
}

func (g *Guard) tlsConfig() *tls.Config {
	if g.TLS != nil {
		config := g.TLS.Clone()
		config.MinVersion = max(config.MinVersion, tls.VersionTLS12)

		return config
	}

	return &tls.Config{MinVersion: tls.VersionTLS12}
}

// Client returns an HTTP client on the guarded transport that follows a
// redirect only within the origin of the request that got it.
func (g *Guard) Client() *http.Client {
	return &http.Client{
		Transport: g.Transport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}

			first := via[0].URL
			if req.URL.Scheme != first.Scheme || !strings.EqualFold(req.URL.Host, first.Host) {
				return errors.Errorf("refusing a redirect from %s to another origin", first.Host)
			}

			return nil
		},
	}
}

// httpsOnly refuses a request in clear: the secrets of the user go with it.
// With PlainHTTP, a host the operator admitted is the exception.
type httpsOnly struct {
	next  http.RoundTripper
	guard *Guard
}

func (h httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	plain := req.URL.Scheme == "http" && h.guard.PlainHTTP && h.guard.allowed(req.URL.Hostname())

	if req.URL.Scheme != "https" && !plain {
		if req.Body != nil {
			_ = req.Body.Close()
		}

		return nil, errors.Errorf("refusing to connect to %s without HTTPS", req.URL.Host)
	}

	return h.next.RoundTrip(req)
}
