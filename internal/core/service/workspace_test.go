package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

type wsFixture struct {
	t        *testing.T
	store    *gormstore.Store
	faulty   *testkit.Faulty
	service  *service.Workspaces
	storage  *model.StorageLocation
	alice    *service.Principal
	bob      *service.Principal
	policies policy.Set
}

func newWorkspaces(t *testing.T) *wsFixture {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	connector, err := local.New(t.TempDir())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	faulty := &testkit.Faulty{Connector: connector}
	ctx := context.Background()

	location := &model.StorageLocation{Name: "Partagé", Kind: local.Kind, Enabled: true}
	if err := store.SaveStorage(ctx, location); err != nil {
		t.Fatalf("%+v", err)
	}

	f := &wsFixture{
		t: t, store: store, faulty: faulty, storage: location,
		service: &service.Workspaces{
			Store:      store,
			Connectors: testkit.StaticFactory{Connector: faulty},
			Dependencies: map[model.ResourceKind]service.DependencyChecker{
				model.ResourceTool: func(_ context.Context, _ *service.Principal, id string) (bool, error) {
					return id != "ghost_tool", nil
				},
			},
		},
		policies: policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 1, Document: model.PolicyDocument{
			Storages:  model.ListRule{Allow: []string{location.ID}},
			Templates: model.ListRule{Allow: []string{model.Wildcard}},
			Tools:     model.ListRule{Allow: []string{model.Wildcard}},
			Limits:    model.Limits{MaxFileBytes: 1024, MaxFiles: 5, MaxWorkspaceBytes: 2048},
		}}},
	}

	f.alice = f.principal("alice")
	f.bob = f.principal("bob")

	// The copies of manifests written in the background end before the
	// store and the directories of the test go.
	t.Cleanup(f.service.WaitFolders)

	return f
}

func (f *wsFixture) principal(name string) *service.Principal {
	f.t.Helper()

	user, err := f.store.UpsertUser(context.Background(), model.Identity{Issuer: "test", Subject: name, Email: name + "@exemple.fr"}, time.Now())
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return &service.Principal{User: user, Role: "analyst", Policies: f.policies}
}

func (f *wsFixture) create(p *service.Principal, name string) *model.Workspace {
	f.t.Helper()

	created, err := f.service.Create(context.Background(), p, service.CreateRequest{Name: name, StorageID: f.storage.ID})
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return created.Workspace
}

func digest(content string) string {
	sum := sha256.Sum256([]byte(content))

	return hex.EncodeToString(sum[:])
}

// write uploads a content and returns the upsert that references it.
func (f *wsFixture) upload(p *service.Principal, workspaceID, path, content string, origin model.Origin) model.Upsert {
	f.t.Helper()

	sha := digest(content)
	if err := f.service.PutBlob(context.Background(), p, workspaceID, sha, strings.NewReader(content)); err != nil {
		f.t.Fatalf("%+v", err)
	}

	return model.Upsert{Path: path, SHA256: sha, Size: int64(len(content)), Origin: origin}
}

func (f *wsFixture) lease(p *service.Principal, workspaceID, tab string, takeover bool) *service.Lease {
	f.t.Helper()

	lease, err := f.service.AcquireLease(context.Background(), p, workspaceID, tab, takeover)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return lease
}

func (f *wsFixture) files(p *service.Principal, workspaceID string) model.Manifest {
	f.t.Helper()

	workspace, err := f.service.Get(context.Background(), p, workspaceID)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	manifest, err := f.service.Manifest(context.Background(), workspace)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return manifest
}

func commitCode(err error) service.CommitCode {
	var commitErr *service.CommitError
	if errors.As(err, &commitErr) {
		return commitErr.Code
	}

	return ""
}

