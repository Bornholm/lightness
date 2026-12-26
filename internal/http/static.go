package http

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// staticFiles serves the files embedded in the binary, such as the bundle
// of the workspace page and the shell, 10 MB of WebAssembly. An embedded
// file has no date, so the browser could keep none of them: each opening
// of a workspace downloaded them all again. Each file gets an ETag from its
// content, and is sent gzipped to a browser that takes it, once compressed
// and kept in memory.
type staticFiles struct {
	fsys  fs.FS
	mutex sync.Mutex
	files map[string]*staticFile
}

type staticFile struct {
	once        sync.Once
	raw         []byte
	gzipped     []byte
	etag        string
	contentType string
	err         error
}

// hashedName matches a file whose name holds the digest of its content, as
// the build names the chunks and the workers, and as the fonts are named: its address never serves
// other bytes.
var hashedName = regexp.MustCompile(`-[A-Za-z0-9_-]{8}\.(js|css|wasm|woff2)$`)

// minGzipSize is the size under which compressing saves less than it costs.
const minGzipSize = 1024

func newStaticFiles(fsys fs.FS) *staticFiles {
	return &staticFiles{fsys: fsys, files: map[string]*staticFile{}}
}

func (s *staticFiles) file(name string) *staticFile {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	file, ok := s.files[name]
	if !ok {
		file = &staticFile{}
		s.files[name] = file
	}

	return file
}

func (s *staticFiles) load(name string) *staticFile {
	file := s.file(name)

	file.once.Do(func() {
		raw, err := fs.ReadFile(s.fsys, name)
		if err != nil {
			file.err = err

			return
		}

		sum := sha256.Sum256(raw)
		file.raw = raw
		file.etag = `"` + hex.EncodeToString(sum[:16]) + `"`

		file.contentType = mime.TypeByExtension(path.Ext(name))
		if file.contentType == "" {
			file.contentType = http.DetectContentType(raw)
		}

		if len(raw) < minGzipSize || !compressible(file.contentType) {
			return
		}

		var buffer bytes.Buffer

		writer, err := gzip.NewWriterLevel(&buffer, gzip.BestCompression)
		if err != nil {
			return
		}

		if _, err := writer.Write(raw); err != nil {
			return
		}

		if err := writer.Close(); err != nil {
			return
		}

		if buffer.Len() < len(raw) {
			file.gzipped = buffer.Bytes()
		}
	})

	return file
}

// compressible tells the types worth compressing: text and WebAssembly,
// not pictures or fonts, which are compressed already.
func compressible(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)

	switch {
	case strings.HasPrefix(mediaType, "text/"):
		return true
	case mediaType == "application/wasm", mediaType == "application/javascript", mediaType == "application/json", mediaType == "image/svg+xml":
		return true
	default:
		return false
	}
}

func (s *staticFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || !fs.ValidPath(name) {
		http.NotFound(w, r)

		return
	}

	file := s.load(name)
	if file.err != nil {
		// A directory, or a name the bundle does not hold.
		http.NotFound(w, r)

		return
	}

	body, etag := file.raw, file.etag

	gzipped := file.gzipped != nil && acceptsGzip(r.Header.Get("Accept-Encoding"))
	if gzipped {
		// Each encoding is a representation of its own, with its own tag.
		body, etag = file.gzipped, strings.TrimSuffix(file.etag, `"`)+`-gzip"`
	}

	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Vary", "Accept-Encoding")

	if hashedName.MatchString(name) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		// The same address serves the next version: the browser asks
		// again, and gets a 304 while the file did not change.
		h.Set("Cache-Control", "no-cache")
	}

	if matchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)

		return
	}

	h.Set("Content-Type", file.contentType)

	if gzipped {
		h.Set("Content-Encoding", "gzip")
	}

	h.Set("Content-Length", strconv.Itoa(len(body)))

	if r.Method == http.MethodHead {
		return
	}

	_, _ = w.Write(body)
}

// matchesETag tells whether an If-None-Match header names etag.
func matchesETag(header, etag string) bool {
	for candidate := range strings.SplitSeq(header, ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}

	return false
}
