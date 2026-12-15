package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/schema"
)

const (
	// MaxExtensionBytes bounds a package, and what it holds once unpacked.
	MaxExtensionBytes = 8 << 20
	maxExtensionBytes = MaxExtensionBytes
	maxExtensionFiles = 256
	maxViewerSuffixes = 16
	maxContextFiles   = 4
	// MaxExtensionInstructions bounds, in characters, the instructions an
	// extension adds for the agent.
	MaxExtensionInstructions = 4000
	// MaxContextFileBytes bounds what one context file of an extension adds
	// to the instructions of the agent.
	MaxContextFileBytes = 16 << 10
)

var (
	extensionID      = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)
	extensionVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)
	extensionTool    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	extensionSlot    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	viewerSuffix     = regexp.MustCompile(`^\.[a-z0-9][a-z0-9._-]{0,15}$`)
)

// ExtensionError is a package the kernel refuses, or an operation that does
// not apply. Its message is shown to the administrator.
type ExtensionError struct {
	Message string
}

func (e *ExtensionError) Error() string { return "extension refused: " + e.Message }

func refuseExtension(message string) error {
	return errors.WithStack(&ExtensionError{Message: message})
}

// Extensions installs and serves the Web extensions. Installing is the
// operator's and the administrator's business: nothing in a workspace can
// add or enable one.
type Extensions struct {
	Store port.ExtensionStore
	Now   func() time.Time

	mu sync.RWMutex
	// defaults are the extensions the server shipped and installed itself:
	// a role uses them without naming them in its policy.
	defaults map[string]bool
}

// InstallDefaults installs the extensions the server ships with and
// approves their capabilities: the operator who deploys the binary vouches
// for them. A package already installed is left alone. An extension the
// administrator disabled stays disabled, whatever version comes. One they
// deleted comes back at the next start: disabling is how to turn it off.
func (e *Extensions) InstallDefaults(ctx context.Context, packages [][]byte) error {
	installed, err := e.Store.ListExtensions(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	bySum, disabled := map[string]model.Extension{}, map[string]bool{}
	for _, extension := range installed {
		bySum[extension.SHA256] = extension
		disabled[extension.ID] = extension.Status == model.ExtensionDisabled
	}

	ids := map[string]bool{}

	for _, archive := range packages {
		sum := sha256.Sum256(archive)

		extension, same := bySum[hex.EncodeToString(sum[:])]
		if !same {
			installed, err := e.Install(ctx, archive)
			if err != nil {
				return errors.Wrap(err, "default extension")
			}

			extension = *installed
		}

		ids[extension.ID] = true

		// Pending means new, a version that asks for more, or a start
		// that stopped before the approval: all are approved. Disabled is
		// the administrator's word and stays, even when the new version
		// asks for more.
		var err error

		switch {
		case disabled[extension.ID]:
			if extension.Status != model.ExtensionDisabled {
				err = e.Disable(ctx, extension.ID)
			}
		case extension.Status == model.ExtensionPending:
			err = e.Approve(ctx, extension.ID)
		}

		if err != nil {
			return err
		}
	}

	e.mu.Lock()
	e.defaults = ids
	e.mu.Unlock()

	return nil
}

// Reserve notes the extensions the server ships with, without installing
// them: a command that has no server to start still knows their names.
func (e *Extensions) Reserve(packages [][]byte) error {
	ids := map[string]bool{}

	for _, archive := range packages {
		manifest, err := e.Check(archive)
		if err != nil {
			return errors.Wrap(err, "default extension")
		}

		ids[manifest.ID] = true
	}

	e.mu.Lock()
	e.defaults = ids
	e.mu.Unlock()

	return nil
}

// Check reads a package and returns its manifest, or why the package is
// refused. It installs nothing.
func (e *Extensions) Check(archive []byte) (model.ExtensionManifest, error) {
	manifest, _, err := readPackage(archive)

	return manifest, err
}

// IsDefault tells whether the server shipped this extension.
func (e *Extensions) IsDefault(id string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.defaults[id]
}

// allowed applies the policies to an extension. A default extension needs
// no line in the policy of a role: it is refused only when the role or the
// instance denies it, or when the template of the workspace leaves it out.
func (e *Extensions) allowed(set policy.Set, id string, restriction policy.Restriction) bool {
	decision := set.Evaluate(model.ResourceExtension, id, restriction)
	if decision.Allowed {
		return true
	}

	if decision.Reason != model.DecisionRoleNotAllowed || !e.IsDefault(id) {
		return false
	}

	names, restricted := restriction[model.ResourceExtension]

	return !restricted || slices.Contains(names, id)
}

func (e *Extensions) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}

	return time.Now()
}

