//go:build !linux

package definitions

import "io/fs"

// changeTime is zero where the change time is not read: the size and the
// modification time alone then tell that a file changed.
func changeTime(fs.FileInfo) int64 {
	return 0
}
