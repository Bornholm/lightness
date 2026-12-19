package definitions

import (
	"io/fs"
	"syscall"
)

// changeTime is the ctime of a file, in nanoseconds: the system sets it on
// every change, and nothing sets it back.
func changeTime(info fs.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ctim.Nano()
	}

	return 0
}
