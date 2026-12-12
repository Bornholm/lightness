package http_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/testkit"
)

// Every response carries the headers that keep the page from being framed,
// sniffed or given device access. HSTS only goes out over HTTPS, which the
// test application does not use.
func TestSecurity_Headers(t *testing.T) {
	a := testkit.NewApp(t)
	client := a.Login(testkit.Verified(testkit.AdminEmail))

	res := client.Do(http.MethodGet, "/", "", nil)
	defer func() { _ = res.Body.Close() }()

	for name, want := range map[string]string{
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "no-referrer",
		"Cross-Origin-Opener-Policy": "same-origin",
	} {
		if got := res.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") {
		t.Errorf("content security policy = %q", csp)
	}

	if policy := res.Header.Get("Permissions-Policy"); !strings.Contains(policy, "camera=()") {
		t.Errorf("permissions policy = %q", policy)
	}

	if hsts := res.Header.Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("HSTS over plain HTTP: %q", hsts)
	}
}

// The form token is read from the body, so the body is parsed before the
// request is trusted. A body larger than any real form is cut there: the
// token placed after 20 MiB of padding is never reached.
func TestSecurity_FormBodyBounded(t *testing.T) {
	a := testkit.NewApp(t)
	client := a.Login(testkit.Verified(testkit.AdminEmail))

	// The token travels in the body only: the header would settle the
	// check before the body is read.
	token := client.CSRF
	client.CSRF = ""

	t.Cleanup(func() { client.CSRF = token })

	form := func(padding int) (*bytes.Buffer, string) {
		body := &bytes.Buffer{}
		writer := multipart.NewWriter(body)

		part, err := writer.CreateFormFile("package", "big.zip")
		if err != nil {
			t.Fatalf("%+v", err)
		}

		if _, err := part.Write(bytes.Repeat([]byte{'x'}, padding)); err != nil {
			t.Fatalf("%+v", err)
		}

		if err := writer.WriteField("_csrf", token); err != nil {
			t.Fatalf("%+v", err)
		}

		if err := writer.Close(); err != nil {
			t.Fatalf("%+v", err)
		}

		return body, writer.FormDataContentType()
	}

	// A small form with its token in the body goes through the check: the
	// package is refused for what it is, not for the token.
	body, contentType := form(1 << 10)

	res := client.Do(http.MethodPost, "/admin/extensions", contentType, body)
	_ = res.Body.Close()

	if res.StatusCode == http.StatusForbidden {
		t.Fatalf("a small form with its token is refused: %d", res.StatusCode)
	}

	body, contentType = form(20 << 20)

	res = client.Do(http.MethodPost, "/admin/extensions", contentType, body)
	_ = res.Body.Close()

	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("a 20 MiB form was read to its end: %d", res.StatusCode)
	}

	// With the token in the header the check reads no body, and the
	// handler does: the bound holds there too. The package is cut, so it
	// is not installed.
	client.CSRF = token
	body, contentType = form(20 << 20)

	res = client.Do(http.MethodPost, "/admin/extensions", contentType, body)
	page, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()

	if !strings.Contains(string(page), "Choisissez un paquet") {
		t.Fatalf("a 20 MiB form with its token in the header was parsed: %d %.200s", res.StatusCode, page)
	}
}
