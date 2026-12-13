package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

func TestCheck(t *testing.T) {
	refused := []string{
		"127.0.0.1", "127.1.2.3", "10.0.0.1", "172.16.0.1", "172.31.255.254", "192.168.1.1",
		"169.254.169.254", "169.254.0.1", "100.64.0.1", "100.100.100.200", "0.0.0.0", "224.0.0.1",
		"255.255.255.255", "198.18.0.1", "::", "::1", "fe80::1", "fc00::1", "fd00:ec2::254",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:7f00:1::1", "ff02::1",
	}
	for _, raw := range refused {
		if err := Check(netip.MustParseAddr(raw)); !errors.Is(err, ErrForbiddenAddress) {
			t.Errorf("%s: want a refusal, got %v", raw, err)
		}
	}

	public := []string{"8.8.8.8", "93.184.216.34", "2606:4700:4700::1111", "::ffff:8.8.8.8", "64:ff9b::808:808"}
	for _, raw := range public {
		if err := Check(netip.MustParseAddr(raw)); err != nil {
			t.Errorf("%s: want it public, got %v", raw, err)
		}
	}
}

// TestControl checks the last lock: the address the socket connects to,
// whatever gave it.
func TestControl(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "[::1]:443", "[::ffff:10.0.0.1]:443", "169.254.169.254:80"} {
		if err := control("tcp", address, nil); !errors.Is(err, ErrForbiddenAddress) {
			t.Errorf("%s: want a refusal, got %v", address, err)
		}
	}

	if err := control("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("a public address is refused: %v", err)
	}
}

// tlsServer starts an HTTPS server on the loopback interface and returns it
// with a TLS configuration that trusts it.
func tlsServer(t *testing.T, handler http.Handler) (*httptest.Server, *tls.Config) {
	t.Helper()

	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)

	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())

	return server, &tls.Config{RootCAs: pool}
}

func get(guard *Guard, url string) error {
	res, err := guard.Client().Get(url)
	if err != nil {
		return err
	}

	res.Body.Close()

	return nil
}

func TestGuard(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })

	t.Run("refuses the loopback interface", func(t *testing.T) {
		server, config := tlsServer(t, ok)
		guard := &Guard{TLS: config}

		if err := get(guard, server.URL); !errors.Is(err, ErrForbiddenAddress) {
			t.Fatalf("want a refusal, got %v", err)
		}
	})

	t.Run("refuses a name that resolves to a private address", func(t *testing.T) {
		server, config := tlsServer(t, ok)
		_, port, _ := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))

		guard := &Guard{TLS: config, Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("127.0.0.1")}, nil
		}}

		if err := get(guard, "https://storage.exemple.fr:"+port); !errors.Is(err, ErrForbiddenAddress) {
			t.Fatalf("want a refusal, got %v", err)
		}
	})

	t.Run("admits a host the operator lists", func(t *testing.T) {
		server, config := tlsServer(t, ok)
		guard := &Guard{TLS: config, AllowedHosts: []string{" 127.0.0.1 "}}

		if err := get(guard, server.URL); err != nil {
			t.Fatalf("%+v", err)
		}
	})

	t.Run("requires HTTPS, even for a listed host", func(t *testing.T) {
		server := httptest.NewServer(ok)
		t.Cleanup(server.Close)

		guard := &Guard{AllowedHosts: []string{"127.0.0.1"}}

		if err := get(guard, server.URL); err == nil || !strings.Contains(err.Error(), "without HTTPS") {
			t.Fatalf("want a refusal, got %v", err)
		}
	})

	t.Run("follows a redirect within the origin only", func(t *testing.T) {
		other, config := tlsServer(t, ok)

		mux := http.NewServeMux()
		mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/done", http.StatusFound) })
		mux.HandleFunc("/done", ok)
		mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/done", http.StatusTemporaryRedirect)
		})

		server := httptest.NewUnstartedServer(mux)
		server.TLS = &tls.Config{Certificates: other.TLS.Certificates}
		server.StartTLS()
		t.Cleanup(server.Close)

		guard := &Guard{TLS: config, AllowedHosts: []string{"127.0.0.1"}}

		if err := get(guard, server.URL+"/same"); err != nil {
			t.Fatalf("a redirect within the origin failed: %+v", err)
		}

		if err := get(guard, server.URL+"/away"); err == nil || !strings.Contains(err.Error(), "another origin") {
			t.Fatalf("want the redirect refused, got %v", err)
		}
	})

	// A name that answers with a public address first and a private one
	// next, the way DNS rebinding works, is checked again on each
	// connection, and the connection goes to the address checked.
	t.Run("resists DNS rebinding", func(t *testing.T) {
		var (
			mu      sync.Mutex
			lookups int
			dialled []string
		)

		guard := &Guard{
			Lookup: func(context.Context, string) ([]netip.Addr, error) {
				mu.Lock()
				defer mu.Unlock()

				lookups++
				if lookups == 1 {
					return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
				}

				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			},
			dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				mu.Lock()
				defer mu.Unlock()

				dialled = append(dialled, addr)

				return nil, errors.New("no network in this test")
			},
		}

		if _, err := guard.DialContext(context.Background(), "tcp", "rebind.exemple.fr:443"); err == nil {
			t.Fatalf("the fake dialer should have failed")
		}

		if _, err := guard.DialContext(context.Background(), "tcp", "rebind.exemple.fr:443"); !errors.Is(err, ErrForbiddenAddress) {
			t.Fatalf("want the second answer refused, got %v", err)
		}

		if len(dialled) != 1 || dialled[0] != "8.8.8.8:443" {
			t.Fatalf("want one connection, to the checked address, got %v", dialled)
		}
	})
}
