package backup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/backup"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/testkit"
)

// instance is a store and a storage directory, as a deployed instance has.
type instance struct {
	store     *gormstore.Store
	connector *local.Connector
	factory   testkit.StaticFactory
}

func newInstance(t *testing.T) *instance {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "lightness.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	connector, err := local.New(t.TempDir())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return &instance{store: store, connector: connector, factory: testkit.StaticFactory{Connector: connector}}
}

// source is an instance with two workspaces of two users, built through
// the service as a real instance would be.
type source struct {
	*instance
	t          *testing.T
	workspaces *service.Workspaces
	alice, bob *service.Principal
	first      *model.Workspace
	second     *model.Workspace
	// gonePrefix is where the deleted workspace kept its objects: its
	// folder is released with them.
	gonePrefix string
	// replaced is a content only an older revision references.
	replaced string
}

func digest(content string) string {
	sum := sha256.Sum256([]byte(content))

	return hex.EncodeToString(sum[:])
}

func newSource(t *testing.T) *source {
	t.Helper()

	ctx := context.Background()
	s := &source{instance: newInstance(t), t: t}

	location := &model.StorageLocation{Name: "Partagé", Kind: local.Kind, Enabled: true, Config: map[string]string{"root": "ignored"}}
	if err := s.store.SaveStorage(ctx, location); err != nil {
		t.Fatalf("%+v", err)
	}

	policies := policy.Set{Role: &model.Policy{Scope: model.ScopeRole, Role: "analyst", Version: 1, Document: model.PolicyDocument{
		Storages:  model.ListRule{Allow: []string{location.ID}},
		Templates: model.ListRule{Allow: []string{model.Wildcard}},
		Tools:     model.ListRule{Allow: []string{model.Wildcard}},
		Limits:    model.Limits{MaxFileBytes: 1 << 20, MaxFiles: 100, MaxWorkspaceBytes: 1 << 22},
	}}}

	s.workspaces = &service.Workspaces{Store: s.store, Connectors: s.factory}
	t.Cleanup(s.workspaces.WaitFolders)

	principal := func(name string) *service.Principal {
		user, err := s.store.UpsertUser(ctx, model.Identity{Issuer: "test", Subject: name, Email: name + "@exemple.fr"}, time.Now())
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return &service.Principal{User: user, Role: "analyst", Policies: policies}
	}

	s.alice = principal("alice")
	s.bob = principal("bob")

	s.first = s.create(s.alice, "Ventes", location.ID)
	s.second = s.create(s.bob, "Achats", location.ID)

	s.replaced = "première version"
	s.commit(s.alice, s.first.ID, "op1", map[string]string{"notes.txt": s.replaced, "data/chiffres.csv": "a;b\n1;2\n"})
	// The same content under two paths, and a replaced file whose old
	// content stays in the connector.
	s.commit(s.alice, s.first.ID, "op2", map[string]string{"notes.txt": "seconde version", "copie.txt": "a;b\n1;2\n"})
	s.commit(s.bob, s.second.ID, "op1", map[string]string{"lisez-moi.md": "# Achats\n", "vide.txt": ""})

	// A workspace that is deleted: its rows are kept, its objects are not
	// exported.
	gone := s.create(s.bob, "Obsolète", location.ID)
	s.commit(s.bob, gone.ID, "op1", map[string]string{"ancien.txt": "à oublier"})
	s.gonePrefix = gone.StoragePrefix()
	if err := s.workspaces.Delete(ctx, s.bob, gone.ID, "Obsolète"); err != nil {
		t.Fatalf("%+v", err)
	}

	// Rows of other tables: an encrypted token and a session.
	err := s.store.SaveUserToken(ctx, &model.UserProviderToken{
		UserID: s.alice.User.ID, ProviderID: "forge", AccessToken: []byte{0x01, 0xfe, 0x42}, RefreshToken: []byte("chiffré"),
		Expiry: time.Now().Add(time.Hour).UTC().Truncate(time.Second),
	})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	err = s.store.CreateSession(ctx, &model.Session{TokenHash: "session-alice", UserID: s.alice.User.ID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Reload the workspaces to get their current revision.
	s.first = s.get(s.first.ID)
	s.second = s.get(s.second.ID)

	return s
}

func (s *source) create(p *service.Principal, name, storageID string) *model.Workspace {
	s.t.Helper()

	created, err := s.workspaces.Create(context.Background(), p, service.CreateRequest{Name: name, StorageID: storageID})
	if err != nil {
		s.t.Fatalf("%+v", err)
	}

	return created.Workspace
}

func (s *source) get(id string) *model.Workspace {
	s.t.Helper()

	workspace, err := s.store.GetWorkspace(context.Background(), id)
	if err != nil {
		s.t.Fatalf("%+v", err)
	}

	return workspace
}

func (s *source) commit(p *service.Principal, workspaceID, operation string, files map[string]string) {
	s.t.Helper()

	ctx := context.Background()

	lease, err := s.workspaces.AcquireLease(ctx, p, workspaceID, "tab", false)
	if err != nil {
		s.t.Fatalf("%+v", err)
	}

	batch := model.Batch{OperationID: operation, BaseRevision: lease.Revision, LeaseEpoch: lease.Epoch}

	for path, content := range files {
		sha := digest(content)
		if err := s.workspaces.PutBlob(ctx, p, workspaceID, sha, strings.NewReader(content)); err != nil {
			s.t.Fatalf("%+v", err)
		}

		batch.Upserts = append(batch.Upserts, model.Upsert{
			Path: path, SHA256: sha, Size: int64(len(content)), Origin: model.OriginHuman,
			ReadVersion: s.currentVersion(workspaceID, path),
		})
	}

	if _, err := s.workspaces.Commit(ctx, p, workspaceID, batch); err != nil {
		s.t.Fatalf("%+v", err)
	}
}

func (s *source) currentVersion(workspaceID, path string) string {
	workspace := s.get(workspaceID)
	if workspace.Revision == 0 {
		return ""
	}

	revision, err := s.store.GetRevision(context.Background(), workspaceID, workspace.Revision)
	if err != nil {
		s.t.Fatalf("%+v", err)
	}

	return revision.Manifest[path].SHA256
}

func (s *source) export() []byte {
	s.t.Helper()

	var archive bytes.Buffer
	if _, err := backup.Export(context.Background(), s.store, s.factory, &archive); err != nil {
		s.t.Fatalf("%+v", err)
	}

	return archive.Bytes()
}

func readObject(t *testing.T, connector port.Connector, key string) []byte {
	t.Helper()

	reader, err := connector.Read(context.Background(), key)
	if err != nil {
		t.Fatalf("%s: %+v", key, err)
	}
	defer reader.Close()

	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return content
}

func manifest(t *testing.T, store *gormstore.Store, workspaceID string) model.Manifest {
	t.Helper()

	workspace, err := store.GetWorkspace(context.Background(), workspaceID)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	revision, err := store.GetRevision(context.Background(), workspaceID, workspace.Revision)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return revision.Manifest
}

// STO-05: an export restored into a new database and a new storage
// directory gives the same manifests and the same contents.
func TestExportRestore_RoundTrip(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	// What the folder held is not carried: the restore does not write the
	// folder back.
	if err := src.store.SaveSyncEntries(ctx, []model.WorkspaceSyncEntry{{WorkspaceID: src.first.ID, Path: "a.md", SHA256: "x", Tag: "t"}}); err != nil {
		t.Fatalf("%+v", err)
	}

	archive := src.export()

	dst := newInstance(t)
	if err := backup.Restore(ctx, dst.store, dst.factory, bytes.NewReader(archive), backup.RestoreOptions{}); err != nil {
		t.Fatalf("%+v", err)
	}

	for _, workspace := range []*model.Workspace{src.first, src.second} {
		restored, err := dst.store.GetWorkspace(ctx, workspace.ID)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if restored.Revision != workspace.Revision || restored.OwnerID != workspace.OwnerID || restored.Status != model.WorkspaceActive {
			t.Errorf("workspace %s restored as %+v", workspace.ID, restored)
		}

		want := manifest(t, src.store, workspace.ID)
		got := manifest(t, dst.store, workspace.ID)
		if !reflect.DeepEqual(want, got) {
			t.Errorf("workspace %s: manifest %v, want %v", workspace.ID, got, want)
		}

		for path, entry := range want {
			key := workspace.ObjectKey(entry.SHA256)
			if !bytes.Equal(readObject(t, src.connector, key), readObject(t, dst.connector, key)) {
				t.Errorf("workspace %s: %s differs after restore", workspace.ID, path)
			}
		}

		// The copy of the manifest is back next to the objects.
		if _, err := dst.connector.Stat(ctx, workspace.RevisionKey(workspace.Revision)); err != nil {
			t.Errorf("workspace %s: manifest copy: %v", workspace.ID, err)
		}
	}

	if entries, err := dst.store.ListSyncEntries(ctx, src.first.ID); err != nil || len(entries) != 0 {
		t.Errorf("the state of a folder was restored: %v, %v", entries, err)
	}

	// Older revisions stay in the database, but their contents are not
	// carried.
	if _, err := dst.store.GetRevision(ctx, src.first.ID, 2); err != nil {
		t.Errorf("an older revision was lost: %v", err)
	}
	if _, err := dst.connector.Stat(ctx, src.first.ObjectKey(digest(src.replaced))); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("an unreferenced object was restored: %v", err)
	}

	// The deleted workspace keeps its row, not its objects.
	deleted, err := dst.store.ListWorkspacesByStatus(ctx, model.WorkspaceDeleted)
	if err != nil || len(deleted) != 1 {
		t.Fatalf("deleted workspaces: %v, %v", deleted, err)
	}
	if deleted[0].FolderName() != "" || !strings.HasPrefix(src.gonePrefix, "obsolete-") {
		t.Fatalf("the deleted workspace kept its folder %q, or had none: %q", deleted[0].FolderName(), src.gonePrefix)
	}
	if keys, _ := dst.connector.List(ctx, src.gonePrefix); len(keys) != 0 {
		t.Errorf("objects of a deleted workspace were restored: %v", keys)
	}

	// The token comes back encrypted as it was; the session does not.
	token, err := dst.store.GetUserToken(ctx, src.alice.User.ID, "forge")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !bytes.Equal(token.AccessToken, []byte{0x01, 0xfe, 0x42}) || string(token.RefreshToken) != "chiffré" {
		t.Errorf("token restored as %+v", token)
	}
	if _, err := dst.store.GetSession(ctx, "session-alice"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a session was restored: %v", err)
	}

	report, err := backup.Verify(ctx, dst.store, dst.factory, backup.VerifyOptions{Deep: true})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !report.OK() || report.Workspaces != 2 || report.Objects != 4 {
		t.Errorf("unexpected report after restore: %+v", report)
	}

	// The restored instance exports again, to the same tables.
	var again bytes.Buffer
	if _, err := backup.Export(ctx, dst.store, dst.factory, &again); err != nil {
		t.Fatalf("%+v", err)
	}
	if !reflect.DeepEqual(entries(t, archive, "tables/"), entries(t, again.Bytes(), "tables/")) {
		t.Errorf("a second export differs from the first")
	}
}

// entries returns the content of the archive entries under prefix.
func entries(t *testing.T, archive []byte, prefix string) map[string]string {
	t.Helper()

	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	tr := tar.NewReader(gz)
	found := map[string]string{}

	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return found
		}
		if err != nil {
			t.Fatalf("%+v", err)
		}

		if strings.HasPrefix(header.Name, prefix) {
			content, _ := io.ReadAll(tr)
			found[header.Name] = string(content)
		}
	}
}

