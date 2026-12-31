package http_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/adapter/storage/gdrive"
	"github.com/bornholm/lightness/internal/adapter/storage/local"
	"github.com/bornholm/lightness/internal/adapter/storage/s3"
	"github.com/bornholm/lightness/internal/adapter/storage/webdav"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	xwebdav "golang.org/x/net/webdav"
)

// connectors builds each of the three connectors against a local fake.
var connectors = map[string]func(t *testing.T) port.Connector{
	"local-server": func(t *testing.T) port.Connector {
		connector, err := local.New(t.TempDir())
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return connector
	},
	"s3": func(t *testing.T) port.Connector {
		backend := s3mem.New()
		if err := backend.CreateBucket("lightness"); err != nil {
			t.Fatalf("%+v", err)
		}

		server := httptest.NewServer(gofakes3.New(backend).Server())
		t.Cleanup(server.Close)

		connector, err := s3.New(s3.Options{
			Endpoint: strings.TrimPrefix(server.URL, "http://"), Bucket: "lightness",
			AccessKey: "access", SecretKey: "secret", Region: "us-east-1",
		})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return connector
	},
	"webdav": func(t *testing.T) port.Connector {
		server := httptest.NewServer(&xwebdav.Handler{FileSystem: xwebdav.Dir(t.TempDir()), LockSystem: xwebdav.NewMemLS()})
		t.Cleanup(server.Close)

		connector, err := webdav.New(webdav.Options{URL: server.URL})
		if err != nil {
			t.Fatalf("%+v", err)
		}

		return connector
	},
	gdrive.Kind: func(t *testing.T) port.Connector {
		drive := testkit.NewDrive(t)
		drive.PageSize = 1000

		return gdrive.NewConnector(gdrive.Account{
			URL: drive.URL, UploadURL: drive.URL + "/upload", Token: func(context.Context) (string, error) { return "t", nil },
		}, testkit.DriveRoot)
	},
}

type storageApp struct {
	*testkit.App
	faulty  *testkit.Faulty
	storage *model.StorageLocation
}

// newStorageApp starts an application whose only storage location is the
// given connector, with failures on demand.
func newStorageApp(t *testing.T, kind string, extra ...func(opts *httpserver.Options)) *storageApp {
	t.Helper()

	faulty := &testkit.Faulty{Connector: connectors[kind](t)}

	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) {
		opts.Workspaces.Connectors = testkit.StaticFactory{Connector: faulty}

		for _, customize := range extra {
			customize(opts)
		}
	})

	location := &model.StorageLocation{Name: "Stockage de test", Kind: kind, Enabled: true}
	if err := app.Store.SaveStorage(t.Context(), location); err != nil {
		t.Fatalf("%+v", err)
	}

	app.PublishRules(analystRules()...)
	app.PublishPolicy("analyst", model.PolicyDocument{
		Storages:  model.ListRule{Allow: []string{location.ID}},
		Templates: model.ListRule{Allow: []string{model.Wildcard}},
		Tools:     model.ListRule{Allow: []string{model.Wildcard}},
	})

	return &storageApp{App: app, faulty: faulty, storage: location}
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))

	return hex.EncodeToString(sum[:])
}

func createWorkspace(t *testing.T, client *testkit.Client, storageID, name string) string {
	t.Helper()

	var out struct {
		Workspace struct {
			ID       string `json:"id"`
			Revision int    `json:"revision"`
		} `json:"workspace"`
	}

	status := client.JSON(http.MethodPost, "/api/workspaces", map[string]string{"name": name, "storage_id": storageID}, &out)
	if status != http.StatusCreated || out.Workspace.Revision != 1 {
		t.Fatalf("creation answered %d: %+v", status, out)
	}

	return out.Workspace.ID
}

func putBlob(t *testing.T, client *testkit.Client, workspaceID, content string) int {
	t.Helper()

	res := client.Do(http.MethodPut, "/api/workspaces/"+workspaceID+"/blobs/"+sha(content), "application/octet-stream", strings.NewReader(content))
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()

	return res.StatusCode
}

type leaseJSON struct {
	Writer   bool  `json:"writer"`
	Epoch    int64 `json:"epoch"`
	Revision int   `json:"revision"`
}

func lease(t *testing.T, client *testkit.Client, workspaceID, tab string, takeover bool) leaseJSON {
	t.Helper()

	var out leaseJSON

	status := client.JSON(http.MethodPost, "/api/workspaces/"+workspaceID+"/lease", map[string]any{"holder": tab, "takeover": takeover}, &out)
	if status != http.StatusOK {
		t.Fatalf("lease answered %d", status)
	}

	return out
}

