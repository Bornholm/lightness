package definitions

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
)

// ExtensionsDir holds the Web extensions: <id>.zip is the package, and
// <id>.yaml beside it, optional, says how it arrives.
const ExtensionsDir = "extensions"

var extensionFile = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

// Extension is a Web extension as the directory holds it.
type Extension struct {
	ID      string
	Archive []byte
	// Enabled approves the capabilities of the extension when it arrives,
	// and when a new version asks for more: whoever maintains the
	// directory vouches for it. Without it, the extension waits for an
	// administrator. One an administrator disabled stays disabled.
	Enabled bool
	Digest  string
}

// ExtensionChecker tells whether a package can be installed.
type ExtensionChecker interface {
	Check(archive []byte) (model.ExtensionManifest, error)
	IsDefault(id string) bool
}

type extensionManifest struct {
	Enabled bool `yaml:"enabled"`
}

// extensions reads the packages of the directory.
func (l *loader) extensions() []Extension {
	listed, err := os.ReadDir(filepath.Join(l.root, ExtensionsDir))
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		l.problem(ExtensionsDir, "illisible (%s)", err)

		return nil
	}

	packages, manifests := map[string]bool{}, map[string]bool{}

	for _, entry := range listed {
		name := entry.Name()

		if entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}

		switch ext := path.Ext(name); ext {
		case ".zip":
			packages[strings.TrimSuffix(name, ext)] = true
		case ".yaml":
			manifests[strings.TrimSuffix(name, ext)] = true
		}
	}

	for id := range manifests {
		if !packages[id] {
			l.problem(path.Join(ExtensionsDir, id+".yaml"), "aucun paquet %s.zip à côté", id)
		}
	}

	ids := make([]string, 0, len(packages))
	for id := range packages {
		ids = append(ids, id)
	}

	sort.Strings(ids)

	var extensions []Extension

	for _, id := range ids {
		if extension, ok := l.extension(id, manifests[id]); ok {
			extensions = append(extensions, extension)
		}
	}

	return extensions
}

func (l *loader) extension(id string, described bool) (Extension, bool) {
	where := path.Join(ExtensionsDir, id+".zip")

	if !extensionFile.MatchString(id) {
		l.problem(where, "le nom du fichier doit être l'identifiant de l'extension : une lettre minuscule, puis des lettres minuscules et des chiffres, 32 caractères au plus")

		return Extension{}, false
	}

	extension := Extension{ID: id}

	if described {
		var manifest extensionManifest

		at := path.Join(ExtensionsDir, id+".yaml")

		data, ok := l.read(at, maxManifestBytes)
		if !ok || !l.manifest(at, data, &manifest) {
			return Extension{}, false
		}

		extension.Enabled = manifest.Enabled
	}

	archive, ok := l.read(where, service.MaxExtensionBytes)
	if !ok {
		return Extension{}, false
	}

	extension.Archive = archive

	if l.extensionChecker != nil {
		manifest, err := l.extensionChecker.Check(archive)

		switch {
		case err != nil:
			l.problem(where, "%s", extensionReason(err))

			return Extension{}, false
		case manifest.ID != id:
			l.problem(where, "le paquet est celui de l'extension « %s » : nommez le fichier %s.zip", manifest.ID, manifest.ID)

			return Extension{}, false
		case l.extensionChecker.IsDefault(id):
			l.problem(where, "l'extension « %s » est livrée avec le serveur", id)

			return Extension{}, false
		}
	}

	sum := sha256.Sum256(archive)
	extension.Digest = digest(hex.EncodeToString(sum[:]), extension.Enabled)

	return extension, true
}

// extensionReason is what a refused package says, without the prefix meant
// for the logs.
func extensionReason(err error) string {
	var refused *service.ExtensionError
	if errors.As(err, &refused) {
		return refused.Message
	}

	return err.Error()
}
