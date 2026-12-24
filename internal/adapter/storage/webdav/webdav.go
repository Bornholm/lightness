// Package webdav stores objects in a collection of a WebDAV server.
package webdav

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

// Kind is the name of this connector in a storage location.
const Kind = "webdav"

// Options configures the connector.
type Options struct {
	// URL is the collection reserved to lightness; everything is kept under
	// it. It is created on the first write if it does not exist.
	URL string
	// Username enables Basic authentication when it is not empty.
	Username string
	Password string
	// Client defaults to defaultClient, which keeps a connection for each
	// request of a scan.
	Client *http.Client
}

// Connector implements port.Connector on a WebDAV collection.
type Connector struct {
	client   *http.Client
	username string
	password string
	// origin is the scheme and host, root the decoded path segments of the
	// collection. They are kept apart because a collection is created by
	// walking up its segments.
	origin string
	root   []string
}

// defaultClient keeps a connection for each request of a scan: with the two of
// http.DefaultClient, HTTP/1.1 would open new ones all along.
var defaultClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = scanRequests

	return &http.Client{Transport: transport}
}()

// New opens a connector on a collection, without reaching the server.
func New(opts Options) (*Connector, error) {
	if opts.URL == "" {
		return nil, errors.Wrap(port.ErrInvalid, "the webdav connector needs a URL")
	}

	parsed, err := url.Parse(opts.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		// The parse error is dropped: it quotes the URL.
		return nil, errors.Wrap(port.ErrInvalid, "the webdav connector needs an http or https URL")
	}

	// Credentials in the URL would end up in the errors of the HTTP client.
	if parsed.User != nil {
		return nil, errors.Wrap(port.ErrInvalid, "the webdav URL must not hold credentials, use the username and password")
	}

	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.Wrap(port.ErrInvalid, "the webdav URL must not have a query or a fragment")
	}

	var root []string

	for _, segment := range strings.Split(parsed.Path, "/") {
		switch segment {
		case "":
		case ".", "..":
			return nil, errors.Wrap(port.ErrInvalid, "the webdav URL must not have relative segments")
		default:
			root = append(root, segment)
		}
	}

	client := opts.Client
	if client == nil {
		client = defaultClient
	}

	return &Connector{
		client:   client,
		username: opts.Username,
		password: opts.Password,
		origin:   parsed.Scheme + "://" + parsed.Host,
		root:     root,
	}, nil
}

// target builds the URL of segments below the server root, a collection
// taking a trailing slash: several servers redirect without it, and a
// redirect loses the method.
func (c *Connector) target(segments []string, collection bool) string {
	var builder strings.Builder

	builder.WriteString(c.origin)

	for _, segment := range segments {
		builder.WriteString("/")
		builder.WriteString(url.PathEscape(segment))
	}

	if collection {
		builder.WriteString("/")
	}

	return builder.String()
}

func (c *Connector) segments(key string) []string {
	segments := append([]string{}, c.root...)
	if key == "" {
		return segments
	}

	return append(segments, strings.Split(key, "/")...)
}

func (c *Connector) objectURL(key string) (string, error) {
	if err := storage.CheckKey(key); err != nil {
		return "", err
	}

	return c.target(c.segments(key), false), nil
}

func (c *Connector) do(ctx context.Context, method, target string, body io.Reader, header map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for name, value := range header {
		req.Header.Set(name, value)
	}

	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}

	res, err := c.client.Do(req)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return res, nil
}

// discard lets the connection be reused.
func discard(res *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	res.Body.Close()
}

// unexpected names the method and the status only: the URL is configuration
// and the body is whatever the server chose to say.
func unexpected(method string, res *http.Response) error {
	return errors.Errorf("webdav: unexpected status %d on %s", res.StatusCode, method)
}

func (c *Connector) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	target, err := c.objectURL(key)
	if err != nil {
		return nil, err
	}

	res, err := c.do(ctx, http.MethodGet, target, nil, nil)
	if err != nil {
		return nil, err
	}

	switch res.StatusCode {
	case http.StatusOK:
		return res.Body, nil
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// 405 is how a server refuses GET on a collection, which is not an
		// object.
		discard(res)

		return nil, errors.WithStack(port.ErrNotFound)
	default:
		discard(res)

		return nil, unexpected(http.MethodGet, res)
	}
}