// Install reads a package and installs the version it holds. A version that
// asks for nothing more than what was approved stays approved. Any other
// waits for the administrator.
func (e *Extensions) Install(ctx context.Context, archive []byte) (*model.Extension, error) {
	manifest, files, err := readPackage(archive)
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(archive)
	extension := &model.Extension{
		ID: manifest.ID, Version: manifest.Version, SHA256: hex.EncodeToString(sum[:]), Manifest: manifest,
		Status: model.ExtensionPending, InstalledAt: e.now(),
	}

	previous, err := e.Store.GetExtension(ctx, manifest.ID)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}

	if err == nil {
		extension.Priority = previous.Priority

		// What stays approved is what was approved and is still asked
		// for. A capability a version gives up is gone: getting it back
		// later is a new request.
		for _, capability := range manifest.Capabilities {
			if slices.Contains(previous.Approved, capability) {
				extension.Approved = append(extension.Approved, capability)
			}
		}

		asksMore := slices.ContainsFunc(manifest.Capabilities, func(capability string) bool {
			return !slices.Contains(previous.Approved, capability)
		})

		// Disabled is the administrator's word: it holds whatever the
		// version asks for, and never passes through pending.
		if previous.Status == model.ExtensionDisabled || (previous.Status != model.ExtensionPending && !asksMore) {
			extension.Status = previous.Status
			extension.ApprovedAt = previous.ApprovedAt
		}
	}

	if err := e.Store.SaveExtension(ctx, extension, files); err != nil {
		return nil, errors.WithStack(err)
	}

	return extension, nil
}

// readPackage unpacks a package and checks its manifest.
func readPackage(archive []byte) (model.ExtensionManifest, []model.ExtensionFile, error) {
	var manifest model.ExtensionManifest

	if len(archive) > maxExtensionBytes {
		return manifest, nil, refuseExtension("Le paquet dépasse 8 Mo.")
	}

	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return manifest, nil, refuseExtension("Le paquet n'est pas une archive zip lisible.")
	}

	if len(reader.File) > maxExtensionFiles {
		return manifest, nil, refuseExtension("Le paquet contient trop de fichiers.")
	}

	var (
		files []model.ExtensionFile
		total int64
	)

	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() {
			continue
		}

		name := entry.Name
		if name != path.Clean(name) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\x00") {
			return manifest, nil, refuseExtension("Le paquet contient un chemin de fichier invalide.")
		}

		source, err := entry.Open()
		if err != nil {
			return manifest, nil, refuseExtension("Le paquet contient un fichier illisible.")
		}

		data, err := io.ReadAll(io.LimitReader(source, maxExtensionBytes-total+1))
		_ = source.Close()

		if err != nil {
			return manifest, nil, refuseExtension("Le paquet contient un fichier illisible.")
		}

		// The declared sizes of a zip are the archive's word: what
		// counts is what was really read.
		total += int64(len(data))
		if total > maxExtensionBytes {
			return manifest, nil, refuseExtension("Le paquet décompressé dépasse 8 Mo.")
		}

		files = append(files, model.ExtensionFile{Path: name, Data: data})
	}

	index := slices.IndexFunc(files, func(file model.ExtensionFile) bool { return file.Path == "manifest.json" })
	if index < 0 {
		return manifest, nil, refuseExtension("Le paquet n'a pas de fichier manifest.json à sa racine.")
	}

	decoder := json.NewDecoder(bytes.NewReader(files[index].Data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&manifest); err != nil {
		return manifest, nil, refuseExtension("Le manifeste n'est pas lisible : " + err.Error())
	}

	if err := checkManifest(manifest); err != nil {
		return manifest, nil, err
	}

	if !slices.ContainsFunc(files, func(file model.ExtensionFile) bool { return file.Path == manifest.Entry }) {
		return manifest, nil, refuseExtension("Le fichier d'entrée déclaré par le manifeste est absent du paquet.")
	}

	return manifest, files, nil
}

