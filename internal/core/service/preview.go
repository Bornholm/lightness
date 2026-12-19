package service

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

const (
	// DefaultPreviewTTL is how long a preview address stays valid.
	DefaultPreviewTTL = time.Hour
	// defaultMaxPreviews bounds the grants the process keeps.
	defaultMaxPreviews = 10000
	// maxPreviewsPerUser bounds the grants of one person: a new one
	// replaces their oldest.
	maxPreviewsPerUser = 32
)

// PreviewGrant is an address where the server serves the published files of
// a workspace, for the frame of an extension.
type PreviewGrant struct {
	Token     string
	ExpiresAt time.Time
}

type previewGrant struct {
	userID      string
	workspaceID string
	// capability is what an active extension of the person must hold for
	// the token to serve: preview, or render for a token given to the
	// service that renders pages.
	capability string
	issuedAt   time.Time
	expiresAt  time.Time
}

// Previews hands out and checks the tokens of the preview addresses. A
// token is the only credential of a request to the preview: the frame that
// loads it has no origin and sends no cookie. It is bound to a person and a
// workspace, and their rights are checked again on every request. Tokens
// live in the memory of the process: a restart revokes them all.
type Previews struct {
	Access     *Access
	Workspaces *Workspaces
	Extensions *Extensions
	// TTL defaults to DefaultPreviewTTL, Max to 10000 grants.
	TTL time.Duration
	Max int
	Now func() time.Time

	mu sync.Mutex
	// grants is keyed by the hash of the token: the tokens themselves are
	// not kept.
	grants map[string]previewGrant
	// pages are pages held in memory for one rendering each, by the hash
	// of their token.
	pages map[string]previewPage
}

func (p *Previews) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}

	return time.Now()
}

func (p *Previews) ttl() time.Duration {
	if p.TTL > 0 {
		return p.TTL
	}

	return DefaultPreviewTTL
}

func (p *Previews) max() int {
	if p.Max > 0 {
		return p.Max
	}

	return defaultMaxPreviews
}

// notServed is what the preview answers to anything it does not serve: an
// unknown or expired token, lost rights, a missing file. The same answer for
// all of them tells nothing to whoever tries tokens.
func notServed() error {
	return errors.WithStack(port.ErrNotFound)
}

// allowed tells whether an extension active for the principal in the
// workspace has the capability.
func (p *Previews) allowed(ctx context.Context, principal *Principal, workspace *model.Workspace, capability string) (bool, error) {
	active, err := p.Extensions.Active(ctx, principal.Policies, Restriction(workspace))
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(active, func(extension model.Extension) bool {
		return slices.Contains(extension.Approved, capability)
	}), nil
}

// Issue gives the principal a preview token for a workspace they may open.
// It is refused when no extension active for them has the capability
// preview: nothing else in the application needs it.
func (p *Previews) Issue(ctx context.Context, principal *Principal, workspaceID string) (*PreviewGrant, error) {
	workspace, err := p.Workspaces.Get(ctx, principal, workspaceID)
	if err != nil {
		return nil, err
	}

	return p.issue(ctx, principal, workspace, model.CapabilityPreview, p.ttl())
}

// issue gives a token for a workspace the principal opened, bound to a
// capability one of their active extensions must hold.
func (p *Previews) issue(ctx context.Context, principal *Principal, workspace *model.Workspace, capability string, ttl time.Duration) (*PreviewGrant, error) {
	ok, err := p.allowed(ctx, principal, workspace, capability)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, errors.WithStack(&ForbiddenError{
			Kind: model.ResourceExtension, ID: capability,
			Decision: model.Decision{Reason: model.DecisionRoleNotAllowed},
		})
	}

	token, err := randomToken()
	if err != nil {
		return nil, err
	}

	now := p.now()
	grant := previewGrant{userID: principal.User.ID, workspaceID: workspace.ID, capability: capability, issuedAt: now, expiresAt: now.Add(ttl)}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.grants == nil {
		p.grants = map[string]previewGrant{}
	}

	p.purge(now)
	// A rendering evicts no preview of its person: only the table bound
	// applies to it.
	if grant.capability == model.CapabilityPreview {
		p.evict(grant.userID)
	} else {
		p.evict("")
	}
	p.grants[hashToken(token)] = grant

	return &PreviewGrant{Token: token, ExpiresAt: grant.expiresAt}, nil
}

// previewPage is a page the preview serves from memory, as the index.html
// of its token and nothing else.
type previewPage struct {
	html      []byte
	expiresAt time.Time
}

// issuePage gives a token that serves one page held in memory, for a
// rendering of a page no workspace holds. The caller checked the rights of
// the person and holds a slot of the renderings, which bounds the pages.
func (p *Previews) issuePage(html []byte, ttl time.Duration) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}

	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.pages == nil {
		p.pages = map[string]previewPage{}
	}

	for key, page := range p.pages {
		if !page.expiresAt.After(now) {
			delete(p.pages, key)
		}
	}

	p.pages[hashToken(token)] = previewPage{html: html, expiresAt: now.Add(ttl)}

	return token, nil
}

