package http_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/adapter/oauthflow"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/setup"
	"github.com/bornholm/lightness/internal/testkit"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// A user links their Google account, reads a folder of their Drive and takes
// the account back. Everything that came from it goes away.
func TestGoogleDrive(t *testing.T) {
	const (
		reads, admins = "/read-locations", "/admin/read-locations"
		clientID      = "client-1.apps.exemple.fr"
		clientSecret  = "google-secret-5c81"
	)

	auth := testkit.NewAuthServer(t, clientID, "")
	drive := testkit.NewDrive(t)
	drive.Require(auth.Bearer)
	drive.Put(
		testkit.DriveFile{ID: "folder-aaaa", Parents: []string{testkit.DriveRoot}, Name: "Projets", MimeType: testkit.DriveFolder},
		testkit.DriveFile{ID: "file-doc0000", Parents: []string{"folder-aaaa"}, Name: "Compte rendu", MimeType: testkit.DriveDoc, Content: "docx", Modified: "2026-01-02T00:00:00Z"},
	)

	kind := settings.ObjectType{
		ID: "collection", Label: "Collection", Plural: "Collections de documents",
		Scopes: []settings.ObjectScope{settings.ScopePersonal},
		Fields: []settings.ObjectField{{Name: "location", Label: "Emplacement", Type: settings.FieldLocation, Required: true}},
	}
	runner := &listingRunner{}
	clock := &testClock{now: time.Now()}
	var (
		jobs    *service.PluginJobs
		google  *service.GoogleDrive
		mu      sync.Mutex
		revoked []string
	)
	given := func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(revoked)
	}

	logs := captureLogs(t)
	a := newPersonalApp(t, func(opts *httpserver.Options, _ *testkit.WebDAV) {
		google = opts.PersonalReads.Drive
		google.Endpoints = service.GoogleEndpoints{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), DriveURL: drive.URL, UploadURL: drive.URL + "/upload"}
		google.HTTP = http.DefaultClient
		google.Revoke = func(_ context.Context, token string) error {
			mu.Lock()
			defer mu.Unlock()
			revoked = append(revoked, token)

			return nil
		}
		opts.MCP.AllowedHosts, opts.MCP.Now = []string{"127.0.0.1"}, clock.Now
		opts.MCP.OAuth = &oauthflow.Client{Secrets: opts.MCP.Secrets}

		runner.readers, jobs = opts.Storages, opts.PluginJobs
		opts.PluginJobs.Runner = runner
		opts.PluginObjects.Plugins = func() []service.PluginStatus {
			return []service.PluginStatus{{
				ID: "library", State: service.PluginReady, Objects: []settings.ObjectType{kind},
				Job: &service.PluginJobInfo{Label: "Indexer", Interval: time.Hour},
			}}
		}
	})
	t.Cleanup(setup.StartJobs(jobs))
	a.PublishPolicy("analyst", model.PolicyDocument{Objects: map[string]*model.ListRule{"library/collection": {Allow: []string{model.PersonalObjects}}}})

	alice, bob := a.Login(testkit.Verified("alice@exemple.fr")), a.Login(testkit.Verified("bob@exemple.fr"))
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	aliceID := a.user(t, "alice@exemple.fr")

	// Nothing shows until an administrator declares a client.
	if _, body := page(t, alice, reads); strings.Contains(body, "Google") {
		t.Error("google drive is offered without a client")
	}
	dangerFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {clientID}}), "a client without a secret", "secret")
	if res := alice.Form(admins+"/google", url.Values{"client_id": {clientID}, "client_secret": {clientSecret}}); res.StatusCode != http.StatusForbidden && res.StatusCode != http.StatusNotFound {
		t.Errorf("a user declares the client: %d", res.StatusCode)
	}
	okFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {clientID}, "client_secret": {clientSecret}}), "the client")
	if _, body := page(t, admin, admins); !strings.Contains(body, a.Server.URL+"/google/callback") || strings.Contains(body, clientSecret) {
		t.Error("the page of the administrator lacks the redirect address, or shows the secret")
	}
	dangerFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {"another"}}), "another client with the same secret", "saisissez aussi")

	form := url.Values{"kind": {"google-drive"}, "name": {"Mon Drive"}, "enabled": {"true"}, "config_folder": {"https://drive.google.com/drive/folders/folder-aaaa"}}
	dangerFlash(t, alice.Form(reads, form), "a location without an account", "Reliez d'abord")

	link := func(client *testkit.Client) string {
		t.Helper()

		noFollow := *client.HTTP
		noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := noFollow.Get(client.Base + "/google/link")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther {
			t.Fatalf("link: %d", res.StatusCode)
		}

		return res.Header.Get("Location")
	}

	// A right the user unticked: nothing is kept, here nor at Google.
	auth.Grant("alice")
	auth.Scope("openid")
	if res := alice.Do(http.MethodGet, authorizeAt(t, link(alice)), "", nil); !strings.Contains(flashOf(res), "cochez la case") {
		t.Errorf("a right that was not given: %q", flashOf(res))
	}
	if n := len(given()); n != 1 {
		t.Errorf("%d tokens given back after a partial consent", n)
	}
	mu.Lock()
	revoked = nil
	mu.Unlock()
	auth.Scope("")

	target := link(alice)
	if query, _ := url.Parse(target); query.Query().Get("access_type") != "offline" || query.Query().Get("prompt") != "consent" ||
		query.Query().Get("scope") != "https://www.googleapis.com/auth/drive.readonly" || query.Query().Has("resource") {
		t.Errorf("authorization = %s", target)
	}
	callback := authorizeAt(t, target)
	// The address of somebody else's flow links nothing.
	if res := bob.Do(http.MethodGet, callback, "", nil); !strings.Contains(flashOf(res), "pas été demandée") {
		t.Errorf("bob ends the flow of alice: %q", flashOf(res))
	}
	callback = authorizeAt(t, link(alice))
	okFlash(t, alice.Do(http.MethodGet, callback, "", nil), "the link")
	if res := alice.Do(http.MethodGet, callback, "", nil); !strings.Contains(flashOf(res), "déjà servi") {
		t.Errorf("a callback served twice: %q", flashOf(res))
	}

	bad := url.Values{"kind": {"google-drive"}, "name": {"Mon Drive"}, "config_folder": {"https://exemple.fr/x"}}
	dangerFlash(t, alice.Form(reads, bad), "a bad link", "dossier de votre Google Drive")
	okFlash(t, alice.Form(reads, form), "the location")
	locations, err := a.Store.ListReadLocations(t.Context(), aliceID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	location := locations[0]
	if res := alice.Form(reads+"/diagnose", url.Values{"id": {location.ID}}); !strings.Contains(flashOf(res), "réussi : 1 fichier") {
		t.Errorf("diagnose: %q", flashOf(res))
	}

	// The token is renewed when it is about to expire.
	clock.Advance(2 * time.Hour)
	reader, err := runner.readers.OpenReader(t.Context(), &location)
	if err != nil {
		t.Fatal(err)
	}
	content, err := reader.Read(t.Context(), "Compte rendu.docx")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	data, _ := io.ReadAll(content)
	content.Close()
	if string(data) != "docx" || auth.Refreshes() != 1 {
		t.Errorf("content = %q after %d renewals", data, auth.Refreshes())
	}

	alice.Form("/objects/library/collection/edit", url.Values{"action": {"save"}, "name": {"Mes notes"}, "enabled": {"true"}, "f_location": {location.ID}})
	runner.wait(t, func(run service.PluginRun) bool { return len(run.Objects) == 1 && len(run.Locations) == 1 })

	// Google refuses the renewal: the page offers to link the account again,
	// and the plugin keeps what it has.
	auth.FailRefresh(true)
	clock.Advance(2 * time.Hour)
	if res := alice.Form(reads+"/diagnose", url.Values{"id": {location.ID}}); !strings.Contains(flashOf(res), "Reliez-le") {
		t.Errorf("diagnose without a token: %q", flashOf(res))
	}
	if _, body := page(t, alice, reads); !strings.Contains(body, "accepte plus") || !strings.Contains(body, "Mon Drive") {
		t.Error("the page does not ask to link the account again")
	}
	auth.FailRefresh(false)
	okFlash(t, alice.Do(http.MethodGet, authorizeAt(t, link(alice)), "", nil), "the second link")

	// Unlinked, nothing of the account is left, and the plugin forgets it.
	okFlash(t, alice.Form("/google/unlink", nil), "unlink")
	runner.wait(t, func(run service.PluginRun) bool { return len(run.Objects) == 0 })
	if len(given()) != 1 {
		t.Errorf("%d tokens given back", len(given()))
	}
	if left, _ := a.Store.ListReadLocations(t.Context(), aliceID); len(left) != 0 {
		t.Errorf("locations left: %+v", left)
	}
	if _, err := a.Store.GetMCPCredential(t.Context(), aliceID, model.GoogleDriveServer); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the tokens are still there: %v", err)
	}

	// Without the client, the locations of everybody go.
	okFlash(t, alice.Do(http.MethodGet, authorizeAt(t, link(alice)), "", nil), "the third link")
	okFlash(t, alice.Form(reads, form), "the location again")
	okFlash(t, admin.Form(admins+"/google/remove", nil), "removing the client")
	if left, _ := a.Store.ListReadLocations(t.Context(), aliceID); len(left) != 0 {
		t.Errorf("locations left without a client: %+v", left)
	}
	if len(given()) != 2 {
		t.Errorf("%d tokens given back once the client is removed", len(given()))
	}

	// Another client keeps the locations, and gives the tokens back.
	okFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {clientID}, "client_secret": {clientSecret}}), "the client again")
	okFlash(t, alice.Do(http.MethodGet, authorizeAt(t, link(alice)), "", nil), "the fourth link")
	okFlash(t, alice.Form(reads, form), "the last location")
	okFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {"client-2.apps.exemple.fr"}, "client_secret": {clientSecret}}), "another client")
	if left, _ := a.Store.ListReadLocations(t.Context(), aliceID); len(left) != 1 || len(given()) != 3 {
		t.Errorf("after another client: %d locations, %d tokens given back", len(left), len(given()))
	}
	if _, err := a.Store.GetMCPCredential(t.Context(), aliceID, model.GoogleDriveServer); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("the tokens of the first client are still there: %v", err)
	}

	for _, secret := range append(given(), clientSecret, "at-") {
		if strings.Contains(logs(), secret) {
			t.Errorf("the logs hold a secret")
		}
	}
}

