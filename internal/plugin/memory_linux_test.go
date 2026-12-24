//go:build linux

package plugin

import (
	"os"
	"os/exec"
	"testing"
)

func TestResidentMemoryCountsDescendants(t *testing.T) {
	alone, err := residentMemory(os.Getpid())
	if err != nil || alone <= 0 {
		t.Fatalf("residentMemory = %d, %v", alone, err)
	}

	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	child, err := residentMemory(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if both, err := residentMemory(os.Getpid()); err != nil || both < child {
		t.Errorf("with a child of %d bytes: %d, %v", child, both, err)
	}

	if _, err := residentMemory(1 << 30); err == nil {
		t.Error("a process that does not exist was measured")
	}
}

func TestParseStatus(t *testing.T) {
	parent, held := parseStatus([]byte("Name:\tx: y\nPPid:\t42\nVmRSS:\t  900 kB\nRssAnon:\t  100 kB\nRssFile:\t  700 kB\nRssShmem:\t  20 kB\nVmSwap:\t  3 kB\n"))
	if parent != 42 || held != 123<<10 {
		t.Errorf("parent %d, held %d", parent, held)
	}
}

func BenchmarkResidentMemory(b *testing.B) {
	for b.Loop() {
		if _, err := residentMemory(os.Getpid()); err != nil {
			b.Fatal(err)
		}
	}
}
