package http

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/http/view"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

const flowCookie = "lightness_flow"

// flow is the state of an authorization round trip, kept in a short-lived
// cookie so it is bound to the browser that started it.
type flow struct {
	// Kind is "login" or "link".
	Kind     string `json:"k"`
	Provider string `json:"p"`
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x,omitempty"`
}

func (s *Server) mountAuth() {
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("GET /auth/{provider}/start", s.handleLoginStart)
	s.mux.HandleFunc("GET /auth/{provider}/callback", s.handleLoginCallback)
	s.mux.Handle("POST /logout", s.Authenticated(s.handleLogout))
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	// Already signed in: go where the person was heading.
	if _, err := s.Access.Authenticate(r.Context(), s.sessionToken(r)); err == nil {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)

		return
	}

	providers := make([]view.LoginProvider, 0, len(s.IdentityProviders))
	for _, idp := range s.IdentityProviders {
		target := "/auth/" + url.PathEscape(idp.Name()) + "/start"
		if next := r.URL.Query().Get("next"); next != "" {
			target += "?next=" + url.QueryEscape(safeNext(next))
		}

		providers = append(providers, view.LoginProvider{Label: idp.Label(), URL: target})
	}

	render(w, r, http.StatusOK, view.Login(providers, r.URL.Query().Get("denied"), r.URL.Query().Get("error")))
}

func (s *Server) newFlow(w http.ResponseWriter, kind, provider, next string) (*flow, error) {
	state, err := service.RandomToken()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	nonce, err := service.RandomToken()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	f := &flow{
		Kind:     kind,
		Provider: provider,
		State:    state,
		Nonce:    nonce,
		Verifier: oauth2.GenerateVerifier(),
		Next:     next,
	}

	raw, err := json.Marshal(f)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     flowCookie,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})

	return f, nil
}

// takeFlow reads and clears the flow cookie, and checks it belongs to the
// callback being served.
func (s *Server) takeFlow(w http.ResponseWriter, r *http.Request, kind, provider string) (*flow, error) {
	cookie, err := r.Cookie(flowCookie)
	if err != nil {
		return nil, errors.New("no authorization flow in progress")
	}

	http.SetCookie(w, &http.Cookie{Name: flowCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})

	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var f flow
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, errors.WithStack(err)
	}

	if f.Kind != kind || f.Provider != provider || f.State == "" || f.State != r.URL.Query().Get("state") {
		return nil, errors.New("the authorization flow does not match")
	}

	return &f, nil
}

func (s *Server) loginRedirectURL(provider string) string {
	return s.BaseURL + "/auth/" + url.PathEscape(provider) + "/callback"
}

func (s *Server) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	idp, ok := s.idps[r.PathValue("provider")]
	if !ok {
		http.NotFound(w, r)

		return
	}

	f, err := s.newFlow(w, "login", idp.Name(), safeNext(r.URL.Query().Get("next")))
	if err != nil {
		s.loginFailed(w, r, err)

		return
	}

	target := idp.AuthURL(f.State, f.Nonce, f.Verifier, s.loginRedirectURL(idp.Name()))
	if target == "" {
		s.loginFailed(w, r, errors.Errorf("identity provider %q is unavailable", idp.Name()))

		return
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleLoginCallback(w http.ResponseWriter, r *http.Request) {
	idp, ok := s.idps[r.PathValue("provider")]
	if !ok {
		http.NotFound(w, r)

		return
	}

	f, err := s.takeFlow(w, r, "login", idp.Name())
	if err != nil {
		s.loginFailed(w, r, err)

		return
	}

	if r.URL.Query().Get("error") != "" {
		s.loginFailed(w, r, errors.Errorf("the identity provider answered %q", r.URL.Query().Get("error")))

		return
	}

	identity, err := idp.Exchange(r.Context(), r.URL.Query().Get("code"), f.Nonce, f.Verifier, s.loginRedirectURL(idp.Name()))
	if err != nil {
		s.loginFailed(w, r, err)

		return
	}

	token, err := s.Access.SignIn(r.Context(), identity)

	var denied *service.AccessDeniedError
	if errors.As(err, &denied) {
		// The refusal is recorded without the email: the audit log holds
		// decisions, not personal data beyond the actor it already knows.
		slog.InfoContext(r.Context(), "sign-in refused",
			slog.String("provider", idp.Name()), slog.String("reason", string(denied.Affiliation.Reason)))

		_ = s.Audit.AppendAudit(r.Context(), &model.AuditEntry{
			Action: "auth.sign_in", Target: idp.Name(), Decision: "denied",
			Status: string(denied.Affiliation.Reason), StartedAt: s.Access.Clock(),
		})
		http.Redirect(w, r, "/login?denied="+url.QueryEscape(string(denied.Affiliation.Reason)), http.StatusSeeOther)

		return
	}
	if err != nil {
		s.loginFailed(w, r, err)

		return
	}

	s.setSessionCookie(w, token, int(s.Access.SessionTTL.Seconds()))
	http.Redirect(w, r, safeNext(f.Next), http.StatusSeeOther)
}

func (s *Server) loginFailed(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "sign-in failed", slog.Any("error", err))
	http.Redirect(w, r, "/login?error=1", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.Access.SignOut(r.Context(), s.sessionToken(r)); err != nil {
		slog.ErrorContext(r.Context(), "sign-out failed", slog.Any("error", err))
	}

	s.setSessionCookie(w, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