func manifestOf(t *testing.T, client *testkit.Client, workspaceID string) (int, model.Manifest) {
	t.Helper()

	var out struct {
		Workspace struct {
			Revision int `json:"revision"`
		} `json:"workspace"`
		Manifest model.Manifest `json:"manifest"`
	}

	if status := client.JSON(http.MethodGet, "/api/workspaces/"+workspaceID, nil, &out); status != http.StatusOK {
		t.Fatalf("workspace answered %d", status)
	}

	return out.Workspace.Revision, out.Manifest
}

// AC-04, on each connector.
func TestAC04_Isolation(t *testing.T) {
	for kind := range connectors {
		t.Run(kind, func(t *testing.T) {
			app := newStorageApp(t, kind)

			alice := app.Login(testkit.Verified("alice@exemple.fr"))
			bob := app.Login(testkit.Verified("bob@exemple.fr"))

			mine := createWorkspace(t, alice, app.storage.ID, "Ventes")
			theirs := createWorkspace(t, bob, app.storage.ID, "Ventes")

			held := lease(t, alice, mine, "tab", false)
			if status := putBlob(t, alice, mine, "secret d'alice"); status != http.StatusNoContent {
				t.Fatalf("upload answered %d", status)
			}

			batch := model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: held.Epoch, Upserts: []model.Upsert{
				{Path: "notes/secret.txt", SHA256: sha("secret d'alice"), Size: int64(len("secret d'alice")), Origin: model.OriginHuman},
			}}
			if status, body := alice.Raw(http.MethodPost, "/api/workspaces/"+mine+"/commits", batch); status != http.StatusOK {
				t.Fatalf("commit answered %d: %s", status, body)
			}

			// Bob lists only his own.
			var list struct {
				Workspaces []struct {
					ID string `json:"id"`
				} `json:"workspaces"`
			}
			bob.JSON(http.MethodGet, "/api/workspaces", nil, &list)

			if len(list.Workspaces) != 1 || list.Workspaces[0].ID != theirs {
				t.Errorf("bob lists %+v", list)
			}

			// Every direct call answers like an identifier that never
			// existed: same status, same body.
			const ghost = "00000000-0000-4000-8000-000000000000"

			calls := []struct {
				method, path string
				body         any
			}{
				{http.MethodGet, "/api/workspaces/%s", nil},
				{http.MethodPatch, "/api/workspaces/%s", map[string]string{"name": "x"}},
				{http.MethodDelete, "/api/workspaces/%s", map[string]string{"confirm_name": "Ventes"}},
				{http.MethodPost, "/api/workspaces/%s/lease", map[string]any{"holder": "t", "takeover": true}},
				{http.MethodGet, "/api/workspaces/%s/blobs/" + sha("secret d'alice"), nil},
				{http.MethodPost, "/api/workspaces/%s/commits", model.Batch{OperationID: "x", BaseRevision: 2, LeaseEpoch: held.Epoch}},
				{http.MethodGet, "/api/workspaces/%s/export.zip", nil},
				{http.MethodGet, "/w/%s", nil},
			}

			for _, call := range calls {
				status, body := bob.Raw(call.method, strings.Replace(call.path, "%s", mine, 1), call.body)
				ghostStatus, ghostBody := bob.Raw(call.method, strings.Replace(call.path, "%s", ghost, 1), call.body)

				if status != http.StatusNotFound || status != ghostStatus || !bytes.Equal(body, ghostBody) {
					t.Errorf("%s %s: got %d %q, a missing workspace gives %d %q", call.method, call.path, status, body, ghostStatus, ghostBody)
				}
			}

			if status := putBlob(t, bob, mine, "intrusion"); status != http.StatusNotFound {
				t.Errorf("upload into another workspace answered %d", status)
			}

			// Alice's content is intact, and the digest opens nothing
			// from Bob's workspace.
			if status, body := alice.Raw(http.MethodGet, "/api/workspaces/"+mine+"/blobs/"+sha("secret d'alice"), nil); status != http.StatusOK || string(body) != "secret d'alice" {
				t.Errorf("alice reads %d %q", status, body)
			}
			if status, _ := bob.Raw(http.MethodGet, "/api/workspaces/"+theirs+"/blobs/"+sha("secret d'alice"), nil); status != http.StatusNotFound {
				t.Errorf("a digest of another workspace answered %d", status)
			}

			if _, files := manifestOf(t, alice, mine); len(files) != 1 {
				t.Errorf("alice's files changed: %v", files)
			}
		})
	}
}

