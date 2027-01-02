package api

import (
	"git.aegis-hq.xyz/coldforge/cloistr-common/buildinfo"
	"github.com/coldforge/vault/internal/config"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/coldforge/vault/internal/auth"
	"github.com/coldforge/vault/internal/observability"
	"github.com/coldforge/vault/internal/security"
	"github.com/coldforge/vault/internal/vault"
	"github.com/gin-gonic/gin"
)

// notFoundJSON is the JSON 404 used for unmatched API/metrics/.well-known paths.
func notFoundJSON(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{
		"error":   "Not Found",
		"message": "The requested endpoint does not exist",
	})
}

// spaHandler serves the React build from webDir, falling back to index.html for
// client-side routes. API/metrics/.well-known paths keep returning JSON 404s.
// http.Dir guards against path traversal when serving real files.
func spaHandler(webDir string) gin.HandlerFunc {
	fileServer := http.FileServer(http.Dir(webDir))
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if strings.HasPrefix(p, "/api") || strings.HasPrefix(p, "/metrics") || strings.HasPrefix(p, "/.well-known") {
			notFoundJSON(c)
			return
		}
		full := filepath.Join(webDir, filepath.FromSlash(path.Clean("/"+p)))
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			// Vite content-hashes everything under /assets, so a changed file
			// gets a new name; cache those for a year. index.html is not
			// hashed and must stay revalidated.
			if strings.HasPrefix(p, "/assets/") {
				c.Header("Cache-Control", "public, max-age=31536000, immutable")
			}
			fileServer.ServeHTTP(c.Writer, c.Request)
			return
		}
		// The page names the hashed files of one release: an old copy would go on
		// running the old app after a deploy.
		c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
		c.File(filepath.Join(webDir, "index.html"))
	}
}

// newEngine is gin.New with the client address taken from X-Real-IP.
//
// Gin's default trusts every proxy, so ClientIP() returned the leftmost
// X-Forwarded-For entry, which is whatever the client sent: the public edge
// nginx only appends to XFF. It does SET X-Real-IP to the real peer,
// overwriting any client value, so that header is the client address. With no
// trusted proxies, a request without X-Real-IP (in-cluster) falls back to the
// TCP peer and XFF is never consulted.
func newEngine() *gin.Engine {
	router := gin.New()
	router.TrustedPlatform = "X-Real-IP"
	if err := router.SetTrustedProxies(nil); err != nil {
		panic(err) // nil is always valid
	}
	return router
}