// rewrite copies an archive through edit, which returns the new content of
// an entry, or false to drop it.
func rewrite(t *testing.T, archive []byte, edit func(name string, content []byte) ([]byte, bool)) []byte {
	t.Helper()

	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var out bytes.Buffer
	gzOut := gzip.NewWriter(&out)
	tr := tar.NewReader(gz)
	tw := tar.NewWriter(gzOut)

	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%+v", err)
		}

		content, _ := io.ReadAll(tr)

		content, keep := edit(header.Name, content)
		if !keep {
			continue
		}
		header.Size = int64(len(content))

		if err := tw.WriteHeader(header); err != nil {
			t.Fatalf("%+v", err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("%+v", err)
	}
	if err := gzOut.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	return out.Bytes()
}

func TestRestore_RefusesNonEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)
	archive := src.export()

	err := backup.Restore(ctx, src.store, src.factory, bytes.NewReader(archive), backup.RestoreOptions{})
	if !errors.Is(err, backup.ErrNotEmpty) {
		t.Fatalf("expected ErrNotEmpty, got %v", err)
	}

	// Explicitly forced, the restore replaces the content, sessions
	// included.
	if err := backup.Restore(ctx, src.store, src.factory, bytes.NewReader(archive), backup.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := src.store.GetSession(ctx, "session-alice"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a forced restore kept a session: %v", err)
	}
	if files := manifest(t, src.store, src.first.ID); len(files) != 3 {
		t.Errorf("unexpected manifest after a forced restore: %v", files)
	}
}