// AC-05, on each connector.
func TestAC05_Publication(t *testing.T) {
	for kind := range connectors {
		t.Run(kind, func(t *testing.T) {
			app := newStorageApp(t, kind)
			client := app.Login(testkit.Verified("alice@exemple.fr"))
			id := createWorkspace(t, client, app.storage.ID, "Ventes")
			commits := "/api/workspaces/" + id + "/commits"

			first := lease(t, client, id, "tab-1", false)
			if !first.Writer {
				t.Fatalf("the first tab did not get the lease")
			}

			for _, content := range []string{"aaa", "bbb"} {
				if status := putBlob(t, client, id, content); status != http.StatusNoContent {
					t.Fatalf("upload answered %d", status)
				}
			}

			batch := model.Batch{OperationID: "op1", BaseRevision: 1, LeaseEpoch: first.Epoch, Upserts: []model.Upsert{
				{Path: "a.txt", SHA256: sha("aaa"), Size: 3, Origin: model.OriginHuman},
				{Path: "b.txt", SHA256: sha("bbb"), Size: 3, Origin: model.OriginHuman},
			}}

			// The storage fails in the middle of the batch.
			app.faulty.SetFail(func(op, key string) bool { return op == "commit" && strings.HasSuffix(key, sha("bbb")) })

			if status, _ := client.Raw(http.MethodPost, commits, batch); status < 500 {
				t.Fatalf("a failing storage answered %d", status)
			}

			if revision, files := manifestOf(t, client, id); revision != 1 || len(files) != 0 {
				t.Fatalf("a partial revision is visible: revision %d, %v", revision, files)
			}

			app.faulty.SetFail(nil)

			var out struct {
				Revision int  `json:"revision"`
				Replayed bool `json:"replayed"`
			}

			if status := client.JSON(http.MethodPost, commits, batch, &out); status != http.StatusOK || out.Revision != 2 || out.Replayed {
				t.Fatalf("retry answered %d %+v", status, out)
			}
			if status := client.JSON(http.MethodPost, commits, batch, &out); status != http.StatusOK || out.Revision != 2 || !out.Replayed {
				t.Fatalf("replay answered %d %+v", status, out)
			}

			if revision, files := manifestOf(t, client, id); revision != 2 || len(files) != 2 {
				t.Fatalf("expected one publication of two files, got revision %d, %v", revision, files)
			}

			// A second tab reads, then takes over explicitly.
			if second := lease(t, client, id, "tab-2", false); second.Writer {
				t.Fatalf("a second tab writes without a takeover")
			}

			second := lease(t, client, id, "tab-2", true)
			if !second.Writer {
				t.Fatalf("the takeover failed")
			}

			// The first tab publishes late.
			putBlob(t, client, id, "tard")

			late := model.Batch{OperationID: "op2", BaseRevision: 2, LeaseEpoch: first.Epoch, Upserts: []model.Upsert{
				{Path: "tard.txt", SHA256: sha("tard"), Size: 4, Origin: model.OriginHuman},
			}}

			var refused testkit.APIError

			if status := client.JSON(http.MethodPost, commits, late, &refused); status != http.StatusConflict || refused.Error.Code != "lease_lost" {
				t.Fatalf("a late write answered %d %+v", status, refused)
			}

			if revision, files := manifestOf(t, client, id); revision != 2 || len(files) != 2 {
				t.Errorf("a refused late write changed the workspace: revision %d, %v", revision, files)
			}

			// The new holder writes.
			late.OperationID, late.LeaseEpoch = "op3", second.Epoch
			if status, body := client.Raw(http.MethodPost, commits, late); status != http.StatusOK {
				t.Fatalf("the new holder was refused: %d %s", status, body)
			}

			// The export holds the published files, and only them.
			status, archive := client.Raw(http.MethodGet, "/api/workspaces/"+id+"/export.zip", nil)
			if status != http.StatusOK {
				t.Fatalf("export answered %d", status)
			}

			reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
			if err != nil {
				t.Fatalf("%+v", err)
			}

			got := map[string]string{}
			for _, file := range reader.File {
				rc, _ := file.Open()
				content, _ := io.ReadAll(rc)
				rc.Close()
				got[file.Name] = string(content)
			}

			if len(got) != 3 || got["a.txt"] != "aaa" || got["b.txt"] != "bbb" || got["tard.txt"] != "tard" {
				t.Errorf("unexpected export: %v", got)
			}
		})
	}
}

