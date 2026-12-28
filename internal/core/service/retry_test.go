package service

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bornholm/genai/llm"
	"github.com/pkg/errors"
)

func TestRetryable(t *testing.T) {
	for err, want := range map[error]bool{
		llm.ErrNoMessage:                                  true,
		llm.ErrRateLimit:                                  true,
		errors.WithStack(llm.ErrRateLimit):                true,
		&llm.HTTPError{StatusCode: http.StatusBadGateway}: true,
		&llm.HTTPError{StatusCode: http.StatusBadRequest}: false,
		io.ErrUnexpectedEOF:                               true,
		ErrStreamIdle:                                     false,
		errors.New("autre chose"):                         false,
	} {
		if got := Retryable(err); got != want {
			t.Errorf("Retryable(%v) = %v", err, got)
		}
	}
}

func TestProviderFailureMessage(t *testing.T) {
	limit := "la limite d'usage ou les crédits"

	for _, c := range []struct {
		err  error
		want string
	}{
		{llm.RateLimitError(429, `{"error":{"code":"quota_exceeded"}}`), limit},
		{llm.RateLimitError(429, `{"error":{"type":"insufficient_quota","code":null}}`), limit},
		{errors.New(`received error while streaming: {"code":"plan_exhausted"}`), limit},
		{llm.RateLimitError(429, `{"error":{"message":"plan_exhausted","code":429}}`), "trop en peu de temps (HTTP 429)"},
		{llm.RateLimitError(429, "slow down"), "trop en peu de temps (HTTP 429)"},
		{llm.NewHTTPError(403, ""), "refuse l'accès"},
		{llm.NewHTTPError(422, ""), "a refusé la requête (HTTP 422)"},
		{llm.NewHTTPError(502, ""), "est indisponible (HTTP 502)"},
		{io.ErrUnexpectedEOF, "la connexion a été coupée"},
		{llm.ErrNoMessage, "réponse vide"},
		{errors.New("autre chose"), "a signalé une erreur"},
	} {
		if got := ProviderFailureMessage(c.err); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q", c.err, got)
		}
	}

	// The request may be the reason: the message must not say the contrary.
	for _, status := range []int{400, 413} {
		if got := ProviderFailureMessage(llm.NewHTTPError(status, "")); strings.Contains(got, "ne sont pas en cause") {
			t.Errorf("HTTP %d: %q", status, got)
		}
	}
}
