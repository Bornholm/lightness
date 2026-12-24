package main

import "golang.org/x/sys/unix"

// limitMemory bounds the address space of a command that just started. It may
// have ended already.
func limitMemory(pid int, bytes uint64) {
	_ = unix.Prlimit(pid, unix.RLIMIT_AS, &unix.Rlimit{Cur: bytes, Max: bytes}, nil)
}
