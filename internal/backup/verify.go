package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sort"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

// VerifyOptions tunes Verify.
type VerifyOptions struct {
	// Deep reads every object and checks its digest, instead of only its
	// presence and size. It costs a full read of the storage.
	Deep bool
}

// Report is the outcome of Verify.
type Report struct {
	// Workspaces and Objects count what was checked.
	Workspaces int
	Objects    int
	// Unreachable lists the storage locations that could not be opened
	// or did not answer. Their workspaces were not checked further.
	Unreachable []UnreachableLocation
	// Workspaces with at least one problem, sorted by identifier.
	Problems []WorkspaceProblems
	// Personal holds what is wrong on the personal storage locations of
	// users. The operator runs neither these services nor their backups,
	// so these findings do not make the verification fail.
	Personal PersonalReport
}

// PersonalReport lists the findings on personal storage locations.
type PersonalReport struct {
	Unreachable []UnreachableLocation
	Problems    []WorkspaceProblems
}

// Empty reports whether no personal location has a finding.
func (p *PersonalReport) Empty() bool {
	return len(p.Unreachable) == 0 && len(p.Problems) == 0
}

// OK reports whether nothing is wrong on the storage locations of the
// instance. Findings on personal locations do not count.
func (r *Report) OK() bool {
	return len(r.Unreachable) == 0 && len(r.Problems) == 0
}

// Clean reports whether nothing is wrong anywhere, personal locations
// included.
func (r *Report) Clean() bool {
	return r.OK() && r.Personal.Empty()
}

// UnreachableLocation is a storage location Verify could not use.
type UnreachableLocation struct {
	StorageID  string
	Name       string
	OwnerID    string
	Reason     string
	Workspaces []string
}

// WorkspaceProblems lists what is wrong with the current revision of one
// workspace.
type WorkspaceProblems struct {
	WorkspaceID string
	StorageID   string
	// Error is set when the manifest itself could not be read.
	Error string
	// Missing objects are absent from the connector.
	Missing []ObjectProblem
	// Corrupt objects have the wrong size, or the wrong digest in deep
	// mode.
	Corrupt []ObjectProblem
	// Unreadable objects gave an error other than absence while the
	// location as a whole still answered.
	Unreadable []ObjectProblem
}

func (w *WorkspaceProblems) empty() bool {
	return w.Error == "" && len(w.Missing) == 0 && len(w.Corrupt) == 0 && len(w.Unreadable) == 0
}

// ObjectProblem names a file of a manifest and what was found.
type ObjectProblem struct {
	Path   string
	SHA256 string
	Detail string
}

// location is the state of a storage location during a verification.
type location struct {
	model     *model.StorageLocation
	connector port.Connector
	reason    string
}

func (l *location) personal() bool {
	return l.model != nil && l.model.Personal()
}

type objectState int

const (
	objectOK objectState = iota
	objectMissing
	objectCorrupt
	objectUnreadable
	objectLocationDown
)

// Verify checks that every file of the current revision of every active
// workspace exists in its storage location with the right size and, in
// deep mode, the right digest. It only returns an error when the database
// cannot be read; everything wrong with the storage ends up in the report.
// What is wrong on a personal location goes to Report.Personal, except a
// workspace that points at the location of another user: that one is a
// fault of the database and counts as a problem of the instance.
func Verify(ctx context.Context, store port.WorkspaceStore, factory port.ConnectorFactory, opts VerifyOptions) (*Report, error) {
	workspaces, err := store.ListWorkspacesByStatus(ctx, model.WorkspaceActive)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	sort.Slice(workspaces, func(i, j int) bool { return workspaces[i].ID < workspaces[j].ID })

	report := &Report{}
	locations := map[string]*location{}
	unreachable := map[string]*UnreachableLocation{}

	markDown := func(loc *location, storageID, workspaceID string) {
		down, ok := unreachable[storageID]
		if !ok {
			down = &UnreachableLocation{StorageID: storageID, Reason: loc.reason}
			if loc.model != nil {
				down.Name = loc.model.Name
				down.OwnerID = loc.model.OwnerID
			}

			unreachable[storageID] = down
		}
		down.Workspaces = append(down.Workspaces, workspaceID)
	}

	for _, workspace := range workspaces {
		report.Workspaces++

		loc, ok := locations[workspace.StorageID]
		if !ok {
			loc = openLocation(ctx, store, factory, workspace.StorageID)
			locations[workspace.StorageID] = loc
		}

		// A personal location serves the workspaces of its owner only. The
		// check needs no connector: it holds when the location is down too.
		if loc.personal() && loc.model.OwnerID != workspace.OwnerID {
			report.Problems = append(report.Problems, WorkspaceProblems{
				WorkspaceID: workspace.ID, StorageID: workspace.StorageID,
				Error: "the storage location belongs to another user",
			})

			continue
		}

		if loc.connector == nil {
			markDown(loc, workspace.StorageID, workspace.ID)

			continue
		}

		problems := WorkspaceProblems{WorkspaceID: workspace.ID, StorageID: workspace.StorageID}

		if workspace.Revision > 0 {
			revision, err := store.GetRevision(ctx, workspace.ID, workspace.Revision)
			if err != nil {
				problems.Error = err.Error()
			} else if down := checkManifest(ctx, loc, &workspace, revision.Manifest, opts.Deep, report, &problems); down {
				markDown(loc, workspace.StorageID, workspace.ID)
			}
		}

		// A manifest the database cannot give is a fault of the instance,
		// wherever the files are.
		switch {
		case problems.empty():
		case loc.personal() && problems.Error == "":
			report.Personal.Problems = append(report.Personal.Problems, problems)
		default:
			report.Problems = append(report.Problems, problems)
		}
	}

	for storageID, down := range unreachable {
		if locations[storageID].personal() {
			report.Personal.Unreachable = append(report.Personal.Unreachable, *down)
		} else {
			report.Unreachable = append(report.Unreachable, *down)
		}
	}

	for _, list := range [][]UnreachableLocation{report.Unreachable, report.Personal.Unreachable} {
		sort.Slice(list, func(i, j int) bool { return list[i].StorageID < list[j].StorageID })
	}

	return report, nil
}