func TestWorkspace_DeletionNeedsTheName(t *testing.T) {
	app := newStorageApp(t, "local-server")
	client := app.Login(testkit.Verified("alice@exemple.fr"))
	id := createWorkspace(t, client, app.storage.ID, "Ventes")

	if status, _ := client.Raw(http.MethodDelete, "/api/workspaces/"+id, map[string]string{"confirm_name": "autre"}); status != http.StatusBadRequest {
		t.Fatalf("a wrong confirmation answered %d", status)
	}

	created, err := app.Store.GetWorkspace(t.Context(), id)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	// Something to clean up, or the check at the end proves nothing.
	if keys, _ := app.faulty.List(t.Context(), created.StoragePrefix()); len(keys) == 0 {
		t.Fatalf("the workspace has no object under %s", created.StoragePrefix())
	}

	// The cleanup fails: the answer says so, and the workspace is gone.
	app.faulty.SetFail(func(op, _ string) bool { return op == "delete_prefix" })

	var pending testkit.APIError
	if status := client.JSON(http.MethodDelete, "/api/workspaces/"+id, map[string]string{"confirm_name": "Ventes"}, &pending); status != http.StatusAccepted || pending.Error.Code != "cleanup_pending" {
		t.Fatalf("a failed cleanup answered %d %+v", status, pending)
	}

	if status, _ := client.Raw(http.MethodGet, "/api/workspaces/"+id, nil); status != http.StatusNotFound {
		t.Errorf("the deleted workspace still answers %d", status)
	}

	// The administrator sees it and retries.
	app.faulty.SetFail(nil)

	admin := app.Login(testkit.Verified(testkit.AdminEmail))

	if _, page := admin.Raw(http.MethodGet, "/admin/storages", nil); !strings.Contains(string(page), id) {
		t.Fatalf("the failed cleanup is not listed for the administrator")
	}

	admin.Form("/admin/storages/cleanup", url.Values{"id": {id}})

	if keys, _ := app.faulty.List(t.Context(), created.StoragePrefix()); len(keys) != 0 {
		t.Errorf("objects remain after the retry: %v", keys)
	}
}

func TestWorkspace_PolicyWithdrawsStorage(t *testing.T) {
	app := newStorageApp(t, "local-server")
	client := app.Login(testkit.Verified("alice@exemple.fr"))
	id := createWorkspace(t, client, app.storage.ID, "Ventes")

	// The role loses the location: the open session is refused on the
	// next call, with the level that refused.
	app.PublishPolicy("analyst", model.PolicyDocument{})

	var refused testkit.APIError
	if status := client.JSON(http.MethodGet, "/api/workspaces/"+id, nil, &refused); status != http.StatusForbidden {
		t.Fatalf("expected 403, got %d %+v", status, refused)
	}

	var storages struct {
		Storages []any `json:"storages"`
	}
	client.JSON(http.MethodGet, "/api/storages", nil, &storages)

	if len(storages.Storages) != 0 {
		t.Errorf("a withdrawn location is still offered: %+v", storages)
	}

	if status, _ := client.Raw(http.MethodPost, "/api/workspaces", map[string]string{"name": "X", "storage_id": app.storage.ID}); status != http.StatusForbidden {
		t.Errorf("creating on a withdrawn location answered %d", status)
	}
}

