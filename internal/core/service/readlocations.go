package service

import (
	"context"
	"io"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// ReadCheck is what a check of a read-only location found.
type ReadCheck struct {
	Files int
	Bytes int64
	// Read is the file whose first bytes were read, empty when the location
	// holds no file.
	Read string
}

// CheckReader lists a read-only location and reads the start of its first
// file. It writes nothing. The error names the step that failed.
func CheckReader(ctx context.Context, reader port.Reader) (ReadCheck, error) {
	var check ReadCheck

	files, err := reader.Scan(ctx, "")
	if err != nil {
		return check, errors.Wrap(err, "list")
	}

	check.Files = len(files)
	for _, file := range files {
		check.Bytes += file.Size
	}
	if len(files) == 0 {
		return check, nil
	}

	check.Read = files[0].Key

	content, err := reader.Read(ctx, check.Read)
	if err != nil {
		return check, errors.Wrapf(err, "read %s", check.Read)
	}
	defer content.Close()

	if _, err := io.Copy(io.Discard, io.LimitReader(content, 4096)); err != nil {
		return check, errors.Wrapf(err, "read %s", check.Read)
	}

	return check, nil
}
