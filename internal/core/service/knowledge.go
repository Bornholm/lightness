package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

// ErrKnowledgeUnavailable means the instance has no index for knowledge
// bases: LIGHTNESS_KNOWLEDGE_DIR is empty.
var ErrKnowledgeUnavailable = errors.New("knowledge bases are unavailable")

// KnowledgeInputError is a request about a knowledge base the service
// refuses. Message is meant for the person who made it.
type KnowledgeInputError struct {
	Message string
}

func (e *KnowledgeInputError) Error() string { return "invalid knowledge base request: " + e.Message }

// Stable codes of a document that could not be indexed.
const (
	KnowledgeErrorUnsupported = "unsupported"
	KnowledgeErrorNoText      = "no_text"
	KnowledgeErrorFailed      = "index_failed"
	// KnowledgeErrorSourceUnreadable is a file of a workspace its owner can
	// no longer read.
	KnowledgeErrorSourceUnreadable = model.KnowledgeErrorSourceUnreadable
)

const (
	// knowledgeAttempts is how many times a task runs before an indexing
	// is given up. A purge never is.
	knowledgeAttempts = 5
	// knowledgeIdle is how long a worker waits for a task when nobody
	// wakes it.
	knowledgeIdle = 5 * time.Second
	// DefaultKnowledgeTaskTimeout bounds one task when none is configured.
	DefaultKnowledgeTaskTimeout = 10 * time.Minute
)

// KnowledgeBaseInput is what a person submits to create or change a base.
type KnowledgeBaseInput struct {
	// ID is empty for a new base.
	ID          string
	Name        string
	Description string
	// StorageID is read for a new base only: the files it keeps would not
	// follow a change of location. Empty, the base takes no file.
	StorageID string
}

// Knowledge keeps the knowledge bases: their documents, the files deposited
// in them and the indexing of both.
type Knowledge struct {
	Store port.KnowledgeStore
	// Engine is nil when the instance has no index: every operation then
	// returns ErrKnowledgeUnavailable.
	Engine     port.KnowledgeEngine
	Locations  port.WorkspaceStore
	Connectors port.ConnectorFactory
	// Workspaces and Principals read the workspaces that feed a base, with
	// the rights their owner has at that moment. Without them, a base
	// takes no workspace.
	Workspaces *Workspaces
	Principals func(ctx context.Context, userID string) (*Principal, error)
	// Audit records the reading of a workspace by a source. Optional.
	Audit port.AuditStore
	// Workers is how many tasks run at once, 1 when unset.
	Workers     int
	TaskTimeout time.Duration
	Now         func() time.Time

	// wake is closed and replaced to wake every waiting worker at once.
	wakeMu sync.Mutex
	wake   chan struct{}
	// objects serialises, per base, the deposit of an object and the
	// purge that deletes one no document refers to any more.
	objects sync.Map
}

func (k *Knowledge) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}

	return time.Now()
}

// signal returns the channel the next Wake closes.
func (k *Knowledge) signal() <-chan struct{} {
	k.wakeMu.Lock()
	defer k.wakeMu.Unlock()

	if k.wake == nil {
		k.wake = make(chan struct{})
	}

	return k.wake
}

// Wake tells the waiting workers that a task is waiting.
func (k *Knowledge) Wake() {
	k.wakeMu.Lock()
	defer k.wakeMu.Unlock()

	if k.wake != nil {
		close(k.wake)
	}

	k.wake = make(chan struct{})
}

// objectLock is the lock of the objects of a base.
func (k *Knowledge) objectLock(baseID string) *sync.Mutex {
	lock, _ := k.objects.LoadOrStore(baseID, &sync.Mutex{})

	return lock.(*sync.Mutex)
}

// Available reports whether the instance indexes knowledge bases.
func (k *Knowledge) Available() bool {
	return k != nil && k.Engine != nil
}

// Extensions lists the file extensions a base indexes.
func (k *Knowledge) Extensions() []string {
	if !k.Available() {
		return nil
	}

	return k.Engine.Extensions()
}

