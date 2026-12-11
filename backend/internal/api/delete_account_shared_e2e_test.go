package api_test

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coldforge/vault/internal/auth"
)

// Deleting an account takes its teams and shared folders away from everyone
// else, so the request must name each of them first.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.

type idReply struct {
	ID string `json:"id"`
}

func create(t *testing.T, srv *httptest.Server, token, path string, body any) string {
	t.Helper()
	var r idReply
	call(t, srv, http.MethodPost, path, token, mustJSON(t, body), http.StatusCreated, &r)
	return r.ID
}

func TestDeleteAccount_OwnerMustAcknowledgeWhatOthersLose(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	owner := emailAccount(t, srv)
	memberEmail := fmt.Sprintf("member-%s@example.test", uuid.NewString())
	member := accountWithEmail(t, srv, memberEmail) // invitations go to one address (!190)
	friend := emailAccount(t, srv)

	team := create(t, srv, owner, "/api/v1/teams", map[string]string{"name": "Family"})
	invite := create(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{"email": memberEmail, "role": "member"})
	call(t, srv, http.MethodPost, "/api/v1/invitations/"+invite+"/accept", member, nil, http.StatusOK, nil)
	// An email-matched accept waits for the owner's approval (!192).
	var pending pendingList
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team+"/pending", owner, nil, http.StatusOK, &pending)
	if len(pending.Pending) != 1 {
		t.Fatalf("pending list %+v", pending)
	}
	call(t, srv, http.MethodPost, "/api/v1/teams/"+team+"/pending/"+pending.Pending[0].ID+"/approve", owner, nil, http.StatusOK, nil)
	lonely := create(t, srv, owner, "/api/v1/teams", map[string]string{"name": "Just me"})
	_ = lonely

	teamFolder := create(t, srv, owner, "/api/v1/folders", map[string]string{"name": "Shared logins"})
	toTeam := create(t, srv, owner, "/api/v1/sharing/folder", map[string]any{
		"folder_id": teamFolder, "team_id": team, "permission_level": "view", "encrypted_folder_key": "k"})
	direct := create(t, srv, owner, "/api/v1/folders", map[string]string{"name": "For a friend"})
	toFriend := create(t, srv, owner, "/api/v1/sharing/folder", map[string]any{
		"folder_id": direct, "user_id": userIDOf(t, db, friend), "permission_level": "view", "encrypted_folder_key": "k"})

	var impact auth.DeletionImpact
	call(t, srv, http.MethodGet, "/api/v1/account/deletion-impact", owner, nil, http.StatusOK, &impact)
	if len(impact.Teams) != 1 || impact.Teams[0].ID.String() != team || impact.Teams[0].Name != "Family" ||
		impact.Teams[0].OtherMembers != 1 || impact.Teams[0].SharedFolders != 1 {
		t.Fatalf("teams: %+v (the team with no one else must not be listed)", impact.Teams)
	}
	if len(impact.SharedFolders) != 2 {
		t.Fatalf("shared folders: %+v", impact.SharedFolders)
	}
	for _, f := range impact.SharedFolders {
		if f.OtherPeople != 1 || (f.ID.String() == toTeam) != (f.FolderName == "Shared logins" && f.TeamName == "Family") {
			t.Errorf("shared folder: %+v", f)
		}
	}

	proof := proveEmail(t, srv, owner, "delete_account")
	refused := func(body any) {
		t.Helper()
		var b []byte
		if body != nil {
			b = mustJSON(t, body)
		}
		reply := callProof(t, srv, http.MethodDelete, accountPath, owner, proof, b, http.StatusConflict, nil)
		var r struct {
			Code   string              `json:"code"`
			Impact auth.DeletionImpact `json:"impact"`
		}
		if err := json.Unmarshal([]byte(reply), &r); err != nil || r.Code != "ACKNOWLEDGE_SHARED_LOSS" || len(r.Impact.Teams) != 1 {
			t.Errorf("reply %s", reply)
		}
	}
	refused(nil)
	refused(map[string]any{})
	refused(map[string]any{"acknowledged_teams": []string{team}, "acknowledged_shared_folders": []string{toTeam}})
	refused(map[string]any{"acknowledged_teams": []string{lonely}, "acknowledged_shared_folders": []string{toTeam, toFriend}})
	call(t, srv, http.MethodGet, "/api/v1/teams/"+team, member, nil, http.StatusOK, nil)

	// The refusals did not use up the proof.
	callProof(t, srv, http.MethodDelete, accountPath, owner, proof, mustJSON(t, map[string]any{
		"acknowledged_teams": []string{team}, "acknowledged_shared_folders": []string{toTeam, toFriend},
	}), http.StatusNoContent, nil)

	var teams struct {
		Teams []json.RawMessage `json:"teams"`
	}
	call(t, srv, http.MethodGet, "/api/v1/teams", member, nil, http.StatusOK, &teams)
	if len(teams.Teams) != 0 {
		t.Errorf("member still sees %d teams", len(teams.Teams))
	}
	call(t, srv, http.MethodGet, "/api/v1/vault", member, nil, http.StatusOK, nil)
	call(t, srv, http.MethodGet, "/api/v1/vault", friend, nil, http.StatusOK, nil)
}

func TestDeleteAccount_NothingSharedNeedsNoAcknowledgement(t *testing.T) {
	srv, _ := newE2EServerWithDB(t)
	token := emailAccount(t, srv)
	create(t, srv, token, "/api/v1/teams", map[string]string{"name": "Just me"})
	create(t, srv, token, "/api/v1/folders", map[string]string{"name": "Mine"})
	var impact auth.DeletionImpact
	call(t, srv, http.MethodGet, "/api/v1/account/deletion-impact", token, nil, http.StatusOK, &impact)
	if !impact.Empty() {
		t.Fatalf("impact %+v, want empty", impact)
	}
	callProof(t, srv, http.MethodDelete, accountPath, token, proveEmail(t, srv, token, "delete_account"), nil, http.StatusNoContent, nil)
}

func TestNostrChallengeRefusesWhatIsNotAKey(t *testing.T) {
	srv := newE2EServer(t)
	for name, key := range map[string]string{
		"short":            "abc",
		"64 non-hex":       "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
		"not on the curve": "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			call(t, srv, http.MethodPost, "/api/v1/auth/nostr/challenge", "", mustJSON(t, map[string]string{"public_key": key}), http.StatusBadRequest, nil)
		})
	}
	call(t, srv, http.MethodPost, "/api/v1/auth/nostr/challenge", "", mustJSON(t, map[string]string{"public_key": newNostrKey(t).pub()}), http.StatusOK, nil)
}
