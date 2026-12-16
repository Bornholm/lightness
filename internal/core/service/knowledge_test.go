package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/adapter/knowledge"
	"github.com/bornholm/lightness/internal/adapter/secret"
	"github.com/bornholm/lightness/internal/adapter/storage"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
)

type knowledgeFixture struct {
	t         *testing.T
	store     *gormstore.Store
	engine    *knowledge.Engine
	knowledge *service.Knowledge
	shared    *model.StorageLocation
	root      string
}

func newKnowledge(t *testing.T) *knowledgeFixture {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	engine, err := knowledge.Open(context.Background(), knowledge.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	root := t.TempDir()

	shared := &model.StorageLocation{Name: "Partagé", Kind: local.Kind, Config: map[string]string{"root": root}, Enabled: true}
	if err := store.SaveStorage(context.Background(), shared); err != nil {
		t.Fatalf("%+v", err)
	}

	factory := storage.NewFactory(secret.Resolver{}, local.Definition())

	return &knowledgeFixture{
		t: t, store: store, engine: engine, shared: shared, root: root,
		knowledge: &service.Knowledge{Store: store, Engine: engine, Locations: store, Connectors: factory},
	}
}

// principal signs a user in with a role whose knowledge and storages rules
// are given.
func (f *knowledgeFixture) principal(name, role string, knowledgeRule, storages model.ListRule) *service.Principal {
	f.t.Helper()

	user, err := f.store.UpsertUser(context.Background(), model.Identity{Issuer: "test", Subject: name, Email: name + "@exemple.fr"}, time.Now())
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return &service.Principal{User: user, Role: role, Policies: policy.Set{
		Role: &model.Policy{Scope: model.ScopeRole, Role: role, Version: 1, Document: model.PolicyDocument{Knowledge: knowledgeRule, Storages: storages}},
	}}
}

func (f *knowledgeFixture) admin() *service.Principal {
	return f.principal("admin", model.RoleAdmin, model.ListRule{Allow: []string{"*"}}, model.ListRule{Allow: []string{"*"}})
}

// drain runs the tasks until none is due.
func (f *knowledgeFixture) drain() {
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

func (f *knowledgeFixture) upload(base *model.KnowledgeBase, name, content string) *model.KnowledgeDocument {
	f.t.Helper()

	document, err := f.knowledge.Upload(context.Background(), base, name, strings.NewReader(content))
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return document
}

func (f *knowledgeFixture) document(id string) *model.KnowledgeDocument {
	f.t.Helper()

	document, err := f.store.GetKnowledgeDocument(context.Background(), id)
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	return document
}

// sources returns the engine sources a search finds in a base.
func (f *knowledgeFixture) sources(base *model.KnowledgeBase, query string) []string {
	f.t.Helper()

	hits, _, err := f.engine.Search(context.Background(), query, []string{base.CollectionID}, 20, "")
	if err != nil {
		f.t.Fatalf("%+v", err)
	}

	sources := make([]string, 0, len(hits))
	for _, hit := range hits {
		sources = append(sources, hit.Source)
	}

	return sources
}

// object tells whether the location of a base keeps the file of a version.
func (f *knowledgeFixture) object(base *model.KnowledgeBase, sha string) bool {
	f.t.Helper()

	_, err := os.Stat(filepath.Join(f.root, "kb", base.ID, "objects", sha))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatalf("%+v", err)
	}

	return err == nil
}

// countingStore counts the claims of tasks.
type countingStore struct {
	port.KnowledgeStore
	claims atomic.Int64
}

func (s *countingStore) ClaimKnowledgeTask(ctx context.Context, now time.Time) (*model.KnowledgeTask, error) {
	s.claims.Add(1)

	return s.KnowledgeStore.ClaimKnowledgeTask(ctx, now)
}

// A wake with nothing to do does not keep the workers turning.
func TestKnowledge_IdleWorkersWait(t *testing.T) {
	f := newKnowledge(t)
	store := &countingStore{KnowledgeStore: f.store}
	f.knowledge.Store, f.knowledge.Workers = store, 2

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- f.knowledge.Run(ctx) }()

	time.Sleep(100 * time.Millisecond)
	f.knowledge.Wake()
	time.Sleep(300 * time.Millisecond)

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("%+v", err)
	}

	// Each worker claims once at start and once per wake.
	if claims := store.claims.Load(); claims > 6 {
		t.Fatalf("%d claims for one wake", claims)
	}
}