// PersonalAllowed tells whether the principal's policies grant personal
// bases.
func (k *Knowledge) PersonalAllowed(principal *Principal) model.Decision {
	return principal.Policies.Evaluate(model.ResourceKnowledge, model.PersonalKnowledge, nil)
}

// KnowledgeSourceURL is the engine source of a version of a document.
func KnowledgeSourceURL(baseID, documentID, sha string) string {
	return "kb://" + baseID + "/" + documentID + "/" + sha
}

func knowledgeObjectKey(baseID, sha string) string {
	return "kb/" + baseID + "/objects/" + sha
}

func knowledgeStagingKey(baseID string) string {
	return "kb/" + baseID + "/staging/" + uuid.NewString()
}

func knowledgePrefix(baseID string) string {
	return "kb/" + baseID + "/"
}

// ListAdmin returns the administered bases.
func (k *Knowledge) ListAdmin(ctx context.Context) ([]model.KnowledgeBase, error) {
	bases, err := k.Store.ListKnowledgeBases(ctx, "")

	return bases, errors.WithStack(err)
}

// ListPersonal returns the bases of the principal. It does not need the
// right: a user who lost it still sees and deletes what they own.
func (k *Knowledge) ListPersonal(ctx context.Context, principal *Principal) ([]model.KnowledgeBase, error) {
	bases, err := k.Store.ListKnowledgeBases(ctx, principal.User.ID)

	return bases, errors.WithStack(err)
}

