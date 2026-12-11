package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coldforge/vault/internal/database"
)

// A signed-in user can delete their own account, and only their own, after
// confirming it's them; nothing stored for it is left behind.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.

const accountPath = "/api/v1/account"

func userIDOf(t *testing.T, db *database.DB, token string) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT user_id FROM sessions WHERE token = $1`, token).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// rowsFor counts, in every table with a column pointing at users, the rows
// that point at userID.
func rowsFor(t *testing.T, db *database.DB, userID string) map[string]int {
	t.Helper()
	rows, err := db.Query(`
		SELECT c.table_name, c.column_name FROM information_schema.columns c
		JOIN information_schema.tables tb ON tb.table_name = c.table_name AND tb.table_schema = c.table_schema
		WHERE c.table_schema = current_schema() AND tb.table_type = 'BASE TABLE' AND c.data_type = 'uuid'
		  AND (c.column_name IN ('user_id', 'owner_id', 'shared_by', 'shared_with', 'invited_by')
		       OR (c.table_name = 'users' AND c.column_name = 'id'))`)
	if err != nil {
		t.Fatal(err)
	}
	var cols [][2]string
	for rows.Next() {
		var tbl, col string
		if err := rows.Scan(&tbl, &col); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, [2]string{tbl, col})
	}
	_ = rows.Close()
	if len(cols) < 10 {
		t.Fatalf("found only %d user columns: %v", len(cols), cols)
	}
	out := map[string]int{}
	for _, tc := range cols {
		var n int
		q := fmt.Sprintf(`SELECT count(*) FROM %q WHERE %q = $1`, tc[0], tc[1])
		if err := db.QueryRow(q, userID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out[tc[0]+"."+tc[1]] = n
		}
	}
	return out
}

// fill stores something in as many per-user places as the API reaches.
func fill(t *testing.T, srv *httptest.Server, db *database.DB, token string) {
	t.Helper()
	addPasskey(t, srv, token, proveEmail(t, srv, token, "add_passkey"))
	call(t, srv, http.MethodPost, "/api/v1/folders", token, mustJSON(t, map[string]string{"name": "f"}), http.StatusCreated, nil)
	call(t, srv, http.MethodPost, "/api/v1/tags", token, mustJSON(t, map[string]string{"name": "t"}), http.StatusCreated, nil)
	call(t, srv, http.MethodPost, reauthPath+"/passkey/begin", token, nil, http.StatusOK, nil)
	if _, err := db.Exec(`INSERT INTO audit_logs (user_id, action) VALUES ($1, 'test')`, userIDOf(t, db, token)); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteAccount_OwnerDeletesEverything(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	token := emailAccount(t, srv)
	id := userIDOf(t, db, token)
	fill(t, srv, db, token)
	other := emailAccount(t, srv)
	otherID := userIDOf(t, db, other)
	fill(t, srv, db, other)
	otherBefore := rowsFor(t, db, otherID)

	before := rowsFor(t, db, id)
	for _, want := range []string{"users.id", "vaults.user_id", "auth_methods.user_id", "sessions.user_id",
		"recovery_codes.user_id", "webauthn_credentials.user_id", "vault_folders.user_id", "vault_tags.user_id",
		"audit_logs.user_id"} {
		if before[want] == 0 {
			t.Errorf("test setup stored nothing in %s", want)
		}
	}

	callProof(t, srv, http.MethodDelete, accountPath, token, proveEmail(t, srv, token, "delete_account"), nil, http.StatusNoContent, nil)

	if left := rowsFor(t, db, id); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	call(t, srv, http.MethodGet, "/api/v1/vault", token, nil, http.StatusUnauthorized, nil)
	if after := rowsFor(t, db, otherID); fmt.Sprint(after) != fmt.Sprint(otherBefore) {
		t.Errorf("another account changed: %v, was %v", after, otherBefore)
	}
	call(t, srv, http.MethodGet, "/api/v1/vault", other, nil, http.StatusOK, nil)
}

func TestDeleteAccount_RefusedWithoutFreshConfirmation(t *testing.T) {
	srv, db := newE2EServerWithDB(t)
	a := emailAccount(t, srv)
	b := emailAccount(t, srv)
	aID := userIDOf(t, db, a)

	call(t, srv, http.MethodDelete, accountPath, "", nil, http.StatusUnauthorized, nil)
	wantCode(t, call(t, srv, http.MethodDelete, accountPath, a, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	callProof(t, srv, http.MethodDelete, accountPath, a, "made-up", nil, http.StatusForbidden, nil)

	// B cannot use A's proof, and nothing in the request can name A.
	aProof := proveEmail(t, srv, a, "delete_account")
	callProof(t, srv, http.MethodDelete, accountPath, b, aProof, nil, http.StatusForbidden, nil)
	callProof(t, srv, http.MethodDelete, accountPath+"?user_id="+aID, b, proveEmail(t, srv, b, "delete_account"), mustJSON(t, map[string]string{"user_id": aID}), http.StatusNoContent, nil)
	call(t, srv, http.MethodGet, "/api/v1/vault", a, nil, http.StatusOK, nil)
	if rowsFor(t, db, aID)["users.id"] != 1 {
		t.Fatal("A's account is gone")
	}

	// A proof is spent by the deletion; a second one with it is refused.
	c := emailAccount(t, srv)
	proof := proveEmail(t, srv, c, "delete_account")
	callProof(t, srv, http.MethodDelete, accountPath, a, proof, nil, http.StatusForbidden, nil)
	callProof(t, srv, http.MethodDelete, accountPath, c, proof, nil, http.StatusNoContent, nil)
	callProof(t, srv, http.MethodDelete, accountPath, c, proof, nil, http.StatusUnauthorized, nil)
	callProof(t, srv, http.MethodDelete, accountPath, a, aProof, nil, http.StatusNoContent, nil)
}
