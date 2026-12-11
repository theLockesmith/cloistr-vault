package api_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/google/uuid"

	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/crypto"
)

// Changing how an account is signed in to or recovered needs a fresh proof of
// a method the account already has, not just a session.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.

const reauthPath = "/api/v1/auth/reauth"

type proofReply struct {
	Proof string `json:"proof"`
}

// proveEmail confirms an email account made with zkAuthKey, for action.
func proveEmail(t *testing.T, srv *httptest.Server, token, action string) string {
	t.Helper()
	var r proofReply
	call(t, srv, http.MethodPost, reauthPath, token,
		mustJSON(t, map[string]string{"method": "email", "auth_key": zkAuthKey, "action": action}), http.StatusOK, &r)
	return r.Proof
}

type nostrKey struct{ priv *btcec.PrivateKey }

func newNostrKey(t *testing.T) nostrKey {
	t.Helper()
	k, err := btcec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return nostrKey{k}
}

func (k nostrKey) pub() string { return hex.EncodeToString(schnorr.SerializePubKey(k.priv.PubKey())) }

var originTag = []string{auth.OriginEventTag, e2eOrigin}

// sign returns a signed kind 22242 event over challenge, for the test site.
func (k nostrKey) sign(t *testing.T, challenge string, extra ...[]string) string {
	t.Helper()
	return k.signTags(t, append([][]string{{"challenge", challenge}, originTag}, extra...)...)
}

// signTags returns a signed kind 22242 event with exactly these tags.
func (k nostrKey) signTags(t *testing.T, tags ...[]string) string {
	t.Helper()
	ev := crypto.NostrEvent{
		PubKey: k.pub(), CreatedAt: time.Now().Unix(), Kind: 22242,
		Tags: tags,
	}
	id, err := crypto.ComputeEventID(ev.PubKey, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content)
	if err != nil {
		t.Fatal(err)
	}
	ev.ID = id
	digest, _ := hex.DecodeString(id)
	sig, err := schnorr.Sign(k.priv, digest)
	if err != nil {
		t.Fatal(err)
	}
	ev.Sig = hex.EncodeToString(sig.Serialize())
	return string(mustJSON(t, ev))
}

var confirmTag = []string{auth.ReauthEventTag, "1"}

func loginChallenge(t *testing.T, srv *httptest.Server, pub string) string {
	t.Helper()
	var c struct {
		Challenge string `json:"challenge"`
	}
	call(t, srv, http.MethodPost, "/api/v1/auth/nostr/challenge", "", mustJSON(t, map[string]string{"public_key": pub}), http.StatusOK, &c)
	return c.Challenge
}

func (k nostrKey) login(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	var r loginResult
	call(t, srv, http.MethodPost, "/api/v1/auth/login", "", mustJSON(t, map[string]string{
		"method": "nostr", "nostr_pubkey": k.pub(), "signed_event": k.sign(t, loginChallenge(t, srv, k.pub())),
	}), http.StatusOK, &r)
	return r.Token
}

func reauthChallenge(t *testing.T, srv *httptest.Server, token string) string {
	t.Helper()
	var c struct {
		Challenge string `json:"challenge"`
	}
	call(t, srv, http.MethodPost, reauthPath+"/nostr/challenge", token, nil, http.StatusOK, &c)
	return c.Challenge
}

func nostrReauthBody(t *testing.T, event string) []byte {
	return mustJSON(t, map[string]string{"method": "nostr", "signed_event": event, "action": auth.ActionAddPasskey})
}

func addPasskey(t *testing.T, srv *httptest.Server, token, proof string) *authenticator {
	t.Helper()
	a := newAuthenticator(t)
	var creation publicKeyOptions
	callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/begin", token, proof, nil, http.StatusOK, &creation)
	callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/finish", token, proof,
		a.attestation(t, creation.PublicKey.Challenge), http.StatusCreated, nil)
	return a
}

func wantCode(t *testing.T, reply, code string) {
	t.Helper()
	if !strings.Contains(reply, code) {
		t.Errorf("reply %s, want code %s", reply, code)
	}
}

