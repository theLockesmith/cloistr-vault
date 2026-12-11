package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Vault cannot check that an account owns its email address, so an invitation
// accepted through an email match grants nothing until it is approved.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.

func seesFolder(t *testing.T, srv *httptest.Server, token, folder string) bool {
	t.Helper()
	var raw map[string]any
	reply := call(t, srv, http.MethodGet, "/api/v1/sharing/folders", token, nil, http.StatusOK, &raw)
	return strings.Contains(reply, folder)
}

type pendingList struct {
	Pending []struct {
		ID      string `json:"id"`
		UserID  string `json:"user_id"`
		SignIns []struct {
			Type, Identifier string
		} `json:"sign_in_methods"`
	} `json:"pending"`
}

func TestTeamInvitation_EmailMatchWaitsForApproval(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	owner := emailAccount(t, srv)
	team := newID(t, srv, owner, "/api/v1/teams", map[string]string{"name": "Family"})
	folder := newID(t, srv, owner, "/api/v1/folders", map[string]string{"name": "Shared logins"})
	newID(t, srv, owner, "/api/v1/sharing/folder", map[string]any{
		"folder_id": folder, "team_id": team, "permission_level": "view", "encrypted_folder_key": "k"})
	invite := func(email string) string {
		return newID(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{"email": email, "role": "admin"})
	}
	aliceEmail := fmt.Sprintf("alice-%s@example.test", uuid.NewString())
	alice := accountWithEmail(t, srv, aliceEmail)
	var accepted struct{ Status string }
	call(t, srv, http.MethodPost, "/api/v1/invitations/"+invite(aliceEmail)+"/accept", alice, nil, http.StatusOK, &accepted)
	if accepted.Status != "pending" {
		t.Fatalf("email-matched accept: status %q, want pending", accepted.Status)
	}

	// Pending grants nothing: no team, no folders, and the invited admin role
	// cannot invite or approve anyone.
	if seesFolder(t, srv, alice, folder) {
		t.Error("a pending member sees the team's folder")
	}
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team, alice, nil, http.StatusNotFound, nil)
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team+"/members", alice, nil, http.StatusNotFound, nil)
	var teams struct{ Teams []any }
	call(t, srv, http.MethodGet, "/api/v1/teams", alice, nil, http.StatusOK, &teams)
	if len(teams.Teams) != 0 {
		t.Errorf("a pending member lists %d teams", len(teams.Teams))
	}
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/invite", alice, mustJSON(t, map[string]string{"email": "x@example.test", "role": "member"}), http.StatusForbidden, nil)

	// The owner sees who accepted, by their sign-in methods.
	var p pendingList
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team+"/pending", owner, nil, http.StatusOK, &p)
	if len(p.Pending) != 1 || len(p.Pending[0].SignIns) != 1 || p.Pending[0].SignIns[0].Identifier != aliceEmail {
		t.Fatalf("pending list %+v", p)
	}
	member := p.Pending[0].ID
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team+"/pending", alice, nil, http.StatusNotFound, nil)
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+member+"/approve", alice, nil, http.StatusForbidden, nil)
	stranger := emailAccount(t, srv)
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+member+"/approve", stranger, nil, http.StatusForbidden, nil)

	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+member+"/approve", owner, nil, http.StatusOK, nil)
	if !seesFolder(t, srv, alice, folder) {
		t.Error("an approved member does not see the team's folder")
	}
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team, alice, nil, http.StatusOK, nil)
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+member+"/approve", owner, nil, http.StatusNotFound, nil)

	// Rejected: gone, and the invitation is used up.
	bobEmail := fmt.Sprintf("bob-%s@example.test", uuid.NewString())
	bob := accountWithEmail(t, srv, bobEmail)
	bobInvite := invite(bobEmail)
	call(t, srv, http.MethodPost, "/api/v1/invitations/"+bobInvite+"/accept", bob, nil, http.StatusOK, nil)
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team+"/pending", owner, nil, http.StatusOK, &p)
	if len(p.Pending) != 1 {
		t.Fatalf("pending list %+v", p)
	}
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+p.Pending[0].ID+"/reject", owner, nil, http.StatusOK, nil)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM team_members tm JOIN sessions s ON s.user_id = tm.user_id WHERE tm.team_id = $1 AND s.token = $2`, team, bob).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("a rejected membership is still there")
	}
	if seesFolder(t, srv, bob, folder) {
		t.Error("a rejected member sees the team's folder")
	}
	call(t, srv, http.MethodPost, "/api/v1/invitations/"+bobInvite+"/accept", bob, nil, http.StatusConflict, nil)
}

func TestTeamInvitation_NostrKeyMatchJoinsAtOnce(t *testing.T) {
	srv, _ := newE2EServerWithDB(t)
	owner := emailAccount(t, srv)
	team := newID(t, srv, owner, "/api/v1/teams", map[string]string{"name": "Family"})
	folder := newID(t, srv, owner, "/api/v1/folders", map[string]string{"name": "Shared logins"})
	newID(t, srv, owner, "/api/v1/sharing/folder", map[string]any{
		"folder_id": folder, "team_id": team, "permission_level": "view", "encrypted_folder_key": "k"})
	pub, carol := nostrAccount(t, srv)
	inv := newID(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{"pubkey": pub, "role": "member"})
	var accepted struct{ Status string }
	call(t, srv, http.MethodPost, "/api/v1/invitations/"+inv+"/accept", carol, nil, http.StatusOK, &accepted)
	if accepted.Status != "active" {
		t.Fatalf("status %q, want active", accepted.Status)
	}
	if !seesFolder(t, srv, carol, folder) {
		t.Error("a Nostr-matched member does not see the team's folder")
	}
}
