package api_test

import (
	"net/http"
	"testing"

	"github.com/coldforge/vault/internal/auth"
)

// A proof works only for the action it was confirmed for.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.
func TestReauth_ProofIsForOneAction(t *testing.T) {
	srv := newE2EServer(t)
	token := emailAccount(t, srv)
	addPasskeyProof := proveEmail(t, srv, token, auth.ActionAddPasskey)

	wantCode(t, callProof(t, srv, http.MethodPost, "/api/v1/recovery/regenerate", token, addPasskeyProof, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	wantCode(t, callProof(t, srv, http.MethodDelete, "/api/v1/user/webauthn/credentials/AAAA", token, addPasskeyProof, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	wantCode(t, callProof(t, srv, http.MethodDelete, accountPath, token, addPasskeyProof, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	call(t, srv, http.MethodGet, "/api/v1/vault", token, nil, http.StatusOK, nil)
	// The refusals left it usable for its own action.
	addPasskey(t, srv, token, addPasskeyProof)

	regenerate := proveEmail(t, srv, token, auth.ActionRegenerateRecovery)
	wantCode(t, callProof(t, srv, http.MethodPost, "/api/v1/user/webauthn/register/begin", token, regenerate, nil, http.StatusForbidden, nil), "REAUTH_REQUIRED")
	callProof(t, srv, http.MethodPost, "/api/v1/recovery/regenerate", token, regenerate, nil, http.StatusOK, nil)

	for _, action := range []string{"", "anything", "authentication"} {
		call(t, srv, http.MethodPost, reauthPath, token, mustJSON(t, map[string]string{
			"method": "email", "auth_key": zkAuthKey, "action": action}), http.StatusBadRequest, nil)
	}
}
