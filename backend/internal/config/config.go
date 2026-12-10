package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Server    ServerConfig
	Database  DatabaseConfig
	Security  SecurityConfig
	Auth      AuthConfig
	WebAuthn  WebAuthnConfig
	Client    ClientConfig
	RateLimit RateLimitConfig
}

// RateLimitConfig is requests per minute per client address. 0 turns a bucket
// off. Env: RATE_LIMIT_API_PER_MINUTE, RATE_LIMIT_AUTH_PER_MINUTE.
//
// The web client has no background polling: it calls the API on load, on
// unlock and on user actions, a few dozen requests at most in a burst. 600 a
// minute leaves room for many people behind one NAT address. The auth bucket
// covers login, registration, recovery and the login challenges; one login is
// two requests (challenge, then verify), so 30 allows 15 logins a minute.
type RateLimitConfig struct {
	APIPerMinute  int
	AuthPerMinute int
}

// ClientConfig is the service addresses the web UI reads at page load from
// /config.js. Each defaults to production, so an image run with no
// environment behaves exactly as production; staging sets CLOISTR_* to its
// own hosts. Same contract as the nginx-served Cloistr apps
// (cloistr-collab-common docs/runtime-config-adoption.md).
type ClientConfig struct {
	RelayURL     string
	SignerURL    string
	BlossomURL   string
	DiscoveryURL string
	AppURL       string
	Environment  string
}

// LoadClientConfig reads ClientConfig from CLOISTR_* environment variables.
// There are no defaults: production sets them in its deployment config, and
// LoadConfig refuses to start outside development when any is missing.
func LoadClientConfig() ClientConfig {
	return ClientConfig{
		RelayURL:     os.Getenv("CLOISTR_RELAY_URL"),
		SignerURL:    os.Getenv("CLOISTR_SIGNER_URL"),
		BlossomURL:   os.Getenv("CLOISTR_BLOSSOM_URL"),
		DiscoveryURL: os.Getenv("CLOISTR_DISCOVERY_URL"),
		AppURL:       os.Getenv("CLOISTR_APP_URL"),
		Environment:  os.Getenv("CLOISTR_ENVIRONMENT"),
	}
}

// AuthConfig holds unified-auth settings.
type AuthConfig struct {
	// SignerURL is the base URL of the Cloistr signer service used for unified-auth
	// (slice 3). When set, AuthMiddleware will fall back to validating a signer
	// session cookie / Bearer JWT and provisioning a vault user on first login.
	// Empty string disables the feature. Env: VAULT_SIGNER_URL.
	SignerURL string

	// CookieName is the signer's session cookie: the only one read from the
	// browser and the name it is forwarded to the signer under. Staging uses
	// its own name because browsers also send production's .cloistr.xyz cookie
	// to *.staging.cloistr.xyz. Env: CLOISTR_AUTH_COOKIE_NAME.
	CookieName string

	// InternalURL and InternalSecret reach the signer's internal API, which
	// says when a user's sessions were ended (account deleted, or signed out
	// everywhere). Both empty turns the check off; one alone refuses to start.
	// Env: SIGNER_INTERNAL_URL, SIGNER_INTERNAL_API_SECRET.
	InternalURL    string
	InternalSecret string
}

const defaultAuthCookieName = "auth_token"

func (a AuthConfig) checkInternalAPI() error {
	switch {
	case a.InternalURL == "" && a.InternalSecret == "":
		return nil
	case a.InternalURL == "":
		return fmt.Errorf("config: SIGNER_INTERNAL_API_SECRET is set but SIGNER_INTERNAL_URL is missing; set both or neither")
	case a.InternalSecret == "":
		return fmt.Errorf("config: SIGNER_INTERNAL_URL is set but SIGNER_INTERNAL_API_SECRET is missing; set both or neither")
	}
	// A lookup that always fails allows every session, so catch a bad URL here.
	if u, err := url.Parse(a.InternalURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("config: SIGNER_INTERNAL_URL is not an http(s) URL")
	}
	return nil
}

type ServerConfig struct {
	Port string
	Host string
	Env  string
}

