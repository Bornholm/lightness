package http_test

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// The directory of definitions holds Web extensions: a package arrives
// waiting for an administrator, or approved when the directory says so.
func TestDefinitionExtensions(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 8000, func(opts *httpserver.Options) { opts.Definitions.Dir = dir })
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	extensions := &service.Extensions{Store: a.Store}

	sync := func() string {
		t.Helper()

		return admin.Form("/admin/definitions/sync", nil).Request.URL.Query().Get("kind")
	}

	status := func(id string) model.ExtensionStatus {
		t.Helper()

		list, err := extensions.List(context.Background())
		if err != nil {
			t.Fatalf("%+v", err)
		}

		for _, extension := range list {
			if extension.ID == id {
				return extension.Status
			}
		}

		return ""
	}

	place := func(name string, data []byte) {
		t.Helper()
		writeDefinition(t, filepath.Join(dir, "extensions", name), string(data))
	}

	place("qcm.zip", pack(t, quizManifest("1.0.0", "tools", "interactions"), nil))
	place("html.zip", pack(t, htmlManifest("viewers"), nil))
	place("html.yaml", []byte("enabled: true\n"))
	place("README.md", []byte("notes"))

	if sync() != "ok" {
		t.Fatalf("the synchronization was refused")
	}

	// One waits for the administrator, the other was vouched for.
	if status("qcm") != model.ExtensionPending || status("html") != model.ExtensionApproved {
		t.Fatalf("unexpected states: qcm %q, html %q", status("qcm"), status("html"))
	}

	// It is removed and replaced in the directory, not by hand.
	admin.Form("/admin/extensions/delete", url.Values{"id": {"html"}})

	if status("html") == "" {
		t.Errorf("an extension of the directory was deleted by hand")
	}

	if _, page := admin.Raw("GET", "/admin/extensions", nil); !strings.Contains(string(page), "Vient du dossier des définitions") {
		t.Errorf("the page does not say where the extension comes from")
	}

	// Disabled by an administrator, it stays so when a version comes.
	admin.Form("/admin/extensions/disable", url.Values{"id": {"html"}})

	manifest := htmlManifest("viewers", "files.read")
	manifest["version"] = "1.1.0"
	place("html.zip", pack(t, manifest, nil))

	// Turning the other one on in the directory approves it.
	place("qcm.yaml", []byte("enabled: true\n"))

	if sync() != "ok" {
		t.Fatalf("the second synchronization was refused")
	}

	if status("html") != model.ExtensionDisabled || status("qcm") != model.ExtensionApproved {
		t.Errorf("unexpected states after the update: html %q, qcm %q", status("html"), status("qcm"))
	}

	// What is wrong is refused, and nothing is applied.
	for name, content := range map[string][]byte{
		"autre.zip":     pack(t, htmlManifest("viewers"), nil),
		"casse.zip":     []byte("not a zip"),
		"orphelin.yaml": []byte("enabled: true\n"),
		"Mal.zip":       pack(t, htmlManifest("viewers"), nil),
	} {
		place(name, content)

		if sync() == "ok" {
			t.Errorf("%s was accepted", name)
		}

		if err := os.Remove(filepath.Join(dir, "extensions", name)); err != nil {
			t.Fatalf("%+v", err)
		}
	}

	// Gone from the directory, it is removed.
	if err := os.Remove(filepath.Join(dir, "extensions", "qcm.zip")); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.Remove(filepath.Join(dir, "extensions", "qcm.yaml")); err != nil {
		t.Fatalf("%+v", err)
	}

	if sync() != "ok" || status("qcm") != "" || status("html") == "" {
		t.Errorf("the removal was not applied: qcm %q, html %q", status("qcm"), status("html"))
	}
}