// A user lets lightness write in their Drive, and keeps a workspace there. The
// files go both ways.
func TestGoogleDrive_Workspace(t *testing.T) {
	const (
		storages = "/storages"
		clientID = "client-1.apps.exemple.fr"
	)

	auth := testkit.NewAuthServer(t, clientID, "")
	drive := testkit.NewDrive(t)
	drive.PageSize = 1000
	drive.Require(auth.Bearer)
	clock := &testClock{now: time.Now()}

	var workspaces *service.Workspaces
	a := newPersonalApp(t, func(opts *httpserver.Options, _ *testkit.WebDAV) {
		google := opts.PersonalReads.Drive
		google.Endpoints = service.GoogleEndpoints{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), DriveURL: drive.URL, UploadURL: drive.URL + "/upload"}
		google.HTTP, google.Revoke = http.DefaultClient, nil
		opts.MCP.AllowedHosts, opts.MCP.Now = []string{"127.0.0.1"}, clock.Now
		opts.MCP.OAuth = &oauthflow.Client{Secrets: opts.MCP.Secrets}
		workspaces = opts.Workspaces
		opts.PluginObjects.Plugins = func() []service.PluginStatus {
			return []service.PluginStatus{{ID: "library", State: service.PluginReady, Objects: []settings.ObjectType{{
				ID: "collection", Label: "Collection", Plural: "Collections", Scopes: []settings.ObjectScope{settings.ScopePersonal},
			}}}}
		}
	})
	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{model.PersonalStorages}}, Tools: model.ListRule{Allow: []string{model.Wildcard}},
		Templates: model.ListRule{Allow: []string{model.Wildcard}},
		Objects:   map[string]*model.ListRule{"library/collection": {Allow: []string{model.PersonalObjects}}},
	})

	alice, admin := a.Login(testkit.Verified("alice@exemple.fr")), a.Login(testkit.Verified(testkit.AdminEmail))
	aliceID := a.user(t, "alice@exemple.fr")
	okFlash(t, admin.Form("/admin/read-locations/google", url.Values{"client_id": {clientID}, "client_secret": {"s"}}), "the client")

	begin := func(query string) string {
		t.Helper()

		noFollow := *alice.HTTP
		noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := noFollow.Get(alice.Base + "/google/link" + query)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		return res.Header.Get("Location")
	}
	link := func(query string) {
		t.Helper()

		target := begin(query)
		if !strings.Contains(target, url.QueryEscape("https://www.googleapis.com/auth/drive")+"&") {
			t.Errorf("the right to write is not asked: %s", target)
		}
		res := alice.Do(http.MethodGet, authorizeAt(t, target), "", nil)
		okFlash(t, res, "the link")
		if res.Request.URL.Path != storages {
			t.Errorf("back to %s", res.Request.URL.Path)
		}
	}

	form := url.Values{"kind": {"google-drive"}, "name": {"Mon Drive"}, "enabled": {"true"}, "readable_files": {"true"}}
	dangerFlash(t, alice.Form(storages, form), "a location without an account", "Autorisez lightness")
	auth.Grant("alice")

	// Linked to read only, the location for workspaces waits for more.
	auth.Scope("https://www.googleapis.com/auth/drive.readonly")
	alice.Do(http.MethodGet, authorizeAt(t, begin("")), "", nil)
	dangerFlash(t, alice.Form(storages, form), "a location with an account that only reads", "Autorisez lightness")
	auth.Scope("")
	link("?write=1")
	okFlash(t, alice.Form(storages, form), "the location")
	if _, ok := drive.Files()["lightness"]; !ok {
		t.Fatalf("no folder: %v", drive.Files())
	}
	id := a.personalID(t, "alice@exemple.fr", "Mon Drive")
	okFlash(t, alice.Form(storages+"/diagnose", url.Values{"id": {id}}), "the diagnostic")

	// An empty folder changes nothing: the workspaces are in the one it has.
	drive.Put(testkit.DriveFile{ID: "folder-other", Name: "Autre", MimeType: testkit.DriveFolder, Parents: []string{testkit.DriveRoot}})
	folder := func() string {
		location, err := a.Store.GetStorage(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}

		return location.Config["folder"]
	}
	edit := url.Values{"id": {id}, "name": {"Mon Drive"}, "enabled": {"true"}, "readable_files": {"true"}, "config_folder": {"https://drive.google.com/drive/folders/folder-other"}}
	okFlash(t, alice.Form(storages, edit), "another folder")
	edit.Set("config_folder", "")
	okFlash(t, alice.Form(storages, edit), "no folder")
	if folder() != "folder-other" {
		t.Errorf("an empty field moved the location to %q", folder())
	}

	workspace := createWorkspace(t, alice, id, "Notes")
	publishAs(t, alice, workspace, map[string]string{"rapport.md": "version 1"})
	workspaces.WaitFolders()

	var path string
	for p, f := range drive.Files() {
		if strings.HasSuffix(p, "/rapport.md") && f.Content == "version 1" {
			path = p
		}
	}
	if path == "" {
		t.Fatalf("the file is not in the Drive: %v", drive.Files())
	}

	// Changed in Drive, it comes back.
	f := drive.Files()[path]
	f.Content, f.Size = "version 2", ""
	drive.Put(f)
	held := lease(t, alice, workspace, "tab", true)
	if status, body := alice.Raw(http.MethodPost, "/api/workspaces/"+workspace+"/sync", map[string]any{"holder": "tab", "lease_epoch": held.Epoch}); status != http.StatusOK || !strings.Contains(string(body), sha("version 2")) {
		t.Errorf("sync answered %d: %s", status, body)
	}

	// A full Drive is a refusal: the browser may prepare something smaller.
	drive.Refuse(func(r *http.Request) *testkit.DriveRefusal {
		if strings.HasPrefix(r.URL.Path, "/upload") {
			return &testkit.DriveRefusal{Status: 403, Reason: "storageQuotaExceeded"}
		}

		return nil
	})
	if status, body := alice.Raw(http.MethodPut, "/api/workspaces/"+workspace+"/blobs/"+sha("x"), "x"); status != http.StatusConflict || !strings.Contains(string(body), `"storage_full"`) {
		t.Errorf("a write on a full Drive answered %d: %s", status, body)
	}
	drive.Refuse(nil)

	// Nothing is made in the Drive of a user who has no room for a location.
	folders := len(drive.Files())
	for i := range model.MaxPersonalStorages - 1 {
		if err := a.Store.SaveStorage(t.Context(), &model.StorageLocation{OwnerID: aliceID, Name: strconv.Itoa(i), Kind: "webdav"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range drive.Files() {
		if f.Name == "lightness" {
			drive.Erase(f.ID)
			folders--
		}
	}
	if res := alice.Form(storages, form); res.Request.URL.Query().Get("kind") != "danger" || len(drive.Files()) != folders {
		t.Errorf("one location too many: %q, files %v", flashOf(res), drive.Files())
	}

	// Without the account, the workspace says why, and it opens again with it.
	okFlash(t, alice.Form("/google/unlink", url.Values{"from": {"storages"}}), "unlink")
	if left, _ := a.Store.ListUserStorages(t.Context(), aliceID); len(left) != model.MaxPersonalStorages {
		t.Errorf("unlinking removed the location of the workspaces: %+v", left)
	}
	if res := alice.Form(storages+"/diagnose", url.Values{"id": {id}}); !strings.Contains(flashOf(res), "Autorisez lightness") {
		t.Errorf("diagnose without the account: %q", flashOf(res))
	}
	if status, body := alice.Raw(http.MethodPut, "/api/workspaces/"+workspace+"/blobs/"+sha("x"), "x"); status != http.StatusConflict || !strings.Contains(string(body), "Autorisez lightness") {
		t.Errorf("a write without the account answered %d: %s", status, body)
	}
	if _, body := page(t, alice, storages); !strings.Contains(body, "ne s'ouvrent pas") && !strings.Contains(body, "ne s&#39;ouvrent pas") {
		t.Error("the page does not say that the workspaces wait")
	}

	// Even from the page of the read-only locations, the right to write comes
	// back: the workspaces need it.
	link("")
	okFlash(t, alice.Form(storages+"/diagnose", url.Values{"id": {id}}), "the diagnostic again")
}