func TestAdmin_StorageAndTemplatePages(t *testing.T) {
	definitionsDir := t.TempDir()
	app := testkit.NewApp(t, func(_ *testkit.App, opts *httpserver.Options) { opts.Definitions.Dir = definitionsDir })
	app.PublishRules(analystRules()...)
	t.Setenv("LIGHTNESS_TEST_S3_SECRET", "s3cr3t-value")

	admin := app.Login(testkit.Verified(testkit.AdminEmail))
	root := t.TempDir()

	admin.Form("/admin/storages", url.Values{"kind": {"local-server"}, "name": {"Disque"}, "config_root": {root}, "enabled": {"true"}})

	locations, err := app.Store.ListStorages(t.Context())
	if err != nil || len(locations) != 1 || locations[0].Config["root"] != root {
		t.Fatalf("the location was not saved: %+v %v", locations, err)
	}

	res := admin.Form("/admin/storages/diagnose", url.Values{"id": {locations[0].ID}})
	if !strings.Contains(res.Request.URL.Query().Get("flash"), "réussi") {
		t.Errorf("the diagnostic did not pass: %s", res.Request.URL)
	}

	// A raw secret in place of a reference is refused, and not stored.
	res = admin.Form("/admin/storages", url.Values{
		"kind": {"s3"}, "name": {"Objets"}, "config_endpoint": {"s3.exemple.fr"}, "config_bucket": {"b"},
		"config_access_key_ref": {"AKIAEXAMPLE"}, "config_secret_key_ref": {"env:LIGHTNESS_TEST_S3_SECRET"},
	})
	if res.Request.URL.Query().Get("kind") != "danger" {
		t.Errorf("a raw secret was accepted: %s", res.Request.URL)
	}

	if locations, _ := app.Store.ListStorages(t.Context()); len(locations) != 1 {
		t.Errorf("a refused location was stored")
	}

	// The template comes from the directory of definitions. A manifest that
	// is wrong applies nothing.
	manifest := filepath.Join(definitionsDir, "templates", "csv", "template.yaml")
	writeDefinition(t, manifest, "nom: CSV\n")
	writeDefinition(t, filepath.Join(definitionsDir, "templates", "csv", "files", "AGENTS.md"), "# CSV")

	res = admin.Form("/admin/definitions/sync", nil)
	if res.Request.URL.Query().Get("kind") != "danger" {
		t.Errorf("a template with a wrong manifest was accepted")
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/definitions", nil); !strings.Contains(string(page), "templates/csv/template.yaml") {
		t.Errorf("the page does not say which file is wrong")
	}

	writeDefinition(t, manifest, "name: CSV\n")
	admin.Form("/admin/definitions/sync", nil)

	template, err := app.Store.PublishedTemplate(t.Context(), "csv")
	if err != nil || template.Version != 1 || len(template.Spec.Files) != 1 {
		t.Fatalf("the template was not published: %+v %v", template, err)
	}

	// The page has no form to publish one by hand any more.
	if res := admin.Form("/admin/templates", url.Values{"key": {"autre"}, "name": {"Autre"}, "spec": {"{}"}}); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("publishing a template by hand answered %d", res.StatusCode)
	}

	// An analyst creates from it through the page.
	app.PublishPolicy("analyst", model.PolicyDocument{
		Storages:  model.ListRule{Allow: []string{locations[0].ID}},
		Templates: model.ListRule{Allow: []string{"csv"}},
	})

	analyst := app.Login(testkit.Verified("alice@exemple.fr"))

	// A new template is turned off: the policy alone does not offer it.
	var offered struct {
		Templates []struct {
			Key string `json:"key"`
		} `json:"templates"`
	}

	listed := func() int {
		t.Helper()

		if status := analyst.JSON(http.MethodGet, "/api/templates", nil, &offered); status != http.StatusOK {
			t.Fatalf("the templates answered %d", status)
		}

		return len(offered.Templates)
	}

	if listed() != 0 {
		t.Errorf("a template nobody turned on is offered: %+v", offered.Templates)
	}

	if res := analyst.Form("/workspaces", url.Values{"name": {"Tôt"}, "storage_id": {locations[0].ID}, "template_key": {"csv"}}); strings.HasPrefix(res.Request.URL.Path, "/w/") {
		t.Errorf("a workspace was created from a template that is turned off")
	}

	admin.Form("/admin/definitions/template/enable", url.Values{"key": {"csv"}})

	if listed() != 1 {
		t.Errorf("the template is not offered once turned on")
	}

	res = analyst.Form("/workspaces", url.Values{"name": {"Analyse"}, "storage_id": {locations[0].ID}, "template_key": {"csv"}})
	if !strings.HasPrefix(res.Request.URL.Path, "/w/") {
		t.Fatalf("the creation did not open the workspace: %s", res.Request.URL)
	}

	// The settings page lists the files whether the workspace application
	// was built into the binary or not.
	if _, page := analyst.Raw(http.MethodGet, strings.TrimSuffix(res.Request.URL.Path, "/settings")+"/settings", nil); !strings.Contains(string(page), "AGENTS.md") {
		t.Errorf("the workspace page does not list the template file")
	}
}

// writeDefinition writes a file of a directory of definitions.
func writeDefinition(t *testing.T, name, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatalf("%+v", err)
	}
}
