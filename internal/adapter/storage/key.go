// Package storage holds what the storage connectors share.
package storage

import (
	"strings"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// CheckKey refuses a key a connector must not map to its backend: empty,
// absolute, or with a segment that is empty, ".", ".." or holds a character
// outside [A-Za-z0-9._-]. The core only builds keys from identifiers and
// hashes; this is the second lock.
func CheckKey(key string) error {
	if key == "" || len(key) > 512 {
		return errors.Wrap(port.ErrInvalid, "invalid storage key")
	}

	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return errors.Wrap(port.ErrInvalid, "invalid storage key")
		}

		for _, c := range segment {
			ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
			if !ok {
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
