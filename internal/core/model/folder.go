package model

import (
	"crypto/rand"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	"golang.org/x/text/unicode/norm"
)

// MaxSlug is the longest slug a folder name takes from a workspace name.
const MaxSlug = 48

// Slug turns a name into ASCII for a folder: lowercase letters and digits,
// accents dropped, a dash for every run of anything else. A name with no
// letter nor digit gives "".
func Slug(name string) string {
	var b strings.Builder

	dash := false

	for _, r := range norm.NFKD.String(latin.Replace(name)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			// The accent of a letter decomposed above.
			continue
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r >= 'A' && r <= 'Z':
			r = unicode.ToLower(r)
		default:
			dash = b.Len() > 0

			continue
		}

		if dash {
			b.WriteByte('-')
			dash = false
		}

		b.WriteRune(r)
	}

	slug := b.String()
	if len(slug) > MaxSlug {
		slug = strings.TrimRight(slug[:MaxSlug], "-")
	}

	return slug
}

// latin spells the Latin letters that Unicode does not decompose into a
// base letter and an accent.
var latin = strings.NewReplacer(
	"Œ", "OE", "œ", "oe", "Æ", "AE", "æ", "ae", "ß", "ss", "Ø", "O", "ø", "o",
	"Ł", "L", "ł", "l", "Đ", "D", "đ", "d", "Þ", "TH", "þ", "th", "ı", "i",
)

// ErrInvalidFolder is a sub-folder that cannot be made into a path.
var ErrInvalidFolder = errors.New("invalid folder")

// SubFolder turns what a person typed into the path of a sub-folder of a
// location, each segment a slug: "Clients/Été 2026" gives
// "clients/ete-2026". Spaces around the slashes do not count. An empty
// input gives "". An absolute path, "..", or a segment left empty is
// refused.
func SubFolder(input string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return "", nil
	}

	if strings.HasPrefix(input, "/") || strings.HasPrefix(input, "\\") || len(input) > 512 {
		return "", errors.WithStack(ErrInvalidFolder)
	}

	segments := strings.Split(strings.TrimSuffix(input, "/"), "/")
	slugs := make([]string, 0, len(segments))

	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == ".." || segment == "." {
			return "", errors.WithStack(ErrInvalidFolder)
		}

		slug := Slug(segment)
		if slug == "" {
			return "", errors.WithStack(ErrInvalidFolder)
		}

		slugs = append(slugs, slug)
	}

	if len(slugs) > 8 {
		return "", errors.WithStack(ErrInvalidFolder)
	}

	// The namespaces lightness keeps for itself on a location: the
	// workspaces without a folder, the diagnostic, and kb, where the
	// knowledge bases of the versions before 0.20 left their files.
	switch slugs[0] {
	case "ws", "kb", "diagnostic":
		return "", errors.WithStack(ErrInvalidFolder)
	}

	return strings.Join(slugs, "/"), nil
}

const shortIDAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// FolderAncestors lists the folders that hold folder, from the top one:
// "a/b/c" gives "a" and "a/b".
func FolderAncestors(folder string) []string {
	var ancestors []string

	for i := strings.IndexByte(folder, '/'); i >= 0; {
		ancestors = append(ancestors, folder[:i])

		next := strings.IndexByte(folder[i+1:], '/')
		if next < 0 {
			break
		}

		i += next + 1
	}

	return ancestors
}

// WorkspaceFolder is the folder of a new workspace: its sub-folder, then
// the slug of its name and a short random identifier, which tells apart
// two workspaces of the same name.
func WorkspaceFolder(subFolder, name string) string {
	slug := Slug(name)
	if slug == "" {
		slug = "workspace"
	}

	id := make([]byte, 6)
	random := make([]byte, len(id))
	_, _ = rand.Read(random)

	for i := range id {
		id[i] = shortIDAlphabet[int(random[i])%len(shortIDAlphabet)]
	}

	folder := slug + "-" + string(id)
	if subFolder != "" {
		folder = subFolder + "/" + folder
	}

	return folder
}
