package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Passkey sign-in by email is open to anybody. Its answers must not tell apart
// an address with a passkey, one with an account but no passkey, and one
// without an account.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.
func TestPasskeyLogin_DoesNotSayWhatAnAddressHas(t *testing.T) {
	srv, withPasskey, authn, userHandle := passkeyUser(t)
	noPasskey := fmt.Sprintf("known-%s@example.test", uuid.NewString())
	call(t, srv, http.MethodPost, "/api/v1/auth/register", "", mustJSON(t, map[string]interface{}{
		"method":     "email",
		"email":      noPasskey,
		"auth_key":   zkAuthKey,
		"vault_data": []byte(`{"v":2}`),
	}), http.StatusCreated, nil)
	addresses := map[string]string{
		"with a passkey":     withPasskey,
		"without a passkey":  noPasskey,
		"without an account": fmt.Sprintf("other-%s@example.test", uuid.NewString()),
	}

	shapes := map[string]string{}
	finishes := map[string]string{}
	again := map[string]string{}
	none := map[string]string{}
	for what, email := range addresses {
		routing := map[string]string{"email": email}
		none[what] = answer(t, srv, "/api/v1/auth/webauthn/login/finish",
			authn.assertion(t, authn.key, "AAAA", userHandle, routing))

		shape1, id1, _ := beginShape(t, srv, email)
		shape2, id2, challenge := beginShape(t, srv, email)
		if id1 != id2 {
			t.Errorf("address %s: the credential changes between two requests", what)
		}
		if shape1 != shape2 {
			t.Errorf("address %s: the answer changes between two requests", what)
		}
		shapes[what] = shape1

		// Name the very credential that was offered, signed with a wrong key.
		id, err := b64.DecodeString(id1)
		if err != nil {
			t.Fatal(err)
		}
		forger := newAuthenticator(t)
		forger.credID = id
		body := forger.assertion(t, forger.key, challenge, nil, routing)
		finishes[what] = answer(t, srv, "/api/v1/auth/webauthn/login/finish", body)
		again[what] = answer(t, srv, "/api/v1/auth/webauthn/login/finish", body)
	}
	for name, answers := range map[string]map[string]string{
		"finish without begin": none, "begin": shapes, "finish": finishes, "second finish": again,
	} {
		for what, got := range answers {
			if want := answers["with a passkey"]; got != want {
				t.Errorf("%s: address %s answers\n %s\nan address with a passkey\n %s", name, what, got, want)
			}
		}
	}
	if !strings.HasPrefix(shapes["with a passkey"], "200 ") || !strings.HasPrefix(finishes["with a passkey"], "400 ") {
		t.Errorf("unexpected answers: begin %s, finish %s", shapes["with a passkey"], finishes["with a passkey"])
	}
}

// beginShape starts a sign-in and returns its answer with the challenge blanked
// and the credentials (one or two) reduced to one without its ID, then the
// first ID and the challenge.
func beginShape(t *testing.T, srv *httptest.Server, email string) (shape, credID, challenge string) {
	t.Helper()
	got := answer(t, srv, "/api/v1/auth/webauthn/login/begin", mustJSON(t, map[string]string{"email": email}))
	var opts struct {
		PublicKey struct {
			Challenge        string `json:"challenge"`
			AllowCredentials []struct {
				ID string `json:"id"`
			} `json:"allowCredentials"`
		} `json:"publicKey"`
	}
	_, body, _ := strings.Cut(got, " ")
	if err := json.Unmarshal([]byte(body), &opts); err != nil || len(opts.PublicKey.AllowCredentials) == 0 {
		t.Fatalf("begin: no challenge with a credential: %s", got)
	}
	credID, challenge = opts.PublicKey.AllowCredentials[0].ID, opts.PublicKey.Challenge
	shape = strings.Replace(got, challenge, "CHALLENGE", 1)
	for _, c := range opts.PublicKey.AllowCredentials {
		shape = strings.Replace(shape, c.ID, "ID", 1)
	}
	const one = `{"type":"public-key","id":"ID"}`
	if !strings.Contains(shape, one) {
		t.Fatalf("begin: credentials carry more than type and id: %s", got)
	}
	return strings.ReplaceAll(shape, one+","+one, one), credID, challenge
}

// answer posts body and returns status and body as one string.
func answer(t *testing.T, srv *httptest.Server, path string, body []byte) string {
	t.Helper()
	resp, err := srv.Client().Post(srv.URL+path, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d %s", resp.StatusCode, b)
}
