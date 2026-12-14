package http

import (
	"encoding/base64"
	"net/http"
	"slices"
	"unicode/utf8"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/definitions"
	"github.com/bornholm/lightness/internal/http/view"
)

const collectionsPage = "/admin/collections"

// Bounds of one read of files of a collection by an extension.
const (
	maxCollectionPaths     = 256
	maxCollectionReadBytes = 16 << 20
)

func (s *Server) mountCollections() {
	s.mux.Handle("GET "+collectionsPage, s.Admin(s.handleCollectionsPage))
	s.mux.Handle("GET /api/workspaces/{id}/collections", s.Authenticated(s.handleCollectionList))
	s.mux.Handle("GET /api/workspaces/{id}/collections/{key}/files", s.Authenticated(s.handleCollectionFiles))
	s.mux.Handle("POST /api/workspaces/{id}/collections/{key}/read", s.Authenticated(s.handleCollectionRead))
}

// enabledCollections returns the collections of the directory an
// administrator turned on. One the directory holds and no synchronization
// recorded yet is not among them.
func (s *Server) enabledCollections(r *http.Request) ([]definitions.Collection, error) {
	if !s.Definitions.Configured() {
		return nil, nil
	}

	entries, err := s.Definitions.Store.ListDefinitions(r.Context())
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// A collection whose manifest is wrong is left out, not the others.
	all, _ := definitions.Collections(s.Definitions.Dir)

	return slices.DeleteFunc(all, func(collection definitions.Collection) bool {
		return !slices.ContainsFunc(entries, func(entry model.Definition) bool {
			return entry.Kind == model.DefinitionCollection && entry.Key == collection.Key && entry.Enabled
		})
	}), nil
}

// readableCollections returns the collections the principal may read from
// a workspace: those that are turned on and that the policies of their
// roles allow, when an extension active for them has the capability. The
// collections exist for the extensions: nothing else reads them.
func (s *Server) readableCollections(r *http.Request) ([]definitions.Collection, error) {
	principal := PrincipalFrom(r.Context())

	workspace, err := s.Workspaces.Get(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		return nil, err
	}

	restriction := service.Restriction(workspace)

	active, err := s.Extensions.Active(r.Context(), principal.Policies, restriction)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !slices.ContainsFunc(active, func(extension model.Extension) bool {
		return slices.Contains(extension.Approved, model.CapabilityCollections)
	}) {
		return nil, errors.WithStack(&service.ForbiddenError{
			Kind: model.ResourceExtension, ID: model.CapabilityCollections,
			Decision: model.Decision{Reason: model.DecisionRoleNotAllowed},
		})
	}

	enabled, err := s.enabledCollections(r)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(enabled, func(collection definitions.Collection) bool {
		return !principal.Policies.Evaluate(model.ResourceCollection, collection.Key, restriction).Allowed
	}), nil
}

// readableCollection tells whether the principal may read the collection
// of the request. One they may not read does not exist for them.
func (s *Server) readableCollection(r *http.Request) error {
	readable, err := s.readableCollections(r)
	if err != nil {
		return err
	}

	key := r.PathValue("key")

	if !slices.ContainsFunc(readable, func(collection definitions.Collection) bool { return collection.Key == key }) {
		return errors.Wrapf(port.ErrNotFound, "collection %q", key)
	}

	return nil
}

type collectionOut struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
}

func (s *Server) handleCollectionList(w http.ResponseWriter, r *http.Request) {
	readable, err := s.readableCollections(r)
	if err != nil {
		s.WriteError(w, r, err)

		return
	}

	out := make([]collectionOut, 0, len(readable))
	for _, collection := range readable {
		out = append(out, collectionOut{Key: collection.Key, Name: collection.Name, Description: collection.Description, Kind: collection.Kind})
	}

	WriteJSON(w, http.StatusOK, map[string]any{"collections": out})
}

