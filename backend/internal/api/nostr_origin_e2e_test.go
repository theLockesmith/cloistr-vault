package api_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/coldforge/vault/internal/auth"
)

// A signed event counts only if it names this site. Every request below carries
// a live challenge and a good signature; only the tags differ.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.
func TestNostrEventMustNameThisSite(t *testing.T) {
	srv := newE2EServer(t)
	key := newNostrKey(t)
	token := key.login(t, srv)
	newcomer := newNostrKey(t)

	uses := []struct {
		name    string
		key     nostrKey
		extra   [][]string
		fresh   func() string
		send    func(event string, status int) string
		refused int
		ok      int
	}{
		{"sign in", key, nil,
			func() string { return loginChallenge(t, srv, key.pub()) },
			func(event string, status int) string {
				return call(t, srv, http.MethodPost, "/api/v1/auth/login", "", mustJSON(t, map[string]string{
					"method": "nostr", "nostr_pubkey": key.pub(), "signed_event": event}), status, nil)
			}, http.StatusUnauthorized, http.StatusOK},
		{"register", newcomer, nil,
			func() string { return loginChallenge(t, srv, newcomer.pub()) },
			func(event string, status int) string {
				return call(t, srv, http.MethodPost, "/api/v1/auth/register", "", mustJSON(t, map[string]any{
					"method": "nostr", "nostr_pubkey": newcomer.pub(), "vault_data": []byte("x"), "signed_event": event}), status, nil)
			}, http.StatusBadRequest, http.StatusCreated},
		{"confirm", key, [][]string{confirmTag},
			func() string { return reauthChallenge(t, srv, token) },
			func(event string, status int) string {
				return call(t, srv, http.MethodPost, reauthPath, token, nostrReauthBody(t, event), status, nil)
			}, http.StatusForbidden, http.StatusOK},
	}

	relay := []string{"relay", "wss://relay.example.com/"}
	refused := []struct {
		name string
		tags [][]string
	}{
		{"relay login", [][]string{relay}},
		{"relay login that also names this site", [][]string{relay, originTag}},
		{"relay tag holding this site", [][]string{{"relay", e2eOrigin}}},
		{"another site", [][]string{{auth.OriginEventTag, "https://vault.example.com"}}},
		{"trailing slash", [][]string{{auth.OriginEventTag, e2eOrigin + "/"}}},
		{"longer host", [][]string{{auth.OriginEventTag, e2eOrigin + ".example.com"}}},
		{"empty", [][]string{{auth.OriginEventTag, ""}}},
		{"no value", [][]string{{auth.OriginEventTag}}},
		{"named twice", [][]string{originTag, originTag}},
		{"named with another", [][]string{originTag, {auth.OriginEventTag, "https://vault.example.com"}}},
	}

	for _, use := range uses {
		t.Run(use.name, func(t *testing.T) {
			event := func(tags [][]string) string {
				all := append([][]string{{"challenge", use.fresh()}}, use.extra...)
				return use.key.signTags(t, append(all, tags...)...)
			}
			for _, r := range refused {
				t.Run(r.name, func(t *testing.T) { use.send(event(r.tags), use.refused) })
			}
			t.Run("page from before this was required", func(t *testing.T) {
				wantCode(t, use.send(event(nil), http.StatusBadRequest), "CLIENT_OUTDATED")
			})
			t.Run("this site", func(t *testing.T) { use.send(event([][]string{originTag}), use.ok) })
		})
	}
}

// Request headers are the caller's to choose, so they must not decide the site.
func TestNostrOriginIgnoresRequestHeaders(t *testing.T) {
	srv := newE2EServer(t)
	key := newNostrKey(t)
	const other = "https://vault.example.com"
	event := key.signTags(t, []string{"challenge", loginChallenge(t, srv, key.pub())}, []string{auth.OriginEventTag, other})
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/login", bytes.NewReader(mustJSON(t, map[string]string{
		"method": "nostr", "nostr_pubkey": key.pub(), "signed_event": event})))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "vault.example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", other)
	req.Header.Set("X-Forwarded-Host", "vault.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", resp.StatusCode)
	}
}
