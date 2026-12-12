//go:build linux

package plugin

import "golang.org/x/sys/unix"

// landlockABI returns the Landlock ABI of the kernel, zero without Landlock.
func landlockABI() int {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}

	return int(abi)
}