// Stat asks with PROPFIND rather than HEAD, because servers disagree on HEAD
// for a collection (200 with a listing, 405, a redirect) and a collection is
// not an object.
func (c *Connector) Stat(ctx context.Context, key string) (int64, error) {
	target, err := c.objectURL(key)
	if err != nil {
		return 0, err
	}

	resources, err := c.propfind(ctx, target, "0")
	if err != nil {
		return 0, err
	}

	if len(resources) == 0 || resources[0].collection {
		return 0, errors.WithStack(port.ErrNotFound)
	}

	if resources[0].size >= 0 {
		return resources[0].size, nil
	}

	// getcontentlength is optional for a server.
	res, err := c.do(ctx, http.MethodHead, target, nil, nil)
	if err != nil {
		return 0, err
	}
	defer discard(res)

	switch {
	case res.StatusCode == http.StatusNotFound:
		return 0, errors.WithStack(port.ErrNotFound)
	case res.StatusCode != http.StatusOK:
		return 0, unexpected(http.MethodHead, res)
	case res.ContentLength < 0:
		return 0, errors.New("webdav: the server does not tell the size of the object")
	}

	return res.ContentLength, nil
}

func (c *Connector) WriteProvisional(ctx context.Context, key string, content io.Reader) error {
	target, err := c.objectURL(key)
	if err != nil {
		return err
	}

	segments := c.segments(key)
	if err := c.mkcol(ctx, segments[:len(segments)-1]); err != nil {
		return err
	}

	res, err := c.do(ctx, http.MethodPut, target, content, nil)
	if err != nil {
		return err
	}
	defer discard(res)

	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	default:
		return unexpected(http.MethodPut, res)
	}
}

func (c *Connector) Commit(ctx context.Context, provisionalKey, key string) error {
	source, err := c.objectURL(provisionalKey)
	if err != nil {
		return err
	}

	target, err := c.objectURL(key)
	if err != nil {
		return err
	}

	// The source is checked before the MOVE and not through its status:
	// with "Overwrite: T" a server may remove the destination before it
	// finds the source missing, so that replaying a Commit would destroy the
	// committed object.
	resources, err := c.propfind(ctx, source, "0")
	if err != nil {
		return err
	}

	if len(resources) == 0 || resources[0].collection {
		// Already committed by an earlier, interrupted attempt?
		if _, statErr := c.Stat(ctx, key); statErr != nil {
			return statErr
		}

		return nil
	}

	segments := c.segments(key)

	// With "Overwrite: T", a server removes a collection at the
	// destination, with all it holds: a file never takes the place of a
	// collection. The probe uses the collection form, which no server
	// redirects.
	existing, err := c.propfind(ctx, c.target(segments, true), "0")
	if err != nil {
		return err
	}
	if len(existing) > 0 && existing[0].collection {
		return errors.Wrapf(port.ErrConflict, "a collection is at %q", key)
	}

	if err := c.mkcol(ctx, segments[:len(segments)-1]); err != nil {
		return err
	}

	res, err := c.do(ctx, "MOVE", source, nil, map[string]string{"Destination": target, "Overwrite": "T"})
	if err != nil {
		return err
	}
	defer discard(res)

	switch res.StatusCode {
	case http.StatusCreated, http.StatusNoContent, http.StatusOK:
		return nil
	case http.StatusNotFound:
		// The source went away since the check: a concurrent Commit of the
		// same object took it.
		if _, statErr := c.Stat(ctx, key); statErr != nil {
			return statErr
		}

		return nil
	default:
		return unexpected("MOVE", res)
	}
}

// Delete first checks what the key names: DELETE on a collection removes all
// it holds, and a key that happens to be a collection is no object to remove.
func (c *Connector) Delete(ctx context.Context, key string) error {
	target, err := c.objectURL(key)
	if err != nil {
		return err
	}

	resources, err := c.propfind(ctx, target, "0")
	if err != nil {
		return err
	}

	if len(resources) == 0 || resources[0].collection {
		return nil
	}

	return c.delete(ctx, target)
}

func (c *Connector) DeletePrefix(ctx context.Context, prefix string) error {
	if err := storage.CheckPrefix(prefix); err != nil {
		return err
	}

	target := c.target(c.segments(strings.TrimSuffix(prefix, "/")), true)

	// The prefix names what is under a collection. A server takes "a.md/"
	// for the file a.md, which is not under it: only a collection goes.
	// The probe uses the collection form, which no server redirects.
	resources, err := c.propfind(ctx, target, "0")
	if err != nil {
		return err
	}
	if len(resources) == 0 || !resources[0].collection {
		return nil
	}

	return c.delete(ctx, target)
}

func (c *Connector) delete(ctx context.Context, target string) error {
	res, err := c.do(ctx, http.MethodDelete, target, nil, nil)
	if err != nil {
		return err
	}
	defer discard(res)

	switch res.StatusCode {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
		return nil
	default:
		// This includes 207, which reports members that could not be removed.
		return unexpected(http.MethodDelete, res)
	}
}