// AC-04.
func TestAC04_WorkspacesAreIsolated(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	mine := f.create(f.alice, "Ventes")
	theirs := f.create(f.bob, "Ventes")

	if mine.ID == theirs.ID {
		t.Fatalf("two workspaces share an identifier")
	}

	lease := f.lease(f.alice, mine.ID, "tab", false)
	upsert := f.upload(f.alice, mine.ID, "secret.txt", "à alice", model.OriginHuman)

	_, err := f.service.Commit(ctx, f.alice, mine.ID, model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{upsert}})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Bob sees only his own, and every direct call on Alice's answers as if
	// it did not exist.
	list, _ := f.service.List(ctx, f.bob)
	if len(list) != 1 || list[0].ID != theirs.ID {
		t.Errorf("bob lists %+v", list)
	}

	if _, err := f.service.Get(ctx, f.bob, mine.ID); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Get: expected ErrNotFound, got %v", err)
	}
	if _, _, err := f.service.OpenBlob(ctx, f.bob, mine.ID, upsert.SHA256); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("OpenBlob: expected ErrNotFound, got %v", err)
	}
	if err := f.service.PutBlob(ctx, f.bob, mine.ID, upsert.SHA256, strings.NewReader("à alice")); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("PutBlob: expected ErrNotFound, got %v", err)
	}
	if _, err := f.service.Commit(ctx, f.bob, mine.ID, model.Batch{OperationID: "x", BaseRevision: 2}); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Commit: expected ErrNotFound, got %v", err)
	}
	if _, err := f.service.AcquireLease(ctx, f.bob, mine.ID, "tab", true); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("AcquireLease: expected ErrNotFound, got %v", err)
	}
	if err := f.service.Delete(ctx, f.bob, mine.ID, "Ventes"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Delete: expected ErrNotFound, got %v", err)
	}

	// The same content in Bob's workspace is not readable through his own
	// identifier either: a digest alone opens nothing.
	if _, _, err := f.service.OpenBlob(ctx, f.bob, theirs.ID, upsert.SHA256); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a digest of another workspace was served: %v", err)
	}

	if len(f.files(f.bob, theirs.ID)) != 0 {
		t.Errorf("bob's workspace is not empty")
	}
}

// AC-05.
func TestAC05_PublicationAndConcurrency(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")
	first := f.lease(f.alice, workspace.ID, "tab-1", false)

	a := f.upload(f.alice, workspace.ID, "a.txt", "aaa", model.OriginHuman)
	b := f.upload(f.alice, workspace.ID, "b.txt", "bbb", model.OriginHuman)
	batch := model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: first.Epoch, Upserts: []model.Upsert{a, b}}

	// The storage fails while the second content is made final.
	f.faulty.SetFail(func(op, key string) bool { return op == "commit" && strings.HasSuffix(key, b.SHA256) })

	if _, err := f.service.Commit(ctx, f.alice, workspace.ID, batch); !errors.Is(err, testkit.ErrInjected) {
		t.Fatalf("expected the injected failure, got %v", err)
	}

	if files := f.files(f.alice, workspace.ID); len(files) != 0 {
		t.Fatalf("a partial revision is visible: %v", files)
	}

	// The same batch, retried once the storage is back, goes in once.
	f.faulty.SetFail(nil)

	committed, err := f.service.Commit(ctx, f.alice, workspace.ID, batch)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if committed.Replayed || committed.Revision.Number != 2 {
		t.Errorf("unexpected first publication: %+v", committed)
	}

	replayed, err := f.service.Commit(ctx, f.alice, workspace.ID, batch)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !replayed.Replayed || replayed.Revision.Number != 2 {
		t.Errorf("a replayed batch was published again: %+v", replayed)
	}

	if current, _ := f.service.Get(ctx, f.alice, workspace.ID); current.Revision != 2 {
		t.Errorf("expected revision 2, got %d", current.Revision)
	}

	// A second tab reads only, until it takes over.
	second := f.lease(f.alice, workspace.ID, "tab-2", false)
	if second.Writer {
		t.Fatalf("a second tab got the write lease without asking")
	}

	second = f.lease(f.alice, workspace.ID, "tab-2", true)
	if !second.Writer || second.Epoch == first.Epoch {
		t.Fatalf("the takeover did not change hands: %+v", second)
	}

	// The first tab publishes late: refused, and nothing changes.
	late := f.upload(f.alice, workspace.ID, "late.txt", "trop tard", model.OriginHuman)

	_, err = f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{OperationID: "op2", BaseRevision: 2, LeaseEpoch: first.Epoch, Upserts: []model.Upsert{late}})
	if commitCode(err) != service.CommitLeaseLost {
		t.Fatalf("expected lease_lost, got %v", err)
	}

	if _, ok := f.files(f.alice, workspace.ID)["late.txt"]; ok {
		t.Errorf("a late write of the old tab is visible")
	}

	// The first tab asks again and learns it lost the lease.
	if again := f.lease(f.alice, workspace.ID, "tab-1", false); again.Writer {
		t.Errorf("the old tab got the lease back without a takeover")
	}

	// A batch built on an old revision is refused too.
	_, err = f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{OperationID: "op3", BaseRevision: 1, LeaseEpoch: second.Epoch, Upserts: []model.Upsert{late}})
	if commitCode(err) != service.CommitRevisionConflict {
		t.Errorf("expected revision_conflict, got %v", err)
	}
}