// checkManifest refuses a manifest the kernel cannot run.
func checkManifest(manifest model.ExtensionManifest) error {
	switch {
	case !extensionID.MatchString(manifest.ID):
		return refuseExtension("L'identifiant doit faire 2 à 32 caractères, lettres minuscules et chiffres, et commencer par une lettre.")
	case strings.TrimSpace(manifest.Name) == "" || len(manifest.Name) > 80:
		return refuseExtension("Le manifeste doit donner un nom de 80 caractères au plus.")
	case !extensionVersion.MatchString(manifest.Version):
		return refuseExtension("La version doit avoir la forme 1.2.3.")
	case manifest.SDK != model.ExtensionSDK:
		return refuseExtension("Cette extension vise la version " + manifest.SDK + " du SDK. Cette instance parle la version " + model.ExtensionSDK + ".")
	case manifest.Entry == "" || !strings.HasSuffix(manifest.Entry, ".html"):
		return refuseExtension("Le manifeste doit désigner une page HTML d'entrée.")
	}

	seen := map[string]bool{}

	for _, capability := range manifest.Capabilities {
		if !slices.Contains(model.Capabilities, capability) {
			return refuseExtension("Capacité inconnue : " + capability + ".")
		}

		if seen[capability] {
			return refuseExtension("Capacité déclarée deux fois : " + capability + ".")
		}
		seen[capability] = true
	}

	// A contribution without its capability would be a way around the
	// approval: the manifest is refused, not trimmed.
	needs := func(capability, what string) error {
		if !seen[capability] {
			return refuseExtension("Le manifeste contribue " + what + " sans demander la capacité " + capability + ".")
		}

		return nil
	}

	contributions := manifest.Contributions
	names := map[string]bool{}

	for _, tool := range contributions.Tools {
		if !extensionTool.MatchString(tool.Name) || names[tool.Name] {
			return refuseExtension("Nom d'outil invalide ou en double : " + tool.Name + ".")
		}
		names[tool.Name] = true

		if strings.TrimSpace(tool.Description) == "" {
			return refuseExtension("L'outil " + tool.Name + " n'a pas de description.")
		}

		parameters, err := json.Marshal(tool.Parameters)
		if err != nil || tool.Parameters == nil || schema.Check(parameters) != nil {
			return refuseExtension("Le schéma des paramètres de l'outil " + tool.Name + " n'est pas valide.")
		}

		switch tool.Kind {
		case model.ExtensionToolLocal:
			if err := needs(model.CapabilityTools, "un outil"); err != nil {
				return err
			}

			if tool.Blocking || tool.ResponseSchema != nil || tool.ResponseSchemaFrom != "" {
				return refuseExtension("L'outil " + tool.Name + " n'est pas une interaction : il ne peut ni attendre ni déclarer de schéma de réponse.")
			}
		case model.ExtensionToolInteraction:
			if err := needs(model.CapabilityInteractions, "une interaction"); err != nil {
				return err
			}

			if tool.ResponseSchema != nil && tool.ResponseSchemaFrom != "" {
				return refuseExtension("L'interaction " + tool.Name + " déclare deux schémas de réponse.")
			}

			if tool.Blocking && tool.ResponseSchema == nil && tool.ResponseSchemaFrom == "" {
				return refuseExtension("L'interaction " + tool.Name + " attend une réponse sans dire quel schéma elle doit respecter.")
			}

			if tool.ResponseSchemaFrom != "" && !strings.HasPrefix(tool.ResponseSchemaFrom, "/") {
				return refuseExtension("L'interaction " + tool.Name + " désigne son schéma de réponse par un chemin invalide.")
			}
		default:
			return refuseExtension("L'outil " + tool.Name + " doit être de type local ou interaction.")
		}
	}

	slots := []struct {
		capability, what string
		list             []model.ExtensionSlot
	}{
		{model.CapabilityPanels, "un panneau", contributions.Panels},
		{model.CapabilityMenus, "une entrée de menu", contributions.Menus},
		{model.CapabilityActions, "une action", contributions.Actions},
	}

	for _, group := range slots {
		for _, slot := range group.list {
			if err := needs(group.capability, group.what); err != nil {
				return err
			}

			if !extensionSlot.MatchString(slot.ID) || strings.TrimSpace(slot.Title) == "" || (slot.Slot != "" && !extensionSlot.MatchString(slot.Slot)) {
				return refuseExtension("Contribution invalide : " + slot.ID + ".")
			}
		}
	}

	if len(contributions.Renderers) > 0 {
		if err := needs(model.CapabilityRenderers, "un rendu"); err != nil {
			return err
		}
	}

	if contributions.Compaction {
		if err := needs(model.CapabilityCompaction, "une stratégie de compaction"); err != nil {
			return err
		}
	}

	if err := checkViewers(contributions.Viewers, needs); err != nil {
		return err
	}

	if err := checkCommands(contributions.Commands, needs); err != nil {
		return err
	}

	return checkContext(contributions, needs)
}