func SetupRouter(authService *auth.AuthService, vaultService VaultService, folderService *vault.FolderService, entryService *vault.EntryService, secretService *vault.SecretService, passwordService *vault.PasswordService, tagService *vault.TagService, searchService *vault.SearchService, securityService *security.SecurityService, attachmentService *vault.AttachmentService, sharingService *vault.SharingService, webDir string, signer config.AuthConfig, client config.ClientConfig, rateLimit gin.HandlerFunc) *gin.Engine {
	// Set Gin mode
	gin.SetMode(gin.ReleaseMode) // Change to gin.DebugMode for development

	router := newEngine()

	// Global middleware - use observability for logging and metrics
	router.Use(observability.LoggingMiddleware())
	router.Use(observability.MetricsMiddleware())
	router.Use(ErrorHandlingMiddleware())
	router.Use(CORSMiddleware())
	router.Use(SecurityHeadersMiddleware(client.SignerURL, client.RelayURL))
	// After CORS, so preflights (answered there) are not counted.
	if rateLimit != nil {
		router.Use(rateLimit)
	}
	router.Use(RequestTimeoutMiddleware(30 * time.Second))

	// Initialize handlers
	handlers := NewHandlers(authService, vaultService)
	folderHandlers := NewFolderHandlers(folderService)
	entryHandlers := NewEntryHandlers(entryService)
	secretHandlers := NewSecretHandlers(secretService, passwordService)
	tagHandlers := NewTagHandlers(tagService)
	searchHandlers := NewSearchHandlers(searchService)
	securityHandlers := NewSecurityHandlers(securityService)
	attachmentHandlers := NewAttachmentHandlers(attachmentService)
	sharingHandlers := NewSharingHandlers(sharingService)

	// Metrics endpoint (no auth required, for Prometheus scraping)
	router.GET("/metrics", observability.MetricsHandler())

	// Public routes
	public := router.Group("/api/v1")
	{
		// Health check
		public.GET("/health", handlers.HealthCheck)

		// API info
		public.GET("/info", handlers.GetAPIInfo)
		
		// Authentication routes
		auth := public.Group("/auth")
		{
			auth.POST("/register", ContentTypeMiddleware(), handlers.Register)
			auth.POST("/login", ContentTypeMiddleware(), handlers.Login)
			auth.POST("/nostr/challenge", ContentTypeMiddleware(), handlers.NostrChallenge)
			auth.POST("/lightning/challenge", ContentTypeMiddleware(), handlers.LightningChallenge)
			auth.POST("/recover", ContentTypeMiddleware(), handlers.RecoverAccount)
		}

		// WebAuthn public endpoints (for login)
		webauthn := public.Group("/auth/webauthn")
		{
			webauthn.POST("/login/begin", ContentTypeMiddleware(), handlers.WebAuthnBeginLogin)
			webauthn.POST("/login/begin/discoverable", handlers.WebAuthnBeginDiscoverableLogin)
			webauthn.POST("/login/finish", ContentTypeMiddleware(), handlers.WebAuthnFinishLogin)
		}
	}

	// .well-known endpoints at root level
	router.GET("/.well-known/nostr.json", handlers.GetNostrJSON)

	// Passkey/WebAuthn domain association files
	// iOS: Apple App Site Association (AASA)
	router.GET("/.well-known/apple-app-site-association", handlers.AppleAppSiteAssociation)
	// Android: Digital Asset Links
	router.GET("/.well-known/assetlinks.json", handlers.AssetLinks)
	
	// Protected routes (require authentication)
	protected := router.Group("/api/v1")
	protected.Use(AuthMiddleware(authService, signer))
	// Every route that changes how the account is signed in to or recovered
	// takes one of these: a session alone must not be enough.
	checkProof := func(action string) gin.HandlerFunc { return requireReauth(authService.CheckReauthProof, action) }
	spendProof := func(action string) gin.HandlerFunc { return requireReauth(authService.SpendReauthProof, action) }
	{
		// Authentication routes that require being logged in
		auth := protected.Group("/auth")
		{
			auth.POST("/logout", handlers.Logout)
			registerReauthRoutes(auth, handlers)
		}
		
		// User routes
		user := protected.Group("/user")
		{
			user.GET("/profile", handlers.GetProfile)
		}

		// NIP-05 routes (authenticated)
		nip05 := protected.Group("/nip05")
		{
			nip05.GET("/lookup", handlers.LookupNIP05)
			nip05.POST("/verify", ContentTypeMiddleware(), handlers.VerifyNIP05)
		}
		
		// Vault routes (legacy blob-based)
		vault := protected.Group("/vault")
		{
			vault.GET("", handlers.GetVault)
			vault.PUT("", ContentTypeMiddleware(), handlers.UpdateVault)
		}

		// Folder routes (enhanced vault)
		folders := protected.Group("/folders")
		{
			folders.GET("", folderHandlers.ListFolders)
			folders.POST("", ContentTypeMiddleware(), folderHandlers.CreateFolder)
			folders.GET("/:id", folderHandlers.GetFolder)
			folders.PUT("/:id", ContentTypeMiddleware(), folderHandlers.UpdateFolder)
			folders.DELETE("/:id", folderHandlers.DeleteFolder)
			folders.POST("/reorder", ContentTypeMiddleware(), folderHandlers.ReorderFolders)
		}

		// Entry routes (enhanced vault)
		entries := protected.Group("/entries")
		{
			entries.GET("", entryHandlers.ListEntries)
			entries.POST("", ContentTypeMiddleware(), entryHandlers.CreateEntry)
			entries.GET("/:id", entryHandlers.GetEntry)
			entries.PUT("/:id", ContentTypeMiddleware(), entryHandlers.UpdateEntry)
			entries.DELETE("/:id", entryHandlers.DeleteEntry)
			entries.POST("/:id/usage", entryHandlers.RecordUsage)
			// Secret management within entries
			entries.GET("/:id/secrets", secretHandlers.ListSecrets)
			entries.POST("/:id/secrets", ContentTypeMiddleware(), secretHandlers.AddSecret)
			entries.PUT("/:id/secrets/:secretId", ContentTypeMiddleware(), secretHandlers.UpdateSecret)
			entries.DELETE("/:id/secrets/:secretId", secretHandlers.DeleteSecret)
			entries.POST("/:id/secrets/reorder", ContentTypeMiddleware(), secretHandlers.ReorderSecrets)
			// Attachment management within entries
			entries.GET("/:id/attachments", attachmentHandlers.ListAttachments)
			entries.POST("/:id/attachments", ContentTypeMiddleware(), attachmentHandlers.AddAttachment)
			entries.GET("/:id/attachments/:attachmentId", attachmentHandlers.GetAttachment)
			entries.GET("/:id/attachments/:attachmentId/meta", attachmentHandlers.GetAttachmentMetadata)
			entries.PUT("/:id/attachments/:attachmentId", ContentTypeMiddleware(), attachmentHandlers.UpdateAttachment)
			entries.DELETE("/:id/attachments/:attachmentId", attachmentHandlers.DeleteAttachment)
		}

		// Attachment storage usage
		attachments := protected.Group("/attachments")
		{
			attachments.GET("/usage", attachmentHandlers.GetStorageUsage)
		}

		// Password generator
		password := protected.Group("/password")
		{
			password.POST("/generate", ContentTypeMiddleware(), secretHandlers.GeneratePassword)
			password.GET("/history", secretHandlers.GetPasswordHistory)
		}

		// Tag routes
		tags := protected.Group("/tags")
		{
			tags.GET("", tagHandlers.ListTags)
			tags.POST("", ContentTypeMiddleware(), tagHandlers.CreateTag)
			tags.GET("/:id", tagHandlers.GetTag)
			tags.PUT("/:id", ContentTypeMiddleware(), tagHandlers.UpdateTag)
			tags.DELETE("/:id", tagHandlers.DeleteTag)
			tags.GET("/:id/entries", tagHandlers.GetTagEntries)
			tags.POST("/init", tagHandlers.InitializeSystemTags)
		}

		// Search routes
		search := protected.Group("/search")
		{
			search.GET("", searchHandlers.Search)
			search.GET("/recent", searchHandlers.GetRecentEntries)
			search.GET("/frequent", searchHandlers.GetFrequentEntries)
		}

		// Security routes
		sec := protected.Group("/security")
		{
			sec.GET("/score", securityHandlers.GetSecurityScore)
			sec.POST("/analyze-password", ContentTypeMiddleware(), securityHandlers.AnalyzePassword)
			sec.POST("/check-breach", ContentTypeMiddleware(), securityHandlers.CheckBreach)
			sec.GET("/weak-passwords", securityHandlers.GetWeakPasswords)
			sec.GET("/breached-passwords", securityHandlers.GetBreachedPasswords)
			sec.GET("/reused-passwords", securityHandlers.GetReusedPasswords)
			sec.GET("/expiring-secrets", securityHandlers.GetExpiringSecrets)
		}

		// Team routes
		teams := protected.Group("/teams")
		{
			teams.GET("", sharingHandlers.ListTeams)
			teams.POST("", ContentTypeMiddleware(), sharingHandlers.CreateTeam)
			teams.GET("/:id", sharingHandlers.GetTeam)
			teams.GET("/:id/members", sharingHandlers.GetTeamMembers)
			teams.POST("/:id/invite", ContentTypeMiddleware(), sharingHandlers.InviteToTeam)
			teams.GET("/:id/pending", sharingHandlers.ListPendingMembers)
			teams.POST("/:id/pending/:memberId/approve", sharingHandlers.ApprovePendingMember)
			teams.POST("/:id/pending/:memberId/reject", sharingHandlers.RejectPendingMember)
		}

		// Team invitation routes
		invitations := protected.Group("/invitations")
		{
			invitations.POST("/:id/accept", sharingHandlers.AcceptTeamInvitation)
		}

		// Sharing routes
		sharing := protected.Group("/sharing")
		{
			sharing.POST("/folder", ContentTypeMiddleware(), sharingHandlers.ShareFolder)
			sharing.GET("/folders", sharingHandlers.GetSharedFolders)
			sharing.GET("/folders/:id/key", sharingHandlers.GetFolderKey)
			sharing.DELETE("/:id", sharingHandlers.RevokeShare)
		}

		// Recovery routes (authenticated)
		recovery := protected.Group("/recovery")
		{
			recovery.GET("/status", handlers.GetRecoveryStatus)
			recovery.POST("/regenerate", spendProof(actionRegenerateRecovery), handlers.RegenerateRecoveryCodes)
		}

		protected.GET("/account/deletion-impact", handlers.AccountDeletionImpact)
		protected.DELETE("/account", checkProof(actionDeleteAccount), handlers.DeleteAccount)

		// WebAuthn routes (authenticated - for credential management)
		webauthn := protected.Group("/user/webauthn")
		{
			webauthn.POST("/register/begin", checkProof(actionAddPasskey), handlers.WebAuthnBeginRegistration)
			webauthn.POST("/register/finish", ContentTypeMiddleware(), spendProof(actionAddPasskey), handlers.WebAuthnFinishRegistration)
			webauthn.GET("/credentials", handlers.ListWebAuthnCredentials)
			webauthn.DELETE("/credentials/:id", spendProof(actionRemovePasskey), handlers.DeleteWebAuthnCredential)
			webauthn.PUT("/credentials/:id", ContentTypeMiddleware(), handlers.UpdateWebAuthnCredential)
		}
	}
	
	// Runtime service config for the web UI, written per environment at
	// container start. Exact path, registered before the SPA catch-all.
	router.GET("/config.js", RuntimeConfigHandler(client))
	router.HEAD("/config.js", RuntimeConfigHandler(client))

	// Build identity (commit, ref, pipeline, builtAt), so a deploy can be
	// proven rather than assumed. Public, uncached, before the SPA catch-all.
	router.GET("/version.json", gin.WrapH(buildinfo.Handler()))
	router.HEAD("/version.json", gin.WrapH(buildinfo.Handler()))

	// Catch-all: serve the web UI (SPA) when a build dir is configured,
	// otherwise return a JSON 404 (API-only mode).
	if webDir != "" {
		router.NoRoute(spaHandler(webDir))
	} else {
		router.NoRoute(notFoundJSON)
	}

	return router
}