type DatabaseConfig struct {
	Host     string
	Port     string
	User     string
	Password string
	DBName   string
	SSLMode  string
}

type SecurityConfig struct {
	JWTSecret       string
	ScryptN         int
	ScryptR         int
	ScryptP         int
	SessionDuration int // hours
}

// WebAuthnConfig holds the relying-party identity for passkeys.
//
// RPID must be the site's registrable domain and Origin must match the exact
// scheme+host+port the browser is on, or the authenticator refuses the
// ceremony. For local development that means RPID "localhost" and an Origin of
// the dev server, e.g. http://localhost:3000 — not the API's own port, since
// the browser is talking to the frontend.
//
// Credentials are scoped to RPID: passkeys registered against localhost will
// not work against vault.cloistr.xyz, and vice versa.
type WebAuthnConfig struct {
	RPID        string
	Origin      string
	DisplayName string
}

// Secrets have NO compiled-in fallback.
//
// Until 2026-09-02 this file shipped three of them: DB_PASSWORD defaulted to
// "vault_password", JWT_SECRET to "your-secret-key-change-in-production" and
// KMS_TOKEN to "coldforge-dev-token" (the KMS itself was removed 2026-10-09:
// nothing ever used its keys). A compiled-in default for a secret is
// worse than a missing one, because a misconfigured deployment starts happily
// and signs real sessions with a value that is published in a public AGPL
// repository. Anyone could mint a valid vault JWT from the source tree.
//
// So the secrets are now read with no fallback and the process refuses to start
// without them. See LoadConfig for the two rules, and devFallback for the only
// place a value is ever invented (local development, never in a pod, and never
// a fixed string).