// List walks the collections one level at a time: servers commonly refuse
// "Depth: infinity", and some truncate its answer without saying so.
func (c *Connector) List(ctx context.Context, prefix string) ([]string, error) {
	objects, err := c.Scan(ctx, prefix)
	if err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(objects))
	for _, object := range objects {
		keys = append(keys, object.Key)
	}

	return keys, nil
}

func (c *Connector) Scan(ctx context.Context, prefix string) ([]port.ObjectInfo, error) {
	if err := storage.CheckScanPrefix(prefix); err != nil {
		return nil, err
	}

	return c.walk(ctx, strings.TrimSuffix(prefix, "/"), func(string) bool { return true })
}

// Walk implements port.Walker.
func (c *Connector) Walk(ctx context.Context, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	return c.walk(ctx, "", enter)
}

func (c *Connector) walk(ctx context.Context, base string, enter func(dir string) bool) ([]port.ObjectInfo, error) {
	objects := []port.ObjectInfo{}
	level := []string{base}

	var failure error

	// The collections of a level are read side by side: on a remote service
	// a tree of a few hundred ones takes minutes one request at a time.
	for len(level) > 0 && failure == nil {
		listings := make([]listing, len(level))

		group, groupCtx := errgroup.WithContext(ctx)
		group.SetLimit(scanRequests)

		for i, collection := range level {
			group.Go(func() error {
				var err error
				listings[i], err = c.scanOne(groupCtx, collection)

				return err
			})
		}

		failure = group.Wait()

		level = nil
		for _, found := range listings {
			objects = append(objects, found.objects...)
			for _, collection := range found.collections {
				if enter(collection) {
					level = append(level, collection)
				}
			}
		}
	}

	if failure != nil && !errors.Is(failure, context.DeadlineExceeded) {
		return nil, failure
	}

	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })

	return objects, failure
}

// scanRequests is how many collections a scan reads at once. The transport of
// netguard, which personal locations use, keeps as many connections.
const scanRequests = 8

// listing is what a collection holds itself.
type listing struct {
	objects     []port.ObjectInfo
	collections []string
}

func (c *Connector) scanOne(ctx context.Context, collection string) (listing, error) {
	var found listing

	resources, err := c.propfind(ctx, c.target(c.segments(collection), true), "1")
	if err != nil {
		return found, err
	}

	if resources == nil && collection == "" {
		return found, errors.New("webdav: the root collection does not exist")
	}

	for _, resource := range resources {
		// Only members are kept, which also drops the collection itself
		// and makes the walk go strictly down.
		if collection != "" && !strings.HasPrefix(resource.key, collection+"/") {
			continue
		}

		if resource.collection {
			found.collections = append(found.collections, resource.key)

			continue
		}

		if resource.size < 0 {
			// A server that keeps getcontentlength to itself still
			// answers a HEAD.
			size, err := c.Stat(ctx, resource.key)
			if errors.Is(err, port.ErrNotFound) {
				// Removed since the listing.
				continue
			}
			if err != nil {
				return found, err
			}

			resource.size = size
		}

		// Everything the server says of a version: a server whose ETag
		// stays put, or whose date counts in seconds, is still caught when
		// another of the three moves. Without an ETag nor a date, a change
		// of the same size goes unseen.
		tag := resource.etag + "|" + resource.modified + "|" + strconv.FormatInt(resource.size, 10)

		found.objects = append(found.objects, port.ObjectInfo{Key: resource.key, Size: resource.size, Tag: tag})
	}

	return found, nil
}

// mkcol creates a collection and, when the server reports them missing, its
// ancestors. It starts from the deepest one because the connector cannot know
// where the WebDAV tree of the server begins: asking above it would fail.
func (c *Connector) mkcol(ctx context.Context, segments []string) error {
	status, err := c.mkcolOne(ctx, segments)
	if err != nil {
		return err
	}

	if (status == http.StatusConflict || status == http.StatusNotFound) && len(segments) > 0 {
		if err := c.mkcol(ctx, segments[:len(segments)-1]); err != nil {
			return err
		}

		if status, err = c.mkcolOne(ctx, segments); err != nil {
			return err
		}
	}

	switch status {
	case http.StatusCreated, http.StatusOK, http.StatusNoContent, http.StatusMethodNotAllowed:
		// 405 is the answer for a collection that already exists.
		return nil
	default:
		return errors.Errorf("webdav: unexpected status %d on MKCOL", status)
	}
}

