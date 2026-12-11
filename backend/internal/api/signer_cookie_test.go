package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coldforge/vault/internal/config"
)

// cookiesForwarded sends one request carrying cookies through the full router,
// configured from the environment, and returns the Cookie header of each call
// the signer received. The signer answers 401, so no vault user is looked up.
func cookiesForwarded(t *testing.T, cookieName string, cookies ...*http.Cookie) []string {
	t.Helper()
	var got []string
	signer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Cookie"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer signer.Close()

	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("VAULT_SIGNER_URL", signer.URL)
	t.Setenv("CLOISTR_AUTH_COOKIE_NAME", cookieName)
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	r := SetupRouter(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "", cfg.Auth, config.ClientConfig{}, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/vault", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	return got
}

func TestSignerCookieName(t *testing.T) {
	prod := &http.Cookie{Name: "auth_token", Value: "prod-session"}
	staging := &http.Cookie{Name: "cloistr_staging_auth_token", Value: "staging-session"}

	for _, tc := range []struct {
		name    string
		setting string
		cookies []*http.Cookie
		want    string // "" = the signer must not be called
	}{
		{"unset reads and forwards auth_token", "", []*http.Cookie{staging, prod}, "auth_token=prod-session"},
		{"unset ignores other names", "", []*http.Cookie{staging}, ""},
		{"set reads and forwards only that name", staging.Name, []*http.Cookie{prod, staging}, "cloistr_staging_auth_token=staging-session"},
		{"set does not fall back to auth_token", staging.Name, []*http.Cookie{prod}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cookiesForwarded(t, tc.setting, tc.cookies...)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("signer was called with %q, want no call", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("signer received %q, want exactly [%q]", got, tc.want)
			}
		})
	}
}