func TestRestore_RefusesObjectNotMatchingItsDigest(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	target := src.second.ObjectKey(digest("# Achats\n"))
	tampered := rewrite(t, src.export(), func(name string, content []byte) ([]byte, bool) {
		if name == "objects/"+src.second.ID+"/"+digest("# Achats\n") {
			// Same size, different bytes.
			return []byte("# Ventes\n"), true
		}

		return content, true
	})

	dst := newInstance(t)

	err := backup.Restore(ctx, dst.store, dst.factory, bytes.NewReader(tampered), backup.RestoreOptions{})
	if !errors.Is(err, backup.ErrInvalidArchive) || !strings.Contains(err.Error(), digest("# Achats\n")) {
		t.Fatalf("expected ErrInvalidArchive naming the object, got %v", err)
	}

	// Nothing of the database was kept, and the bad content was not made
	// final.
	if workspaces, _ := dst.store.ListWorkspacesByStatus(ctx, model.WorkspaceActive); len(workspaces) != 0 {
		t.Errorf("a failed restore left rows: %v", workspaces)
	}
	if _, err := dst.connector.Stat(ctx, target); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a corrupt object was committed: %v", err)
	}
	if _, err := dst.connector.Stat(ctx, src.second.StagingKey(digest("# Achats\n"))); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("a corrupt object stayed in staging: %v", err)
	}
}

