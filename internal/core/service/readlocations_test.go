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

// slowRequest gives up by itself after a few files.
type slowRequest struct{ endlessReader }

func (slowRequest) Scan(context.Context, string) ([]port.ObjectInfo, error) {
	return []port.ObjectInfo{{Key: "a.md"}}, errors.WithStack(context.DeadlineExceeded)
}

func TestCheckReader_LongList(t *testing.T) {
	previous := readListTime
	readListTime = 10 * time.Millisecond
	t.Cleanup(func() { readListTime = previous })

	check, err := CheckReader(t.Context(), endlessReader{seen: []port.ObjectInfo{{Key: "a.md", Size: 3}}})
	if err != nil || !check.Partial || check.Files != 1 || check.Read != "a.md" {
		t.Errorf("check = %+v, %v", check, err)
	}

	// A request that took too long, while the list still had time.
	readListTime = time.Minute
	if check, err := CheckReader(t.Context(), slowRequest{}); !errors.Is(err, context.DeadlineExceeded) || check.Partial {
		t.Errorf("slow request: %+v, %v", check, err)
	}
	readListTime = 10 * time.Millisecond

	// Nothing seen: the location does not answer.
	if _, err := CheckReader(t.Context(), endlessReader{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}
