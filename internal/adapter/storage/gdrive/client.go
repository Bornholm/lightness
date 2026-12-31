package gdrive

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// The addresses of the Drive API.
const (
	DefaultURL       = "https://www.googleapis.com/drive/v3"
	DefaultUploadURL = "https://www.googleapis.com/upload/drive/v3"
)

// retryDelays are the waits before a request is made again, when Drive refuses
// it for its rate or fails.
var retryDelays = []time.Duration{time.Second, 4 * time.Second, 16 * time.Second}

// ErrQuota means that Drive refuses more requests for now.
var ErrQuota = errors.New("Google Drive refuses more requests for now")

// errExists answers the creation of a file whose identifier is taken: an
// earlier attempt made it.
var errExists = errors.New("google drive: the file exists")

// Account gives access to the files of a user.
type Account struct {
	// Client sends the requests. Nil is http.DefaultClient.
	Client *http.Client
	// URL is the address of the API, DefaultURL when empty, and UploadURL the
	// one of the contents.
	URL, UploadURL string
	// Token returns an access token that is valid now.
	Token func(ctx context.Context) (string, error)
	// Refused turns the refusal of a token by Drive into an error.
	Refused func(ctx context.Context) error
}

// client sends the requests of one run.
type client struct {
	account Account
	// spent is set once Drive refused a request in spite of the waits: the
	// rest of the run does not ask again.
	spent *atomic.Bool
}

func newClient(account Account) client {
	account.URL = strings.TrimSuffix(cmp.Or(account.URL, DefaultURL), "/")
	account.UploadURL = strings.TrimSuffix(cmp.Or(account.UploadURL, DefaultUploadURL), "/")
	if account.Client == nil {
		account.Client = http.DefaultClient
	}

	return client{account: account, spent: &atomic.Bool{}}
}

// refusal is what Drive says of a request it refuses.
type refusal struct {
	Error struct {
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func reasonOf(res *http.Response) string {
	defer res.Body.Close()

	var body refusal
	if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&body) != nil || len(body.Error.Errors) == 0 {
		return ""
	}

	return body.Error.Errors[0].Reason
}

// request is a request that can be sent again.
type request struct {
	// what names it in the errors, which never quote the address: it holds
	// the identifiers of the user.
	what, method, target string
	query                url.Values
	header               map[string]string
	// body returns the content from its start, with its size.
	body func() (io.Reader, int64, error)
	// once leaves the next attempt to the caller, after errCut.
	once bool
}

// errCut is a request that may pass later, of those sent once.
var errCut = errors.New("google drive: request cut")

// jsonBody is the body of a request about the description of a file.
func jsonBody(value any) func() (io.Reader, int64, error) {
	return func() (io.Reader, int64, error) {
		encoded, err := json.Marshal(value)

		return bytes.NewReader(encoded), int64(len(encoded)), errors.WithStack(err)
	}
}

var (
	rateReasons = []string{"rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded", "quotaExceeded"}
	fileReasons = []string{"exportSizeLimitExceeded", "cannotDownloadFile", "cannotExportFile", "cannotDownloadAbusiveFile", "fileNotDownloadable"}
)

// send returns the answer when Drive accepts the request.
func (c *client) send(ctx context.Context, r request) (*http.Response, error) {
	query := url.Values{"supportsAllDrives": {"true"}}
	for key, values := range r.query {
		query[key] = values
	}

	target := r.target + "?" + query.Encode()
	if r.query == nil {
		// The address of an upload in progress comes with its own query.
		target = r.target
	}

	for attempt := 0; ; attempt++ {
		if c.spent.Load() {
			return nil, errors.WithStack(ErrQuota)
		}

		token, err := c.account.Token(ctx)
		if err != nil {
			return nil, err
		}

		var (
			body io.Reader
			size int64
		)
		if r.body != nil {
			if body, size, err = r.body(); err != nil {
				return nil, err
			}
			if size == 0 {
				body = http.NoBody
			}
		}

		req, err := http.NewRequestWithContext(ctx, r.method, target, body)
		if err != nil {
			return nil, errors.Errorf("google drive: invalid address on %s", r.what)
		}
		req.ContentLength = size
		req.Header.Set("Authorization", "Bearer "+token)
		for name, value := range r.header {
			req.Header.Set(name, value)
		}

		res, err := c.account.Client.Do(req)
		if err != nil {
			if cause := (*url.Error)(nil); errors.As(err, &cause) {
				err = cause.Err
			}

			return nil, errors.Wrapf(err, "google drive: %s", r.what)
		}
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			return res, nil
		}

		reason := reasonOf(res)
		limited := res.StatusCode == http.StatusTooManyRequests ||
			res.StatusCode == http.StatusForbidden && slices.Contains(rateReasons, reason)

		switch {
		case limited || res.StatusCode >= 500:
		case res.StatusCode == http.StatusUnauthorized && c.account.Refused != nil:
			return nil, c.account.Refused(ctx)
		case res.StatusCode == http.StatusNotFound:
			return nil, errors.Wrapf(port.ErrNotFound, "google drive: %s", r.what)
		case res.StatusCode == http.StatusConflict:
			return nil, errors.WithStack(errExists)
		case reason == "storageQuotaExceeded":
			return nil, errors.Wrap(port.ErrStorageFull, "google drive")
		case slices.Contains(fileReasons, reason):
			return nil, errors.Wrapf(port.ErrFileRefused, "google drive: %s", reason)
		default:
			return nil, errors.Errorf("google drive: status %d on %s %s", res.StatusCode, r.what, reason)
		}

		if r.once {
			cause := ErrQuota
			if !limited {
				cause = errors.Errorf("status %d on %s", res.StatusCode, r.what)
			}

			return nil, errors.WithStack(fmt.Errorf("%w: %w", errCut, cause))
		}

		if attempt >= len(retryDelays) {
			if !limited {
				return nil, errors.Errorf("google drive: status %d on %s", res.StatusCode, r.what)
			}
			c.spent.Store(true)

			return nil, errors.WithStack(ErrQuota)
		}

		select {
		case <-ctx.Done():
			return nil, errors.WithStack(ctx.Err())
		case <-time.After(retryDelays[attempt]):
		}
	}
}

// get reads something of Drive.
func (c *client) get(ctx context.Context, what, target string, query url.Values) (*http.Response, error) {
	return c.send(ctx, request{what: what, method: http.MethodGet, target: c.account.URL + target, query: query})
}

func (c *client) decode(ctx context.Context, what, target string, query url.Values, out any) error {
	res, err := c.get(ctx, what, target, query)
	if err != nil {
		return err
	}

	return decodeBody(ctx, what, res, out)
}

func decodeBody(ctx context.Context, what string, res *http.Response, out any) error {
	defer res.Body.Close()

	if err := json.NewDecoder(io.LimitReader(res.Body, maxListBytes)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		return errors.Errorf("google drive: unreadable answer on %s", what)
	}

	return nil
}
