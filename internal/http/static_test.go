package http

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// The files of the bundle are kept by the browser: an ETag from their
// content, a 304 while it holds them, gzip for the WebAssembly of the shell,
// and a year for a name that holds its digest.
func TestStaticFiles(t *testing.T) {
	shell := append([]byte("\x00asm\x01\x00\x00\x00"), bytes.Repeat([]byte("module"), 4096)...)
	files := newStaticFiles(fstest.MapFS{
		"lightness.wasm":                     {Data: shell},
		"worker/hardness-worker-D0Ot1pLU.js": {Data: []byte("self.onmessage = () => {};")},
		"logo.png":                           {Data: bytes.Repeat([]byte{0x89}, 4096)},
	})

	get := func(name string, header http.Header) *http.Response {
		t.Helper()

		request := httptest.NewRequest(http.MethodGet, "/"+name, nil)
		for key, values := range header {
			request.Header[key] = values
		}

		recorder := httptest.NewRecorder()
		files.ServeHTTP(recorder, request)

		return recorder.Result()
	}

	plain := get("lightness.wasm", nil)
	body, _ := io.ReadAll(plain.Body)

	if plain.StatusCode != http.StatusOK || !bytes.Equal(body, shell) {
		t.Fatalf("plain: %d, %d bytes", plain.StatusCode, len(body))
	}

	if plain.Header.Get("Content-Type") != "application/wasm" || plain.Header.Get("Cache-Control") != "no-cache" || plain.Header.Get("ETag") == "" {
		t.Errorf("plain headers: %v", plain.Header)
	}

	// gzip, for the browser that takes it, with a tag of its own.
	zipped := get("lightness.wasm", http.Header{"Accept-Encoding": {"gzip, deflate, br"}})
	if zipped.Header.Get("Content-Encoding") != "gzip" || zipped.Header.Get("ETag") == plain.Header.Get("ETag") {
		t.Fatalf("gzip headers: %v", zipped.Header)
	}

	reader, err := gzip.NewReader(zipped.Body)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if unzipped, _ := io.ReadAll(reader); !bytes.Equal(unzipped, shell) {
		t.Errorf("the gzipped body is not the file")
	}

	if get("lightness.wasm", http.Header{"Accept-Encoding": {"gzip;q=0"}}).Header.Get("Content-Encoding") != "" {
		t.Errorf("gzip sent to a browser that refuses it")
	}

	// The browser that holds the file gets a 304, without the body.
	for _, response := range []*http.Response{plain, zipped} {
		header := http.Header{"If-None-Match": {response.Header.Get("ETag")}}
		if response == zipped {
			header.Set("Accept-Encoding", "gzip")
		}

		again := get("lightness.wasm", header)
		if rest, _ := io.ReadAll(again.Body); again.StatusCode != http.StatusNotModified || len(rest) != 0 {
			t.Errorf("revalidation: %d, %d bytes", again.StatusCode, len(rest))
		}
	}

	if get("worker/hardness-worker-D0Ot1pLU.js", nil).Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("a name with its digest is not kept for long")
	}

	// A picture is compressed already.
	if get("logo.png", http.Header{"Accept-Encoding": {"gzip"}}).Header.Get("Content-Encoding") != "" {
		t.Errorf("a picture was gzipped")
	}

	for _, name := range []string{"worker", "absent.js", "../server.go"} {
		if status := get(name, nil).StatusCode; status != http.StatusNotFound {
			t.Errorf("%s: %d", name, status)
		}
	}
}
