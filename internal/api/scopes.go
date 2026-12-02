package api

// Scope catalog (coarse, fixed). See ADR-0028 / the Stage-0 spec.
const (
	ScopeServersRead  = "servers:read"
	ScopeServersWrite = "servers:write"
	ScopeConsole      = "console"
	ScopeFilesRead    = "files:read"
	ScopeFilesWrite   = "files:write"
	ScopeBackups      = "backups"
	ScopeBillingRead  = "billing:read"
)

// AllScopes is the catalog the panel offers and CreateApiKey validates against.
var AllScopes = []string{
	ScopeServersRead, ScopeServersWrite, ScopeConsole,
	ScopeFilesRead, ScopeFilesWrite, ScopeBackups, ScopeBillingRead,
}

// scopeByMethod maps an RPC FullMethod → the scope a per-account key needs.
var scopeByMethod = map[string]string{
	"/controlplane.v1.ControlPlane/ListServers":      ScopeServersRead,
	"/controlplane.v1.ControlPlane/GetServer":        ScopeServersRead,
	"/controlplane.v1.ControlPlane/GetServerMetrics": ScopeServersRead,
	// GetServerTickHistory (honest-tick-metrics Task 7) is a read-only,
	// owner-scoped RPC exactly like GetServerMetrics above — same scope.
	"/controlplane.v1.ControlPlane/GetServerTickHistory": ScopeServersRead,
	// ListServerDiagnostics (lag-diagnostics Task 9) is a read-only,
	// owner-scoped RPC exactly like GetServerTickHistory above — same scope.
	"/controlplane.v1.ControlPlane/ListServerDiagnostics": ScopeServersRead,
	// RunServerDiagnostic (lag-diagnostics Task 9) takes real action on the
	// owning node (an RCON census plus a cgroup/JVM read) and persists a new
	// row against its own server-scoped rate limit — not merely a read, the
	// same reasoning RunScheduleNow below uses for its write classification.
	// A read-scoped key must not be able to trigger a rate-limited,
	// node-touching action a servers:read grant was never meant to cover.
	"/controlplane.v1.ControlPlane/RunServerDiagnostic": ScopeServersWrite,
	"/controlplane.v1.ControlPlane/GetServerBuild":      ScopeServersRead,
	"/controlplane.v1.ControlPlane/GetCapacity":         ScopeServersRead,
	// GetServerCapacity is GetCapacity for the node one owned server lives on —
	// same read-only capacity numbers, gated by the same ownership check as any
	// server-scoped read, so it carries the same scope.
	"/controlplane.v1.ControlPlane/GetServerCapacity":     ScopeServersRead,
	"/controlplane.v1.ControlPlane/ListRegions":           ScopeServersRead,
	"/controlplane.v1.ControlPlane/ListServerMods":        ScopeServersRead,
	"/controlplane.v1.ControlPlane/ListModVersions":       ScopeServersRead,
	"/controlplane.v1.ControlPlane/CreateServer":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/StartServer":           ScopeServersWrite,
	"/controlplane.v1.ControlPlane/StopServer":            ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RestartServer":         ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DeleteServer":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/UpdateServerVersion":   ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetServerProperties":   ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetServerMotd":         ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetServerAlertWebhook": ScopeServersWrite, // SSRF-safe: RPC validates Discord-only URL (load-bearing for key access)
	"/controlplane.v1.ControlPlane/SetPublicStatus":       ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetWakeOnJoin":         ScopeServersWrite,
	"/controlplane.v1.ControlPlane/ResetServerWorld":      ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RetryInstall":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/AddServerMod":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RemoveServerMod":       ScopeServersWrite,
	"/controlplane.v1.ControlPlane/AddServerPort":         ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RemoveServerPort":      ScopeServersWrite,
	// Custom domains (spec 2026-09-08-custom-domains-design.md): same
	// server-ownership write/read shape as the extra-port RPCs above.
	"/controlplane.v1.ControlPlane/AddServerDomain":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RemoveServerDomain":       ScopeServersWrite,
	"/controlplane.v1.ControlPlane/ListServerDomains":        ScopeServersRead,
	"/controlplane.v1.ControlPlane/SetBedrockCrossplay":      ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetExternalBackend":       ScopeServersWrite,
	"/controlplane.v1.ControlPlane/ResizeServerRam":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/GetResizeQuote":           ScopeServersRead,
	"/controlplane.v1.ControlPlane/ListMinecraftVersions":    ScopeServersRead,
	"/controlplane.v1.ControlPlane/RunCommand":               ScopeConsole,
	"/controlplane.v1.ControlPlane/ListFiles":                ScopeFilesRead,
	"/controlplane.v1.ControlPlane/ReadFile":                 ScopeFilesRead,
	"/controlplane.v1.ControlPlane/StatPath":                 ScopeFilesRead,
	"/controlplane.v1.ControlPlane/WriteFile":                ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/CreateFile":               ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/DeleteFile":               ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/CreateBackup":             ScopeBackups,
	"/controlplane.v1.ControlPlane/ListBackups":              ScopeBackups,
	"/controlplane.v1.ControlPlane/RestoreBackup":            ScopeBackups,
	"/controlplane.v1.ControlPlane/DeleteBackup":             ScopeBackups,
	"/controlplane.v1.ControlPlane/SetBackupKept":            ScopeBackups,
	"/controlplane.v1.ControlPlane/GetWallet":                ScopeBillingRead,
	"/controlplane.v1.ControlPlane/ListLedger":               ScopeBillingRead,
	"/controlplane.v1.ControlPlane/CreateCheckoutLink":       ScopeBillingRead,
	"/controlplane.v1.ControlPlane/ListTemplates":            ScopeServersRead,
	"/controlplane.v1.ControlPlane/CreateServerFromTemplate": ScopeServersWrite,
	// Player management (structured server administration; arbitrary commands stay under console)
	"/controlplane.v1.ControlPlane/GetServerPlayers":     ScopeServersRead,
	"/controlplane.v1.ControlPlane/SetWhitelistEntry":    ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetOpEntry":           ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetBanEntry":          ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetIpBanEntry":        ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetWhitelistEnforced": ScopeServersWrite,
	"/controlplane.v1.ControlPlane/KickPlayer":           ScopeServersWrite,
	// Scheduled tasks
	"/controlplane.v1.ControlPlane/ListServerSchedules": ScopeServersRead,
	"/controlplane.v1.ControlPlane/CreateSchedule":      ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DeleteSchedule":      ScopeServersWrite,
	"/controlplane.v1.ControlPlane/SetScheduleEnabled":  ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RunScheduleNow":      ScopeServersWrite,
	// Worlds
	"/controlplane.v1.ControlPlane/ListServerWorlds":  ScopeServersRead,
	"/controlplane.v1.ControlPlane/SetActiveWorld":    ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DeleteServerWorld": ScopeServersWrite,
	// GetServerDatabase returns the DB password — a write-capable credential; gate it
	// on servers:write to prevent a read-scoped key from obtaining it (same anti-escalation
	// precedent as SFTP → files:write above: yielding a secret != a read operation).
	"/controlplane.v1.ControlPlane/GetServerDatabase":            ScopeServersWrite,
	"/controlplane.v1.ControlPlane/CreateServerDatabase":         ScopeServersWrite,
	"/controlplane.v1.ControlPlane/RotateServerDatabasePassword": ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DropServerDatabase":           ScopeServersWrite,
	// SFTP grants file access → gate on files:write (avoid escalation via servers:write)
	"/controlplane.v1.ControlPlane/EnableSftp":         ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/RotateSftpPassword": ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/DisableSftp":        ScopeFilesWrite,
	// File tree ops
	"/controlplane.v1.ControlPlane/RenamePath":     ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/Mkdir":          ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/CopyPath":       ScopeFilesWrite,
	"/controlplane.v1.ControlPlane/ExtractArchive": ScopeFilesWrite,
	// Account limits + server logs + audit (read)
	"/controlplane.v1.ControlPlane/GetAccountLimits": ScopeServersRead,
	"/controlplane.v1.ControlPlane/GetServerLogs":    ScopeServersRead,
	"/controlplane.v1.ControlPlane/ListServerAudit":  ScopeServersRead,
	// Server networks (ADR-0050, phase 1b): both resolvers now enforce
	// public_join_disabled (registry.Cache + clustersvc.AgentStore answer
	// not-found on the private backend's own hostname), so the privacy
	// guarantee a public key could build is real — open to the public
	// ttk_ scope surface like any other server-ownership RPC.
	"/controlplane.v1.ControlPlane/CreateNetwork": ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DeleteNetwork": ScopeServersWrite,
	"/controlplane.v1.ControlPlane/ListNetworks":  ScopeServersRead,
	"/controlplane.v1.ControlPlane/AttachServer":  ScopeServersWrite,
	"/controlplane.v1.ControlPlane/DetachServer":  ScopeServersWrite,
	// AttachProxy (multi-region networks, task-6, 2026-08-15): same
	// server-ownership write shape as AttachServer above — a server the caller
	// owns joins a network the caller owns — so it carries the same scope and
	// public-surface classification.
	"/controlplane.v1.ControlPlane/AttachProxy": ScopeServersWrite,
	// ListAttachableProxies (final review #1, 2026-08-16): a read-only listing
	// scoped to the caller's own account and their own network — same
	// classification as ListNetworks above.
	"/controlplane.v1.ControlPlane/ListAttachableProxies": ScopeServersRead,
	// SetNetworkAuthMode (network-config-ownership Task 6): mutates a network
	// the caller owns — same write classification as CreateNetwork/
	// DeleteNetwork/AttachProxy above.
	"/controlplane.v1.ControlPlane/SetNetworkAuthMode": ScopeServersWrite,
	// MoveServerToNodeWithRoom (node-move rescue, ADR-0073): owner-triggered,
	// same server-ownership write shape as StartServer/RestartServer above —
	// unlike the admin-only MigrateServer (keyDenied below), the caller picks
	// no target and this acts only on a server the caller owns.
	"/controlplane.v1.ControlPlane/MoveServerToNodeWithRoom": ScopeServersWrite,
	// ListServerMoveRegions (ADR-0079) is a live read of where one owned
	// server could move — read-only, same class as GetServerCapacity above.
	"/controlplane.v1.ControlPlane/ListServerMoveRegions": ScopeServersRead,
	// ChangeServerRegion moves the server's data to another region. A write by
	// any reading of the word, and the heaviest one on this surface.
	"/controlplane.v1.ControlPlane/ChangeServerRegion": ScopeServersWrite,
}

