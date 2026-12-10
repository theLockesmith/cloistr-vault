package config

import (
	"strings"
	"testing"
)

// production is the shape the live deployment actually has, verified in the
// running pod on 2026-09-02: ENVIRONMENT=production, secrets present. Every test that wants a healthy production config
// starts from this and removes one thing.
func production(t *testing.T) {
	t.Helper()
	t.Setenv("ENVIRONMENT", "production")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("DB_PASSWORD", "a-real-database-password")
	t.Setenv("JWT_SECRET", "a-real-signing-key")
	for k, v := range productionSettings {
		t.Setenv(k, v)
	}
}

// productionSettings are the service addresses production now sets explicitly
// (cloistr-config base/vault). They used to be compiled-in defaults, which is
// how a staging pod with one missing variable silently talked to production.
var productionSettings = map[string]string{
	"WEBAUTHN_RP_ID":        "vault.cloistr.xyz",
	"WEBAUTHN_ORIGIN":       "https://vault.cloistr.xyz",
	"VAULT_SIGNER_URL":      "http://cloistr-signer.cloistr.svc.cluster.local:7777",
	"CLOISTR_RELAY_URL":     "wss://relay.cloistr.xyz",
	"CLOISTR_SIGNER_URL":    "https://signer.cloistr.xyz",
	"CLOISTR_BLOSSOM_URL":   "https://files.cloistr.xyz",
	"CLOISTR_DISCOVERY_URL": "https://discover.cloistr.xyz",
	"CLOISTR_APP_URL":       "https://vault.cloistr.xyz",
	"CLOISTR_ENVIRONMENT":   "production",
}

// Every service setting must refuse to start when unset outside development,
// naming the variable, instead of falling back to a production host.
func TestNoProductionDefaultsForServiceSettings(t *testing.T) {
	for name := range productionSettings {
		t.Run(name, func(t *testing.T) {
			production(t)
			t.Setenv(name, "")
			cfg, err := LoadConfig()
			if err == nil {
				t.Fatalf("LoadConfig succeeded with %s unset (got %+v); it must refuse to start", name, cfg)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error does not name %s: %v", name, err)
			}
		})
	}
}

func TestAllMissingServiceSettingsReportedAtOnce(t *testing.T) {
	production(t)
	for name := range productionSettings {
		t.Setenv(name, "")
	}
	_, err := LoadConfig()
	if err == nil {
		t.Fatal("LoadConfig succeeded with no service settings")
	}
	for name := range productionSettings {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error omits %s: %v", name, err)
		}
	}
}

func TestProductionReadsServiceSettingsFromEnvironment(t *testing.T) {
	production(t)
	t.Setenv("WEBAUTHN_RP_ID", "vault.staging.cloistr.xyz")
	t.Setenv("CLOISTR_SIGNER_URL", "https://signer.staging.cloistr.xyz")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebAuthn.RPID != "vault.staging.cloistr.xyz" || cfg.Client.SignerURL != "https://signer.staging.cloistr.xyz" {
		t.Fatalf("settings not read from environment: rp=%q signer=%q", cfg.WebAuthn.RPID, cfg.Client.SignerURL)
	}
}

// A developer's local run keeps working with nothing set.
func TestDevelopmentFillsServiceSettings(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for name := range productionSettings {
		t.Setenv(name, "")
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("development with no settings: %v", err)
	}
	if cfg.WebAuthn.RPID == "" || cfg.WebAuthn.Origin == "" || cfg.Auth.SignerURL == "" ||
		cfg.Client.SignerURL == "" || cfg.Client.RelayURL == "" || cfg.Client.Environment == "" {
		t.Fatalf("development left a setting empty: %+v %+v", cfg.WebAuthn, cfg.Client)
	}
}

// This is the regression guard for the whole change: the three strings that
// used to be compiled in must not be reachable any more. If someone
// reintroduces a fallback, one of these fires.
func TestNoCompiledInSecretFallbacks(t *testing.T) {
	cases := []struct {
		unset string
		want  string
	}{
		{"DB_PASSWORD", "DB_PASSWORD"},
		{"JWT_SECRET", "JWT_SECRET"},
	}
	for _, tc := range cases {
		t.Run(tc.unset, func(t *testing.T) {
			production(t)
			t.Setenv(tc.unset, "")

			cfg, err := LoadConfig()
			if err == nil {
				t.Fatalf("LoadConfig succeeded with %s unset; it must refuse to start", tc.unset)
			}
			if cfg != nil {
				t.Errorf("LoadConfig returned a config alongside its error: %+v", cfg)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error does not name the missing variable %q: %v", tc.want, err)
			}
		})
	}
}

func TestProductionWithAllSecretsLoads(t *testing.T) {
	production(t)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig on a correctly configured production env: %v", err)
	}
	if cfg.Security.JWTSecret != "a-real-signing-key" {
		t.Errorf("JWTSecret = %q, want the value from the environment", cfg.Security.JWTSecret)
	}
	if cfg.Database.Password != "a-real-database-password" {
		t.Error("DB_PASSWORD was not read from the environment")
	}
}

