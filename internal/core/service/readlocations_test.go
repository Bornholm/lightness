package service

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// endlessReader never finishes its list.
type endlessReader struct{ seen []port.ObjectInfo }

func (r endlessReader) Scan(ctx context.Context, _ string) ([]port.ObjectInfo, error) {
	<-ctx.Done()

	return r.seen, errors.WithStack(ctx.Err())
}

func (endlessReader) Read(ctx context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("x")), ctx.Err()
}

func TestCheckReader_LongList(t *testing.T) {
	previous := readListTime
	readListTime = 10 * time.Millisecond
	t.Cleanup(func() { readListTime = previous })

	check, err := CheckReader(t.Context(), endlessReader{seen: []port.ObjectInfo{{Key: "a.md", Size: 3}}})
	if err != nil || !check.Partial || check.Files != 1 || check.Read != "a.md" {
		t.Errorf("check = %+v, %v", check, err)
	}

	// Nothing seen: the location does not answer.
	if _, err := CheckReader(t.Context(), endlessReader{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}