// The manifest copy next to the objects is a convenience: the database says
// which revision is published, so a copy that cannot be written does not
// undo a publication.
func TestCommit_ManifestCopyDoesNotDecide(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")
	lease := f.lease(f.alice, workspace.ID, "tab", false)
	a := f.upload(f.alice, workspace.ID, "a.txt", "aaa", model.OriginHuman)

	f.faulty.SetFail(func(op, key string) bool { return op == "write" && strings.Contains(key, "/revisions/") })

	batch := model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{a}}
	if _, err := f.service.Commit(ctx, f.alice, workspace.ID, batch); err != nil {
		t.Fatalf("%+v", err)
	}
	f.service.WaitFolders()

	if current, _ := f.service.Get(ctx, f.alice, workspace.ID); current.Revision != 2 {
		t.Errorf("expected revision 2, got %d", current.Revision)
	}

	if keys, _ := f.faulty.List(ctx, workspace.StoragePrefix()+model.DataFolder+"/revisions/"); len(keys) != 1 {
		t.Errorf("only the copy of the first revision should exist: %v", keys)
	}

	// A batch that loses the race leaves no copy of a revision that was
	// never published.
	f.faulty.SetFail(nil)

	b := f.upload(f.alice, workspace.ID, "b.txt", "bbb", model.OriginHuman)
	stale := model.Batch{OperationID: "op2", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{b}}

	if _, err := f.service.Commit(ctx, f.alice, workspace.ID, stale); commitCode(err) != service.CommitRevisionConflict {
		t.Fatalf("expected revision_conflict, got %v", err)
	}
	f.service.WaitFolders()

	if keys, _ := f.faulty.List(ctx, workspace.StoragePrefix()+model.DataFolder+"/revisions/"); len(keys) != 1 {
		t.Errorf("a refused batch left a manifest copy: %v", keys)
	}
}

func TestCommit_OriginAndSizesAreChecked(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")
	lease := f.lease(f.alice, workspace.ID, "tab", false)
	a := f.upload(f.alice, workspace.ID, "a.txt", "aaa", model.OriginHuman)

	try := func(op string, base int, upserts ...model.Upsert) error {
		_, err := f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{OperationID: op, BaseRevision: base, LeaseEpoch: lease.Epoch, Upserts: upserts})

		return err
	}

	// An origin the client may not speak for is not read as "no read
	// needed".
	for _, origin := range []model.Origin{"", "system", "admin"} {
		forged := a
		forged.Origin = origin

		if err := try("forged-"+string(origin), 1, forged); commitCode(err) != service.CommitInvalid {
			t.Errorf("origin %q: expected invalid_batch, got %v", origin, err)
		}
	}

	// One digest has one size, within a batch and against what is
	// published.
	wrong := a
	wrong.Path, wrong.Size = "b.txt", 4

	if err := try("sizes", 1, a, wrong); commitCode(err) != service.CommitInvalid {
		t.Errorf("two sizes for one digest: expected invalid_batch, got %v", err)
	}

	if err := try("ok", 1, a); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := try("known", 2, wrong); commitCode(err) != service.CommitInvalid {
		t.Errorf("a wrong size for a published digest: expected invalid_batch, got %v", err)
	}
}