func TestReauth_SessionAloneChangesNothing(t *testing.T) {
	srv := newE2EServer(t)
	token := emailAccount(t, srv)
	addPasskey(t, srv, token, proveEmail(t, srv, token, auth.ActionAddPasskey))

	for _, proof := range []string{"", "made-up", strings.Repeat("0", 64)} {
		for _, r := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/user/webauthn/register/begin"},
			{http.MethodPost, "/api/v1/recovery/regenerate"},
			{http.MethodDelete, "/api/v1/user/webauthn/credentials/AAAA"},
		} {
			wantCode(t, callProof(t, srv, r.method, r.path, token, proof, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
		}
	}
	if n := credentialCount(t, srv, token); n != 1 {
		t.Errorf("%d passkeys, want 1", n)
	}
}

func TestReauth_FinishIsCheckedToo(t *testing.T) {
	srv := newE2EServer(t)
	token := emailAccount(t, srv)
	proof := proveEmail(t, srv, token, auth.ActionAddPasskey)
	var creation publicKeyOptions
	callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/begin", token, proof, nil, http.StatusOK, &creation)
	body := newAuthenticator(t).attestation(t, creation.PublicKey.Challenge)

	wantCode(t, call(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/finish", token, body, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	// The refusal did not use up the real user's registration.
	callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/finish", token, proof, body, http.StatusCreated, nil)
	// And the proof is spent.
	wantCode(t, callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/begin", token, proof, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
}

func TestReauth_ProofIsForOneAccountAndExpires(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	alice, bob := emailAccount(t, srv), emailAccount(t, srv)
	proof := proveEmail(t, srv, alice, auth.ActionRegenerateRecovery)
	callProof(t, srv, http.MethodPost, "/api/v1/recovery/regenerate", bob, proof, nil, http.StatusForbidden, nil)

	if _, err := db.Exec(`UPDATE auth_challenges SET expires_at = NOW() - INTERVAL '1 second'`); err != nil {
		t.Fatal(err)
	}
	callProof(t, srv, http.MethodPost, "/api/v1/recovery/regenerate", alice, proof, nil, http.StatusForbidden, nil)
}

func TestReauth_ProofWorksOnceUnderConcurrency(t *testing.T) {
	srv := newE2EServer(t)
	token := emailAccount(t, srv)
	proof := proveEmail(t, srv, token, auth.ActionRegenerateRecovery)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/recovery/regenerate", nil)
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Reauth-Proof", proof)
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Errorf("one proof was accepted %d times, want 1", ok)
	}
}

func TestReauth_EmailAccount(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	token := emailAccount(t, srv)
	wantCode(t, call(t, srv, http.MethodPost, reauthPath, token,
		mustJSON(t, map[string]string{"method": "email", "auth_key": strings.Repeat("cd", 32), "action": auth.ActionRegenerateRecovery}), http.StatusForbidden, nil), "REAUTH_FAILED")
	proof := proveEmail(t, srv, token, auth.ActionRegenerateRecovery)
	callProof(t, srv, http.MethodPost, "/api/v1/recovery/regenerate", token, proof, nil, http.StatusOK, nil)

	// An account from before auth keys never sends its password here. Signing in
	// once upgrades it, so it is not locked out.
	email := fmt.Sprintf("legacy-%s@example.test", uuid.NewString())
	insertLegacyAccount(t, db, email, "old-password")
	_, r := zkLogin(t, srv.URL, map[string]any{"method": "email", "email": email, "password": "old-password"})
	legacy, _ := r["token"].(string)
	wantCode(t, call(t, srv, http.MethodPost, reauthPath, legacy, mustJSON(t, map[string]string{
		"method": "email", "auth_key": zkAuthKey, "password": "old-password", "action": auth.ActionAddPasskey}), http.StatusConflict, nil), "AUTH_UPGRADE_REQUIRED")
	_, r = zkLogin(t, srv.URL, map[string]any{"method": "email", "email": email, "password": "old-password", "auth_key": zkAuthKey})
	upgraded, _ := r["token"].(string)
	addPasskey(t, srv, upgraded, proveEmail(t, srv, upgraded, auth.ActionAddPasskey))
}

func TestReauth_NostrOnlyAccount(t *testing.T) {
	srv := newE2EServer(t)
	key, other := newNostrKey(t), newNostrKey(t)
	token := key.login(t, srv)

	var m struct {
		Methods []string `json:"methods"`
	}
	call(t, srv, http.MethodGet, reauthPath+"/methods", token, nil, http.StatusOK, &m)
	if len(m.Methods) != 1 || m.Methods[0] != "nostr" {
		t.Fatalf("methods %v, want [nostr]", m.Methods)
	}

	refused := map[string]string{
		"another key":                     other.sign(t, reauthChallenge(t, srv, token), confirmTag),
		"a login challenge":               key.sign(t, loginChallenge(t, srv, key.pub()), confirmTag),
		"an event signed for a relay":     key.sign(t, reauthChallenge(t, srv, token), []string{"relay", "wss://relay.test"}),
		"another account's own challenge": key.sign(t, reauthChallenge(t, srv, other.login(t, srv)), confirmTag),
		"no event":                        "",
	}
	for name, event := range refused {
		t.Run(name, func(t *testing.T) {
			wantCode(t, call(t, srv, http.MethodPost, reauthPath, token, nostrReauthBody(t, event), http.StatusForbidden, nil), "REAUTH_FAILED")
		})
	}

	event := key.sign(t, reauthChallenge(t, srv, token), confirmTag)
	// A confirmation is not a login.
	call(t, srv, http.MethodPost, "/api/v1/auth/login", "", mustJSON(t, map[string]string{
		"method": "nostr", "nostr_pubkey": key.pub(), "signed_event": event}), http.StatusUnauthorized, nil)
	var p proofReply
	call(t, srv, http.MethodPost, reauthPath, token, nostrReauthBody(t, event), http.StatusOK, &p)
	addPasskey(t, srv, token, p.Proof)
	call(t, srv, http.MethodPost, reauthPath, token, nostrReauthBody(t, event), http.StatusForbidden, nil)
}

func TestReauth_Passkey(t *testing.T) {
	srv, email, authn, _ := passkeyUser(t)
	var in loginResult
	var login publicKeyOptions
	call(t, srv, http.MethodPost, "/api/v1/auth/webauthn/login/begin", "", mustJSON(t, map[string]string{"email": email}), http.StatusOK, &login)
	call(t, srv, http.MethodPost, "/api/v1/auth/webauthn/login/finish", "",
		authn.assertion(t, authn.key, login.PublicKey.Challenge, nil, map[string]string{"email": email}), http.StatusOK, &in)

	prove := func(a *authenticator, challenge string, status int, action ...string) proofReply {
		t.Helper()
		var p proofReply
		act := auth.ActionAddPasskey
		if len(action) > 0 {
			act = action[0]
		}
		call(t, srv, http.MethodPost, reauthPath, in.Token, mustJSON(t, map[string]interface{}{
			"method": "passkey", "action": act, "credential": json.RawMessage(a.assertion(t, a.key, challenge, nil, nil)),
		}), status, &p)
		return p
	}
	begin := func() string {
		t.Helper()
		var o publicKeyOptions
		call(t, srv, http.MethodPost, reauthPath+"/passkey/begin", in.Token, nil, http.StatusOK, &o)
		return o.PublicKey.Challenge
	}

	prove(newAuthenticator(t), begin(), http.StatusForbidden)
	begin()
	call(t, srv, http.MethodPost, "/api/v1/auth/webauthn/login/begin", "", mustJSON(t, map[string]string{"email": email}), http.StatusOK, &login)
	prove(authn, login.PublicKey.Challenge, http.StatusForbidden) // a login's challenge

	p := prove(authn, begin(), http.StatusOK)
	addPasskey(t, srv, in.Token, p.Proof)
	callProof(t, srv, http.MethodDelete, "/api/v1/user/webauthn/credentials/"+urlB64(authn.credID), in.Token,
		prove(authn, begin(), http.StatusOK, auth.ActionRemovePasskey).Proof, nil, http.StatusOK, nil)
	if n := credentialCount(t, srv, in.Token); n != 1 {
		t.Errorf("%d passkeys, want 1", n)
	}
}

func TestNostrRegistrationNeedsTheKey(t *testing.T) {
	srv := newE2EServer(t)
	key, other := newNostrKey(t), newNostrKey(t)
	register := func(event interface{}, status int) {
		t.Helper()
		call(t, srv, http.MethodPost, "/api/v1/auth/register", "", mustJSON(t, map[string]interface{}{
			"method": "nostr", "nostr_pubkey": key.pub(), "vault_data": []byte("x"), "signed_event": event,
		}), status, nil)
	}
	register(nil, http.StatusBadRequest)
	register(other.sign(t, loginChallenge(t, srv, key.pub())), http.StatusBadRequest)
	register(key.sign(t, loginChallenge(t, srv, key.pub())), http.StatusCreated)
}
