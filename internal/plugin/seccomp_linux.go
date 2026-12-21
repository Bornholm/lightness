//go:build linux

package plugin

import (
	"runtime"
	"unsafe"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// auditArch is the architecture seccomp reports for this binary. A filter
// is only written for the architectures listed here.
var auditArch = map[string]uint32{
	"amd64": unix.AUDIT_ARCH_X86_64,
	"arm64": unix.AUDIT_ARCH_AARCH64,
}

// x32SyscallBit marks the syscalls of the x32 ABI on amd64, which would
// otherwise bypass a filter written with the numbers of the 64-bit ABI.
const x32SyscallBit = 0x40000000

// filterSockets installs a seccomp filter on the calling thread, inherited by
// the plugin through exec. It closes what the network namespace leaves open:
// the named Unix sockets of the host (a database, the Docker daemon, the
// journal), which the filesystem still exposes. The plugin may create stream
// Unix sockets, which go-plugin listens on, but may not connect any socket,
// may not create datagram or sequenced Unix sockets, which send to a path
// without connecting, and may not use io_uring, which would perform the same
// operations out of reach of the filter.
//
// A plugin with network access may connect, and create stream IPv4 and IPv6
// sockets besides its stream Unix sockets: TCP only, which Landlock bounds to
// the ports of the descriptor. No UDP, which nothing would bound: the SDK
// resolves names over TCP. A filter cannot
// tell the family of the socket connect is given: Landlock keeps the named
// Unix sockets of the host out of reach when the kernel can, the account of
// the plugin otherwise.
//
// The caller has set no_new_privs and runs locked to its OS thread.
func filterSockets(network bool) error {
	arch, ok := auditArch[runtime.GOARCH]
	if !ok {
		return errors.Errorf("no seccomp filter for %s", runtime.GOARCH)
	}

	prog := socketFilter(arch, network)

	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		return errors.Wrap(err, "install the seccomp filter")
	}

	return nil
}

func socketFilter(arch uint32, network bool) []unix.SockFilter {
	const (
		offNr   = 0
		offArch = 4
		offArg0 = 16 // low 32 bits of args[0], little endian
		offArg1 = 24 // low 32 bits of args[1]

		allow = unix.SECCOMP_RET_ALLOW
		deny  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
		kill  = unix.SECCOMP_RET_KILL_PROCESS
	)

	load := func(off uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: off}
	}
	ret := func(v uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: v}
	}
	// jeq jumps over skip instructions when the accumulator equals v.
	jeq := func(v uint32, skipTrue, skipFalse uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: v, Jt: skipTrue, Jf: skipFalse}
	}

	if !network {
		return []unix.SockFilter{
			/* 0 */ load(offArch),
			/* 1 */ jeq(arch, 1, 0),
			/* 2 */ ret(kill),
			/* 3 */ load(offNr),
			/* 4 */ {Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: x32SyscallBit, Jt: 9, Jf: 0}, // -> 14 deny
			/* 5 */ jeq(uint32(unix.SYS_CONNECT), 8, 0), // -> 14 deny
			/* 6 */ jeq(uint32(unix.SYS_IO_URING_SETUP), 7, 0), // -> 14 deny
			/* 7 */ jeq(uint32(unix.SYS_SOCKET), 0, 5), // -> 13 allow
			/* 8 */ load(offArg0),
			/* 9 */ jeq(unix.AF_UNIX, 0, 3), // -> 13 allow
			/* 10 */ load(offArg1),
			/* 11 */ {Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: 0xf}, // the socket type, without its flags
			/* 12 */ jeq(unix.SOCK_STREAM, 0, 1), // -> 14 deny
			/* 13 */ ret(allow),
			/* 14 */ ret(deny),
		}
	}

	return []unix.SockFilter{
		/* 0 */ load(offArch),
		/* 1 */ jeq(arch, 1, 0),
		/* 2 */ ret(kill),
		/* 3 */ load(offNr),
		/* 4 */ {Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: x32SyscallBit, Jt: 10, Jf: 0}, // -> 15 deny
		/* 5 */ jeq(uint32(unix.SYS_IO_URING_SETUP), 9, 0), // -> 15 deny
		/* 6 */ jeq(uint32(unix.SYS_SOCKET), 0, 7), // -> 14 allow
		/* 7 */ load(offArg0),
		/* 8 */ jeq(unix.AF_INET, 2, 0), // -> 11 type
		/* 9 */ jeq(unix.AF_INET6, 1, 0), // -> 11 type
		/* 10 */ jeq(unix.AF_UNIX, 0, 4), // -> 15 deny
		/* 11 */ load(offArg1),
		/* 12 */ {Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: 0xf}, // the socket type, without its flags
		/* 13 */ jeq(unix.SOCK_STREAM, 0, 1), // -> 15 deny
		/* 14 */ ret(allow),
		/* 15 */ ret(deny),
	}
}
