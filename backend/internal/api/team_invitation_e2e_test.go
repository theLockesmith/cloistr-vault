package api_test

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/google/uuid"

	"github.com/coldforge/vault/internal/crypto"
	"github.com/coldforge/vault/internal/database"
	"github.com/coldforge/vault/internal/identity"
)

// A team invitation can be accepted only by the account it was addressed to.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.

func accountWithEmail(t *testing.T, srv *httptest.Server, email string) string {
	t.Helper()
	var reg loginResult
	call(t, srv, http.MethodPost, "/api/v1/auth/register", "", mustJSON(t, map[string]interface{}{
		"method": "email", "email": email, "auth_key": zkAuthKey, "vault_data": []byte(`{"v":2}`),
	}), http.StatusCreated, &reg)
	return reg.Token
}

// nostrAccount signs in with a fresh Nostr key and returns its hex key and session.
func nostrAccount(t *testing.T, srv *httptest.Server) (string, string) {
	t.Helper()
	priv, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := hex.EncodeToString(schnorr.SerializePubKey(priv.PubKey()))
	var c struct {
		Challenge string `json:"challenge"`
	}
	call(t, srv, http.MethodPost, "/api/v1/auth/nostr/challenge", "", mustJSON(t, map[string]string{"public_key": pub}), http.StatusOK, &c)
	ev := crypto.NostrEvent{PubKey: pub, CreatedAt: time.Now().Unix(), Kind: 22242,
		Tags: [][]string{{"challenge", c.Challenge}, {"cloistr-vault-origin", e2eOrigin}}}
	if ev.ID, err = crypto.ComputeEventID(ev.PubKey, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content); err != nil {
		t.Fatal(err)
	}
	digest, _ := hex.DecodeString(ev.ID)
	sig, err := schnorr.Sign(priv, digest)
	if err != nil {
		t.Fatal(err)
	}
	ev.Sig = hex.EncodeToString(sig.Serialize())
	var r loginResult
	call(t, srv, http.MethodPost, "/api/v1/auth/login", "", mustJSON(t, map[string]string{
		"method": "nostr", "nostr_pubkey": pub, "signed_event": string(mustJSON(t, ev))}), http.StatusOK, &r)
	return pub, r.Token
}

func newID(t *testing.T, srv *httptest.Server, token, path string, body any) string {
	t.Helper()
	var r struct {
		ID string `json:"id"`
	}
	call(t, srv, http.MethodPost, path, token, mustJSON(t, body), http.StatusCreated, &r)
	return r.ID
}

func memberCount(t *testing.T, db *database.DB, team string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM team_members WHERE team_id = $1`, team).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTeamInvitation_OnlyTheInviteeAccepts(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	owner := emailAccount(t, srv)
	team := newID(t, srv, owner, "/api/v1/teams", map[string]string{"name": "Family"})
	aEmail := fmt.Sprintf("invitee-%s@example.test", uuid.NewString())
	alice := accountWithEmail(t, srv, aEmail)
	bob := emailAccount(t, srv)
	accept := func(token, inv string, status int) string {
		t.Helper()
		return call(t, srv, http.MethodPost, "/api/v1/invitations/"+inv+"/accept", token, nil, status, nil)
	}

	// Addressed by email, written differently from how Alice registered.
	byEmail := newID(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{
		"email": "  " + strings.ToUpper(aEmail) + " ", "role": "admin"})
	accept(bob, byEmail, http.StatusForbidden)
	accept(owner, byEmail, http.StatusForbidden)
	if n := memberCount(t, db, team); n != 1 {
		t.Fatalf("%d members after refused accepts, want 1", n)
	}
	var status string
	_ = db.QueryRow(`SELECT status FROM team_invitations WHERE id = $1`, byEmail).Scan(&status)
	if status != "pending" {
		t.Fatalf("invitation %s after refused accepts, want pending", status)
	}
	accept(alice, byEmail, http.StatusOK)
	accept(alice, byEmail, http.StatusConflict) // used
	accept(bob, byEmail, http.StatusForbidden)  // still says nothing to others
	if n := memberCount(t, db, team); n != 2 {
		t.Fatalf("%d members, want 2", n)
	}

	// Addressed by Nostr key, as hex or npub.
	pub, carol := nostrAccount(t, srv)
	npub, err := identity.EncodeNpub(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{strings.ToUpper(pub), npub} {
		inv := newID(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{"pubkey": key, "role": "member"})
		accept(bob, inv, http.StatusForbidden)
		accept(carol, inv, http.StatusOK)
	}

	// Expired.
	late := newID(t, srv, owner, "/api/v1/teams/"+team+"/invite", map[string]string{"email": "late-" + aEmail, "role": "member"})
	late2 := accountWithEmail(t, srv, "late-"+aEmail)
	if _, err := db.Exec(`UPDATE team_invitations SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}
	accept(late2, late, http.StatusNotFound)
	if n := memberCount(t, db, team); n != 3 {
		t.Fatalf("%d members, want 3", n)
	}
}

// A challenge asked for with an upper-case key is signed for by the same key
// in lower case, as every Nostr event carries it, so sign-in must still work.
func TestNostrChallengeTakesUpperCaseKey(t *testing.T) {
	srv := newE2EServer(t)
	priv, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := hex.EncodeToString(schnorr.SerializePubKey(priv.PubKey()))
	var c struct {
		Challenge string `json:"challenge"`
	}
	call(t, srv, http.MethodPost, "/api/v1/auth/nostr/challenge", "", mustJSON(t, map[string]string{"public_key": strings.ToUpper(pub)}), http.StatusOK, &c)
	ev := crypto.NostrEvent{PubKey: pub, CreatedAt: time.Now().Unix(), Kind: 22242,
		Tags: [][]string{{"challenge", c.Challenge}, {"cloistr-vault-origin", e2eOrigin}}}
	if ev.ID, err = crypto.ComputeEventID(ev.PubKey, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content); err != nil {
		t.Fatal(err)
	}
	digest, _ := hex.DecodeString(ev.ID)
	sig, err := schnorr.Sign(priv, digest)
	if err != nil {
		t.Fatal(err)
	}
	ev.Sig = hex.EncodeToString(sig.Serialize())
	call(t, srv, http.MethodPost, "/api/v1/auth/login", "", mustJSON(t, map[string]string{
		"method": "nostr", "nostr_pubkey": pub, "signed_event": string(mustJSON(t, ev))}), http.StatusOK, nil)
}