// maxExtensionCommands bounds the commands of one extension.
const maxExtensionCommands = 16

func checkCommands(commands []model.ExtensionCommand, needs func(capability, what string) error) error {
	if len(commands) > maxExtensionCommands {
		return refuseExtension("Une extension déclare 16 commandes au plus.")
	}

	names := map[string]bool{}

	for _, command := range commands {
		if err := needs(model.CapabilityCommands, "une commande"); err != nil {
			return err
		}

		if !CommandName.MatchString(command.Name) || names[command.Name] || slices.Contains(BuiltinCommands, command.Name) {
			return refuseExtension("Nom de commande invalide, en double ou réservé : " + command.Name + ".")
		}
		names[command.Name] = true

		if strings.TrimSpace(command.Description) == "" || utf8.RuneCountInString(command.Description) > 300 || utf8.RuneCountInString(command.Hint) > 80 {
			return refuseExtension("La commande " + command.Name + " doit avoir une description de 300 caractères au plus, et une aide de 80.")
		}
	}

	return nil
}

func checkViewers(viewers []model.ExtensionViewer, needs func(capability, what string) error) error {
	ids := map[string]bool{}

	for _, viewer := range viewers {
		if err := needs(model.CapabilityViewers, "un afficheur de fichiers"); err != nil {
			return err
		}

		if !extensionSlot.MatchString(viewer.ID) || ids[viewer.ID] || strings.TrimSpace(viewer.Title) == "" || utf8.RuneCountInString(viewer.Title) > 80 {
			return refuseExtension("Afficheur invalide ou en double : " + viewer.ID + ".")
		}
		ids[viewer.ID] = true

		if len(viewer.Suffixes) == 0 || len(viewer.Suffixes) > maxViewerSuffixes {
			return refuseExtension("L'afficheur " + viewer.ID + " doit déclarer de 1 à 16 suffixes de fichiers.")
		}

		for _, suffix := range viewer.Suffixes {
			if !viewerSuffix.MatchString(suffix) {
				return refuseExtension("Suffixe invalide pour l'afficheur " + viewer.ID + " : " + suffix + ". Un suffixe commence par un point et s'écrit en minuscules, comme .pdf.")
			}
		}
	}

	return nil
}

func checkContext(contributions model.ExtensionContributions, needs func(capability, what string) error) error {
	if contributions.Instructions != "" {
		if err := needs(model.CapabilityContext, "des instructions pour l'agent"); err != nil {
			return err
		}

		if !utf8.ValidString(contributions.Instructions) || utf8.RuneCountInString(contributions.Instructions) > MaxExtensionInstructions {
			return refuseExtension("Les instructions de l'extension dépassent 4000 caractères.")
		}
	}

	if len(contributions.ContextFiles) == 0 {
		return nil
	}

	if err := needs(model.CapabilityContext, "des fichiers de contexte"); err != nil {
		return err
	}

	if len(contributions.ContextFiles) > maxContextFiles {
		return refuseExtension("Une extension déclare 4 fichiers de contexte au plus.")
	}

	seen := map[string]bool{}

	for _, p := range contributions.ContextFiles {
		if _, err := NormalizePath(p); err != nil || seen[p] {
			return refuseExtension("Fichier de contexte invalide ou en double : " + p + ". Donnez un chemin relatif au workspace, comme MEMORY.md.")
		}
		seen[p] = true
	}

	return nil
}