// AdminBase returns an administered base to an administrator. Anything else
// gives ErrNotFound.
func (k *Knowledge) AdminBase(ctx context.Context, principal *Principal, id string) (*model.KnowledgeBase, error) {
	if !principal.IsAdmin() {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	base, err := k.Store.GetKnowledgeBase(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if base.Personal() || base.Status != model.KnowledgeBaseActive {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return base, nil
}

// PersonalBase returns a base of the principal. A base of somebody else, an
// administered base and a base that does not exist give the same
// ErrNotFound.
func (k *Knowledge) PersonalBase(ctx context.Context, principal *Principal, id string) (*model.KnowledgeBase, error) {
	base, err := k.Store.GetKnowledgeBase(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !base.Personal() || base.OwnerID != principal.User.ID || base.Status != model.KnowledgeBaseActive {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return base, nil
}

// SaveAdminBase creates or changes an administered base. Its files go to an
// administered location.
func (k *Knowledge) SaveAdminBase(ctx context.Context, principal *Principal, input KnowledgeBaseInput) (*model.KnowledgeBase, error) {
	if !principal.IsAdmin() {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	var existing *model.KnowledgeBase
	if input.ID != "" {
		base, err := k.AdminBase(ctx, principal, input.ID)
		if err != nil {
			return nil, err
		}
		existing = base
	}

	return k.save(ctx, "", existing, input, func(location *model.StorageLocation) bool {
		return !location.Personal()
	})
}

// SavePersonalBase creates or changes a base of the principal. Its files go
// to one of their personal locations.
func (k *Knowledge) SavePersonalBase(ctx context.Context, principal *Principal, input KnowledgeBaseInput) (*model.KnowledgeBase, error) {
	if err := principal.Require(model.ResourceKnowledge, model.PersonalKnowledge); err != nil {
		return nil, errors.WithStack(err)
	}

	var existing *model.KnowledgeBase
	if input.ID != "" {
		base, err := k.PersonalBase(ctx, principal, input.ID)
		if err != nil {
			return nil, err
		}
		existing = base
	}

	if existing == nil && input.StorageID != "" {
		if err := principal.Require(model.ResourceStorage, model.PersonalStorages); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	return k.save(ctx, principal.User.ID, existing, input, func(location *model.StorageLocation) bool {
		return location.Personal() && location.OwnerID == principal.User.ID
	})
}

func (k *Knowledge) save(ctx context.Context, ownerID string, existing *model.KnowledgeBase, input KnowledgeBaseInput, usable func(*model.StorageLocation) bool) (*model.KnowledgeBase, error) {
	if !k.Available() {
		return nil, errors.WithStack(ErrKnowledgeUnavailable)
	}

	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return nil, errors.WithStack(&KnowledgeInputError{Message: "Donnez un nom de 120 caractères au plus."})
	}

	description := strings.TrimSpace(input.Description)
	if utf8.RuneCountInString(description) > 1000 {
		return nil, errors.WithStack(&KnowledgeInputError{Message: "La description fait 1 000 caractères au plus."})
	}

	now := k.now()

	if existing != nil {
		existing.Name, existing.Description, existing.UpdatedAt = name, description, now

		return existing, errors.WithStack(k.Store.SaveKnowledgeBase(ctx, existing))
	}

	if input.StorageID != "" {
		location, err := k.Locations.GetStorage(ctx, input.StorageID)
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return nil, errors.WithStack(err)
		}

		if err != nil || !usable(location) || !location.Enabled {
			return nil, errors.WithStack(&KnowledgeInputError{Message: "Choisissez un emplacement actif pour les fichiers de la base."})
		}
	}

	base := &model.KnowledgeBase{
		ID: uuid.NewString(), OwnerID: ownerID, Name: name, Description: description,
		StorageID: input.StorageID, Status: model.KnowledgeBaseActive, CreatedAt: now, UpdatedAt: now,
	}

	collection, err := k.Engine.CreateCollection(ctx, base.ID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	base.CollectionID = collection

	if err := k.Store.CreateKnowledgeBase(ctx, base, model.MaxPersonalKnowledgeBases); err != nil {
		_ = k.Engine.DeleteCollection(ctx, collection)

		if errors.Is(err, port.ErrLimitReached) {
			return nil, errors.WithStack(&KnowledgeInputError{Message: "Vous avez déjà le nombre maximal de bases de connaissances."})
		}

		return nil, errors.WithStack(err)
	}

	return base, nil
}

// DeleteBase removes a base at once for everybody. Its index and the files
// deposited in it are purged afterwards.
func (k *Knowledge) DeleteBase(ctx context.Context, base *model.KnowledgeBase) error {
	purge := &model.KnowledgeTask{
		Kind: model.KnowledgeTaskPurge, BaseID: base.ID, Collection: base.CollectionID,
		RunAfter: k.now(), CreatedAt: k.now(),
	}

	if base.StorageID != "" {
		purge.ObjectsStorageID, purge.ObjectsPrefix = base.StorageID, knowledgePrefix(base.ID)
	}

	if err := k.Store.DeleteKnowledgeBase(ctx, base.ID, purge, k.now()); err != nil {
		return errors.WithStack(err)
	}

	k.Wake()

	return nil
}

// Documents returns the documents of a base, by path.
func (k *Knowledge) Documents(ctx context.Context, base *model.KnowledgeBase) ([]model.KnowledgeDocument, error) {
	documents, err := k.Store.ListKnowledgeDocuments(ctx, base.ID)

	return documents, errors.WithStack(err)
}

// FileName validates the name of a deposited file. Only its last segment is
// kept, and it must be one a path segment can be.
func FileName(name string) (string, error) {
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, "\\", "/")))

	if _, err := NormalizePath(name); err != nil || name == "." || name == "/" {
		return "", errors.WithStack(&KnowledgeInputError{Message: "Nom de fichier refusé."})
	}

	return name, nil
}

// Upload deposits a file in a base, under its name: a file of the same name
// is replaced. The file is kept by its digest in the location of the base,
// then indexed in the background.
func (k *Knowledge) Upload(ctx context.Context, base *model.KnowledgeBase, filename string, content io.Reader) (*model.KnowledgeDocument, error) {
	if !k.Available() {
		return nil, errors.WithStack(ErrKnowledgeUnavailable)
	}

	if base.StorageID == "" {
		return nil, errors.WithStack(&KnowledgeInputError{Message: "Cette base ne garde pas de fichiers : elle suit seulement des workspaces."})
	}

	name, err := FileName(filename)
	if err != nil {
		return nil, err
	}

	if !k.Engine.Supports(name) {
		return nil, errors.WithStack(&KnowledgeInputError{
			Message: "Format non pris en charge. Formats acceptés : " + strings.Join(k.Engine.Extensions(), ", ") + ".",
		})
	}

	connector, err := k.connector(ctx, base)
	if err != nil {
		return nil, err
	}

	hash := sha256.New()
	limited := &io.LimitedReader{R: content, N: model.MaxKnowledgeFileBytes + 1}
	counter := &countingReader{r: io.TeeReader(limited, hash)}

	staging := knowledgeStagingKey(base.ID)

	if err := connector.WriteProvisional(ctx, staging, counter); err != nil {
		_ = connector.Delete(ctx, staging)

		return nil, errors.WithStack(err)
	}

	if limited.N <= 0 {
		_ = connector.Delete(ctx, staging)

		return nil, errors.WithStack(&KnowledgeInputError{Message: "Le fichier dépasse 50 Mio."})
	}

	sha := hex.EncodeToString(hash.Sum(nil))

	// A purge must not delete the file between its commit and the record
	// that refers to it.
	lock := k.objectLock(base.ID)
	lock.Lock()
	defer lock.Unlock()

	// The base may have gone while the file came: its purge holds the same
	// lock.
	current, err := k.Store.GetKnowledgeBase(ctx, base.ID)
	if err == nil && current.Status != model.KnowledgeBaseActive {
		err = port.ErrNotFound
	}
	if err != nil {
		_ = connector.Delete(ctx, staging)

		return nil, errors.WithStack(err)
	}

	if err := connector.Commit(ctx, staging, knowledgeObjectKey(base.ID, sha)); err != nil {
		_ = connector.Delete(ctx, staging)

		return nil, errors.WithStack(err)
	}

	recorded := false

	defer func() {
		if recorded {
			return
		}

		// Refused, the file stays only if another document has the
		// same content.
		used, err := k.Store.KnowledgeObjectUsed(context.WithoutCancel(ctx), base.ID, sha)
		if err != nil {
			slog.ErrorContext(ctx, "knowledge deposit cleanup", slog.String("base", base.ID), slog.Any("error", err))

			return
		}

		if !used {
			_ = connector.Delete(context.WithoutCancel(ctx), knowledgeObjectKey(base.ID, sha))
		}
	}()

	source, err := k.Store.UploadSource(ctx, base.ID, k.now())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	document, err := k.Store.PutKnowledgeDocument(ctx, &model.KnowledgeDocument{
		BaseID: base.ID, SourceID: source.ID, Path: name, PendingSHA256: sha, PendingSize: counter.n,
	}, model.MaxKnowledgeDocuments, KnowledgeSourceURL, k.now())
	if errors.Is(err, port.ErrLimitReached) {
		return nil, errors.WithStack(&KnowledgeInputError{Message: "La base contient déjà le nombre maximal de documents."})
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	recorded = true

	k.Wake()

	return document, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err
}

// DeleteDocument removes a deposited file from a base. A document a
// workspace brings goes away with the file, not by hand.
func (k *Knowledge) DeleteDocument(ctx context.Context, base *model.KnowledgeBase, documentID string) error {
	document, err := k.Store.GetKnowledgeDocument(ctx, documentID)
	if err != nil {
		return errors.WithStack(err)
	}

	if document.BaseID != base.ID {
		return errors.WithStack(port.ErrNotFound)
	}

	source, err := k.Store.GetKnowledgeSource(ctx, document.SourceID)
	if err != nil {
		return errors.WithStack(err)
	}

	if source.Kind != model.KnowledgeSourceUpload {
		return errors.WithStack(&KnowledgeInputError{Message: "Ce document vient d'un workspace : retirez le fichier du workspace ou la source de la base."})
	}

	if err := k.Store.RemoveKnowledgeDocument(ctx, document.ID, k.purgeDocument(document)); err != nil {
		return errors.WithStack(err)
	}

	k.Wake()

	return nil
}

// purgeDocument is the task that removes what the engine holds of a
// document.
func (k *Knowledge) purgeDocument(document *model.KnowledgeDocument) *model.KnowledgeTask {
	purge := &model.KnowledgeTask{Kind: model.KnowledgeTaskPurge, BaseID: document.BaseID, RunAfter: k.now(), CreatedAt: k.now()}

	for _, sha := range []string{document.SHA256, document.PendingSHA256, document.FailedSHA256} {
		if sha != "" {
			purge.Sources = append(purge.Sources, KnowledgeSourceURL(document.BaseID, document.ID, sha))
		}
	}

	return purge
}

// connector opens the location that keeps the files of a base.
func (k *Knowledge) connector(ctx context.Context, base *model.KnowledgeBase) (port.Connector, error) {
	location, err := k.Locations.GetStorage(ctx, base.StorageID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(&UnavailableError{Reason: "removed"})
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// A personal location serves the bases of its owner only.
	if location.Personal() && location.OwnerID != base.OwnerID {
		return nil, errors.WithStack(&UnavailableError{Reason: "removed"})
	}

	if !location.Enabled {
		return nil, errors.WithStack(&UnavailableError{Reason: "disabled"})
	}

	connector, err := k.Connectors.Open(ctx, location)

	switch {
	case errors.Is(err, port.ErrNoEncryptionKey):
		return nil, errors.WithStack(&UnavailableError{Reason: "no_encryption_key"})
	case errors.Is(err, port.ErrUnsealFailed):
		return nil, errors.WithStack(&UnavailableError{Reason: "unreadable_secrets"})
	case err != nil:
		return nil, errors.WithStack(err)
	}

	return connector, nil
}

// Run indexes and purges until ctx ends. Tasks a previous run left running
// start again.
func (k *Knowledge) Run(ctx context.Context) error {
	if !k.Available() {
		return nil
	}

	if err := k.Store.ReleaseKnowledgeTasks(ctx); err != nil {
		return errors.WithStack(err)
	}

	// A source read when the server stopped lost its time: every source
	// that follows a workspace is read once more.
	if err := k.Store.ScheduleFollowingSources(ctx, k.now()); err != nil {
		return errors.WithStack(err)
	}

	workers := max(k.Workers, 1)

	var wg sync.WaitGroup

	for range workers {
		wg.Go(func() { k.work(ctx) })
	}

	wg.Wait()

	return nil
}

func (k *Knowledge) work(ctx context.Context) {
	for ctx.Err() == nil {
		// Taken before the run, so a Wake during it is not missed.
		signal := k.signal()

		ran, err := k.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "knowledge task", slog.Any("error", err))
		}

		if ran {
			continue
		}

		timer := time.NewTimer(knowledgeIdle)

		select {
		case <-ctx.Done():
		case <-signal:
		case <-timer.C:
		}

		timer.Stop()
	}
}

// RunOnce reads the next workspace due, or runs the next due task, if any,
// and tells whether there was one.
func (k *Knowledge) RunOnce(ctx context.Context) (bool, error) {
	source, err := k.Store.ClaimDueKnowledgeSource(ctx, k.now())

	switch {
	case err == nil:
		if err := k.sync(ctx, source); err != nil {
			// The claim cleared the time of the source: without a new one
			// it would never be read again. A stop of the server is no
			// failure of the source either.
			_ = k.Store.ScheduleKnowledgeSource(context.WithoutCancel(ctx), source.ID, k.now().Add(KnowledgeSyncDelay))

			return true, err
		}

		return true, nil
	case !errors.Is(err, port.ErrNotFound):
		return false, errors.WithStack(err)
	}

	task, err := k.Store.ClaimKnowledgeTask(ctx, k.now())
	if errors.Is(err, port.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, errors.WithStack(err)
	}

	timeout := k.TaskTimeout
	if timeout <= 0 {
		timeout = DefaultKnowledgeTaskTimeout
	}

	taskCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch task.Kind {
	case model.KnowledgeTaskIndex:
		err = k.index(taskCtx, task)
	case model.KnowledgeTaskPurge:
		err = k.purge(taskCtx, task)
	default:
		err = errors.Errorf("unknown knowledge task kind %q", task.Kind)
	}

	if err == nil {
		return true, errors.WithStack(k.Store.DeleteKnowledgeTask(ctx, task.ID))
	}

	// The server stopping is no failure of the task: it runs again.
	if ctx.Err() != nil {
		return true, nil
	}

	if task.Kind == model.KnowledgeTaskIndex && task.Attempts >= knowledgeAttempts {
		slog.WarnContext(ctx, "a document could not be indexed", slog.String("document", task.DocumentID), slog.Any("error", err))

		if settleErr := k.settle(ctx, task, KnowledgeErrorFailed); settleErr != nil {
			return true, settleErr
		}

		return true, errors.WithStack(k.Store.DeleteKnowledgeTask(ctx, task.ID))
	}

	backoff := min(time.Duration(1<<min(task.Attempts, 10))*10*time.Second, time.Hour)
	if retryErr := k.Store.RetryKnowledgeTask(ctx, task.ID, k.now().Add(backoff)); retryErr != nil {
		return true, errors.WithStack(retryErr)
	}

	return true, err
}

func (k *Knowledge) settle(ctx context.Context, task *model.KnowledgeTask, errorCode string) error {
	_, err := k.Store.SettleKnowledgeDocument(ctx, task.BaseID, task.DocumentID, task.SHA256, errorCode,
		func(sha string) string { return KnowledgeSourceURL(task.BaseID, task.DocumentID, sha) }, k.now())

	if err == nil {
		// A purge may have been queued.
		k.Wake()
	}

	return errors.WithStack(err)
}

// index indexes the pending version of a document. Whatever an earlier,
// interrupted attempt indexed of it is removed first.
func (k *Knowledge) index(ctx context.Context, task *model.KnowledgeTask) error {
	document, err := k.Store.GetKnowledgeDocument(ctx, task.DocumentID)
	if errors.Is(err, port.ErrNotFound) || (err == nil && document.PendingSHA256 != task.SHA256) {
		return k.settle(ctx, task, "")
	}
	if err != nil {
		return errors.WithStack(err)
	}

	base, err := k.Store.GetKnowledgeBase(ctx, task.BaseID)
	if err != nil {
		return errors.WithStack(err)
	}

	source, err := k.Store.GetKnowledgeSource(ctx, document.SourceID)
	if err != nil {
		return errors.WithStack(err)
	}

	engineSource := KnowledgeSourceURL(base.ID, document.ID, task.SHA256)

	if err := k.Engine.Delete(ctx, engineSource); err != nil {
		return errors.WithStack(err)
	}

	reader, err := k.open(ctx, base, source, task.SHA256)
	if errors.Is(err, errSourceUnreadable) {
		return k.settle(ctx, task, KnowledgeErrorSourceUnreadable)
	}
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()

	err = k.Engine.Index(ctx, base.CollectionID, engineSource, path.Base(document.Path), reader)

	switch {
	case errors.Is(err, port.ErrKnowledgeUnsupported):
		_ = k.Engine.Delete(ctx, engineSource)

		return k.settle(ctx, task, KnowledgeErrorUnsupported)
	case errors.Is(err, port.ErrKnowledgeNoText):
		_ = k.Engine.Delete(ctx, engineSource)

		return k.settle(ctx, task, KnowledgeErrorNoText)
	case err != nil:
		return errors.WithStack(err)
	}

	return k.settle(ctx, task, "")
}

// open reads a version of a document from where its source keeps it.
func (k *Knowledge) open(ctx context.Context, base *model.KnowledgeBase, source *model.KnowledgeSource, sha string) (io.ReadCloser, error) {
	switch source.Kind {
	case model.KnowledgeSourceUpload:
		connector, err := k.connector(ctx, base)
		if err != nil {
			return nil, err
		}

		reader, err := connector.Read(ctx, knowledgeObjectKey(base.ID, sha))

		return reader, errors.WithStack(err)
	case model.KnowledgeSourceWorkspace:
		return k.workspaceBlob(ctx, source, sha)
	default:
		return nil, errors.Errorf("unknown knowledge source kind %q", source.Kind)
	}
}

// purge removes engine sources, then, for a deleted base, its collection,
// the files it kept and its record.
func (k *Knowledge) purge(ctx context.Context, task *model.KnowledgeTask) error {
	for _, source := range task.Sources {
		if err := k.Engine.Delete(ctx, source); err != nil {
			return errors.WithStack(err)
		}
	}

	if task.Collection == "" {
		return k.purgeObjects(ctx, task)
	}

	if err := k.Engine.DeleteCollection(ctx, task.Collection); err != nil {
		return errors.WithStack(err)
	}

	// A deposit under way finishes before the files go, or sees the base
	// gone.
	lock := k.objectLock(task.BaseID)
	lock.Lock()
	defer lock.Unlock()

	if task.ObjectsStorageID != "" {
		base, err := k.Store.GetKnowledgeBase(ctx, task.BaseID)
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			return errors.WithStack(err)
		}

		if err == nil {
			connector, err := k.connector(ctx, base)

			var unavailable *UnavailableError

			switch {
			case errors.As(err, &unavailable) && unavailable.Reason == "removed":
				// The location went away with the files.
			case err != nil:
				return err
			default:
				if err := connector.DeletePrefix(ctx, task.ObjectsPrefix); err != nil {
					return errors.WithStack(err)
				}
			}
		}
	}

	if err := k.Store.RemoveKnowledgeBase(ctx, task.BaseID); err != nil {
		return errors.WithStack(err)
	}

	k.objects.Delete(task.BaseID)

	return nil
}

// purgeObjects deletes the deposited files of the versions a purge removes
// that no document of the base refers to any more. Documents share a file
// when they share its content.
func (k *Knowledge) purgeObjects(ctx context.Context, task *model.KnowledgeTask) error {
	base, err := k.Store.GetKnowledgeBase(ctx, task.BaseID)
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}

	// A base on its way out loses all its files at once.
	if base.StorageID == "" || base.Status != model.KnowledgeBaseActive {
		return nil
	}

	var connector port.Connector

	lock := k.objectLock(base.ID)
	lock.Lock()
	defer lock.Unlock()

	for _, source := range task.Sources {
		baseID, _, sha, ok := parseKnowledgeSource(source)
		if !ok || baseID != base.ID {
			continue
		}

		used, err := k.Store.KnowledgeObjectUsed(ctx, base.ID, sha)
		if err != nil {
			return errors.WithStack(err)
		}
		if used {
			continue
		}

		if connector == nil {
			connector, err = k.connector(ctx, base)

			var unavailable *UnavailableError

			switch {
			case errors.As(err, &unavailable) && unavailable.Reason == "removed":
				// The location went away with the files.
				return nil
			case err != nil:
				return err
			}
		}

		// A file a workspace brings is not in the location: deleting a
		// missing object is no error.
		if err := connector.Delete(ctx, knowledgeObjectKey(base.ID, sha)); err != nil {
			return errors.WithStack(err)
		}
	}

	return nil
}

// Rebuild points every active base at a new collection of the engine and
// queues the indexing of all their documents again. It is for an empty
// engine, after a restore or the loss of the index: the workers index the
// documents once the server runs.
func (k *Knowledge) Rebuild(ctx context.Context) (int, error) {
	if !k.Available() {
		return 0, errors.WithStack(ErrKnowledgeUnavailable)
	}

	bases, err := k.Store.ListAllKnowledgeBases(ctx)
	if err != nil {
		return 0, errors.WithStack(err)
	}

	for _, base := range bases {
		collection, err := k.Engine.CreateCollection(ctx, base.Name)
		if err != nil {
			return 0, errors.WithStack(err)
		}

		if err := k.Store.ResetKnowledgeBase(ctx, base.ID, collection, k.now()); err != nil {
			return 0, errors.WithStack(err)
		}
	}

	return len(bases), nil
}
