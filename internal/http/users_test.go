package http_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/testkit"
)

// The administration lists who signed in, with their workspaces, and blocks
// an account: its sessions close, it cannot sign in again, and a refused
// sign-in leaves no trace. Unblocking gives the access back.
func TestAdmin_Users(t *testing.T) {
	a := newStorageApp(t, "local-server")
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	alice := a.Login(testkit.Verified("alice@exemple.fr"))
	bob := a.Login(testkit.Verified("bob@exemple.fr"))

	createWorkspace(t, alice, a.storage.ID, "Ventes")
	createWorkspace(t, alice, a.storage.ID, "Achats")

	users, err := a.Store.ListUsers(t.Context())
	if err != nil || len(users) != 3 {
		t.Fatalf("users: %d, %+v", len(users), err)
	}

	ids := map[string]string{}
	for _, u := range users {
		ids[u.Email] = u.ID
	}

	row := func(page []byte, email string) string {
		t.Helper()

		_, rest, found := strings.Cut(string(page), `data-user="`+ids[email]+`"`)
		if !found {
			t.Fatalf("the page does not list %s", email)
		}

		rest, _, _ = strings.Cut(rest, "</tr>")

		return rest
	}

	// A user who is not an administrator does not see the page.
	if status, _ := alice.Raw(http.MethodGet, "/admin/users", nil); status != http.StatusNotFound {
		t.Errorf("a user read the list of the users: %d", status)
	}

	status, page := admin.Raw(http.MethodGet, "/admin/users", nil)
	if status != http.StatusOK {
		t.Fatalf("the page answered %d", status)
	}

	if got := row(page, "alice@exemple.fr"); !strings.Contains(got, "2 en cours · 2 créés") || !strings.Contains(got, "analyst") || !strings.Contains(got, "Actif") {
		t.Errorf("the row of alice: %s", got)
	}

	if got := row(page, "bob@exemple.fr"); !strings.Contains(got, "0 en cours · 0 créés") {
		t.Errorf("the row of bob: %s", got)
	}

	// The administrator cannot block their own account, which is also a
	// bootstrap administrator: the page offers no button for it.
	if got := row(page, testkit.AdminEmail); strings.Contains(got, "/admin/users/block") || !strings.Contains(got, "(vous)") {
		t.Errorf("the row of the administrator: %s", got)
	}

	admin.Form("/admin/users/block", url.Values{"id": {ids[testkit.AdminEmail]}})

	if u, _ := a.Store.GetUser(t.Context(), ids[testkit.AdminEmail]); u.Blocked() {
		t.Fatalf("an administrator blocked their own account")
	}

	// The search keeps the accounts whose name or address matches.
	_, page = admin.Raw(http.MethodGet, "/admin/users?q=ALICE", nil)
	if strings.Contains(string(page), `data-user="`+ids["bob@exemple.fr"]+`"`) || !strings.Contains(string(page), `data-user="`+ids["alice@exemple.fr"]+`"`) {
		t.Errorf("the search for alice did not keep her alone")
	}

	// A user cannot block anyone.
	bob.Form("/admin/users/block", url.Values{"id": {ids["alice@exemple.fr"]}})

	if u, _ := a.Store.GetUser(t.Context(), ids["alice@exemple.fr"]); u.Blocked() {
		t.Fatalf("a user blocked an account")
	}

	before, _ := a.Store.GetUser(t.Context(), ids["alice@exemple.fr"])

	admin.Form("/admin/users/block", url.Values{"id": {ids["alice@exemple.fr"]}})

	blocked, _ := a.Store.GetUser(t.Context(), ids["alice@exemple.fr"])
	if !blocked.Blocked() || blocked.BlockedBy != ids[testkit.AdminEmail] {
		t.Fatalf("alice is not blocked by the administrator: %+v", blocked)
	}

	// Her open session is closed, for the API and for the pages.
	if status, _ := alice.Raw(http.MethodGet, "/api/me", nil); status != http.StatusUnauthorized {
		t.Errorf("the session of a blocked account answered %d", status)
	}

	// She cannot sign in again, and the attempt changes nothing.
	if _, res := a.TryLogin(testkit.Verified("alice@exemple.fr")); res.Request.URL.Path != "/login" || res.Request.URL.Query().Get("denied") != "blocked" {
		t.Errorf("a blocked account signed in: landed on %s", res.Request.URL)
	}

	if after, _ := a.Store.GetUser(t.Context(), ids["alice@exemple.fr"]); !after.LastLoginAt.Equal(before.LastLoginAt) {
		t.Errorf("a refused sign-in moved the last sign-in from %s to %s", before.LastLoginAt, after.LastLoginAt)
	}

	// Bob is untouched.
	if status, _ := bob.Raw(http.MethodGet, "/api/me", nil); status != http.StatusOK {
		t.Errorf("another account answered %d", status)
	}

	_, page = admin.Raw(http.MethodGet, "/admin/users", nil)
	if got := row(page, "alice@exemple.fr"); !strings.Contains(got, "Bloqué") || !strings.Contains(got, "/admin/users/unblock") {
		t.Errorf("the row of alice once blocked: %s", got)
	}

	if !strings.Contains(string(page), "3 comptes, dont 1 bloqué") {
		t.Errorf("the page does not count the blocked account")
	}

	// The audit log keeps both decisions.
	admin.Form("/admin/users/unblock", url.Values{"id": {ids["alice@exemple.fr"]}})

	_, audit := admin.Raw(http.MethodGet, "/admin/audit", nil)
	if !strings.Contains(string(audit), "user.block") || !strings.Contains(string(audit), "user.unblock") {
		t.Errorf("the audit log lacks the blocking or the unblocking")
	}

	// Unblocked, she signs in again and finds her workspaces.
	alice = a.Login(testkit.Verified("alice@exemple.fr"))

	var list struct {
		Workspaces []struct {
			Name string `json:"name"`
		} `json:"workspaces"`
	}
	if status := alice.JSON(http.MethodGet, "/api/workspaces", nil, &list); status != http.StatusOK || len(list.Workspaces) != 2 {
		t.Errorf("alice found %d workspaces (status %d), wanted 2", len(list.Workspaces), status)
	}
}
