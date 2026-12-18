package http

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// shellTools is hardness-tools.wasm, as make wasm builds it into dist: the
// commands of hardness the page registers with the shell and fetches when
// a script first runs one (unzip, tar, gzip, file, od, xxd...). Nil without
// the build.
type shellTools struct {
	code   []byte
	gz     []byte
	digest string
}

var loadShellTools = sync.OnceValue(func() *shellTools {
	code, err := fs.ReadFile(distFS, "dist/hardness-tools.wasm")
	if err != nil || len(code) == 0 {
		return nil
	}

	sum := sha256.Sum256(code)

	// Compressed once: 4.7 MB of code become 1.3.
	var gz bytes.Buffer

	w, err := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if err == nil {
		_, err = w.Write(code)
	}

	if err == nil {
		err = w.Close()
	}

	tools := &shellTools{code: code, digest: hex.EncodeToString(sum[:])}
	if err == nil {
		tools.gz = gz.Bytes()
	}

	return tools
})

// shellToolsURL is where the page fetches the tools, by digest, or empty
// without them.
func shellToolsURL() string {
	tools := loadShellTools()
	if tools == nil {
		return ""
	}

	return "/api/shell-tools/" + tools.digest
}

func (s *Server) mountShellTools() {
	// The tools are part of the shell of every user, as its commands.
	s.mux.Handle("GET /api/shell-tools/{digest}", s.Authenticated(http.HandlerFunc(handleShellTools)))
}

func handleShellTools(w http.ResponseWriter, r *http.Request) {
	tools := loadShellTools()
	if tools == nil || r.PathValue("digest") != tools.digest {
		http.NotFound(w, r)

		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/wasm")
	// The address names the content.
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")

	body := tools.code
	if tools.gz != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		h.Set("Content-Encoding", "gzip")

		body = tools.gz
	}

	h.Set("Content-Length", strconv.Itoa(len(body)))

	_, _ = w.Write(body)
}

// acceptsGzip tells whether an Accept-Encoding header takes gzip, which no
// q=0 refuses.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}

		q := strings.ReplaceAll(strings.TrimSpace(params), " ", "")

		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}

	return false
}
