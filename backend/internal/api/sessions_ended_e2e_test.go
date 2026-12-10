package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/database"
)

// A vault session over real HTTP and Postgres, against a signer that says the
// account's sessions ended an hour ago.
func TestSessionEndedBySigner(t *testing.T) {
	const pubkey = "ab00000000000000000000000000000000000000000000000000000000000002"
	ended := time.Now().Add(-time.Hour)
	signer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"pubkey":%q,"ended_before":%d}`, r.URL.Query().Get("pubkey"), ended.Unix())
	}))
	defer signer.Close()

	var svc *auth.AuthService
	on := func(a *auth.AuthService) {
		svc = a
		a.UseSessionsEnded(auth.NewSessionsEnded(signer.URL, "secret"))
	}
	off := func(a *auth.AuthService) { svc = a }

	for _, tc := range []struct {
		name      string
		configure func(*auth.AuthService)
		email     bool
		signedIn  any // sessions.created_at
		want      int
	}{
		{"signed in before the end", on, false, ended.Add(-time.Minute), http.StatusUnauthorized},
		{"signed in after the end", on, false, ended.Add(time.Minute), http.StatusOK},
		{"no sign-in time", on, false, nil, http.StatusUnauthorized},
		{"email account", on, true, ended.Add(-time.Minute), http.StatusOK},
		{"check turned off", off, false, ended.Add(-time.Minute), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, db := newE2EServerWithDB(t, tc.configure)
			user, err := svc.FindOrProvisionByNostrPubkey(pubkey)
			if err != nil {
				t.Fatal(err)
			}
			if tc.email {
				mustExec(t, db, `UPDATE auth_methods SET type = 'email', nostr_pubkey = NULL, salt = '\x00', password_hash = '\x00' WHERE user_id = $1`, user.ID)
			}
			token := uuid.NewString()
			mustExec(t, db, `INSERT INTO sessions (user_id, token, expires_at, created_at) VALUES ($1, $2, $3, $4)`,
				user.ID, token, time.Now().Add(time.Hour), tc.signedIn)

			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/vault", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("GET /vault = %d, want %d", resp.StatusCode, tc.want)
			}

			var left int
			if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE token = $1`, token).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if gone := left == 0; gone != (tc.want == http.StatusUnauthorized) {
				t.Fatalf("session row deleted = %v with status %d", gone, tc.want)
			}
		})
	}
}

func mustExec(t *testing.T, db *database.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