func TestCommit_ReadBeforeWriteIsCheckedOnTheServer(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")
	lease := f.lease(f.alice, workspace.ID, "tab", false)

	commit := func(op string, base int, upserts []model.Upsert, removed []model.Removal) error {
		_, err := f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{
			OperationID: op, BaseRevision: base, LeaseEpoch: lease.Epoch, Upserts: upserts, Removed: removed,
		})

		return err
	}

	v1 := f.upload(f.alice, workspace.ID, "rapport.md", "v1", model.OriginAgent)
	if err := commit("create", 1, []model.Upsert{v1}, nil); err != nil {
		t.Fatalf("creating a new file needs no read: %+v", err)
	}

	// The human edits the file after the agent read v1.
	v2 := f.upload(f.alice, workspace.ID, "rapport.md", "v2 humaine", model.OriginHuman)
	if err := commit("human", 2, []model.Upsert{v2}, nil); err != nil {
		t.Fatalf("a human write needs no read: %+v", err)
	}

	for _, origin := range []model.Origin{model.OriginAgent, model.OriginPlugin} {
		stale := f.upload(f.alice, workspace.ID, "rapport.md", "écrasement", origin)
		stale.ReadVersion = v1.SHA256

		if err := commit("stale-"+string(origin), 3, []model.Upsert{stale}, nil); commitCode(err) != service.CommitStaleRead {
			t.Errorf("%s: expected stale_read, got %v", origin, err)
		}

		unread := stale
		unread.ReadVersion = ""

		if err := commit("unread-"+string(origin), 3, []model.Upsert{unread}, nil); commitCode(err) != service.CommitStaleRead {
			t.Errorf("%s without a read: expected stale_read, got %v", origin, err)
		}
	}

	removal := model.Removal{Path: "rapport.md", Origin: model.OriginAgent, ReadVersions: map[string]string{"rapport.md": v1.SHA256}}
	if err := commit("rm", 3, nil, []model.Removal{removal}); commitCode(err) != service.CommitStaleRead {
		t.Errorf("removal: expected stale_read, got %v", err)
	}

	if got := f.files(f.alice, workspace.ID)["rapport.md"].SHA256; got != v2.SHA256 {
		t.Errorf("the recent version was altered")
	}

	// After reading the current version, the agent may write.
	fresh := f.upload(f.alice, workspace.ID, "rapport.md", "v3 agent", model.OriginAgent)
	fresh.ReadVersion = v2.SHA256

	if err := commit("fresh", 3, []model.Upsert{fresh}, nil); err != nil {
		t.Errorf("a write after a fresh read was refused: %+v", err)
	}
}

func TestCommit_PathsAndQuotas(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")
	lease := f.lease(f.alice, workspace.ID, "tab", false)

	sha := digest("x")
	if err := f.service.PutBlob(ctx, f.alice, workspace.ID, sha, strings.NewReader("x")); err != nil {
		t.Fatalf("%+v", err)
	}

	try := func(upserts ...model.Upsert) error {
		_, err := f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{
			OperationID: "op-" + upserts[0].Path + time.Now().String(), BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: upserts,
		})

		return err
	}

	for _, p := range []string{"", "/abs.txt", "../out.txt", "a/../../out.txt", "a//b", "a/./b", "a\\b", "a/", "nul\x00"} {
		err := try(model.Upsert{Path: p, SHA256: sha, Size: 1, Origin: model.OriginHuman})
		if commitCode(err) != service.CommitInvalidPath {
			t.Errorf("path %q: expected invalid_path, got %v", p, err)
		}
	}

	// A digest nobody uploaded.
	if err := try(model.Upsert{Path: "ghost.txt", SHA256: digest("ghost"), Size: 5, Origin: model.OriginHuman}); commitCode(err) != service.CommitMissingBlob {
		t.Errorf("expected missing_blob, got %v", err)
	}

	// A content that is not what its digest says is refused at upload.
	err := f.service.PutBlob(ctx, f.alice, workspace.ID, digest("claimed"), strings.NewReader("other"))
	if commitCode(err) != service.CommitMissingBlob {
		t.Errorf("expected the upload to be refused, got %v", err)
	}

	// Too large for one file.
	big := strings.Repeat("x", 1025)
	if err := f.service.PutBlob(ctx, f.alice, workspace.ID, digest(big), strings.NewReader(big)); commitCode(err) != service.CommitQuota {
		t.Errorf("expected quota_exceeded at upload, got %v", err)
	}

	// Too many files.
	var many []model.Upsert
	for _, name := range []string{"1", "2", "3", "4", "5", "6"} {
		many = append(many, model.Upsert{Path: name, SHA256: sha, Size: 1, Origin: model.OriginHuman})
	}

	err = try(many...)

	var commitErr *service.CommitError
	if !errors.As(err, &commitErr) || commitErr.Code != service.CommitQuota || commitErr.Limit != "max_files" {
		t.Errorf("expected max_files, got %v", err)
	}

	if len(f.files(f.alice, workspace.ID)) != 0 {
		t.Errorf("a refused batch left files behind")
	}
}