func (s *Server) handleCollectionFiles(w http.ResponseWriter, r *http.Request) {
	if err := s.readableCollection(r); err != nil {
		s.WriteError(w, r, err)

		return
	}

	files, truncated, err := definitions.CollectionFiles(s.Definitions.Dir, r.PathValue("key"))
	if err != nil {
		s.WriteError(w, r, collectionError(err))

		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{"files": files, "truncated": truncated})
}

// collectionOverBudget marks a file left out of an answer that reached its
// bound: it can be asked again, unlike one that is too large.
const collectionOverBudget = "over_budget"

// collectionFileOut is one file of a read: its text, its bytes in base64
// when it is not text, or why it was not read.
type collectionFileOut struct {
	Path   string `json:"path"`
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
	Empty  bool   `json:"empty,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) handleCollectionRead(w http.ResponseWriter, r *http.Request) {
	if err := s.readableCollection(r); err != nil {
		s.WriteError(w, r, err)

		return
	}

	var in struct {
		Paths []string `json:"paths"`
	}

	if err := DecodeJSON(w, r, 256<<10, &in); err != nil {
		s.WriteError(w, r, err)

		return
	}

	if len(in.Paths) == 0 || len(in.Paths) > maxCollectionPaths {
		s.WriteError(w, r, errors.WithStack(&service.UserError{Message: "Une lecture porte sur 1 à 256 fichiers."}))

		return
	}

	out, total := make([]collectionFileOut, 0, len(in.Paths)), 0

	for _, name := range in.Paths {
		file := collectionFileOut{Path: name}

		// Past the bound of one answer, the rest is to ask again.
		if total >= maxCollectionReadBytes {
			file.Error = collectionOverBudget
			out = append(out, file)

			continue
		}

		data, err := definitions.CollectionRead(s.Definitions.Dir, r.PathValue("key"), name)

		switch {
		case err == nil && total+len(data) > maxCollectionReadBytes:
			file.Error, data = collectionOverBudget, nil
		case errors.Is(err, definitions.ErrCollectionNotFound):
			file.Error = "not_found"
		case errors.Is(err, definitions.ErrCollectionTooLarge):
			file.Error = "too_large"
		case err != nil:
			s.WriteError(w, r, errors.WithStack(err))

			return
		case len(data) == 0:
			file.Empty = true
		case utf8.Valid(data):
			file.Text = string(data)
		default:
			file.Base64 = base64.StdEncoding.EncodeToString(data)
		}

		total += len(data)
		out = append(out, file)
	}

	WriteJSON(w, http.StatusOK, map[string]any{"files": out})
}

func collectionError(err error) error {
	if errors.Is(err, definitions.ErrCollectionNotFound) {
		return errors.Wrap(port.ErrNotFound, "collection")
	}

	return errors.WithStack(err)
}

func (s *Server) handleCollectionsPage(w http.ResponseWriter, r *http.Request) {
	states, banner, err := s.definitionStates(r, model.DefinitionCollection)
	if err != nil {
		s.pageError(w, r, err)

		return
	}

	data := view.CollectionsData{Page: s.Page(r, "Collections", "collections"), States: states, Definitions: banner}
	data.FlashKind, data.Flash = flash(r)

	if s.Definitions.Configured() {
		all, problems := definitions.Collections(s.Definitions.Dir)
		data.Problems = problems

		// Only what a synchronization recorded can be turned on.
		for _, collection := range all {
			if states[collection.Key].FromDir {
				data.Collections = append(data.Collections, view.CollectionView{
					Key: collection.Key, Name: collection.Name, Description: collection.Description, Kind: collection.Kind,
				})
			}
		}
	}

	render(w, r, http.StatusOK, view.Collections(data))
}

// knownCollections feeds the policy form.
func (s *Server) knownCollections(r *http.Request) ([]view.KnownResource, error) {
	if !s.Definitions.Configured() {
		return nil, nil
	}

	all, _ := definitions.Collections(s.Definitions.Dir)

	known := make([]view.KnownResource, 0, len(all))
	for _, collection := range all {
		known = append(known, view.KnownResource{ID: collection.Key, Label: collection.Name})
	}

	return known, nil
}
