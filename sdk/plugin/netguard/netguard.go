// Package netguard keeps outgoing connections away from the network a
// program runs in: its loopback interface, the private network around it,
// the metadata service of its cloud. A plugin that reaches the Internet for
// its users dials through a Dialer, and so does the lightness server for the
// addresses its users give.
//
// The check applies when the connection opens, to the address actually
// dialled: the name is resolved, every address it gives is checked, and the
// connection goes to a checked address, which the dialer checks once more
// before connecting. A name that answers with a public address at first and
// with a private one when the connection opens (DNS rebinding) is refused.
package netguard

import (
	"context"
	"net"
	"net/netip"
	"strings"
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

	// A prefix never contains an address with a zone: such an address would
	// pass every check below. A zone only makes sense on a local link.
	if !addr.IsValid() || addr.Zone() != "" {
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

// Dialer opens connections to public addresses only. Its zero value refuses
// every address outside the public Internet.
type Dialer struct {
	// AllowedHosts are host names or IP addresses the operator admits even
	// when they resolve to an internal address, such as a search service in
	// the network of the server. They compare without case and without port.
	AllowedHosts []string
	// Lookup resolves a host name. Nil uses the resolver of the system.
	// Tests replace it to play a name that changes its answer.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial replaces the dialer of checked addresses, for tests. Nil uses a
	// net.Dialer that checks the address once more before connecting.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Timeout bounds the opening of a connection. Zero means 30 seconds.
	Timeout time.Duration
	// Resolver resolves host names when Lookup is nil. Nil means the
	// resolver of the system. A plugin uses TCPResolver.
	Resolver *net.Resolver
}

func (d *Dialer) resolver() *net.Resolver {
	if d.Resolver != nil {
		return d.Resolver
	}

	return net.DefaultResolver
}

// Allowed tells whether the operator admitted host.
func (d *Dialer) Allowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))

	for _, allowed := range d.AllowedHosts {
		if strings.ToLower(strings.TrimSuffix(strings.TrimSpace(allowed), ".")) == host {
			return true
		}
	}

	return false
}

func (d *Dialer) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}

	if d.Lookup != nil {
		return d.Lookup(ctx, host)
	}

	addrs, err := d.resolver().LookupNetIP(ctx, "ip", host)

	return addrs, errors.WithStack(err)
}

// TCPResolver resolves names over TCP, to the servers of /etc/resolv.conf. A
// plugin with network access may open TCP sockets only: UDP would reach any
// port of any host, out of reach of the ports its descriptor lists.
var TCPResolver = &net.Resolver{
	PreferGo: true,
	Dial: func(ctx context.Context, _, address string) (net.Conn, error) {
		var d net.Dialer

		return d.DialContext(ctx, "tcp", address)
	},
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
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Resolver: d.resolver()}

	if d.Allowed(host) {
		conn, err := dialer.DialContext(ctx, network, addr)

		return conn, errors.WithStack(err)
	}

	addrs, err := d.lookup(ctx, host)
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
	if d.Dial != nil {
		dial = d.Dial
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
