package api

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/config"
	"github.com/gin-gonic/gin"
)

// Once the signer has ended a session, the same cookie must get 401 from Vault
// on the very next request, not after some delay.
func TestSignerSessionEndsHereWhenSignerEndsIt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var signedOut atomic.Bool
	signer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("auth_token"); err != nil || c.Value != "the-session" || signedOut.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"pubkey":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`))
	}))
	defer signer.Close()

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	userRow := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "email", "created_at", "updated_at"}).
			AddRow("7d1f8f2e-55c4-4f7a-9d5e-0c1a2b3c4d5e", "x@signer.cloistr.xyz", time.Now(), time.Now())
	}
	// Enough lookups for every request to reach the database if let through.
	for i := 0; i < 3; i++ {
		mock.ExpectQuery("FROM users u").WillReturnRows(userRow())
	}

	router := gin.New()
	router.Use(AuthMiddleware(auth.NewAuthService(db, nil), config.AuthConfig{SignerURL: signer.URL, CookieName: "auth_token"}))
	router.GET("/vault", func(c *gin.Context) { c.Status(http.StatusOK) })
	get := func() int {
		req := httptest.NewRequest(http.MethodGet, "/vault", nil)
		req.AddCookie(&http.Cookie{Name: "auth_token", Value: "the-session"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	if got := get(); got != http.StatusOK {
		t.Fatalf("signed in: %d, want 200", got)
	}
	signedOut.Store(true)
	if got := get(); got != http.StatusUnauthorized {
		t.Errorf("same cookie after sign-out: %d, want 401", got)
	}
}
