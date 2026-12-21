package netguard

import (
	"errors"
	"net/netip"
	"testing"
)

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

func TestCheckRefusesZones(t *testing.T) {
	for _, raw := range []string{"fe80::1%eth0", "::1%lo", "fd00::1%1", "2606:4700:4700::1111%eth0"} {
		if err := Check(netip.MustParseAddr(raw)); !errors.Is(err, ErrForbiddenAddress) {
			t.Errorf("%s: want a refusal, got %v", raw, err)
		}
	}

	if err := control("tcp", "[fe80::1%eth0]:80", nil); !errors.Is(err, ErrForbiddenAddress) {
		t.Errorf("control let a zoned address through: %v", err)
	}
}