// keyDenied lists RPCs explicitly unavailable to per-account keys: auth, admin,
// billing mutations, key management, membership, discord, catalog, notifications,
// and any gateway/internal method. Listed so the guard test proves intent (not an oversight).
var keyDenied = map[string]bool{
	// Auth
	"/controlplane.v1.ControlPlane/Signup":               true,
	"/controlplane.v1.ControlPlane/Login":                true,
	"/controlplane.v1.ControlPlane/VerifyEmail":          true,
	"/controlplane.v1.ControlPlane/ResendVerification":   true,
	"/controlplane.v1.ControlPlane/RequestPasswordReset": true,
	"/controlplane.v1.ControlPlane/ResetPassword":        true,
	"/controlplane.v1.ControlPlane/ChangePassword":       true,
	"/controlplane.v1.ControlPlane/RequestEmailChange":   true,
	"/controlplane.v1.ControlPlane/ConfirmEmailChange":   true,
	"/controlplane.v1.ControlPlane/GetAccountSecurity":   true,
	"/controlplane.v1.ControlPlane/UserSecurity":         true,
	// Billing mutations / plan
	"/controlplane.v1.ControlPlane/TopUp":         true,
	"/controlplane.v1.ControlPlane/RedeemPromo":   true,
	"/controlplane.v1.ControlPlane/SetServerPlan": true,
	// Referral (panel-only for now; not yet part of the public ttk_ scope surface)
	"/controlplane.v1.ControlPlane/GetReferralInfo": true,
	// Contribution rewards (panel-only; not yet part of the public ttk_ scope surface)
	"/controlplane.v1.ControlPlane/SubmitContribution": true,
	"/controlplane.v1.ControlPlane/ListContributions":  true,
	"/controlplane.v1.ControlPlane/GetEarnStatus":      true,
	// Auto top-up settings + spend forecast (panel-only; not part of the public ttk_ scope surface)
	"/controlplane.v1.ControlPlane/GetAutoTopUpSettings": true,
	"/controlplane.v1.ControlPlane/SetAutoTopUpSettings": true,
	"/controlplane.v1.ControlPlane/GetSpendForecast":     true,
	// Free-tier usage (panel-only; not part of the public ttk_ scope surface)
	"/controlplane.v1.ControlPlane/GetFreeUsage": true,
	// Monthly spend cap (panel-only; owner-gated; not part of the public ttk_ scope surface)
	"/controlplane.v1.ControlPlane/GetSpendCap": true,
	"/controlplane.v1.ControlPlane/SetSpendCap": true,
	// Free waitlist (free-tier public funnel spec, Task B3; panel-only; owner-gated;
	// not part of the public ttk_ scope surface; mirrors GetSpendCap/SetSpendCap)
	"/controlplane.v1.ControlPlane/JoinFreeWaitlist":  true,
	"/controlplane.v1.ControlPlane/GetWaitlistStatus": true,
	"/controlplane.v1.ControlPlane/LeaveFreeWaitlist": true,
	// Public / fleet (no account context needed or internal)
	"/controlplane.v1.ControlPlane/GetFleetStats":         true,
	"/controlplane.v1.ControlPlane/GetPublicServerStatus": true,
	"/controlplane.v1.ControlPlane/GetFreeAvailability":   true,
	// TickWait reports (ADR-0105): panel-only public reads; uploads are raw
	// unauthenticated handlers on the public API, not RPCs.
	"/controlplane.v1.ControlPlane/GetTickWaitReport":        true,
	"/controlplane.v1.ControlPlane/ListTickWaitFleetReports": true,
	// Catalog (unauthenticated lookups; no server-ownership context)
	"/controlplane.v1.ControlPlane/SearchModpacks":     true,
	"/controlplane.v1.ControlPlane/GetModpackVersions": true,
	"/controlplane.v1.ControlPlane/SearchProjects":     true,
	"/controlplane.v1.ControlPlane/BrowseProjects":     true,
	// Admin RPCs
	"/controlplane.v1.ControlPlane/AdminGetStats":           true,
	"/controlplane.v1.ControlPlane/AdminListAccounts":       true,
	"/controlplane.v1.ControlPlane/AdminListServers":        true,
	"/controlplane.v1.ControlPlane/AdminAdjustWallet":       true,
	"/controlplane.v1.ControlPlane/AdminListContributions":  true,
	"/controlplane.v1.ControlPlane/AdminReviewContribution": true,
	"/controlplane.v1.ControlPlane/AdminCreatePromo":        true,
	"/controlplane.v1.ControlPlane/AdminListPromos":         true,
	"/controlplane.v1.ControlPlane/AdminDisablePromo":       true,
	"/controlplane.v1.ControlPlane/AdminDeletePromo":        true,
	"/controlplane.v1.ControlPlane/AdminSetServerDiskQuota": true,
	"/controlplane.v1.ControlPlane/AdminSetAccountMaxRam":   true,
	// AdminSetAccountMaxServers (final review #3, 2026-08-16): same
	// treatment as AdminSetAccountMaxRam above — service-key + DB role only.
	"/controlplane.v1.ControlPlane/AdminSetAccountMaxServers": true,
	// AdminSetAccountDiscount (ADR-0076): same treatment as the admin RPCs
	// above — service-key + DB role only, never part of the public ttk_
	// scope surface.
	"/controlplane.v1.ControlPlane/AdminSetAccountDiscount": true,
	"/controlplane.v1.ControlPlane/AdminProvisionNode":      true,
	"/controlplane.v1.ControlPlane/AdminListNodes":          true,
	"/controlplane.v1.ControlPlane/AdminFleetSpend":         true,
	// Admin analytics (slice 4): same treatment as the other admin RPCs —
	// service-key + DB role only, never part of the public ttk_ scope surface.
	"/controlplane.v1.ControlPlane/AdminAnalytics":         true,
	"/controlplane.v1.ControlPlane/AdminAnalyticsOverview": true,
	"/controlplane.v1.ControlPlane/AdminAnalyticsActivity": true,
	"/controlplane.v1.ControlPlane/AdminAnalyticsCohorts":  true,
	// Admin forensics RPCs (Task 4): same treatment as the other admin RPCs
	// above — service-key + DB role only, never part of the public ttk_
	// scope surface.
	"/controlplane.v1.ControlPlane/AdminGetServer":      true,
	"/controlplane.v1.ControlPlane/AdminServerTimeline": true,
	"/controlplane.v1.ControlPlane/AdminServerMetrics":  true,
	"/controlplane.v1.ControlPlane/AdminGetServerLogs":  true,
	// Admin ops RPCs (slice 3, Tasks 3-5): same treatment — service-key + DB
	// role only, never part of the public ttk_ scope surface. All five are
	// implemented (freeze: Task 3; resize: Task 4; power/plan/version: Task 5).
	"/controlplane.v1.ControlPlane/AdminResizeServerRam":  true,
	"/controlplane.v1.ControlPlane/AdminServerPower":      true,
	"/controlplane.v1.ControlPlane/AdminSetServerPlan":    true,
	"/controlplane.v1.ControlPlane/AdminSetServerVersion": true,
	"/controlplane.v1.ControlPlane/AdminSetAccountFrozen": true,
	// MigrateServer (node-rebalance, task 7): admin-only, same treatment as
	// every other AdminXxx RPC above — service-key + DB role only, never part
	// of the public ttk_ scope surface.
	"/controlplane.v1.ControlPlane/MigrateServer": true,
	// Discord
	"/controlplane.v1.ControlPlane/CreateDiscordLinkCode": true,
	"/controlplane.v1.ControlPlane/GetDiscordLinkStatus":  true,
	"/controlplane.v1.ControlPlane/UnlinkDiscord":         true,
	"/controlplane.v1.ControlPlane/RedeemDiscordLinkCode": true,
	"/controlplane.v1.ControlPlane/ResolveDiscordAccount": true,
	// Notifications (internal bot delivery)
	"/controlplane.v1.ControlPlane/ListPendingNotifications":   true,
	"/controlplane.v1.ControlPlane/MarkNotificationsDelivered": true,
	// Discord community bot (B) — panel-facing routes (service-auth only, not
	// part of the public ttk_ scope surface) and bot-facing gRPC (internal bot
	// delivery, same treatment as the Discord bot-A RPCs above).
	"/controlplane.v1.ControlPlane/CreateGuildLinkCode":    true,
	"/controlplane.v1.ControlPlane/GetServerGuildBinding":  true,
	"/controlplane.v1.ControlPlane/UnbindGuildServer":      true,
	"/controlplane.v1.ControlPlane/BindGuildServer":        true,
	"/controlplane.v1.ControlPlane/RedeemGuildLinkCode":    true,
	"/controlplane.v1.ControlPlane/GetGuildBindings":       true,
	"/controlplane.v1.ControlPlane/ListBridgeBindings":     true,
	"/controlplane.v1.ControlPlane/MarkGuildBindingBroken": true,
	"/controlplane.v1.ControlPlane/UpdateWhitelist":        true,
	"/controlplane.v1.ControlPlane/SendChatMessage":        true,
	"/controlplane.v1.ControlPlane/StreamServerLogs":       true,
	// Membership / multi-account
	"/controlplane.v1.ControlPlane/CreateInvite":     true,
	"/controlplane.v1.ControlPlane/AcceptInvite":     true,
	"/controlplane.v1.ControlPlane/ListMembers":      true,
	"/controlplane.v1.ControlPlane/RemoveMember":     true,
	"/controlplane.v1.ControlPlane/SetMemberRole":    true,
	"/controlplane.v1.ControlPlane/SetMemberServers": true,
	"/controlplane.v1.ControlPlane/ListInvites":      true,
	"/controlplane.v1.ControlPlane/RevokeInvite":     true,
	"/controlplane.v1.ControlPlane/ListMyAccounts":   true,
	"/controlplane.v1.ControlPlane/ListAccountAudit": true,
	// Key management (Task 5 will add these RPCs; pre-classified as denied)
	"/controlplane.v1.ControlPlane/CreateApiKey": true,
	"/controlplane.v1.ControlPlane/ListApiKeys":  true,
	"/controlplane.v1.ControlPlane/RevokeApiKey": true,
	// CLI device-grant flow: owner-session only; a ttk_ key must NOT self-approve.
	"/controlplane.v1.ControlPlane/ApproveDeviceCode": true,
	// Support widget
	"/controlplane.v1.ControlPlane/SubmitSupportRequest": true, // outbound mail from our domain — panel-only, a ttk_ key must never reach the mailer
	// Rename (ADR-0083): panel-only, owner-gated behind config
	// serverRenameOwnerEnabled (default false; admin path always on) — same
	// treatment as GetSpendCap/SetSpendCap above, not part of the public
	// ttk_ scope surface. RenameServer is out of v1 scope for CLI/MCP entirely
	// (spec §12 — "the REST endpoint appears automatically" is an accepted,
	// deliberate consequence of grpc-gateway, not an invitation to key access).
	// LookupServerName exists for the panel's rename pane alone: its
	// availability check is global (any caller could ask "is this name
	// free"), but its OTHER half — redirect_id, "where did MY held name go" —
	// only answers inside the caller's own account context (ownServer), the
	// same account context the panel's trusted-gateway session already
	// carries and a public per-account key was never scoped for.
	"/controlplane.v1.ControlPlane/RenameServer":     true,
	"/controlplane.v1.ControlPlane/LookupServerName": true,
	// App sign-in (ADR-0084): a ttk_ key has no user, so "my servers" has no
	// meaning for it; reachable only by tta_ (appTokenMethods) and the panel.
	"/controlplane.v1.ControlPlane/ListMyServers": true,
	// App sign-in consent / connected apps (ADR-0084): human session only.
	"/controlplane.v1.ControlPlane/GetDeviceGrant":       true,
	"/controlplane.v1.ControlPlane/ApproveAppDeviceCode": true,
	"/controlplane.v1.ControlPlane/DenyDeviceCode":       true,
	"/controlplane.v1.ControlPlane/ListAppTokens":        true,
	"/controlplane.v1.ControlPlane/RevokeAppToken":       true,
}

