package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bornholm/lightness/internal/adapter/knowledge"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
)

// sourcesFixture is a workspace of alice that feeds a base of hers.
type sourcesFixture struct {
	*wsFixture
	engine    *knowledge.Engine
	knowledge *service.Knowledge
	clock     time.Time
	// rights is what alice may do now, as Access would resolve it.
	rights *service.Principal
	base   *model.KnowledgeBase
	space  *model.Workspace
	epoch  int64
	rev    int
}

func newSources(t *testing.T) *sourcesFixture {
	t.Helper()

	f := &sourcesFixture{wsFixture: newWorkspaces(t), clock: time.Now()}

	engine, err := knowledge.Open(context.Background(), knowledge.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	f.engine = engine

	// Alice keeps personal bases besides what the fixture grants.
	document := f.policies.Role.Document
	document.Knowledge = model.ListRule{Allow: []string{model.PersonalKnowledge}}
	rights := *f.alice
	rights.Policies = policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 1, Document: document}}
	f.rights = &rights

	f.knowledge = &service.Knowledge{
		Store: f.store, Engine: engine, Locations: f.store, Workspaces: f.service, Audit: f.store,
		Principals: func(_ context.Context, userID string) (*service.Principal, error) {
			if userID == f.rights.User.ID {
				return f.rights, nil
			}

			return nil, errors.New("unknown user")
		},
		Now: func() time.Time { return f.clock },
	}
	f.service.OnPublish = f.knowledge.WorkspacePublished

	f.space = f.create(f.alice, "Documentation")
	f.epoch = f.lease(f.alice, f.space.ID, "tab", false).Epoch
	f.rev = f.space.Revision

	f.base, err = f.knowledge.SavePersonalBase(context.Background(), f.rights, service.KnowledgeBaseInput{Name: "Docs"})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return f
}

// publish commits files and removals as alice.
func (f *sourcesFixture) publish(files map[string]string, removed ...string) {
	f.t.Helper()

	batch := model.Batch{OperationID: time.Now().String(), BaseRevision: f.rev, LeaseEpoch: f.epoch}
	for path, content := range files {
		batch.Upserts = append(batch.Upserts, f.upload(f.alice, f.space.ID, path, content, model.OriginHuman))
	}
	for _, path := range removed {
		batch.Removed = append(batch.Removed, model.Removal{Path: path, Origin: model.OriginHuman})
	}

	committed, err := f.service.Commit(context.Background(), f.alice, f.space.ID, batch)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	f.rev = committed.Revision.Number
}

func (f *sourcesFixture) drain() {
	f.t.Helper()

	for range 100 {
		ran, err := f.knowledge.RunOnce(context.Background())
		if err != nil {
			f.t.Fatalf("%+v", err)
		}
		if !ran {
			return
		}
	}

	f.t.Fatal("the tasks never end")
}

func (f *sourcesFixture) found(query string) int {
	f.t.Helper()

	hits, _, err := f.engine.Search(context.Background(), query, []string{f.base.CollectionID}, 20, "")
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return len(hits)
}

func (f *sourcesFixture) paths() map[string]model.KnowledgeDocument {
	f.t.Helper()

	documents, err := f.store.ListKnowledgeDocuments(context.Background(), f.base.ID)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	out := map[string]model.KnowledgeDocument{}
	for _, document := range documents {
		out[document.Path] = document
	}

	return out
}

func (f *sourcesFixture) sourceState(id string) *model.KnowledgeSource {
	f.t.Helper()

	source, err := f.store.GetKnowledgeSource(context.Background(), id)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return source
}