func inputError(err error) bool {
	var input *service.KnowledgeInputError

	return errors.As(err, &input)
}

func TestKnowledge_DepositAndIndex(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()
	admin := f.admin()

	base, err := f.knowledge.SaveAdminBase(ctx, admin, service.KnowledgeBaseInput{Name: "Procédures", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	guide := f.upload(base, "guide.md", "# Guide\n\n## Démarrage\n\nLancez la commande zanzibar.\n")
	notes := f.upload(base, `C:\temp\notes.txt`, "Le mot de passe se change chaque trimestre.\n")

	if notes.Path != "notes.txt" {
		t.Fatalf("path = %q", notes.Path)
	}

	if guide.Status != model.KnowledgeDocumentPending {
		t.Fatalf("status before indexing = %q", guide.Status)
	}

	f.drain()

	indexed := f.document(guide.ID)
	if indexed.Status != model.KnowledgeDocumentReady || indexed.SHA256 == "" || indexed.PendingSHA256 != "" {
		t.Fatalf("document = %+v", indexed)
	}

	want := service.KnowledgeSourceURL(base.ID, guide.ID, indexed.SHA256)
	if got := f.sources(base, "zanzibar"); len(got) != 1 || got[0] != want {
		t.Fatalf("sources = %v, want %s", got, want)
	}

	if got := f.sources(base, "trimestre"); len(got) != 1 {
		t.Fatalf("plain text sources = %v", got)
	}

	// The same file again changes nothing and queues nothing.
	again := f.upload(base, "guide.md", "# Guide\n\n## Démarrage\n\nLancez la commande zanzibar.\n")
	if again.ID != guide.ID || again.PendingSHA256 != "" {
		t.Fatalf("same file = %+v", again)
	}

	if ran, err := f.knowledge.RunOnce(ctx); err != nil || ran {
		t.Fatalf("a task ran for the same file: %v %v", ran, err)
	}

	// A new version replaces the old one, which stops being found.
	f.upload(base, "guide.md", "# Guide\n\n## Démarrage\n\nLancez la commande quetzal.\n")
	f.drain()

	replaced := f.document(guide.ID)
	if replaced.SHA256 == indexed.SHA256 || replaced.Status != model.KnowledgeDocumentReady {
		t.Fatalf("replaced = %+v", replaced)
	}

	if got := f.sources(base, "zanzibar"); len(got) != 0 {
		t.Fatalf("the old version is still found: %v", got)
	}

	// The file of the old version goes with it.
	if f.object(base, indexed.SHA256) {
		t.Fatal("the file of the replaced version is kept")
	}
	if !f.object(base, replaced.SHA256) {
		t.Fatal("the file of the indexed version is gone")
	}
	if got := f.sources(base, "quetzal"); len(got) != 1 {
		t.Fatalf("the new version is not found: %v", got)
	}

	// Removing a document purges it.
	if err := f.knowledge.DeleteDocument(ctx, base, guide.ID); err != nil {
		t.Fatalf("%+v", err)
	}
	f.drain()

	if got := f.sources(base, "quetzal"); len(got) != 0 {
		t.Fatalf("a removed document is still found: %v", got)
	}
	if f.object(base, replaced.SHA256) {
		t.Fatal("the file of a removed document is kept")
	}
}

// A file the base refuses, or a version replaced before its indexing, does
// not stay in the location of the base.
func TestKnowledge_NoFileLeftBehind(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()

	base, err := f.knowledge.SaveAdminBase(ctx, f.admin(), service.KnowledgeBaseInput{Name: "Fichiers", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	digest := func(content string) string {
		sum := sha256.Sum256([]byte(content))

		return hex.EncodeToString(sum[:])
	}

	// Two versions before the workers run: the first is never indexed.
	f.upload(base, "a.md", "# A\n\nversion un\n")
	document := f.upload(base, "a.md", "# A\n\nversion deux\n")
	f.drain()

	if f.object(base, digest("# A\n\nversion un\n")) {
		t.Fatal("the file of a version replaced before its indexing is kept")
	}
	if got := f.document(document.ID); got.SHA256 != digest("# A\n\nversion deux\n") {
		t.Fatalf("document = %+v", got)
	}

	// A base full refuses a new file, and keeps nothing of it.
	for i := range model.MaxKnowledgeDocuments - 1 {
		if _, err := f.store.PutKnowledgeDocument(ctx, &model.KnowledgeDocument{
			BaseID: base.ID, SourceID: document.SourceID, Path: fmt.Sprintf("f%d.md", i), PendingSHA256: fmt.Sprint(i),
		}, model.MaxKnowledgeDocuments, service.KnowledgeSourceURL, time.Now()); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	if _, err := f.knowledge.Upload(ctx, base, "refusé.md", strings.NewReader("refusé")); !inputError(err) {
		t.Fatalf("upload to a full base: %v", err)
	}
	if f.object(base, digest("refusé")) {
		t.Fatal("the file of a refused deposit is kept")
	}
}

// A deposit that arrives once the base is being deleted is refused, and
// leaves nothing in its location.
func TestKnowledge_DepositIntoDeletedBase(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()

	base, err := f.knowledge.SaveAdminBase(ctx, f.admin(), service.KnowledgeBaseInput{Name: "Partante", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	stale := *base

	if err := f.knowledge.DeleteBase(ctx, base); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.knowledge.Upload(ctx, &stale, "tard.md", strings.NewReader("trop tard")); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("deposit into a deleted base: %v", err)
	}

	f.drain()

	var files []string

	if err := filepath.WalkDir(f.root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}

		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("the location keeps %v", files)
	}
}

func TestKnowledge_RefusedFiles(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()
	admin := f.admin()

	base, err := f.knowledge.SaveAdminBase(ctx, admin, service.KnowledgeBaseInput{Name: "Base", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	for _, name := range []string{"photo.png", "", "..", "archive"} {
		if _, err := f.knowledge.Upload(ctx, base, name, strings.NewReader("x")); !inputError(err) {
			t.Fatalf("%q: err = %v", name, err)
		}
	}

	big := io.LimitReader(zeros{}, model.MaxKnowledgeFileBytes+1)
	if _, err := f.knowledge.Upload(ctx, base, "big.txt", big); !inputError(err) {
		t.Fatalf("too large: err = %v", err)
	}

	// Nothing stays staged.
	staged, _ := filepath.Glob(filepath.Join(f.root, "kb", base.ID, "staging", "*"))
	if len(staged) != 0 {
		t.Fatalf("staged files left: %v", staged)
	}

	// A base without a location takes no file.
	bare, err := f.knowledge.SaveAdminBase(ctx, admin, service.KnowledgeBaseInput{Name: "Sans fichiers"})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.knowledge.Upload(ctx, bare, "a.md", strings.NewReader("# A")); !inputError(err) {
		t.Fatalf("base without location: err = %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

func TestKnowledge_FileWithoutText(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed")
	}

	f := newKnowledge(t)
	ctx := context.Background()

	base, err := f.knowledge.SaveAdminBase(ctx, f.admin(), service.KnowledgeBaseInput{Name: "Scans", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	blank, err := os.ReadFile(filepath.Join("..", "..", "adapter", "knowledge", "testdata", "blank.pdf"))
	if err != nil {
		t.Fatal(err)
	}

	text, err := os.ReadFile(filepath.Join("..", "..", "adapter", "knowledge", "testdata", "two-pages.pdf"))
	if err != nil {
		t.Fatal(err)
	}

	document := f.upload(base, "scan.pdf", string(blank))
	f.drain()

	failed := f.document(document.ID)
	if failed.Status != model.KnowledgeDocumentFailed || failed.Error != service.KnowledgeErrorNoText {
		t.Fatalf("document = %+v", failed)
	}

	// The same file fails the same way: it is not tried again.
	f.upload(base, "scan.pdf", string(blank))
	if ran, err := f.knowledge.RunOnce(ctx); err != nil || ran {
		t.Fatalf("the same failing file ran again: %v %v", ran, err)
	}

	// A text version is indexed, then the scan fails again, then the text
	// comes back: the failure goes, with the file of the scan.
	f.upload(base, "scan.pdf", string(text))
	f.drain()
	indexed := f.document(document.ID)

	f.upload(base, "scan.pdf", string(blank))
	f.drain()

	if got := f.document(document.ID); got.Error != service.KnowledgeErrorNoText || got.SHA256 != indexed.SHA256 {
		t.Fatalf("document = %+v", got)
	}

	f.upload(base, "scan.pdf", string(text))
	f.drain()

	if got := f.document(document.ID); got.Error != "" || got.FailedSHA256 != "" || got.Status != model.KnowledgeDocumentReady {
		t.Fatalf("document = %+v", got)
	}
	if f.object(base, failed.FailedSHA256) {
		t.Fatal("the file of the failed version is kept")
	}
}

func TestKnowledge_PersonalBases(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()

	right := model.ListRule{Allow: []string{model.PersonalKnowledge}}

	alice := f.principal("alice", "analyst", right, model.ListRule{})
	bob := f.principal("bob", "analyst", right, model.ListRule{})
	wildcard := f.principal("carol", "analyst", model.ListRule{Allow: []string{"*"}}, model.ListRule{})
	admin := f.admin()

	if _, err := f.knowledge.SavePersonalBase(ctx, wildcard, service.KnowledgeBaseInput{Name: "X"}); !errors.As(err, new(*service.ForbiddenError)) {
		t.Fatalf("a wildcard granted personal bases: %v", err)
	}

	base, err := f.knowledge.SavePersonalBase(ctx, alice, service.KnowledgeBaseInput{Name: "Mes notes"})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.knowledge.PersonalBase(ctx, alice, base.ID); err != nil {
		t.Fatalf("%+v", err)
	}

	for who, p := range map[string]*service.Principal{"bob": bob, "admin": admin} {
		if _, err := f.knowledge.PersonalBase(ctx, p, base.ID); !errors.Is(err, port.ErrNotFound) {
			t.Fatalf("%s opened the base of alice: %v", who, err)
		}
	}

	if _, err := f.knowledge.AdminBase(ctx, admin, base.ID); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("a personal base is an administered one: %v", err)
	}

	// The files of a personal base go to a personal location of its owner,
	// with the right to have one.
	if _, err := f.knowledge.SavePersonalBase(ctx, alice, service.KnowledgeBaseInput{Name: "Y", StorageID: f.shared.ID}); !errors.As(err, new(*service.ForbiddenError)) {
		t.Fatalf("without the right to personal locations: %v", err)
	}

	withStorage := f.principal("alice", "analyst", right, model.ListRule{Allow: []string{model.PersonalStorages}})
	if _, err := f.knowledge.SavePersonalBase(ctx, withStorage, service.KnowledgeBaseInput{Name: "Y", StorageID: f.shared.ID}); !inputError(err) {
		t.Fatalf("an administered location for a personal base: %v", err)
	}

	for i := 1; i < model.MaxPersonalKnowledgeBases; i++ {
		if _, err := f.knowledge.SavePersonalBase(ctx, alice, service.KnowledgeBaseInput{Name: "Base"}); err != nil {
			t.Fatalf("%d: %+v", i, err)
		}
	}

	if _, err := f.knowledge.SavePersonalBase(ctx, alice, service.KnowledgeBaseInput{Name: "De trop"}); !inputError(err) {
		t.Fatalf("over the limit: %v", err)
	}

	// A deleted base frees its place.
	if err := f.knowledge.DeleteBase(ctx, base); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.knowledge.SavePersonalBase(ctx, alice, service.KnowledgeBaseInput{Name: "À la place"}); err != nil {
		t.Fatalf("%+v", err)
	}
}

func TestKnowledge_DeleteBasePurges(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()

	base, err := f.knowledge.SaveAdminBase(ctx, f.admin(), service.KnowledgeBaseInput{Name: "Éphémère", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	f.upload(base, "a.md", "# A\n\nle mot ornithorynque\n")
	f.drain()

	if _, err := os.Stat(filepath.Join(f.root, "kb", base.ID)); err != nil {
		t.Fatalf("the files of the base are not kept: %v", err)
	}

	// A file still waiting when the base goes is not indexed afterwards.
	f.upload(base, "b.md", "# B\n\nle mot ornithorynque encore\n")

	if err := f.knowledge.DeleteBase(ctx, base); err != nil {
		t.Fatalf("%+v", err)
	}

	if _, err := f.knowledge.AdminBase(ctx, f.admin(), base.ID); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("a deleted base opens: %v", err)
	}

	f.drain()

	if got := f.sources(base, "ornithorynque"); len(got) != 0 {
		t.Fatalf("a deleted base is still found: %v", got)
	}

	if _, err := os.Stat(filepath.Join(f.root, "kb", base.ID)); !os.IsNotExist(err) {
		t.Fatalf("the files of the base remain: %v", err)
	}

	if _, err := f.store.GetKnowledgeBase(ctx, base.ID); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("the record of the base remains: %v", err)
	}
}

func TestKnowledge_InterruptedIndexingRunsAgain(t *testing.T) {
	f := newKnowledge(t)
	ctx := context.Background()

	base, err := f.knowledge.SaveAdminBase(ctx, f.admin(), service.KnowledgeBaseInput{Name: "Reprise", StorageID: f.shared.ID})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	document := f.upload(base, "a.md", "# A\n\n## Partie\n\nle mot capybara\n")

	// A first attempt claimed the task and indexed part of the document
	// before the server stopped.
	task, err := f.store.ClaimKnowledgeTask(ctx, time.Now())
	if err != nil {
		t.Fatalf("%+v", err)
	}

	source := service.KnowledgeSourceURL(base.ID, document.ID, task.SHA256)
	if err := f.engine.Index(ctx, base.CollectionID, source, "a.md", strings.NewReader("# A\n\nle mot capybara à moitié\n")); err != nil {
		t.Fatalf("%+v", err)
	}

	// Nothing runs while the task is held.
	if ran, err := f.knowledge.RunOnce(ctx); err != nil || ran {
		t.Fatalf("a held task ran: %v %v", ran, err)
	}

	if err := f.store.ReleaseKnowledgeTasks(ctx); err != nil {
		t.Fatalf("%+v", err)
	}

	f.drain()

	hits, _, err := f.engine.Search(ctx, "capybara", []string{base.CollectionID}, 20, "")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	if len(hits) != 1 || hits[0].Source != source {
		t.Fatalf("hits = %+v", hits)
	}

	for _, section := range hits[0].Sections {
		if strings.Contains(section.Excerpt, "moitié") {
			t.Fatalf("the partial indexing remains: %+v", hits[0].Sections)
		}
	}

	if got := f.document(document.ID); got.Status != model.KnowledgeDocumentReady {
		t.Fatalf("document = %+v", got)
	}
}

func TestKnowledge_Unavailable(t *testing.T) {
	f := newKnowledge(t)
	f.knowledge.Engine = nil

	if _, err := f.knowledge.SaveAdminBase(context.Background(), f.admin(), service.KnowledgeBaseInput{Name: "X"}); !errors.Is(err, service.ErrKnowledgeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}
