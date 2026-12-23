// Package storage holds what the storage connectors share.
package storage

import (
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// CheckKey refuses a key a connector must not map to its backend: empty,
// absolute, longer than 1024 bytes, not UTF-8, or with a segment that is
// empty, ".", ".." or holds a backslash or a control character. A key
// carries the real names of the files of a workspace, spaces and accents
// included; this is the lock that keeps it under the root.
func CheckKey(key string) error {
	if key == "" || len(key) > 1024 || !utf8.ValidString(key) {
		return errors.Wrap(port.ErrInvalid, "invalid storage key")
	}

	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return errors.Wrap(port.ErrInvalid, "invalid storage key")
		}

		for _, c := range segment {
			if c == '\\' || c < 0x20 || c == 0x7f {
				return errors.Wrap(port.ErrInvalid, "invalid storage key")
			}
		}
	}

	return nil
}

// CheckPrefix refuses a prefix that is not a valid key followed by "/".
func CheckPrefix(prefix string) error {
	if !strings.HasSuffix(prefix, "/") {
		return errors.Wrap(port.ErrInvalid, "a storage prefix ends with a slash")
	}

	return CheckKey(strings.TrimSuffix(prefix, "/"))
}

// CheckScanPrefix is CheckPrefix for a listing, which may cover the whole
// root with an empty prefix. A removal never may.
func CheckScanPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}

	return CheckPrefix(prefix)
}
