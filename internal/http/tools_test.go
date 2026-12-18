package http

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestShellTools(t *testing.T) {
	tools := loadShellTools()
	if tools == nil {
		t.Skip("make wasm builds hardness-tools.wasm")
	}

	if url := shellToolsURL(); url != "/api/shell-tools/"+tools.digest {
		t.Fatalf("unexpected address %q", url)
	}

	get := func(digest, encoding string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/shell-tools/"+digest, nil)
		r.SetPathValue("digest", digest)

		if encoding != "" {
			r.Header.Set("Accept-Encoding", encoding)
		}

		w := httptest.NewRecorder()
		handleShellTools(w, r)

		return w
	}

	if w := get("autre", ""); w.Code != http.StatusNotFound {
		t.Errorf("another digest answered %d", w.Code)
	}

	plain := get(tools.digest, "")
	if plain.Code != http.StatusOK || !bytes.Equal(plain.Body.Bytes(), tools.code) || plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected answer without gzip: %d %v", plain.Code, plain.Header())
	}

	if cache := plain.Header().Get("Cache-Control"); cache != "private, max-age=31536000, immutable" {
		t.Errorf("unexpected Cache-Control %q", cache)
	}

	compressed := get(tools.digest, "br, gzip;q=0.8")
	if compressed.Header().Get("Content-Encoding") != "gzip" || compressed.Body.Len() >= len(tools.code) {
		t.Fatalf("unexpected answer with gzip: %v, %d bytes", compressed.Header(), compressed.Body.Len())
	}

	reader, err := gzip.NewReader(compressed.Body)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if code, err := io.ReadAll(reader); err != nil || !bytes.Equal(code, tools.code) {
		t.Errorf("the gzip form is not the code: %v", err)
	}

	if refused := get(tools.digest, "gzip;q=0, identity"); refused.Header().Get("Content-Encoding") != "" {
		t.Errorf("gzip refused by q=0 was sent")
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                  false,
		"gzip":              true,
		"GZIP":              true,
		"br, gzip, deflate": true,
		"gzip;q=0":          false,
		"gzip; q=0.000":     false,
		"gzip;q=0.5":        true,
		"x-gzip":            false,
		"deflate, identity": false,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}
