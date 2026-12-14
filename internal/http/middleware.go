package http

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/pkg/errors"
)

const sessionCookie = "lightness_session"

type principalKey struct{}

// PrincipalFrom returns the authenticated principal of a request that went
// through Authenticated or Admin.
func PrincipalFrom(ctx context.Context) *service.Principal {
	principal, _ := ctx.Value(principalKey{}).(*service.Principal)

	return principal
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	// Extensions run in sandboxed frames served by this origin, hence
	// frame-src 'self'. Nothing else may frame or be framed.
	const csp = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; connect-src 'self'; frame-src 'self'; worker-src 'self' blob:; " +
		"frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if h.Get("Content-Security-Policy") == "" {
			h.Set("Content-Security-Policy", csp)
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")

		// Only over HTTPS: a browser ignores it otherwise, and a
		// development instance on plain HTTP must not pin anything.
		if s.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}

				slog.ErrorContext(r.Context(), "handler panicked",
					slog.Any("panic", recovered), slog.String("stack", string(debug.Stack())))
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func (s *Server) sessionToken(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}

	return cookie.Value
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func wantsJSON(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/")
}

// Authenticated wraps a handler that needs a signed-in, affiliated person.
// The affiliation and the policies are evaluated on every request.
func (s *Server) Authenticated(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.Access.Authenticate(r.Context(), s.sessionToken(r))
		if err != nil {
			s.authFailed(w, r, err)

			return
		}

		if !safeMethod(r.Method) {
			if err := s.checkCSRF(w, r, principal); err != nil {
				if wantsJSON(r) {
					writeAPIError(w, http.StatusForbidden, apiError{Code: "csrf", Message: "Jeton de formulaire invalide. Rechargez la page."})
				} else {
					http.Error(w, "Jeton de formulaire invalide. Rechargez la page.", http.StatusForbidden)
				}

				return
			}
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
	})
}

// Admin wraps a handler only administrators may reach. Others get a 404: the
// administration does not advertise itself.
func (s *Server) Admin(next http.HandlerFunc) http.Handler {
	return s.Authenticated(func(w http.ResponseWriter, r *http.Request) {
		if !PrincipalFrom(r.Context()).IsAdmin() {
			http.NotFound(w, r)

			return
		}

		next(w, r)
	})
}

func (s *Server) authFailed(w http.ResponseWriter, r *http.Request, err error) {
	var denied *service.AccessDeniedError

	switch {
	case wantsJSON(r):
		s.WriteError(w, r, err)
	case errors.As(err, &denied):
		s.setSessionCookie(w, "", -1)
		http.Redirect(w, r, "/login?denied="+url.QueryEscape(string(denied.Affiliation.Reason)), http.StatusSeeOther)
	case errors.Is(err, service.ErrUnauthenticated):
		target := "/login"
		if r.Method == http.MethodGet && r.URL.Path != "/" {
			target += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	default:
		slog.ErrorContext(r.Context(), "authentication failed", slog.Any("error", err))
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// maxFormBytes bounds the body of a page form. The largest is the upload
// of an extension package, 8 MiB at most, with the room its envelope takes.
const maxFormBytes = 9 << 20

// checkCSRF requires the session's token, in a header for the API or a form
// field for pages, and refuses a request another site initiated.
func (s *Server) checkCSRF(w http.ResponseWriter, r *http.Request, principal *service.Principal) error {
	// A page form is parsed whole, here for its token or later by its
	// handler, and a multipart one spills to disk: it is bounded before
	// anything reads it, wherever the token travels. The API bounds its
	// own bodies, which can be files.
	if !wantsJSON(r) {
		limit := int64(maxFormBytes)
		// The upload of a shell module is the one larger form.
		if r.URL.Path == shellModulesPage {
			limit = model.MaxShellModuleBytes + 1<<20
		}

		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}

	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return errors.New("cross-site request")
	}

	token := r.Header.Get("X-CSRF-Token")
	if token == "" && !wantsJSON(r) {
		token = r.PostFormValue("_csrf")
	}

	if subtle.ConstantTimeCompare([]byte(token), []byte(principal.CSRFToken)) != 1 {
		return errors.New("csrf token mismatch")
	}

	return nil
}

// safeNext keeps a post-login redirection inside the site.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}

	return next
}