// Approve accepts the capabilities the installed version asks for.
func (e *Extensions) Approve(ctx context.Context, id string) error {
	extension, err := e.Store.GetExtension(ctx, id)
	if err != nil {
		return errors.WithStack(err)
	}

	now := e.now()
	extension.Status, extension.Approved, extension.ApprovedAt = model.ExtensionApproved, extension.Manifest.Capabilities, &now

	return errors.WithStack(e.Store.UpdateExtension(ctx, extension))
}

// Disable turns an extension off for everyone, whatever the policies say.
func (e *Extensions) Disable(ctx context.Context, id string) error {
	extension, err := e.Store.GetExtension(ctx, id)
	if err != nil {
		return errors.WithStack(err)
	}

	extension.Status = model.ExtensionDisabled

	return errors.WithStack(e.Store.UpdateExtension(ctx, extension))
}

// SetPriority decides who fills an exclusive slot: the highest wins.
func (e *Extensions) SetPriority(ctx context.Context, id string, priority int) error {
	extension, err := e.Store.GetExtension(ctx, id)
	if err != nil {
		return errors.WithStack(err)
	}

	extension.Priority = priority

	return errors.WithStack(e.Store.UpdateExtension(ctx, extension))
}

// Delete removes an extension and its files. The interactions it rendered
// stay: the kernel shows them without it.
func (e *Extensions) Delete(ctx context.Context, id string) error {
	return errors.WithStack(e.Store.DeleteExtension(ctx, id))
}

// List returns every installed extension, highest priority first.
func (e *Extensions) List(ctx context.Context) ([]model.Extension, error) {
	extensions, err := e.Store.ListExtensions(ctx)

	return extensions, errors.WithStack(err)
}

// Active returns the extensions a principal runs: approved by the
// administrator, and allowed to the role by the policy.
func (e *Extensions) Active(ctx context.Context, set policy.Set, restriction policy.Restriction) ([]model.Extension, error) {
	if e == nil || e.Store == nil {
		return nil, nil
	}

	all, err := e.Store.ListExtensions(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	active := make([]model.Extension, 0, len(all))

	for _, extension := range all {
		if extension.Status == model.ExtensionApproved && e.allowed(set, extension.ID, restriction) {
			active = append(active, extension)
		}
	}

	return active, nil
}

// File returns a file of the installed version of an extension, with that
// version. The digest is part of the address, so a frame never runs a mix of
// two versions.
func (e *Extensions) File(ctx context.Context, id, digest, name string) (*model.Extension, []byte, error) {
	extension, err := e.Store.GetExtension(ctx, id)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	if extension.SHA256 != digest || extension.Status != model.ExtensionApproved {
		return nil, nil, errors.WithStack(port.ErrNotFound)
	}

	file, err := e.Store.GetExtensionFile(ctx, id, name)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	return extension, file.Data, nil
}

// ExtensionView is what a tab needs to run an extension.
type ExtensionView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// URL is the address of the entry page, digest included.
	URL           string                       `json:"url"`
	Capabilities  []string                     `json:"capabilities"`
	Contributions model.ExtensionContributions `json:"contributions"`
	Priority      int                          `json:"priority"`
}

// ExtensionPath is where the files of an extension are served.
func ExtensionPath(extension model.Extension) string {
	return "/ext/" + extension.ID + "/" + extension.SHA256 + "/"
}

func viewExtensions(extensions []model.Extension) []ExtensionView {
	views := make([]ExtensionView, 0, len(extensions))

	for _, extension := range extensions {
		views = append(views, ExtensionView{
			ID: extension.ID, Name: extension.Manifest.Name, Version: extension.Version,
			URL: ExtensionPath(extension) + extension.Manifest.Entry, Capabilities: extension.Approved,
			Contributions: extension.Manifest.Contributions, Priority: extension.Priority,
		})
	}

	return views
}
