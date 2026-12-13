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
	"syscall"
	"time"

	"github.com/pkg/errors"
)

// ErrForbiddenAddress is returned for a connection to an address the guard
// refuses.
var ErrForbiddenAddress = errors.New("address not reachable from lightness")

// blocked lists the ranges that are not the public Internet: loopback,
// private, link-local (with the cloud metadata service at 169.254.169.254),
// shared address space (CGNAT, with 100.100.100.200 of some clouds),
// documentation, benchmarking, multicast, reserved, and their IPv6
// counterparts (unique local addresses hold fd00:ec2::254).
var blocked = func() []netip.Prefix {
	var prefixes []netip.Prefix

	for _, cidr := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}

	return prefixes
}()

var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// Check returns ErrForbiddenAddress for an address outside the public
// Internet. An IPv6 address that carries an IPv4 address (mapped, NAT64,
// 6to4) is judged on the IPv4 address it carries.
func Check(addr netip.Addr) error {
	addr = addr.Unmap()

	if !addr.IsValid() {
		return errors.WithStack(ErrForbiddenAddress)
	}

	if addr.Is6() {
		raw := addr.As16()

		switch {
		case nat64.Contains(addr):
			return Check(netip.AddrFrom4([4]byte(raw[12:16])))
		case sixToFour.Contains(addr):
			return Check(netip.AddrFrom4([4]byte(raw[2:6])))
		}
	}

	for _, prefix := range blocked {
		if prefix.Contains(addr) {
			return errors.Wrapf(ErrForbiddenAddress, "%s is not a public address", addr)
		}
	}

	return nil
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

func (g *Guard) allowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))

	for _, allowed := range g.AllowedHosts {
		if strings.ToLower(strings.TrimSuffix(strings.TrimSpace(allowed), ".")) == host {
			return true
		}
	}

	return false
}

func (g *Guard) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}

	if g.Lookup != nil {
		return g.Lookup(ctx, host)
	}

	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)

	return addrs, errors.WithStack(err)
}

// control checks the address the socket is about to connect to. It is the
// last lock: whatever resolved the name, this is the address used.
func control(_ string, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errors.WithStack(ErrForbiddenAddress)
	}

	return Check(ap.Addr())
}

// DialContext opens a connection to addr, "host:port", if the host is
// admitted or if every address it resolves to is public.
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

	if g.allowed(host) {
		conn, err := dialer.DialContext(ctx, network, addr)

		return conn, errors.WithStack(err)
	}

	addrs, err := g.lookup(ctx, host)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot resolve %s", host)
	}
	if len(addrs) == 0 {
		return nil, errors.Errorf("cannot resolve %s", host)
	}

	// Every address must be public: a name that mixes a public and a
	// private address would otherwise reach the private one on a retry.
	for _, a := range addrs {
		if err := Check(a); err != nil {
			return nil, errors.Wrapf(ErrForbiddenAddress, "%s resolves to an address that is not public", host)
		}
	}

	dialer.Control = control

	dial := dialer.DialContext
	if g.dial != nil {
		dial = g.dial
	}

	var last error

	for _, a := range addrs {
		conn, err := dial(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}

		last = err
	}

	return nil, errors.WithStack(last)
}

// Transport returns the transport of guarded connections, shared by every
// client of the guard. It never goes through a proxy: the address checked
// must be the one connected to. It refuses any request that is not HTTPS.
func (g *Guard) Transport() http.RoundTripper {
	g.once.Do(func() {
		g.transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           g.DialContext,
			TLSClientConfig:       g.tlsConfig(),
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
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