// SetupTestRouter creates a router for testing with minimal middleware.
// an empty AuthConfig disables unified-auth in tests.
func SetupTestRouter(authService *auth.AuthService, vaultService VaultService, folderService *vault.FolderService, entryService *vault.EntryService, secretService *vault.SecretService, passwordService *vault.PasswordService, tagService *vault.TagService, searchService *vault.SearchService, securityService *security.SecurityService, attachmentService *vault.AttachmentService, sharingService *vault.SharingService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	
	router := newEngine()
	router.Use(ErrorHandlingMiddleware())
	router.Use(CORSMiddleware())
	
	handlers := NewHandlers(authService, vaultService)
	folderHandlers := NewFolderHandlers(folderService)
	entryHandlers := NewEntryHandlers(entryService)
	secretHandlers := NewSecretHandlers(secretService, passwordService)
	tagHandlers := NewTagHandlers(tagService)
	searchHandlers := NewSearchHandlers(searchService)
	securityHandlers := NewSecurityHandlers(securityService)
	attachmentHandlers := NewAttachmentHandlers(attachmentService)
	sharingHandlers := NewSharingHandlers(sharingService)

	// Public routes
	public := router.Group("/api/v1")
	{
		public.GET("/health", handlers.HealthCheck)
		public.GET("/info", handlers.GetAPIInfo)

		auth := public.Group("/auth")
		{
			auth.POST("/register", handlers.Register)
			auth.POST("/login", handlers.Login)
			auth.POST("/nostr/challenge", handlers.NostrChallenge)
			auth.POST("/lightning/challenge", handlers.LightningChallenge)
			auth.POST("/recover", handlers.RecoverAccount)
		}

		webauthn := public.Group("/auth/webauthn")
		{
			webauthn.POST("/login/begin", handlers.WebAuthnBeginLogin)
			webauthn.POST("/login/begin/discoverable", handlers.WebAuthnBeginDiscoverableLogin)
			webauthn.POST("/login/finish", handlers.WebAuthnFinishLogin)
		}
	}

	router.GET("/.well-known/nostr.json", handlers.GetNostrJSON)
	router.GET("/.well-known/apple-app-site-association", handlers.AppleAppSiteAssociation)
	router.GET("/.well-known/assetlinks.json", handlers.AssetLinks)

	// Protected routes
	protected := router.Group("/api/v1")
	protected.Use(AuthMiddleware(authService, config.AuthConfig{} /* signer disabled in tests */))
	checkProof := func(action string) gin.HandlerFunc { return requireReauth(authService.CheckReauthProof, action) }
	spendProof := func(action string) gin.HandlerFunc { return requireReauth(authService.SpendReauthProof, action) }
	{
		auth := protected.Group("/auth")
		{
			auth.POST("/logout", handlers.Logout)
			registerReauthRoutes(auth, handlers)
		}

		user := protected.Group("/user")
		{
			user.GET("/profile", handlers.GetProfile)
		}

		nip05 := protected.Group("/nip05")
		{
			nip05.GET("/lookup", handlers.LookupNIP05)
			nip05.POST("/verify", handlers.VerifyNIP05)
		}

		vault := protected.Group("/vault")
		{
			vault.GET("", handlers.GetVault)
			vault.PUT("", handlers.UpdateVault)
		}

		folders := protected.Group("/folders")
		{
			folders.GET("", folderHandlers.ListFolders)
			folders.POST("", folderHandlers.CreateFolder)
			folders.GET("/:id", folderHandlers.GetFolder)
			folders.PUT("/:id", folderHandlers.UpdateFolder)
			folders.DELETE("/:id", folderHandlers.DeleteFolder)
			folders.POST("/reorder", folderHandlers.ReorderFolders)
		}

		entries := protected.Group("/entries")
		{
			entries.GET("", entryHandlers.ListEntries)
			entries.POST("", entryHandlers.CreateEntry)
			entries.GET("/:id", entryHandlers.GetEntry)
			entries.PUT("/:id", entryHandlers.UpdateEntry)
			entries.DELETE("/:id", entryHandlers.DeleteEntry)
			entries.POST("/:id/usage", entryHandlers.RecordUsage)
			entries.GET("/:id/secrets", secretHandlers.ListSecrets)
			entries.POST("/:id/secrets", secretHandlers.AddSecret)
			entries.PUT("/:id/secrets/:secretId", secretHandlers.UpdateSecret)
			entries.DELETE("/:id/secrets/:secretId", secretHandlers.DeleteSecret)
			entries.POST("/:id/secrets/reorder", secretHandlers.ReorderSecrets)
			entries.GET("/:id/attachments", attachmentHandlers.ListAttachments)
			entries.POST("/:id/attachments", attachmentHandlers.AddAttachment)
			entries.GET("/:id/attachments/:attachmentId", attachmentHandlers.GetAttachment)
			entries.GET("/:id/attachments/:attachmentId/meta", attachmentHandlers.GetAttachmentMetadata)
			entries.PUT("/:id/attachments/:attachmentId", attachmentHandlers.UpdateAttachment)
			entries.DELETE("/:id/attachments/:attachmentId", attachmentHandlers.DeleteAttachment)
		}

		attachments := protected.Group("/attachments")
		{
			attachments.GET("/usage", attachmentHandlers.GetStorageUsage)
		}

		password := protected.Group("/password")
		{
			password.POST("/generate", secretHandlers.GeneratePassword)
			password.GET("/history", secretHandlers.GetPasswordHistory)
		}

		tags := protected.Group("/tags")
		{
			tags.GET("", tagHandlers.ListTags)
			tags.POST("", tagHandlers.CreateTag)
			tags.GET("/:id", tagHandlers.GetTag)
			tags.PUT("/:id", tagHandlers.UpdateTag)
			tags.DELETE("/:id", tagHandlers.DeleteTag)
			tags.GET("/:id/entries", tagHandlers.GetTagEntries)
			tags.POST("/init", tagHandlers.InitializeSystemTags)
		}

		search := protected.Group("/search")
		{
			search.GET("", searchHandlers.Search)
			search.GET("/recent", searchHandlers.GetRecentEntries)
			search.GET("/frequent", searchHandlers.GetFrequentEntries)
		}

		sec := protected.Group("/security")
		{
			sec.GET("/score", securityHandlers.GetSecurityScore)
			sec.POST("/analyze-password", securityHandlers.AnalyzePassword)
			sec.POST("/check-breach", securityHandlers.CheckBreach)
			sec.GET("/weak-passwords", securityHandlers.GetWeakPasswords)
			sec.GET("/breached-passwords", securityHandlers.GetBreachedPasswords)
			sec.GET("/reused-passwords", securityHandlers.GetReusedPasswords)
			sec.GET("/expiring-secrets", securityHandlers.GetExpiringSecrets)
		}

		teams := protected.Group("/teams")
		{
			teams.GET("", sharingHandlers.ListTeams)
			teams.POST("", sharingHandlers.CreateTeam)
			teams.GET("/:id", sharingHandlers.GetTeam)
			teams.GET("/:id/members", sharingHandlers.GetTeamMembers)
			teams.POST("/:id/invite", sharingHandlers.InviteToTeam)
			teams.GET("/:id/pending", sharingHandlers.ListPendingMembers)
			teams.POST("/:id/pending/:memberId/approve", sharingHandlers.ApprovePendingMember)
			teams.POST("/:id/pending/:memberId/reject", sharingHandlers.RejectPendingMember)
		}

		invitations := protected.Group("/invitations")
		{
			invitations.POST("/:id/accept", sharingHandlers.AcceptTeamInvitation)
		}

		sharing := protected.Group("/sharing")
		{
			sharing.POST("/folder", sharingHandlers.ShareFolder)
			sharing.GET("/folders", sharingHandlers.GetSharedFolders)
			sharing.GET("/folders/:id/key", sharingHandlers.GetFolderKey)
			sharing.DELETE("/:id", sharingHandlers.RevokeShare)
		}

		recovery := protected.Group("/recovery")
		{
			recovery.GET("/status", handlers.GetRecoveryStatus)
			recovery.POST("/regenerate", spendProof(actionRegenerateRecovery), handlers.RegenerateRecoveryCodes)
		}

		protected.GET("/account/deletion-impact", handlers.AccountDeletionImpact)
		protected.DELETE("/account", checkProof(actionDeleteAccount), handlers.DeleteAccount)

		webauthn := protected.Group("/user/webauthn")
		{
			webauthn.POST("/register/begin", checkProof(actionAddPasskey), handlers.WebAuthnBeginRegistration)
			webauthn.POST("/register/finish", spendProof(actionAddPasskey), handlers.WebAuthnFinishRegistration)
			webauthn.GET("/credentials", handlers.ListWebAuthnCredentials)
			webauthn.DELETE("/credentials/:id", spendProof(actionRemovePasskey), handlers.DeleteWebAuthnCredential)
			webauthn.PUT("/credentials/:id", handlers.UpdateWebAuthnCredential)
		}
	}

	return router
}
// registerReauthRoutes sits under /auth/ so guesses share sign-in's rate limit.
func registerReauthRoutes(auth *gin.RouterGroup, h *Handlers) {
	auth.GET("/reauth/methods", h.ReauthMethods)
	auth.POST("/reauth/nostr/challenge", h.ReauthNostrChallenge)
	auth.POST("/reauth/passkey/begin", h.ReauthPasskeyBegin)
	auth.POST("/reauth", ContentTypeMiddleware(), h.Reauth)
}
