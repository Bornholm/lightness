//go:build !linux

package plugin

import "github.com/pkg/errors"

func residentMemory(int) (int64, error) {
	return 0, errors.New("the memory of a plugin is only measured on Linux")
}