// K-03: a base follows a folder of a workspace. A file changed is indexed
// again, alone; a file removed leaves the base.
func TestK03_WorkspaceSource(t *testing.T) {
	f := newSources(t)
	ctx := context.Background()

	f.publish(map[string]string{
		"docs/a.md":            "# A\n\nle mot zanzibar\n",
		"docs/b.txt":           "le mot capybara\n",
		"docs/.cache/c.md":     "# C\n\ncaché zanzibar\n",
		"notes.md":             "# Notes\n\nhors du dossier zanzibar\n",
		"docs/sous/dossier.md": "# D\n\nle mot ornithorynque\n",
	})

	source, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "/docs/", "")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if source.Prefix != "docs" {
		t.Fatalf("prefix = %q", source.Prefix)
	}

	if _, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "docs", ""); !inputError(err) {
		t.Fatalf("the same folder twice: %v", err)
	}

	if _, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "notes", "md, png"); !inputError(err) {
		t.Fatalf("a format the engine does not read: %v", err)
	}

	// Only the Markdown files of the whole workspace.
	markdown, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "", ".MD")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Bob does not feed a base with the workspace of alice.
	if _, err := f.knowledge.AddWorkspaceSource(ctx, f.bob, f.base, f.space.ID, "", ""); !inputError(err) {
		t.Fatalf("a workspace of somebody else: %v", err)
	}

	f.drain()

	markdownOnly, err := f.store.ListSourceDocuments(ctx, markdown.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if len(markdownOnly) != 3 {
		t.Fatalf("the Markdown source holds %d documents", len(markdownOnly))
	}
	if err := f.knowledge.RemoveSource(ctx, f.base, markdown.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	paths := f.paths()
	if len(paths) != 3 || paths["docs/a.md"].Status != model.KnowledgeDocumentReady || paths["docs/b.txt"].Status != model.KnowledgeDocumentReady {
		t.Fatalf("documents = %v", paths)
	}
	if f.found("zanzibar") != 1 || f.found("ornithorynque") != 1 {
		t.Fatal("the files of the folder are not found")
	}

	if got := f.sourceState(source.ID); got.Revision != f.rev || got.State != model.KnowledgeSourceReady {
		t.Fatalf("source = %+v", got)
	}

	before := paths["docs/sous/dossier.md"]

	// A publication is read 30 seconds later, with those that follow.
	f.publish(map[string]string{"docs/a.md": "# A\n\nle mot quetzal\n"}, "docs/b.txt")
	f.drain()

	if f.found("zanzibar") != 1 {
		t.Fatal("the publication was read at once")
	}

	f.clock = f.clock.Add(service.KnowledgeSyncDelay + time.Second)
	f.drain()

	if f.found("zanzibar") != 0 || f.found("quetzal") != 1 || f.found("capybara") != 0 {
		t.Fatal("the publication was not read")
	}

	after := f.paths()
	if _, gone := after["docs/b.txt"]; gone || len(after) != 2 {
		t.Fatalf("documents = %v", after)
	}

	// The unchanged file was not indexed again.
	if got := after["docs/sous/dossier.md"]; got.SHA256 != before.SHA256 || !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("an unchanged file was touched: %+v then %+v", before, got)
	}

	// Removing the source takes its documents out of the base.
	if err := f.knowledge.RemoveSource(ctx, f.base, source.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if f.found("quetzal") != 0 || f.found("ornithorynque") != 0 || len(f.paths()) != 0 {
		t.Fatal("the documents of a removed source remain")
	}
}

// K-05: a source whose owner lost the workspace is suspended, and what it
// indexed stays searchable. It follows again once the right is back.
func TestK05_SourceSuspended(t *testing.T) {
	f := newSources(t)
	ctx := context.Background()

	f.publish(map[string]string{"a.md": "# A\n\nle mot zanzibar\n"})

	source, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "", "")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	// The location of the workspace is withdrawn from the role.
	granted := f.rights
	withdrawn := *f.rights
	withdrawn.Policies = policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 2, Document: model.PolicyDocument{
		Knowledge: model.ListRule{Allow: []string{model.PersonalKnowledge}},
	}}}
	f.rights = &withdrawn

	if err := f.knowledge.SyncNow(ctx, f.base, source.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if got := f.sourceState(source.ID); got.State != model.KnowledgeSourceSuspended || got.Reason != service.KnowledgeSuspendedRefused {
		t.Fatalf("source = %+v", got)
	}
	if f.found("zanzibar") != 1 {
		t.Fatal("what a suspended source indexed is no longer found")
	}

	f.rights = granted

	if err := f.knowledge.SyncNow(ctx, f.base, source.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if got := f.sourceState(source.ID); got.State != model.KnowledgeSourceReady || got.Reason != "" {
		t.Fatalf("source = %+v", got)
	}

	// The workspace goes away.
	if err := f.service.Delete(ctx, f.alice, f.space.ID, f.space.Name); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := f.knowledge.SyncNow(ctx, f.base, source.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if got := f.sourceState(source.ID); got.State != model.KnowledgeSourceSuspended || got.Reason != service.KnowledgeSuspendedGone {
		t.Fatalf("source = %+v", got)
	}

	// A source of another base is not reached through this one.
	other, err := f.knowledge.SavePersonalBase(ctx, f.rights, service.KnowledgeBaseInput{Name: "Autre"})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if err := f.knowledge.SyncNow(ctx, other, source.ID); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("a source reached through another base: %v", err)
	}
}

// After the loss of the index, or a restore, Rebuild indexes every document
// again in a new, empty engine.
func TestKnowledgeRebuild(t *testing.T) {
	f := newSources(t)
	ctx := context.Background()

	f.publish(map[string]string{"a.md": "# A\n\nle mot zanzibar\n"})

	if _, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "", ""); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	dir := t.TempDir()

	fresh, err := knowledge.Open(ctx, knowledge.Config{Dir: dir})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = fresh.Close() })

	f.engine, f.knowledge.Engine = fresh, fresh

	count, err := f.knowledge.Rebuild(ctx)
	if err != nil || count != 1 {
		t.Fatalf("rebuild: %d, %+v", count, err)
	}

	base, err := f.store.GetKnowledgeBase(ctx, f.base.ID)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	f.base = base

	if f.found("zanzibar") != 0 {
		t.Fatal("the new engine is not empty")
	}

	f.drain()

	if f.found("zanzibar") != 1 {
		t.Fatal("the rebuild did not index the document again")
	}
	if got := f.paths()["a.md"]; got.Status != model.KnowledgeDocumentReady {
		t.Fatalf("document = %+v", got)
	}
}

