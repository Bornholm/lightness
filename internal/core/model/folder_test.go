package model

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	for name, want := range map[string]string{
		"Rapport annuel 2026":        "rapport-annuel-2026",
		"Été à Montréal":             "ete-a-montreal",
		"  --Œuvre (v2) !! ":         "oeuvre-v2",
		"ÉCOLE_Ñandú":                "ecole-nandu",
		"Straße Łódź Ørsted":         "strasse-lodz-orsted",
		"!!!":                        "",
		"日本語":                        "",
		"ﬁchier":                     "fichier",
		strings.Repeat("abc ", 30):   "abc-abc-abc-abc-abc-abc-abc-abc-abc-abc-abc-abc",
		"rapport-annuel-2026-k3f9x2": "rapport-annuel-2026-k3f9x2",
		"Rapport\nannuel\x00 fin":    "rapport-annuel-fin",
	} {
		if got := Slug(name); got != want {
			t.Errorf("Slug(%q) = %q, want %q", name, got, want)
		}
		if len(Slug(name)) > MaxSlug {
			t.Errorf("Slug(%q) is longer than %d", name, MaxSlug)
		}
	}
}

func TestSubFolder(t *testing.T) {
	for input, want := range map[string]string{
		"":                      "",
		"   ":                   "",
		"Clients/Été 2026":      "clients/ete-2026",
		" Clients / Acme / ":    "clients/acme",
		"clients/acme/":         "clients/acme",
		"Équipe/Projets (2026)": "equipe/projets-2026",
	} {
		got, err := SubFolder(input)
		if err != nil || got != want {
			t.Errorf("SubFolder(%q) = %q, %v, want %q", input, got, err, want)
		}
	}

	// D-09: what would leave the location, or a segment left empty.
	for _, input := range []string{"../x", "a/../b", "/x", "\\x", "a//b", "a/!!!/b", "./a", strings.Repeat("a/", 9) + "a"} {
		if got, err := SubFolder(input); !errors.Is(err, ErrInvalidFolder) {
			t.Errorf("SubFolder(%q) = %q, %v, want ErrInvalidFolder", input, got, err)
		}
	}
}

// D-01: the folder is the sub-folder, the slug and a short identifier.
func TestWorkspaceFolder(t *testing.T) {
	folder := WorkspaceFolder("clients/ete", "Rapport annuel 2026")
	if !regexp.MustCompile(`^clients/ete/rapport-annuel-2026-[a-z0-9]{6}$`).MatchString(folder) {
		t.Errorf("unexpected folder %q", folder)
	}

	if other := WorkspaceFolder("clients/ete", "Rapport annuel 2026"); other == folder {
		t.Errorf("two folders of the same name met: %q", folder)
	}

	if root := WorkspaceFolder("", "!!!"); !regexp.MustCompile(`^workspace-[a-z0-9]{6}$`).MatchString(root) {
		t.Errorf("unexpected folder %q", root)
	}
}

func TestWorkspaceKeys(t *testing.T) {
	folder := "clients/acme/rapport-k3f9x2"
	modern := &Workspace{ID: "w1", Folder: &folder}
	legacy := &Workspace{ID: "w2"}

	for got, want := range map[string]string{
		modern.ObjectKey("abc"):        "clients/acme/rapport-k3f9x2/.lightness/objects/abc",
		modern.StagingKey("abc"):       "clients/acme/rapport-k3f9x2/.lightness/staging/abc",
		modern.RevisionKey(3):          "clients/acme/rapport-k3f9x2/.lightness/revisions/3.json",
		modern.StoragePrefix():         "clients/acme/rapport-k3f9x2/",
		modern.FileKey("notes/a b.md"): "clients/acme/rapport-k3f9x2/notes/a b.md",
		legacy.ObjectKey("abc"):        "ws/w2/objects/abc",
		legacy.RevisionKey(3):          "ws/w2/revisions/3.json",
		legacy.StoragePrefix():         "ws/w2/",
		legacy.FileKey("a.md"):         "",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	// D-07: the folder of lightness is reserved, in a workspace with a
	// folder only.
	for path, want := range map[string]bool{".lightness": true, ".lightness/x": true, ".lightnessx": false, "a/.lightness": false} {
		if got := modern.Reserved(path); got != want {
			t.Errorf("Reserved(%q) = %v", path, got)
		}
		if legacy.Reserved(path) {
			t.Errorf("a workspace without a folder reserves %q", path)
		}
	}
}

func TestFolderAncestors(t *testing.T) {
	got := FolderAncestors("a/b/c-123456")
	if strings.Join(got, "|") != "a|a/b" {
		t.Errorf("got %q", got)
	}

	if got := FolderAncestors("c-123456"); len(got) != 0 {
		t.Errorf("got %q", got)
	}
}
