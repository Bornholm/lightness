package http_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"sort"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/testkit"
)

// A folder is exported alone, as the root of its archive.
func TestExport_Folder(t *testing.T) {
	a := newKnowledgeApp(t, model.ListRule{Allow: []string{model.PersonalKnowledge}})
	alice := a.Login(testkit.Verified("alice@exemple.fr"))

	ws := createWorkspace(t, alice, a.shared.ID, "Export")
	publishAs(t, alice, ws, map[string]string{
		"design-systems/cadoles/DESIGN.md":    "# Design\n",
		"design-systems/cadoles/img/logo.svg": "<svg/>",
		"design-systems/autre.md":             "autre",
		"MEMORY.md":                           "mémoire",
		"données/a.csv":                       "a,b",
	})

	status, archive := alice.Raw(http.MethodGet, "/api/workspaces/"+ws+"/export.zip?path=design-systems/cadoles", nil)
	if status != http.StatusOK {
		t.Fatalf("export answered %d: %s", status, archive)
	}

	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var names []string
	for _, file := range reader.File {
		names = append(names, file.Name)

		if file.Name == "cadoles/DESIGN.md" {
			rc, _ := file.Open()
			content, _ := io.ReadAll(rc)
			rc.Close()

			if string(content) != "# Design\n" {
				t.Errorf("content = %q", content)
			}
		}
	}
	sort.Strings(names)

	if len(names) != 2 || names[0] != "cadoles/DESIGN.md" || names[1] != "cadoles/img/logo.svg" {
		t.Fatalf("archive = %v", names)
	}

	// A name beyond ASCII is kept, encoded as RFC 2231 says.
	res := alice.Do(http.MethodGet, "/api/workspaces/"+ws+"/export.zip?path=donn%C3%A9es", "", nil)
	res.Body.Close()

	if got := res.Header.Get("Content-Disposition"); got != "attachment; filename*=utf-8''donn%C3%A9es.zip" {
		t.Errorf("Content-Disposition = %q", got)
	}

	// A folder that is not there, a file, or a way out are refused.
	for _, path := range []string{"nulle-part", "MEMORY.md", "../x", "design-systems/cadoles/"} {
		if status, _ := alice.Raw(http.MethodGet, "/api/workspaces/"+ws+"/export.zip?path="+path, nil); status == http.StatusOK {
			t.Errorf("export of %q answered 200", path)
		}
	}
}
