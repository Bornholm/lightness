package service

import (
	"context"
	"io"
	"time"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// ReadCheck is what a check of a read-only location found.
type ReadCheck struct {
	Files int
	Bytes int64
	// Partial tells that the list was too long to be read whole: Files and
	// Bytes only count its start.
	Partial bool
	// Read is the file whose first bytes were read, empty when the location
	// holds no file.
	Read string
}

// readListTime bounds the list of a check, which must leave time to read a file
// before the limit of the page.
var readListTime = 40 * time.Second

// CheckReader lists a read-only location and reads the start of its first
// file. It writes nothing. The error names the step that failed.
func CheckReader(ctx context.Context, reader port.Reader) (ReadCheck, error) {
	var check ReadCheck

	listCtx, cancel := context.WithTimeout(ctx, readListTime)
	defer cancel()

	files, err := reader.Scan(listCtx, "")

	switch {
	case err != nil && len(files) > 0 && ctx.Err() == nil && listCtx.Err() != nil && errors.Is(err, context.DeadlineExceeded):
		// The location works, and holds many files. A time limit of the
		// connector itself is a failure.
		check.Partial = true
	case err != nil:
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
	if errors.Is(err, port.ErrFileRefused) {
		// The location answers all the same.
		return check, nil
	}
	if err != nil {
		return check, errors.Wrapf(err, "read %s", check.Read)
	}
	defer content.Close()

	if _, err := io.Copy(io.Discard, io.LimitReader(content, 4096)); err != nil {
		return check, errors.Wrapf(err, "read %s", check.Read)
	}

	return check, nil
}