// mkcolOne creates one collection. A server answers 423 while another
// request creates the same collection, as the copy of a manifest written in
// the background does next to the upload of a file: it is asked again, a
// little later.
func (c *Connector) mkcolOne(ctx context.Context, segments []string) (int, error) {
	delay := mkcolLockedDelay

	for attempt := 0; ; attempt++ {
		res, err := c.do(ctx, "MKCOL", c.target(segments, true), nil, nil)
		if err != nil {
			return 0, err
		}
		discard(res)

		if res.StatusCode != http.StatusLocked || attempt == mkcolLockedAttempts {
			return res.StatusCode, nil
		}

		select {
		case <-ctx.Done():
			return 0, errors.WithStack(ctx.Err())
		case <-time.After(delay):
		}

		delay *= 2
	}
}

// mkcolLockedAttempts and mkcolLockedDelay bound how a locked collection is
// asked again: five more times, from 50 ms on, doubling, 1.5 s in all.
const (
	mkcolLockedAttempts = 5
	mkcolLockedDelay    = 50 * time.Millisecond
)

type resource struct {
	// key is relative to the root of the connector, without a trailing slash.
	key        string
	collection bool
	// size is -1 when the server did not give it.
	size int64
	// etag and modified are the ETag and the date of the last change, as
	// the server gave them, or "".
	etag     string
	modified string
}

type multistatus struct {
	Responses []struct {
		Href      string `xml:"DAV: href"`
		Propstats []struct {
			Prop struct {
				ResourceType struct {
					Collection *struct{} `xml:"DAV: collection"`
				} `xml:"DAV: resourcetype"`
				ContentLength string `xml:"DAV: getcontentlength"`
				ETag          string `xml:"DAV: getetag"`
				LastModified  string `xml:"DAV: getlastmodified"`
			} `xml:"DAV: prop"`
		} `xml:"DAV: propstat"`
	} `xml:"DAV: response"`
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>` +
	`<D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getetag/><D:getlastmodified/></D:prop></D:propfind>`

// propfind returns the resources a server describes under the root of the
// connector, and none when the target does not exist.
func (c *Connector) propfind(ctx context.Context, target, depth string) ([]resource, error) {
	res, err := c.do(ctx, "PROPFIND", target, strings.NewReader(propfindBody), map[string]string{
		"Depth":        depth,
		"Content-Type": "application/xml; charset=utf-8",
	})
	if err != nil {
		return nil, err
	}
	defer discard(res)

	switch res.StatusCode {
	case http.StatusMultiStatus:
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, unexpected("PROPFIND", res)
	}

	var parsed multistatus
	if err := xml.NewDecoder(res.Body).Decode(&parsed); err != nil {
		return nil, errors.Wrap(err, "webdav: unreadable PROPFIND answer")
	}

	rootPath := ""
	for _, segment := range c.root {
		rootPath += "/" + segment
	}

	// Never nil: only a missing resource is.
	resources := []resource{}

	for _, response := range parsed.Responses {
		// A href is an absolute path or a full URL, percent-encoded.
		href, err := url.Parse(strings.TrimSpace(response.Href))
		if err != nil {
			return nil, errors.Wrap(port.ErrInvalid, "webdav: unreadable href in a PROPFIND answer")
		}

		key, ok := strings.CutPrefix(strings.TrimSuffix(href.Path, "/"), rootPath+"/")
		// What is not a key was not put there by lightness.
		if !ok || storage.CheckKey(key) != nil {
			continue
		}

		found := resource{key: key, size: -1}

		for _, propstat := range response.Propstats {
			if propstat.Prop.ResourceType.Collection != nil {
				found.collection = true
			}

			if size, err := strconv.ParseInt(strings.TrimSpace(propstat.Prop.ContentLength), 10, 64); err == nil && size >= 0 {
				found.size = size
			}

			if etag := strings.TrimSpace(propstat.Prop.ETag); etag != "" {
				found.etag = etag
			}

			if modified := strings.TrimSpace(propstat.Prop.LastModified); modified != "" {
				found.modified = modified
			}
		}

		resources = append(resources, found)
	}

	return resources, nil
}

var (
	_ port.Connector = &Connector{}
	_ port.Walker    = &Connector{}
)

// Definition describes this connector to the factory.
func Definition() storage.Kind {
	return storage.Kind{
		Name: Kind,
		Fields: []storage.Field{
			{Key: "url", Label: "URL de la racine réservée à lightness", ReadLabel: "URL du dossier à lire", Required: true},
			{Key: "username", Label: "Utilisateur"},
			{Key: "password", Label: "Mot de passe", Secret: true},
		},
		Open: func(config map[string]string, client *http.Client) (port.Connector, error) {
			// A given client is the guarded one of a personal location,
			// which only speaks HTTPS.
			if client != nil && !strings.HasPrefix(strings.ToLower(config["url"]), "https://") {
				return nil, errors.Wrap(port.ErrInvalid, "the webdav URL must start with https://")
			}

			return New(Options{URL: config["url"], Username: config["username"], Password: config["password"], Client: client})
		},
		Personal: true,
	}
}
