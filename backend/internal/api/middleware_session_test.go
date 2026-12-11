package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/config"
	"github.com/gin-gonic/gin"
)

// The web app signs the user out on 401 AUTH_INVALID, so the session check may
// only answer that when the session is really gone, not when the database is.
func TestAuthMiddlewareOnlyEndsSessionsThatAreGone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	signer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("auth_token"); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"pubkey":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
	}))
	defer signer.Close()
	dbDown := errors.New("connection reset")

	tests := []struct {
		name       string
		sessionErr error // nil = no vault token sent
		cookie     string
		wantStatus int
		wantCode   string
	}{
		{"unknown session", sql.ErrNoRows, "", http.StatusUnauthorized, "AUTH_INVALID"},
		{"database down during session lookup", dbDown, "", http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"},
		{"database down during signer account lookup", nil, "session-check-test", http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()

			req := httptest.NewRequest(http.MethodGet, "/vault", nil)
			if tt.sessionErr != nil {
				req.Header.Set("Authorization", "Bearer some-token")
				mock.ExpectQuery("FROM users u").WillReturnError(tt.sessionErr)
			}
			if tt.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "auth_token", Value: tt.cookie})
				mock.ExpectQuery("FROM users u").WillReturnError(dbDown)
			}

			router := gin.New()
			router.Use(AuthMiddleware(auth.NewAuthService(db, nil), config.AuthConfig{SignerURL: signer.URL, CookieName: "auth_token"}))
			router.GET("/vault", func(c *gin.Context) { c.Status(http.StatusOK) })
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tt.wantStatus || body.Code != tt.wantCode {
				t.Errorf("got %d %q, want %d %q", rec.Code, body.Code, tt.wantStatus, tt.wantCode)
			}
		})
	}
}