func TestCreate_FromTemplate(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	template := &model.WorkspaceTemplate{Key: "csv", Name: "Analyse CSV", Spec: model.TemplateSpec{
		Files: []model.TemplateFile{{Path: "AGENTS.md", Content: "# Analyse"}, {Path: "skills/csv/SKILL.md", Content: "csv"}},
		Dependencies: []model.TemplateDependency{
			{Kind: model.ResourceTool, ID: "shell_exec", Required: true},
			{Kind: model.ResourceTool, ID: "ghost_tool", Required: false},
		},
		Restrictions: map[model.ResourceKind][]string{model.ResourceTool: {"shell_exec", "read_file"}},
	}}
	if err := f.store.PublishTemplate(ctx, template); err != nil {
		t.Fatalf("%+v", err)
	}

	created, err := f.service.Create(ctx, f.alice, service.CreateRequest{Name: "Ventes", StorageID: f.storage.ID, TemplateKey: "csv"})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(created.Omitted) != 1 || created.Omitted[0].ID != "ghost_tool" {
		t.Errorf("the unavailable optional dependency was not reported: %+v", created.Omitted)
	}

	workspace := created.Workspace
	if workspace.TemplateKey != "csv" || workspace.TemplateVersion != 1 {
		t.Errorf("the source template version was not recorded: %+v", workspace)
	}

	files := f.files(f.alice, workspace.ID)
	if len(files) != 2 || files["AGENTS.md"].SHA256 != digest("# Analyse") {
		t.Errorf("unexpected files: %v", files)
	}

	reader, _, err := f.service.OpenBlob(ctx, f.alice, workspace.ID, digest("csv"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	content, _ := io.ReadAll(reader)
	reader.Close()

	if string(content) != "csv" {
		t.Errorf("unexpected content %q", content)
	}

	// A new template version does not touch the existing workspace.
	next := &model.WorkspaceTemplate{Key: "csv", Name: "Analyse CSV", Spec: model.TemplateSpec{
		Files: []model.TemplateFile{{Path: "AGENTS.md", Content: "# V2"}},
	}}
	if err := f.store.PublishTemplate(ctx, next); err != nil {
		t.Fatalf("%+v", err)
	}

	if got := f.files(f.alice, workspace.ID)["AGENTS.md"].SHA256; got != digest("# Analyse") {
		t.Errorf("publishing a template version changed existing files")
	}

	// A missing required dependency blocks the creation and names itself.
	broken := &model.WorkspaceTemplate{Key: "broken", Name: "Cassé", Spec: model.TemplateSpec{
		Files:        []model.TemplateFile{{Path: "x", Content: "x"}},
		Dependencies: []model.TemplateDependency{{Kind: model.ResourceTool, ID: "ghost_tool", Required: true}},
	}}
	if err := f.store.PublishTemplate(ctx, broken); err != nil {
		t.Fatalf("%+v", err)
	}

	_, err = f.service.Create(ctx, f.alice, service.CreateRequest{Name: "Cassé", StorageID: f.storage.ID, TemplateKey: "broken"})

	var depErr *service.DependencyError
	if !errors.As(err, &depErr) || depErr.ID != "ghost_tool" {
		t.Fatalf("expected a dependency error naming ghost_tool, got %v", err)
	}

	if list, _ := f.service.List(ctx, f.alice); len(list) != 1 {
		t.Errorf("a blocked creation left a workspace: %+v", list)
	}

	// A template published by 0.19 may require a knowledge base: the
	// family is gone, and the dependency no longer blocks anything.
	retired := &model.WorkspaceTemplate{Key: "docs", Name: "Docs", Spec: model.TemplateSpec{
		Files:        []model.TemplateFile{{Path: "x", Content: "x"}},
		Dependencies: []model.TemplateDependency{{Kind: model.RetiredKnowledge, ID: "kb-1", Required: true}},
	}}
	if err := f.store.PublishTemplate(ctx, retired); err != nil {
		t.Fatalf("%+v", err)
	}

	created, err = f.service.Create(ctx, f.alice, service.CreateRequest{Name: "Docs", StorageID: f.storage.ID, TemplateKey: "docs"})
	if err != nil {
		t.Fatalf("a retired dependency blocked the creation: %+v", err)
	}

	if len(created.Omitted) != 0 {
		t.Errorf("a retired dependency is reported as omitted: %+v", created.Omitted)
	}
}

func TestCreate_IsAllOrNothing(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	template := &model.WorkspaceTemplate{Key: "t", Name: "T", Spec: model.TemplateSpec{
		Files: []model.TemplateFile{{Path: "a", Content: "a"}, {Path: "b", Content: "b"}},
	}}
	if err := f.store.PublishTemplate(ctx, template); err != nil {
		t.Fatalf("%+v", err)
	}

	f.faulty.SetFail(func(op, key string) bool { return op == "write" && strings.HasSuffix(key, digest("b")) })

	if _, err := f.service.Create(ctx, f.alice, service.CreateRequest{Name: "W", StorageID: f.storage.ID, TemplateKey: "t", Folder: "essai"}); err == nil {
		t.Fatalf("expected the creation to fail")
	}

	if list, _ := f.service.List(ctx, f.alice); len(list) != 0 {
		t.Errorf("a partial workspace is visible: %+v", list)
	}

	f.faulty.SetFail(nil)

	if keys, _ := f.faulty.List(ctx, "essai/"); len(keys) != 0 {
		t.Errorf("the failed creation left objects: %v", keys)
	}
}

func TestDelete(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")

	if err := f.service.Delete(ctx, f.alice, workspace.ID, "ventes"); !errors.Is(err, port.ErrInvalid) {
		t.Fatalf("a wrong confirmation must be refused, got %v", err)
	}

	// The cleanup fails: the deletion is reported as incomplete, and the
	// workspace is gone for its owner all the same.
	f.faulty.SetFail(func(op, _ string) bool { return op == "delete_prefix" })

	err := f.service.Delete(ctx, f.alice, workspace.ID, "Ventes")

	var pending *service.CleanupPendingError
	if !errors.As(err, &pending) {
		t.Fatalf("expected a pending cleanup, got %v", err)
	}

	if _, err := f.service.Get(ctx, f.alice, workspace.ID); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the workspace came back after a failed cleanup: %v", err)
	}

	failed, _ := f.store.ListWorkspacesByStatus(ctx, model.WorkspaceCleanupFailed)
	if len(failed) != 1 {
		t.Fatalf("the failed cleanup is not flagged: %+v", failed)
	}

	f.faulty.SetFail(nil)

	if err := f.service.RetryCleanup(ctx, workspace.ID); err != nil {
		t.Fatalf("%+v", err)
	}

	if keys, _ := f.faulty.List(ctx, workspace.StoragePrefix()); len(keys) != 0 {
		t.Errorf("objects remain after the cleanup: %v", keys)
	}
}

func TestStorage_WithdrawnOrDisabled(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	workspace := f.create(f.alice, "Ventes")

	// Disabled: unavailable, and the content stays.
	f.storage.Enabled = false
	if err := f.store.SaveStorage(ctx, f.storage); err != nil {
		t.Fatalf("%+v", err)
	}

	lease := f.lease(f.alice, workspace.ID, "tab", false)

	_, err := f.service.Commit(ctx, f.alice, workspace.ID, model.Batch{OperationID: "op", BaseRevision: 1, LeaseEpoch: lease.Epoch})

	var unavailable *service.UnavailableError
	if !errors.As(err, &unavailable) {
		t.Errorf("expected the storage to be unavailable, got %v", err)
	}

	if keys, _ := f.faulty.List(ctx, workspace.StoragePrefix()); len(keys) == 0 {
		t.Errorf("disabling a location removed its content")
	}

	// Withdrawn from the role: refused, with the rule.
	denied := f.principal("alice")
	denied.Policies = policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 2}}

	var forbidden *service.ForbiddenError
	if _, err := f.service.Get(ctx, denied, workspace.ID); !errors.As(err, &forbidden) {
		t.Errorf("expected a forbidden error, got %v", err)
	}
}

// The copy of a revision is written in the background: a workspace deleted
// meanwhile keeps none, whichever of the copy and the cleanup comes first.
func TestCommit_ManifestCopyOfADeletedWorkspace(t *testing.T) {
	f := newWorkspaces(t)
	ctx := context.Background()

	for i := 0; i < 20; i++ {
		workspace := f.create(f.alice, fmt.Sprintf("Ventes %d", i))
		lease := f.lease(f.alice, workspace.ID, "tab", false)
		a := f.upload(f.alice, workspace.ID, "a.txt", "aaa", model.OriginHuman)

		batch := model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: lease.Epoch, Upserts: []model.Upsert{a}}
		if _, err := f.service.Commit(ctx, f.alice, workspace.ID, batch); err != nil {
			t.Fatalf("%+v", err)
		}

		if err := f.service.Delete(ctx, f.alice, workspace.ID, workspace.Name); err != nil {
			t.Fatalf("%+v", err)
		}
		f.service.WaitFolders()

		if keys, _ := f.faulty.List(ctx, workspace.StoragePrefix()); len(keys) != 0 {
			t.Fatalf("a deleted workspace kept objects: %v", keys)
		}
	}
}
