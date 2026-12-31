package http_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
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
		google.Endpoints = service.GoogleEndpoints{AuthURL: auth.AuthURL(), TokenURL: auth.TokenURL(), DriveURL: drive.URL}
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
	if _, body := page(t, admin, admins); !strings.Contains(body, a.Server.URL+"/read-locations/google/callback") || strings.Contains(body, clientSecret) {
		t.Error("the page of the administrator lacks the redirect address, or shows the secret")
	}
	dangerFlash(t, admin.Form(admins+"/google", url.Values{"client_id": {"another"}}), "another client with the same secret", "saisissez aussi")

	form := url.Values{"kind": {"google-drive"}, "name": {"Mon Drive"}, "enabled": {"true"}, "config_folder": {"https://drive.google.com/drive/folders/folder-aaaa"}}
	dangerFlash(t, alice.Form(reads, form), "a location without an account", "Reliez d'abord")

	link := func(client *testkit.Client) string {
		t.Helper()

		noFollow := *client.HTTP
		noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := noFollow.Get(client.Base + reads + "/google/link")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther {
			t.Fatalf("link: %d", res.StatusCode)
		}

		return res.Header.Get("Location")
	}

	auth.Grant("alice")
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
	dangerFlash(t, alice.Form(reads, bad), "a bad link", "dossier de Google Drive")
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
	okFlash(t, alice.Form(reads+"/google/unlink", nil), "unlink")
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