// keyAnyScope: methods any VALID key may call without a specific scope (self-info).
// requiredScope returns ("", true) for these; the auth gate skips the hasScope check.
var keyAnyScope = map[string]bool{
	"/controlplane.v1.ControlPlane/WhoAmI": true,
}

// classified is the union of all three sets — used by the guard test to assert no RPC
// is forgotten.
var classified = func() map[string]bool {
	m := map[string]bool{}
	for k := range scopeByMethod {
		m[k] = true
	}
	for k := range keyDenied {
		m[k] = true
	}
	for k := range keyAnyScope {
		m[k] = true
	}
	return m
}()

// requiredScope returns the scope a key needs for fullMethod, and whether keys
// may call it at all. (scope=="" && keyAllowed==false) means denied/unclassified:
// both explicitly denied RPCs and unclassified ones are indistinguishable at runtime;
// TestEveryRPCClassified catches unclassified at build time.
func requiredScope(fullMethod string) (scope string, keyAllowed bool) {
	if s, ok := scopeByMethod[fullMethod]; ok {
		return s, true
	}
	if keyAnyScope[fullMethod] {
		return "", true // any valid key, no specific scope
	}
	return "", false
}

// PublicScope reports whether a gRPC FullMethod is reachable by a per-account
// ttk_ key and, if so, the scope it requires. Used by the docs generator to
// build a public API reference that matches exactly what a key can call.
// Returns (scope, true) for scopeByMethod entries; ("", true) for keyAnyScope
// entries (any valid key, no specific scope — e.g. WhoAmI); ("", false) otherwise.
func PublicScope(fullMethod string) (scope string, public bool) {
	if s, ok := scopeByMethod[fullMethod]; ok {
		return s, true
	}
	if keyAnyScope[fullMethod] {
		return "", true // key-accessible, no specific scope required
	}
	return "", false
}