// LoadConfig reads configuration from the environment.
//
// It returns an error rather than a half-configured process. Two rules:
//
//  1. Outside development, DB_PASSWORD and JWT_SECRET must be set.
//  2. ENVIRONMENT=development is refused inside Kubernetes. Dev mode invents
//     local credentials; a pod must never take that path, whatever its
//     ConfigMap says.
//
// Verified against the live deployment before this landed: ENVIRONMENT is
// "production" and the secrets are present in the pod with non-fallback
// values. Neither rule fires on it.
func LoadConfig() (*Config, error) {
	env := getEnv("ENVIRONMENT", "development")
	inKubernetes := os.Getenv("KUBERNETES_SERVICE_HOST") != ""
	development := strings.EqualFold(env, "development")

	if development && inKubernetes {
		return nil, fmt.Errorf(
			"config: ENVIRONMENT=%q is refused inside Kubernetes: development mode "+
				"invents local credentials and must never run in a cluster; set "+
				"ENVIRONMENT=production (or staging) on this deployment", env)
	}

	cfg := &Config{
		Server: ServerConfig{
			Port: getEnv("PORT", "7700"),
			Host: getEnv("HOST", "localhost"),
			Env:  env,
		},
		Database: DatabaseConfig{
			Host:     getEnv("DB_HOST", "localhost"),
			Port:     getEnv("DB_PORT", "5432"),
			User:     getEnv("DB_USER", "vault_user"),
			Password: os.Getenv("DB_PASSWORD"),
			DBName:   getEnv("DB_NAME", "vault_db"),
			SSLMode:  getEnv("DB_SSLMODE", "disable"),
		},
		Security: SecurityConfig{
			JWTSecret:       os.Getenv("JWT_SECRET"),
			ScryptN:         getEnvInt("SCRYPT_N", 32768),
			ScryptR:         getEnvInt("SCRYPT_R", 8),
			ScryptP:         getEnvInt("SCRYPT_P", 1),
			SessionDuration: getEnvInt("SESSION_DURATION_HOURS", 24),
		},
		Auth: AuthConfig{
			SignerURL:      os.Getenv("VAULT_SIGNER_URL"),
			CookieName:     getEnv("CLOISTR_AUTH_COOKIE_NAME", defaultAuthCookieName),
			InternalURL:    os.Getenv("SIGNER_INTERNAL_URL"),
			InternalSecret: os.Getenv("SIGNER_INTERNAL_API_SECRET"),
		},
		WebAuthn: WebAuthnConfig{
			RPID:        os.Getenv("WEBAUTHN_RP_ID"),
			Origin:      os.Getenv("WEBAUTHN_ORIGIN"),
			DisplayName: getEnv("WEBAUTHN_DISPLAY_NAME", "Cloistr Vault"),
		},
		Client: LoadClientConfig(),
		RateLimit: RateLimitConfig{
			APIPerMinute:  getEnvInt("RATE_LIMIT_API_PER_MINUTE", 600),
			AuthPerMinute: getEnvInt("RATE_LIMIT_AUTH_PER_MINUTE", 30),
		},
	}

	// net/http silently drops a cookie with an invalid name, which would look
	// like every signer session being signed out.
	if err := (&http.Cookie{Name: cfg.Auth.CookieName}).Valid(); err != nil {
		return nil, fmt.Errorf("config: CLOISTR_AUTH_COOKIE_NAME=%q is not a valid cookie name", cfg.Auth.CookieName)
	}

	if err := cfg.Auth.checkInternalAPI(); err != nil {
		return nil, err
	}

	if development {
		return cfg, devFallback(cfg)
	}

	var missing []string
	if cfg.Database.Password == "" {
		missing = append(missing, "DB_PASSWORD")
	}
	if cfg.Security.JWTSecret == "" {
		missing = append(missing, "JWT_SECRET")
	}
	// Service addresses. These used to default to production hosts, so a
	// staging pod missing one quietly talked to production. Now unset refuses.
	for _, s := range cfg.serviceSettings() {
		if *s.value == "" {
			missing = append(missing, s.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf(
			"config: refusing to start with ENVIRONMENT=%q: missing required setting(s): %s",
			env, strings.Join(missing, ", "))
	}

	return cfg, nil
}

// devFallback fills local-development values for anything unset.
//
// DB_PASSWORD gets the old local-only string back, because it only ever
// addresses a developer's own postgres. JWT_SECRET does
// NOT: a fixed signing key is the one value that stays dangerous even in
// development, since a dev token minted from a published constant is a real
// token. It is generated per process instead, so no shared key exists to leak.
type serviceSetting struct {
	name     string
	value    *string
	devValue string
}

// serviceSettings lists the settings with no default outside development.
// devValue is what used to be compiled in, kept for local runs only.
func (cfg *Config) serviceSettings() []serviceSetting {
	return []serviceSetting{
		{"WEBAUTHN_RP_ID", &cfg.WebAuthn.RPID, "vault.cloistr.xyz"},
		{"WEBAUTHN_ORIGIN", &cfg.WebAuthn.Origin, "https://vault.cloistr.xyz"},
		{"VAULT_SIGNER_URL", &cfg.Auth.SignerURL, "http://cloistr-signer.cloistr.svc.cluster.local:7777"},
		{"CLOISTR_RELAY_URL", &cfg.Client.RelayURL, "wss://relay.cloistr.xyz"},
		{"CLOISTR_SIGNER_URL", &cfg.Client.SignerURL, "https://signer.cloistr.xyz"},
		{"CLOISTR_BLOSSOM_URL", &cfg.Client.BlossomURL, "https://files.cloistr.xyz"},
		{"CLOISTR_DISCOVERY_URL", &cfg.Client.DiscoveryURL, "https://discover.cloistr.xyz"},
		{"CLOISTR_APP_URL", &cfg.Client.AppURL, "https://vault.cloistr.xyz"},
		{"CLOISTR_ENVIRONMENT", &cfg.Client.Environment, "production"},
	}
}

func devFallback(cfg *Config) error {
	for _, s := range cfg.serviceSettings() {
		if *s.value == "" {
			*s.value = s.devValue
		}
	}
	if cfg.Database.Password == "" {
		cfg.Database.Password = "vault_password"
	}
	if cfg.Security.JWTSecret == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return fmt.Errorf("config: generating a development JWT secret: %w", err)
		}
		cfg.Security.JWTSecret = hex.EncodeToString(buf)
		fmt.Fprintln(os.Stderr,
			"config: JWT_SECRET unset; generated a random one for this process. "+
				"Sessions will not survive a restart. Set JWT_SECRET to keep them.")
	}
	return nil
}

func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return fallback
}
