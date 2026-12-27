package http

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteJSONGzip(t *testing.T) {
	value := map[string]string{"content": strings.Repeat("une ligne de texte, ", 5000)}

	for _, encoding := range []string{"gzip, br", "identity", "gzip;q=0", ""} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", encoding)

		w := httptest.NewRecorder()
		writeJSONGzip(w, r, http.StatusOK, value)

		if got := w.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Errorf("%q: Vary is %q", encoding, got)
		}

		var body io.Reader = w.Body

		compressed := w.Header().Get("Content-Encoding") == "gzip"
		if compressed != (encoding == "gzip, br") {
			t.Fatalf("%q: compressed is %v", encoding, compressed)
		}

		if compressed {
			if w.Body.Len() > 5000 {
				t.Errorf("%d bytes once compressed", w.Body.Len())
			}

			reader, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}

			body = reader
		}

		var got map[string]string
		if err := json.NewDecoder(body).Decode(&got); err != nil {
			t.Fatal(err)
		}

		if got["content"] != value["content"] {
			t.Errorf("%q: the content changed", encoding)
		}
	}
}