func TestRestore_RefusesArchiveMissingAnObject(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	truncated := rewrite(t, src.export(), func(name string, content []byte) ([]byte, bool) {
		return content, name != "objects/"+src.second.ID+"/"+digest("# Achats\n")
	})

	dst := newInstance(t)

	err := backup.Restore(ctx, dst.store, dst.factory, bytes.NewReader(truncated), backup.RestoreOptions{})
	if !errors.Is(err, backup.ErrInvalidArchive) || !strings.Contains(err.Error(), `"lisez-moi.md"`) {
		t.Fatalf("expected ErrInvalidArchive naming the file, got %v", err)
	}
	if workspaces, _ := dst.store.ListWorkspacesByStatus(ctx, model.WorkspaceActive); len(workspaces) != 0 {
		t.Errorf("a failed restore left rows: %v", workspaces)
	}
}

func TestVerify_DetectsMissingAndCorruptObjects(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	report, err := backup.Verify(ctx, src.store, src.factory, backup.VerifyOptions{Deep: true})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !report.OK() {
		t.Fatalf("a sound instance reported problems: %+v", report)
	}

	// One object disappears, another one is altered without changing its
	// size.
	if err := src.connector.Delete(ctx, src.second.ObjectKey(digest("# Achats\n"))); err != nil {
		t.Fatalf("%+v", err)
	}

	altered := src.first.ObjectKey(digest("seconde version"))
	if err := src.connector.WriteProvisional(ctx, altered+".tmp", strings.NewReader("seconde versioN")); err != nil {
		t.Fatalf("%+v", err)
	}
	if err := src.connector.Commit(ctx, altered+".tmp", altered); err != nil {
		t.Fatalf("%+v", err)
	}

	shallow, err := backup.Verify(ctx, src.store, src.factory, backup.VerifyOptions{})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if shallow.OK() || len(shallow.Problems) != 1 || shallow.Problems[0].WorkspaceID != src.second.ID ||
		len(shallow.Problems[0].Missing) != 1 || shallow.Problems[0].Missing[0].Path != "lisez-moi.md" {
		t.Errorf("shallow verification: %+v", shallow)
	}

	deep, err := backup.Verify(ctx, src.store, src.factory, backup.VerifyOptions{Deep: true})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	problems := map[string]backup.WorkspaceProblems{}
	for _, p := range deep.Problems {
		problems[p.WorkspaceID] = p
	}

	if corrupt := problems[src.first.ID].Corrupt; len(corrupt) != 1 || corrupt[0].Path != "notes.txt" {
		t.Errorf("deep verification did not find the altered object: %+v", deep)
	}
	if missing := problems[src.second.ID].Missing; len(missing) != 1 {
		t.Errorf("deep verification did not find the missing object: %+v", deep)
	}
}

