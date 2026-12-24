package s3_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/storagetest"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

const bucket = "lightness"

// newOptions starts an in-memory S3 server holding one empty bucket.
func newOptions(t *testing.T) (s3.Options, *s3mem.Backend) {
	t.Helper()

	backend := s3mem.New()
	if err := backend.CreateBucket(bucket); err != nil {
		t.Fatalf("%+v", err)
	}

	server := httptest.NewServer(gofakes3.New(backend).Server())
	t.Cleanup(server.Close)

	return s3.Options{
		Endpoint:  strings.TrimPrefix(server.URL, "http://"),
		Bucket:    bucket,
		AccessKey: "access",
		SecretKey: "secret",
		Region:    "us-east-1",
	}, backend
}

func TestConnector(t *testing.T) {
	t.Run("without a prefix", func(t *testing.T) {
		opts, _ := newOptions(t)

		connector, err := s3.New(opts)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		storagetest.Run(t, connector)
	})

	t.Run("with a prefix", func(t *testing.T) {
		opts, backend := newOptions(t)
		opts.Prefix = "/some/shared/place"

		connector, err := s3.New(opts)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		storagetest.Run(t, connector)

		// Everything the suite left must be under the prefix.
		objects, err := backend.ListBucket(bucket, nil, gofakes3.ListBucketPage{})
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if len(objects.Contents) == 0 {
			t.Fatalf("the suite left no object to check")
		}
		for _, object := range objects.Contents {
			if !strings.HasPrefix(object.Key, "some/shared/place/ws/") {
				t.Errorf("object %q is outside the prefix", object.Key)
			}
		}
	})

	t.Run("a missing bucket is not ErrNotFound on a write", func(t *testing.T) {
		opts, _ := newOptions(t)
		opts.Bucket = "absent"

		connector, err := s3.New(opts)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		err = connector.WriteProvisional(context.Background(), "ws/a/staging/one", strings.NewReader("x"))
		if err == nil || errors.Is(err, port.ErrNotFound) {
			t.Errorf("expected a plain error, got %v", err)
		}
	})
}

func TestNewRefusesIncompleteOptions(t *testing.T) {
	for name, opts := range map[string]s3.Options{
		"no endpoint": {Bucket: bucket},
		"no bucket":   {Endpoint: "localhost:9000"},
	} {
		if _, err := s3.New(opts); !errors.Is(err, port.ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
}

// A list cut short gives what it saw, and never passes for a whole one: the
// files it misses would look removed.
func TestScan_Deadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("continuation-token") != "" {
			<-r.Context().Done()

			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>lightness</Name>`+
			`<KeyCount>1</KeyCount><MaxKeys>1</MaxKeys><IsTruncated>true</IsTruncated><NextContinuationToken>suite</NextContinuationToken>`+
			`<Contents><Key>a.md</Key><Size>3</Size><ETag>"x"</ETag><LastModified>2026-12-24T00:00:00.000Z</LastModified></Contents></ListBucketResult>`)
	}))
	t.Cleanup(server.Close)

	connector, err := s3.New(s3.Options{
		Endpoint: strings.TrimPrefix(server.URL, "http://"), Bucket: bucket, AccessKey: "access", SecretKey: "secret", Region: "us-east-1",
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	objects, err := connector.Scan(ctx, "")
	if !errors.Is(err, context.DeadlineExceeded) || len(objects) != 1 || objects[0].Key != "a.md" {
		t.Errorf("%+v, %v", objects, err)
	}

	// The context has ended before the first page.
	if objects, err := connector.Scan(ctx, ""); err == nil {
		t.Errorf("no error with %d objects", len(objects))
	}
}