func openLocation(ctx context.Context, store port.WorkspaceStore, factory port.ConnectorFactory, storageID string) *location {
	stored, err := store.GetStorage(ctx, storageID)
	if errors.Is(err, port.ErrNotFound) {
		return &location{reason: "the storage location does not exist"}
	}
	if err != nil {
		return &location{reason: err.Error()}
	}

	// A disabled location is still checked: disabling it hides it from
	// users, it does not make its content expendable.
	connector, err := factory.Open(ctx, stored)
	if err != nil {
		return &location{model: stored, reason: err.Error()}
	}

	return &location{model: stored, connector: connector}
}

// checkManifest fills problems for one manifest. It returns true when the
// location stopped answering, in which case the location is marked down and
// the remaining files are not checked.
func checkManifest(ctx context.Context, loc *location, workspace *model.Workspace, manifest model.Manifest, deep bool, report *Report, problems *WorkspaceProblems) bool {
	paths := make([]string, 0, len(manifest))
	for p, entry := range manifest {
		if !entry.Dir {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)

	type result struct {
		state  objectState
		detail string
	}

	checked := map[string]result{}

	for _, p := range paths {
		entry := manifest[p]

		res, ok := checked[entry.SHA256]
		if !ok {
			report.Objects++

			state, detail := checkObject(ctx, loc.connector, workspace, entry, deep)
			if state == objectUnreadable && !answers(ctx, loc.connector, workspace) {
				loc.reason = detail
				loc.connector = nil

				return true
			}

			res = result{state: state, detail: detail}
			checked[entry.SHA256] = res
		}

		problem := ObjectProblem{Path: p, SHA256: entry.SHA256, Detail: res.detail}

		switch res.state {
		case objectMissing:
			problems.Missing = append(problems.Missing, problem)
		case objectCorrupt:
			problems.Corrupt = append(problems.Corrupt, problem)
		case objectUnreadable:
			problems.Unreadable = append(problems.Unreadable, problem)
		}
	}

	return false
}

// answers tells an object that cannot be read from a location that cannot
// be reached, by listing the namespace of the workspace.
func answers(ctx context.Context, connector port.Connector, workspace *model.Workspace) bool {
	_, err := connector.List(ctx, workspace.StoragePrefix())

	return err == nil
}

func checkObject(ctx context.Context, connector port.Connector, workspace *model.Workspace, entry model.FileEntry, deep bool) (objectState, string) {
	key := workspace.ObjectKey(entry.SHA256)

	size, err := connector.Stat(ctx, key)
	if errors.Is(err, port.ErrNotFound) {
		return objectMissing, ""
	}
	if err != nil {
		return objectUnreadable, err.Error()
	}

	if size != entry.Size {
		return objectCorrupt, "size differs from the manifest"
	}

	if !deep {
		return objectOK, ""
	}

	reader, err := connector.Read(ctx, key)
	if errors.Is(err, port.ErrNotFound) {
		return objectMissing, ""
	}
	if err != nil {
		return objectUnreadable, err.Error()
	}
	defer reader.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		return objectUnreadable, err.Error()
	}

	if hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return objectCorrupt, "content does not match its digest"
	}

	return objectOK, ""
}