// failingFactory stands for a storage location that cannot be opened.
type failingFactory struct{}

func (failingFactory) Open(context.Context, *model.StorageLocation) (port.Connector, error) {
	return nil, errors.New("connection refused")
}

// down is a location that opened, then stopped answering.
type down struct {
	port.Connector
}

func (down) Stat(context.Context, string) (int64, error) {
	return 0, errors.New("i/o timeout")
}

func (down) List(context.Context, string) ([]string, error) {
	return nil, errors.New("i/o timeout")
}

func TestVerify_ReportsUnreachableLocations(t *testing.T) {
	src := newSource(t)

	report, err := backup.Verify(context.Background(), src.store, failingFactory{}, backup.VerifyOptions{})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if report.OK() || len(report.Unreachable) != 1 || len(report.Unreachable[0].Workspaces) != 2 {
		t.Errorf("unexpected report: %+v", report)
	}

	// A location that opens but stops answering is reported the same way.
	report, err = backup.Verify(context.Background(), src.store, testkit.StaticFactory{Connector: down{src.connector}}, backup.VerifyOptions{})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if report.OK() || len(report.Unreachable) != 1 || len(report.Problems) != 0 {
		t.Errorf("unexpected report: %+v", report)
	}
}

func TestExport_FailsOnMissingReferencedObject(t *testing.T) {
	src := newSource(t)

	if err := src.connector.Delete(context.Background(), src.first.ObjectKey(digest("seconde version"))); err != nil {
		t.Fatalf("%+v", err)
	}

	_, err := backup.Export(context.Background(), src.store, src.factory, io.Discard)
	if err == nil {
		t.Fatal("the export succeeded without a referenced object")
	}
	if !strings.Contains(err.Error(), src.first.ID) || !strings.Contains(err.Error(), `"notes.txt"`) {
		t.Errorf("the error does not name the workspace and the path: %v", err)
	}
	if !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the error lost its cause: %v", err)
	}
}

// The pictures the conversation shows go with the archive, even when the
// current revision no longer holds them; one whose object is gone does not
// stop the backup.
func TestExportRestore_ImagesOfTheConversation(t *testing.T) {
	ctx := context.Background()
	src := newSource(t)

	message := &model.Message{
		ID: "m-image", WorkspaceID: src.first.ID, Seq: 1, Role: model.RoleTool, Content: "capture",
		Images: []model.ImageRef{
			{Path: "notes.txt", SHA256: digest(src.replaced), MediaType: "image/png", Size: int64(len(src.replaced))},
			{Path: "gone.png", SHA256: digest("never stored"), MediaType: "image/png", Size: 12},
		},
		CreatedAt: time.Now(),
	}
	if err := src.store.AppendMessage(ctx, message); err != nil {
		t.Fatalf("%+v", err)
	}

	archive := src.export()

	dst := newInstance(t)
	if err := backup.Restore(ctx, dst.store, dst.factory, bytes.NewReader(archive), backup.RestoreOptions{}); err != nil {
		t.Fatalf("%+v", err)
	}

	key := src.first.ObjectKey(digest(src.replaced))
	if !bytes.Equal(readObject(t, dst.connector, key), []byte(src.replaced)) {
		t.Errorf("the picture of an earlier version was not restored")
	}

	report, err := backup.Verify(ctx, dst.store, dst.factory, backup.VerifyOptions{Deep: true})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !report.OK() {
		t.Errorf("the restored instance does not verify: %+v", report)
	}
}
