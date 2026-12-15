package service_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gormstore "github.com/bornholm/lightness/internal/adapter/gorm"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/service"
)

func packExtension(t *testing.T, manifest map[string]any) []byte {
	t.Helper()

	var buffer bytes.Buffer

	archive := zip.NewWriter(&buffer)
	encoded, _ := json.Marshal(manifest)

	for name, content := range map[string]string{"manifest.json": string(encoded), "index.html": "<!doctype html>"} {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		_, _ = entry.Write([]byte(content))
	}

	if err := archive.Close(); err != nil {
		t.Fatalf("%+v", err)
	}

	return buffer.Bytes()
}

func newExtensions(t *testing.T) *service.Extensions {
	t.Helper()

	store, err := gormstore.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	return &service.Extensions{Store: store}
}

func viewerManifest(capabilities []string, contributions map[string]any) map[string]any {
	return map[string]any{
		"id": "pdf", "name": "PDF", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": capabilities, "contributions": contributions,
	}
}

// X-05: a viewer, instructions and context files are contributions like
// the others. Without their capability, or malformed, the package is
// refused rather than trimmed.
func TestInstall_ViewersAndContext(t *testing.T) {
	extensions := newExtensions(t)
	ctx := context.Background()

	viewer := []any{map[string]any{"id": "pdf", "title": "PDF", "suffixes": []string{".pdf"}}}

	accepted := []struct {
		name          string
		capabilities  []string
		contributions map[string]any
	}{
		{"viewer", []string{"viewers", "files.read"}, map[string]any{"viewers": viewer}},
		{"context", []string{"context"}, map[string]any{"instructions": "Lis MEMORY.md.", "context_files": []string{"MEMORY.md", "memory/index.md"}}},
		{"preview without contribution", []string{"preview", "viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "html", "title": "Page", "suffixes": []string{".html", ".htm"}}}}},
		{"instructions at the limit", []string{"context"}, map[string]any{"instructions": strings.Repeat("é", service.MaxExtensionInstructions)}},
		{"commands", []string{"commands"}, map[string]any{"commands": []any{map[string]any{"name": "cite", "description": "Insère une citation", "hint": "<auteur>"}}}},
	}

	for _, c := range accepted {
		if _, err := extensions.Install(ctx, packExtension(t, viewerManifest(c.capabilities, c.contributions))); err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
		}
	}

	refused := []struct {
		name          string
		capabilities  []string
		contributions map[string]any
		message       string
	}{
		{"viewer without viewers", []string{"files.read"}, map[string]any{"viewers": viewer}, "sans demander la capacité viewers"},
		{"instructions without context", []string{"tools"}, map[string]any{"instructions": "Souviens-toi."}, "sans demander la capacité context"},
		{"context files without context", nil, map[string]any{"context_files": []string{"MEMORY.md"}}, "sans demander la capacité context"},
		{"upper case suffix", []string{"viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "pdf", "title": "PDF", "suffixes": []string{".PDF"}}}}, "Suffixe invalide"},
		{"suffix without dot", []string{"viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "pdf", "title": "PDF", "suffixes": []string{"pdf"}}}}, "Suffixe invalide"},
		{"no suffix", []string{"viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "pdf", "title": "PDF"}}}, "de 1 à 16 suffixes"},
		{"viewer without title", []string{"viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "pdf", "suffixes": []string{".pdf"}}}}, "Afficheur invalide"},
		{"two viewers with one id", []string{"viewers"}, map[string]any{"viewers": []any{viewer[0], viewer[0]}}, "Afficheur invalide"},
		{"unknown field of a viewer", []string{"viewers"}, map[string]any{"viewers": []any{map[string]any{"id": "pdf", "title": "PDF", "suffixes": []string{".pdf"}, "mime": "application/pdf"}}}, "pas lisible"},
		{"instructions too long", []string{"context"}, map[string]any{"instructions": strings.Repeat("a", service.MaxExtensionInstructions+1)}, "4000 caractères"},
		{"five context files", []string{"context"}, map[string]any{"context_files": []string{"a.md", "b.md", "c.md", "d.md", "e.md"}}, "4 fichiers"},
		{"context file out of the workspace", []string{"context"}, map[string]any{"context_files": []string{"../secret.md"}}, "Fichier de contexte invalide"},
		{"absolute context file", []string{"context"}, map[string]any{"context_files": []string{"/etc/passwd"}}, "Fichier de contexte invalide"},
		{"context file that needs cleaning", []string{"context"}, map[string]any{"context_files": []string{"./MEMORY.md"}}, "Fichier de contexte invalide"},
		{"same context file twice", []string{"context"}, map[string]any{"context_files": []string{"MEMORY.md", "MEMORY.md"}}, "Fichier de contexte invalide"},
		{"unknown capability", []string{"memory"}, map[string]any{}, "Capacité inconnue"},
		{"command without commands", []string{"tools"}, map[string]any{"commands": []any{map[string]any{"name": "cite", "description": "Insère une citation"}}}, "sans demander la capacité commands"},
		{"command of the server", []string{"commands"}, map[string]any{"commands": []any{map[string]any{"name": "reset", "description": "Oublie"}}}, "réservé : reset"},
		{"command in upper case", []string{"commands"}, map[string]any{"commands": []any{map[string]any{"name": "Cite", "description": "x"}}}, "Nom de commande invalide"},
		{"same command twice", []string{"commands"}, map[string]any{"commands": []any{map[string]any{"name": "cite", "description": "Insère une citation"}, map[string]any{"name": "cite", "description": "Insère une citation"}}}, "en double"},
		{"command without description", []string{"commands"}, map[string]any{"commands": []any{map[string]any{"name": "cite"}}}, "description"},
	}

	for _, c := range refused {
		_, err := extensions.Install(ctx, packExtension(t, viewerManifest(c.capabilities, c.contributions)))

		var refusal *service.ExtensionError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, c.message) {
			t.Errorf("%s: want a refusal that says %q, got %v", c.name, c.message, err)
		}
	}
}

func TestInstallDefaults(t *testing.T) {
	ctx := context.Background()
	extensions := newExtensions(t)

	shipped := packExtension(t, map[string]any{
		"id": "viewer", "name": "Viewer", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": []string{"files.read"},
	})
	other := packExtension(t, map[string]any{
		"id": "other", "name": "Other", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": []string{"files.read"},
	})

	if _, err := extensions.Install(ctx, other); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := extensions.Approve(ctx, "other"); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := extensions.InstallDefaults(ctx, [][]byte{shipped}); err != nil {
		t.Fatalf("%+v", err)
	}

	names := func(set policy.Set, restriction policy.Restriction) []string {
		active, err := extensions.Active(ctx, set, restriction)
		if err != nil {
			t.Fatalf("%+v", err)
		}

		ids := []string{}
		for _, extension := range active {
			ids = append(ids, extension.ID)
		}

		return ids
	}

	role := func(rule model.ListRule) policy.Set {
		return policy.Set{Role: &model.Policy{Document: model.PolicyDocument{Extensions: rule}}}
	}

	// A role that names nothing gets the shipped extension, and only it.
	if got := names(role(model.ListRule{}), nil); !slices.Equal(got, []string{"viewer"}) {
		t.Fatalf("active for an empty policy: %v", got)
	}

	// A role, the instance or a template can still refuse it.
	if got := names(role(model.ListRule{Deny: []string{"viewer"}}), nil); len(got) != 0 {
		t.Fatalf("active though the role denies it: %v", got)
	}

	instance := role(model.ListRule{})
	instance.Instance = &model.Policy{Document: model.PolicyDocument{Extensions: model.ListRule{Deny: []string{"viewer"}}}}

	if got := names(instance, nil); len(got) != 0 {
		t.Fatalf("active though the instance denies it: %v", got)
	}

	if got := names(role(model.ListRule{}), policy.Restriction{model.ResourceExtension: {"other"}}); len(got) != 0 {
		t.Fatalf("active though the template leaves it out: %v", got)
	}

	if got := names(policy.Set{}, nil); len(got) != 0 {
		t.Fatalf("active without a role: %v", got)
	}

	// Disabled by the administrator, it stays so at the next start, even
	// with a new version.
	if err := extensions.Disable(ctx, "viewer"); err != nil {
		t.Fatalf("%+v", err)
	}

	next := packExtension(t, map[string]any{
		"id": "viewer", "name": "Viewer", "version": "1.1.0", "sdk": "1", "entry": "index.html",
		"capabilities":  []string{"files.read", "viewers"},
		"contributions": map[string]any{"viewers": []map[string]any{{"id": "v", "title": "V", "suffixes": []string{".v"}}}},
	})

	if err := extensions.InstallDefaults(ctx, [][]byte{next}); err != nil {
		t.Fatalf("%+v", err)
	}

	if got := names(role(model.ListRule{}), nil); len(got) != 0 {
		t.Fatalf("active though the administrator disabled it: %v", got)
	}

	// Approved again, a version that asks for more is approved by the
	// server that ships it.
	if err := extensions.Approve(ctx, "viewer"); err != nil {
		t.Fatalf("%+v", err)
	}

	last := packExtension(t, map[string]any{
		"id": "viewer", "name": "Viewer", "version": "1.2.0", "sdk": "1", "entry": "index.html",
		"capabilities":  []string{"files.read", "viewers", "preview"},
		"contributions": map[string]any{"viewers": []map[string]any{{"id": "v", "title": "V", "suffixes": []string{".v"}}}},
	})

	if err := extensions.InstallDefaults(ctx, [][]byte{last}); err != nil {
		t.Fatalf("%+v", err)
	}

	active, err := extensions.Active(ctx, role(model.ListRule{}), nil)
	if err != nil || len(active) != 1 || active[0].Version != "1.2.0" || !slices.Contains(active[0].Approved, "preview") {
		t.Fatalf("the new version is not active with its capabilities: %+v %v", active, err)
	}

	// The same package found pending, as after a start that stopped before
	// the approval, is approved by the next start.
	pending := packExtension(t, map[string]any{
		"id": "late", "name": "Late", "version": "1.0.0", "sdk": "1", "entry": "index.html",
		"capabilities": []string{"files.read"},
	})

	if _, err := extensions.Install(ctx, pending); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := extensions.InstallDefaults(ctx, [][]byte{pending}); err != nil {
		t.Fatalf("%+v", err)
	}

	if list, err := extensions.List(ctx); err != nil || !slices.ContainsFunc(list, func(extension model.Extension) bool {
		return extension.ID == "late" && extension.Status == model.ExtensionApproved
	}) {
		t.Fatalf("a pending default is not approved: %+v %v", list, err)
	}

	if err := extensions.Delete(ctx, "late"); err != nil {
		t.Fatalf("%+v", err)
	}
}
