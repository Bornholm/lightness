//go:build linux

package plugin

import (
	"bytes"
	"os"
	"strconv"

	"github.com/pkg/errors"
)

// residentMemory returns the memory the process pid and its descendants hold
// that the kernel cannot take back by dropping pages of files: anonymous and
// shared memory, swap included. The plugin is the init of its PID namespace,
// so a process whose parent died comes back under it. Memory two of them share
// counts twice.
func residentMemory(pid int) (int64, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, errors.WithStack(err)
	}

	type process struct {
		parent int
		bytes  int64
	}
	processes := make(map[int]process, len(entries))

	for _, entry := range entries {
		id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		// A process may end between the listing and the read.
		data, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil {
			continue
		}

		parent, held := parseStatus(data)
		processes[id] = process{parent: parent, bytes: held}
	}

	if _, ok := processes[pid]; !ok {
		return 0, errors.Errorf("no readable process %d", pid)
	}

	var total int64
	for id, process := range processes {
		// The depth is bounded by the number of processes: a listing taken
		// while processes come and go could hold a loop, or miss a parent.
		// A process left out this way is counted at the next measure.
		for current, steps := id, 0; current != 0 && steps <= len(processes); steps++ {
			if current == pid {
				total += process.bytes
				break
			}
			current = processes[current].parent
		}
	}

	return total, nil
}

// parseStatus reads the parent and the held memory in a /proc/pid/status.
func parseStatus(data []byte) (parent int, held int64) {
	for line := range bytes.Lines(data) {
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}

		fields := bytes.Fields(value)
		if len(fields) == 0 {
			continue
		}

		switch string(name) {
		case "PPid":
			parent, _ = strconv.Atoi(string(fields[0]))
		case "RssAnon", "RssShmem", "VmSwap":
			kib, _ := strconv.ParseInt(string(fields[0]), 10, 64)
			held += kib << 10
		}
	}

	return parent, held
}