// A file its owner could not read while indexing is read again once the
// access comes back, though its content did not change.
func TestKnowledge_UnreadableFileRetried(t *testing.T) {
	f := newSources(t)
	ctx := context.Background()

	f.publish(map[string]string{"a.md": "# A\n\nle mot zanzibar\n"})

	source, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "", "")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// The source is read, then the access goes before the indexing.
	if ran, err := f.knowledge.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("sync: %v %+v", ran, err)
	}

	granted := f.rights
	withdrawn := *f.rights
	withdrawn.Policies = policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 2, Document: model.PolicyDocument{
		Knowledge: model.ListRule{Allow: []string{model.PersonalKnowledge}},
	}}}
	f.rights = &withdrawn
	f.drain()

	if got := f.paths()["a.md"]; got.Error != service.KnowledgeErrorSourceUnreadable {
		t.Fatalf("document = %+v", got)
	}

	f.rights = granted

	if err := f.knowledge.SyncNow(ctx, f.base, source.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if got := f.paths()["a.md"]; got.Status != model.KnowledgeDocumentReady || got.Error != "" {
		t.Fatalf("document = %+v", got)
	}
	if f.found("zanzibar") != 1 {
		t.Fatal("the file read again is not found")
	}
}

// A source the server was reading when it stopped is read again when the
// workers start.
func TestKnowledge_InterruptedSyncRunsAgain(t *testing.T) {
	f := newSources(t)
	ctx := context.Background()

	f.publish(map[string]string{"a.md": "# A\n\nle mot zanzibar\n"})

	if _, err := f.knowledge.AddWorkspaceSource(ctx, f.rights, f.base, f.space.ID, "", ""); err != nil {
		t.Fatalf("%+v", err)
	}

	// The claim clears the due time; the server stops before the read.
	if _, err := f.store.ClaimDueKnowledgeSource(ctx, f.clock); err != nil {
		t.Fatalf("%+v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)

	go func() { done <- f.knowledge.Run(runCtx) }()

	deadline := time.Now().Add(10 * time.Second)
	for f.paths()["a.md"].Status != model.KnowledgeDocumentReady {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the interrupted source is never read again")
		}

		time.Sleep(20 * time.Millisecond)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("%+v", err)
	}
}
