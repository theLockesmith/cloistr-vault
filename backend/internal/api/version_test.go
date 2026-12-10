package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/config"
	"github.com/coldforge/vault/internal/security"
	"github.com/coldforge/vault/internal/vault"
)

// /version.json names the commit the running build was made from, so a
// deploy can be proven rather than assumed. It goes through the production
// router with the web UI enabled: without its own route the SPA catch-all
// would answer with index.html.
func TestVersionJSON(t *testing.T) {
	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<!doctype html><div id=root></div>"), 0o644); err != nil {
		t.Fatal(err)
	}
	router := SetupRouter(
		auth.NewAuthService(nil, nil),
		vault.NewService(nil),
		vault.NewFolderService(nil),
		vault.NewEntryService(nil),
		vault.NewSecretService(nil),
		vault.NewPasswordService(nil),
		vault.NewTagService(nil),
		vault.NewSearchService(nil, nil, nil, nil),
		security.NewSecurityService(nil),
		vault.NewAttachmentService(nil),
		vault.NewSharingService(nil),
		webDir, config.AuthConfig{}, config.ClientConfig{}, nil,
	)

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(method, "/version.json", nil))

			if w.Code != http.StatusOK {
				t.Fatalf("status %d, want 200: %s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type %q, want application/json", got)
			}
			if got := w.Header().Get("Cache-Control"); !contains(got, "no-store") {
				t.Fatalf("Cache-Control %q, want no-store", got)
			}
			if method == http.MethodHead {
				return
			}
			var v map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
				t.Fatalf("body is not JSON: %v: %s", err, w.Body.String())
			}
			for _, k := range []string{"commit", "ref", "pipeline", "builtAt"} {
				if v[k] == "" {
					t.Errorf("field %q missing: %s", k, w.Body.String())
				}
			}
			if len(v) != 4 {
				t.Errorf("want exactly the four fields, got %v", v)
			}
		})
	}
}