// openPage returns the page of a token of issuePage. found is false for
// any other token.
func (p *Previews) openPage(token, name string) (file *PreviewFile, found bool) {
	key := hashToken(token)

	p.mu.Lock()
	page, found := p.pages[key]

	if found && !page.expiresAt.After(p.now()) {
		delete(p.pages, key)

		found = false
	}
	p.mu.Unlock()

	if !found || name != "index.html" {
		return nil, found
	}

	return &PreviewFile{Path: name, Size: int64(len(page.html)), Content: io.NopCloser(bytes.NewReader(page.html))}, true
}

// Revoke forgets a token before it expires.
func (p *Previews) Revoke(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	key := hashToken(token)
	delete(p.grants, key)
	delete(p.pages, key)
}

// purge forgets the expired grants. The caller holds the lock.
func (p *Previews) purge(now time.Time) {
	for key, grant := range p.grants {
		if !grant.expiresAt.After(now) {
			delete(p.grants, key)
		}
	}
}

// evict makes room for a grant of a user (none for a rendering): their oldest goes when they hold
// too many, the oldest of all when the process does. The caller holds the
// lock.
func (p *Previews) evict(userID string) {
	oldest := func(match func(previewGrant) bool) (string, int) {
		var (
			key   string
			found time.Time
			count int
		)

		for k, grant := range p.grants {
			if !match(grant) {
				continue
			}

			count++

			if key == "" || grant.issuedAt.Before(found) {
				key, found = k, grant.issuedAt
			}
		}

		return key, count
	}

	// The tokens of the renderings running are left alone: their number is
	// bounded by the slots of the renderings, and evicting one would fail
	// a rendering in the middle of a load.
	if key, count := oldest(func(g previewGrant) bool { return g.userID == userID && g.capability == model.CapabilityPreview }); count >= maxPreviewsPerUser {
		delete(p.grants, key)
	}

	if len(p.grants) >= p.max() {
		// The oldest preview goes. A rendering is never evicted: the
		// slots bound them, and their token dies with the rendering. The
		// table may then go over its size by those few.
		if key, _ := oldest(func(g previewGrant) bool { return g.capability == model.CapabilityPreview }); key != "" {
			delete(p.grants, key)
		}
	}
}

// Len returns how many grants the process holds, expired ones included
// until the next purge.
func (p *Previews) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.grants)
}

// resolve finds who a token was given to, and checks again that they may
// open the workspace and still run an extension with the capability
// preview.
func (p *Previews) resolve(ctx context.Context, token string) (*Principal, *model.Workspace, error) {
	if token == "" {
		return nil, nil, notServed()
	}

	now := p.now()
	key := hashToken(token)

	p.mu.Lock()
	grant, found := p.grants[key]

	if found && !grant.expiresAt.After(now) {
		delete(p.grants, key)

		found = false
	}
	p.mu.Unlock()

	if !found {
		return nil, nil, notServed()
	}

	principal, err := p.Access.PrincipalFor(ctx, grant.userID)
	if err != nil {
		return nil, nil, noPreview(err)
	}

	workspace, err := p.Workspaces.Get(ctx, principal, grant.workspaceID)
	if err != nil {
		return nil, nil, noPreview(err)
	}

	ok, err := p.allowed(ctx, principal, workspace, grant.capability)
	if err != nil {
		return nil, nil, err
	}

	if !ok {
		return nil, nil, notServed()
	}

	return principal, workspace, nil
}

// noPreview turns a refusal into the answer of the preview, and keeps the
// errors that are failures of the server.
func noPreview(err error) error {
	var (
		forbidden *ForbiddenError
		denied    *AccessDeniedError
	)

	if errors.Is(err, port.ErrNotFound) || errors.Is(err, ErrUnauthenticated) || errors.As(err, &forbidden) || errors.As(err, &denied) {
		return notServed()
	}

	return err
}

// PreviewFile is a file of the published revision, opened for the preview.
type PreviewFile struct {
	// Path is the workspace path that was served.
	Path    string
	Size    int64
	Content io.ReadCloser
}

// Open returns a file of the last published revision of the workspace of a
// token. A path that ends with a slash, or is empty, names the index.html
// of that directory. Anything not served gives port.ErrNotFound.
func (p *Previews) Open(ctx context.Context, token, name string) (*PreviewFile, error) {
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}

	if _, err := NormalizePath(name); err != nil {
		return nil, notServed()
	}

	if token != "" {
		if file, found := p.openPage(token, name); found {
			if file == nil {
				return nil, notServed()
			}

			return file, nil
		}
	}

	principal, workspace, err := p.resolve(ctx, token)
	if err != nil {
		return nil, err
	}

	manifest, err := p.Workspaces.Manifest(ctx, workspace)
	if err != nil {
		return nil, err
	}

	entry, ok := manifest[name]
	if !ok || entry.Dir {
		return nil, notServed()
	}

	reader, size, err := p.Workspaces.OpenBlob(ctx, principal, workspace.ID, entry.SHA256)
	if err != nil {
		return nil, noPreview(err)
	}

	return &PreviewFile{Path: name, Size: size, Content: reader}, nil
}
