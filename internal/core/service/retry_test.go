package service

import (
	"io"
	"net/http"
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