// All missing secrets should be reported together, not one per restart.
func TestAllMissingSecretsReportedAtOnce(t *testing.T) {
	production(t)
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("JWT_SECRET", "")

	_, err := LoadConfig()
	if err == nil {
		t.Fatal("LoadConfig succeeded with no secrets set")
	}
	for _, name := range []string{"DB_PASSWORD", "JWT_SECRET"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error omits %s, so an operator fixes one variable per restart: %v", name, err)
		}
	}
}

// The KMS was removed (nothing used its keys). Production still sets
// KMS_PROVIDER=vault until cloistr-config drops it; with the token gone the
// server must start either way, so the config change can land after this one.
func TestKMSSettingsAreIgnored(t *testing.T) {
	production(t)
	t.Setenv("KMS_PROVIDER", "vault")
	t.Setenv("KMS_TOKEN", "")

	if _, err := LoadConfig(); err != nil {
		t.Fatalf("leftover KMS settings must not affect startup: %v", err)
	}
}

// Rule 2: dev mode invents credentials, so it must never run in a pod. This is
// the rule that would have caught the class of mistake the old defaults hid.
func TestDevelopmentIsRefusedInsideKubernetes(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")

	_, err := LoadConfig()
	if err == nil {
		t.Fatal("ENVIRONMENT=development was accepted inside Kubernetes")
	}
	if !strings.Contains(err.Error(), "Kubernetes") {
		t.Errorf("error should say why it refused: %v", err)
	}
}

// Rule 2 must not fire outside a cluster, or local development stops working.
func TestDevelopmentOutsideKubernetesLoads(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("JWT_SECRET", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("development outside a cluster should load: %v", err)
	}
	if cfg.Security.JWTSecret == "" {
		t.Fatal("development left JWTSecret empty; nothing can sign")
	}
	if cfg.Security.JWTSecret == "your-secret-key-change-in-production" {
		t.Fatal("development reintroduced the old published signing key")
	}
	if len(cfg.Security.JWTSecret) != 64 {
		t.Errorf("development JWT secret is %d hex chars, want 64 (32 bytes)", len(cfg.Security.JWTSecret))
	}
}

// A generated dev key is only worth anything if it is not the same key twice.
func TestDevelopmentJWTSecretIsNotFixed(t *testing.T) {
	load := func() string {
		t.Helper()
		t.Setenv("ENVIRONMENT", "development")
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		t.Setenv("JWT_SECRET", "")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		return cfg.Security.JWTSecret
	}
	if a, b := load(), load(); a == b {
		t.Errorf("two loads produced the same development signing key %q", a)
	}
}

// An explicitly set JWT_SECRET must win in development too, or sessions cannot
// survive a restart while someone is working on them.
func TestDevelopmentHonoursExplicitJWTSecret(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("JWT_SECRET", "my-stable-dev-key")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Security.JWTSecret != "my-stable-dev-key" {
		t.Errorf("JWTSecret = %q, want the explicit value", cfg.Security.JWTSecret)
	}
}

func TestAuthCookieName(t *testing.T) {
	for value, want := range map[string]string{
		"":                           "auth_token",
		"cloistr_staging_auth_token": "cloistr_staging_auth_token",
	} {
		production(t)
		t.Setenv("CLOISTR_AUTH_COOKIE_NAME", value)
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("CLOISTR_AUTH_COOKIE_NAME=%q: %v", value, err)
		}
		if cfg.Auth.CookieName != want {
			t.Errorf("CLOISTR_AUTH_COOKIE_NAME=%q: CookieName = %q, want %q", value, cfg.Auth.CookieName, want)
		}
	}
}

func TestInvalidAuthCookieNameRefusesToStart(t *testing.T) {
	for _, env := range []string{"production", "development"} {
		for _, name := range []string{"auth token", " auth_token", "auth=token", "auth;token", "auth\ntoken", "aüth"} {
			production(t)
			t.Setenv("ENVIRONMENT", env)
			if env == "development" {
				t.Setenv("KUBERNETES_SERVICE_HOST", "")
			}
			t.Setenv("CLOISTR_AUTH_COOKIE_NAME", name)
			_, err := LoadConfig()
			if err == nil {
				t.Errorf("%s: LoadConfig accepted CLOISTR_AUTH_COOKIE_NAME=%q", env, name)
			} else if !strings.Contains(err.Error(), "CLOISTR_AUTH_COOKIE_NAME") {
				t.Errorf("%s: error does not name the setting: %v", env, err)
			}
		}
	}
}

func TestSignerInternalAPISettings(t *testing.T) {
	const u, s = "http://cloistr-signer-internal:7778", "signer-internal-secret"
	for _, tc := range []struct{ name, url, secret, wantErr string }{
		{"both unset", "", "", ""},
		{"both set", u, s, ""},
		{"only the URL", u, "", "SIGNER_INTERNAL_API_SECRET is missing"},
		{"only the secret", "", s, "SIGNER_INTERNAL_URL is missing"},
		{"not a URL", "cloistr-signer:7778", s, "SIGNER_INTERNAL_URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			production(t)
			t.Setenv("SIGNER_INTERNAL_URL", tc.url)
			t.Setenv("SIGNER_INTERNAL_API_SECRET", tc.secret)
			cfg, err := LoadConfig()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), s) {
					t.Fatal("the secret is in the error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Auth.InternalURL != tc.url || cfg.Auth.InternalSecret != tc.secret {
				t.Fatal("settings not read from the environment")
			}
		})
	}
}
