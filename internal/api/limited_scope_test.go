package api

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// This file is the instrument ADR-0025 asked for. Its risk list
// (docs/decisions/ADR-0025-subuser-account-membership.md:68) says every
// server/account RPC has to be classified owner-only vs member-allowed, and
// that a missed one is a hole.
// A list in someone's head does not survive six months, so the classification
// lives here as a walk over pb.ControlPlane_ServiceDesc.Methods: every unary RPC
// is invoked as a "limited" member (ADR-0077) who holds NO server_members rows
// at all, and must refuse — unless it is named in one of three maps, each
// carrying a different claim and a different failure mode:
//
//	limitedAllowed   — legitimately reachable; never fails (see its own header
//	                   for the criterion an entry has to meet).
//	limitedBotPlane  — ungated by design, reachable only over the internal
//	                   service-key plane; fails if it STARTS refusing.
//	limitedKnownGaps — reachable and should not be; fails if it starts refusing,
//	                   which is how a closed gap forces its entry's deletion.
//
// Add an RPC without deciding which bucket it belongs in and this test goes red.
//
// LIMITATION — streaming RPCs are NOT covered. ServiceDesc.Methods holds only
// the unary handlers; the single streaming RPC, StreamServerLogs, lives in
// ServiceDesc.Streams, whose handler signature this walk cannot drive. It was
// classified by hand instead: streamlogs.go gates on
// s.guildOpBinding(ctx, r.ServerId, "") — the guild binding IS the
// authorization, exactly like SendChatMessage, and no account role is consulted
// for any role. It belongs with limitedBotPlane below, not with the
// ownServer-gated set. A NEW streaming RPC would NOT be caught by this walk —
// classify it by hand the same way.

// limitedAllowed lists the RPCs a limited member with NO server scope may still
// reach, each with the reason it is legitimate. Nothing lands here to make the
// test pass: an entry claims the RPC exposes nothing beyond the caller's own
// identity, the caller's own scope, or a surface that is public to anyone at
// all. RPCs that expose more than that but are reachable only over the internal
// service-key plane live in limitedBotPlane below, NOT here — this bucket never
// fails, so it must not hold anything whose safety depends on a caller staying
// away from it.
var limitedAllowed = map[string]string{
	// --- The caller's own identity / session, not account data. ---
	"UserSecurity":   "reads the caller's OWN role + session epoch; the panel re-reads it on every sensitive op",
	"WhoAmI":         "echoes the account id the caller is already acting as, plus that account's contact email",
	"ListMyAccounts": "the account switcher: lists the caller's OWN memberships, nothing about any account's contents",
	// NOT self-service: both resolve the target by ACCOUNT, not by user —
	// GetUserByAccount(ctx, r.AccountId) at authrpc.go:155 and
	// emailchange_rpc.go:45 — and the panel passes the session's ACTIVE account
	// (web/lib/api.ts:471,477). For a limited member switched into a shared
	// account that targets the account OWNER's credential, not their own. They
	// stay reachable because the authorization is the bcrypt check on that
	// user's CURRENT password, which such a member does not hold; account role
	// is never consulted, and the same is true for a plain member.
	"ChangePassword": "authorized by presenting the account user's CURRENT password, never by account role",
	"RequestEmailChange": "same mechanism as ChangePassword: the current password is the authorization, and the " +
		"confirmation link goes to the new address",

	// --- Membership entry point: the invite is addressed to this user's email. ---
	"AcceptInvite": "how a limited member becomes one at all: keyed on the acting user (x-user-id) + a verified email + the invite token, never on account role",

	// --- Scoped to the caller's own scope, which is empty here → empty list. ---
	"ListServers":   "returns [] for an unscoped limited member (TestLimitedWithNoScopeSeesNothing), never the account inventory",
	"ListMyServers": "per-USER view computed from the caller's OWN memberships (AccountsForUser + the limited scope via ListServerIDsForMember), never from the asserted account — ADR-0084 (pinned by TestListMyServersVisibility: limited sees charli, not delta)",

	// --- App sign-in: consent + connected apps (ADR-0084). requireSessionUser
	// (caller.go) is the ENTIRE gate for all five — no requireMemberOf, no
	// ownServer, no account_id in the request at all. What authorizes each is
	// the caller's own user_code / user id, never account role:
	"GetDeviceGrant":       "reads a PENDING grant by its user_code alone — the code is the authorization, the same shape as AcceptInvite's invite token; the response describes the requesting CLIENT, not any account",
	"ApproveAppDeviceCode": "binds an APP grant to the caller's OWN user id (never the asserted account) — any signed-in user may approve their own device code (TestApproveAppCodeBySessionUser)",
	"DenyDeviceCode":       "denies a grant by its user_code alone, the same authorization shape as GetDeviceGrant — no account role consulted",
	"ListAppTokens":        "lists the caller's OWN app tokens (store.ListAppTokens keyed by userID), never the asserted account's",
	"RevokeAppToken":       "revokes by id scoped to the caller's OWN user id in the store call; a foreign user's token comes back NotFound, not another account's data (TestRevokeForeignTokenIsNotFound)",

	// --- Public / anonymous auth surface: no account membership involved. ---
	"Signup":                   "public: creates an account, has no caller",
	"Login":                    "public: the credentials are the authorization",
	"VerifyEmail":              "public: the emailed token is the authorization",
	"ResendVerification":       "public: takes an email address, tells the caller nothing",
	"RequestPasswordReset":     "public: takes an email address, answers identically whether or not it exists",
	"ResetPassword":            "public: the emailed token is the authorization",
	"ConfirmEmailChange":       "public: the emailed token is the authorization (panel calls it unauthenticated)",
	"SubmitSupportRequest":     "public: the support widget works logged out (account_id may be empty); rate-limited by account or IP",
	"GetPublicServerStatus":    "public: the opt-in status page a server owner publishes by slug; no caller is consulted at all",
	"GetTickWaitReport":        "public: a TickWait report anyone with its link may view (ADR-0105); no account or server state",
	"ListTickWaitFleetReports": "public: TickWait reports uploaded from our own nodes, shown on /tickwait; no account or server state",

	// --- Public catalogs and fleet-wide surfaces: no account or server state. ---
	"ListMinecraftVersions": "public catalog of Minecraft versions",
	"ListTemplates":         "public catalog of server templates (static, compiled in)",
	"ListRegions":           "public region + capacity list; the landing page renders it logged out",
	"GetFreeAvailability":   "public free-tier slot availability per region",
	"GetFleetStats":         "public: fleet-wide aggregates only (server and sample counts, TPS average/minimum, node core totals) — no per-account or per-server row is exposed",
	"GetCapacity":           "node capacity snapshot; the only caller-specific field is the caller's OWN account server limit",
	"SearchModpacks":        "public catalog proxy (Modrinth/CurseForge); keyDenied as an unauthenticated lookup",
	"GetModpackVersions":    "public catalog proxy; same as SearchModpacks",
	"SearchProjects":        "public catalog proxy; same as SearchModpacks",
	"BrowseProjects":        "public catalog proxy; same as SearchModpacks",

	// --- Two-tier answer: a public fact, plus one field re-gated by ownServer. ---
	// LookupServerName (ADR-0083, Task 17) answers "is this name free/invalid/
	// reserved/taken/held" — availability of a NAME, not any account's data,
	// the same kind of fact GetFreeAvailability/GetCapacity expose. Its one
	// field that names a server, redirect_id (the panel's old-URL redirect for
	// a held name), is filled only when s.ownServer(ctx, owner) succeeds —
	// the SAME account+scope gate every id-operation uses (hard rule 7) — so
	// an unscoped limited member's redirect_id is always "": TestLookupServerName's
	// acc-2 case is exactly this proof. Nothing here exceeds "public" or "the
	// caller's own scope".
	"LookupServerName": "answers name availability (public) with redirect_id gated by ownServer — never exposes a server outside the caller's own scope",
}

// limitedBotPlane are the RPCs the Discord bot and the chat-bridge follower
// reach over the internal service-key plane. They consult NO account session at
// all: authorization is the shared service key plus the Discord identity or the
// server's guild binding carried in the request, and the answer is identical for
// owner, member and limited — so the limited role is not a new exposure for
// them. Verified by grep over web/: the panel calls none of them.
//
// They are deliberately NOT in limitedAllowed, because several DO expose state
// far beyond the caller's own identity and would falsify that map's criterion:
// ListPendingNotifications (discord.go:223) returns every account's outbox rows,
// GetGuildBindings (discordguild.go:216) returns any guild's bindings with their
// account_id and hostname, MarkGuildBindingBroken (discordguild.go:252) mutates
// any server's binding, and UpdateWhitelist/SendChatMessage run RCON against any
// bound server. What makes them acceptable is the plane they live on, not what
// they return — so the argument rests entirely on no panel route existing in
// front of them.
//
// Hence the same shrink-only semantics limitedKnownGaps has: an entry must still
// FAIL to refuse. The day one of these grows a membership gate the walk goes red
// and tells the author to reclassify it, instead of the change disappearing into
// a bucket that can never fail.
//
// What this proves and what it does not: the walk observes only "did not
// refuse". Five of these validate their request before reaching any gate, so
// limitedValidRequest feeds them valid input and the call lands in the handler
// body (where it panics on the nil Discord store, which the walk reports as
// "panicked past the gate"). Without that, a gate added AFTER the validation
// would leave this list silently green.
var limitedBotPlane = map[string]string{
	"ResolveDiscordAccount":      "maps a Discord user id to an account; no account session is consulted for any role",
	"RedeemDiscordLinkCode":      "the link code is the authorization; no account session is consulted for any role",
	"ListPendingNotifications":   "the bot's cross-account outbox poll; no account session is consulted for any role",
	"MarkNotificationsDelivered": "the bot acking its own outbox; no account session is consulted for any role",
	"BindGuildServer":            "authorized by the Discord identity's linked account; no account session is consulted for any role",
	"RedeemGuildLinkCode":        "the guild link code is the authorization; no account session is consulted for any role",
	"GetGuildBindings":           "keyed by guild id, not by account; no account session is consulted for any role",
	"ListBridgeBindings":         "the bridge manager's follower list; no account session is consulted for any role",
	"MarkGuildBindingBroken":     "the follower reporting its own failure; no account session is consulted for any role",
	"SendChatMessage":            "gated on the server's guild binding, not on any account role",
	"UpdateWhitelist":            "gated on the server's guild binding, not on any account role",
}

// limitedKnownGaps are RPCs an unscoped limited member CAN reach today and
// should not: each is on the account-session plane but checks the caller's
// x-account-id alone (present, or equal to the request's account_id) with no
// requireMemberOf and no ownServer, so every role passes it identically. They
// are recorded rather than allowlisted because they are defects, not
// legitimacy — fixing one is a production change outside this test-only task.
//
// The assertion is inverted on purpose: an entry here must still FAIL to refuse.
// The moment a gate is added the walk goes red and tells you to delete the
// entry, so this list can only shrink and can never quietly rot into an
// exemption list.
//
// Task 4b closed all six entries this map used to carry (UnbindGuildServer,
// CreateDiscordLinkCode, UnlinkDiscord, GetDiscordLinkStatus,
// CreateCheckoutLink, GetAccountSecurity) — each now gates on ownServer or
// requireMemberOf; see discordguild.go, discord.go, checkout.go, authrpc.go
// and internal/api/gapclose_test.go. The map stays declared (rather than
// deleted) so a future gap has somewhere to land the same way.
// ChangeServerRegion carried an entry here through Task 6 (Unimplemented
// stub, no role consulted at all) and Task 7 gave ListServerMoveRegions its
// ownServer-gated body the same way. Task 8 gave ChangeServerRegion itself a
// body starting with ownServer + requireMemberOf(owner), so its entry is
// gone — see limitedKnownGaps' own doc for why an entry is deleted rather
// than left to rot once the gate lands.
//
// RenameServer/LookupServerName (ADR-0083, Task 14): proto-only stubs —
// codes.Unimplemented, no role consulted at all — the same shape
// ChangeServerRegion carried here through Task 6. Task 16 gave RenameServer
// its body starting with ownServer + requireMemberOf(owner) unless platform
// admin (rename is owner-ranked, same as ChangeServerRegion), so its entry
// came out the same way ChangeServerRegion's did. Task 17 gave
// LookupServerName its account-scoped body — but unlike RenameServer, its
// answer is legitimately reachable by an unscoped limited member (a name's
// availability is public; the one server-naming field, redirect_id, is
// gated by ownServer), so its entry moved to limitedAllowed instead of being
// deleted outright.
var limitedKnownGaps = map[string]string{}

// limitedValidRequest supplies the minimum VALID field values for handlers that
// validate their request BEFORE running the permission gate. Without them the
// walk sees InvalidArgument, which proves nothing about gating. An entry here is
// a fixture, not an exemption: the method must still refuse afterwards.
var limitedValidRequest = map[string]func(proto.Message){
	"SetServerPlan":       func(m proto.Message) { m.(*pb.SetServerPlanRequest).Plan = "metered" },
	"SetWhitelistEntry":   func(m proto.Message) { m.(*pb.SetWhitelistEntryRequest).Name = "Notch" },
	"SetOpEntry":          func(m proto.Message) { m.(*pb.SetOpEntryRequest).Name = "Notch" },
	"SetBanEntry":         func(m proto.Message) { m.(*pb.SetBanEntryRequest).Name = "Notch" },
	"SetIpBanEntry":       func(m proto.Message) { m.(*pb.SetIpBanEntryRequest).Ip = "203.0.113.7" },
	"KickPlayer":          func(m proto.Message) { m.(*pb.KickPlayerRequest).Name = "Notch" },
	"AddServerPort":       func(m proto.Message) { r := m.(*pb.AddServerPortRequest); r.Proto, r.ContainerPort = "tcp", 25566 },
	"UpdateServerVersion": func(m proto.Message) { r := m.(*pb.UpdateServerVersionRequest); r.Type, r.Version = "PAPER", "1.21.1" },
	"TopUp":               func(m proto.Message) { m.(*pb.TopUpRequest).AmountMicros = 1_000_000 },
	"RedeemPromo":         func(m proto.Message) { m.(*pb.RedeemPromoRequest).Code = "WELCOME" },
	"CreateServerFromTemplate": func(m proto.Message) {
		r := m.(*pb.CreateServerFromTemplateRequest)
		r.TemplateId, r.Name = "paper-survival", "walk-probe"
	},
	// Bot-plane entries: without these five the call stops at its own argument
	// validation, and limitedBotPlane's "does not refuse" assertion would never
	// be looking at the handler body at all.
	"RedeemDiscordLinkCode": func(m proto.Message) {
		r := m.(*pb.RedeemDiscordLinkCodeRequest)
		r.DiscordUserId, r.Code = "42", "ABCD"
	},
	"BindGuildServer": func(m proto.Message) {
		r := m.(*pb.BindGuildServerRequest)
		r.DiscordUserId, r.GuildId = "42", "g-1"
	},
	"RedeemGuildLinkCode": func(m proto.Message) {
		r := m.(*pb.RedeemGuildLinkCodeRequest)
		r.DiscordUserId, r.Code, r.GuildId = "42", "ABCD", "g-1"
	},
	"GetGuildBindings": func(m proto.Message) { m.(*pb.GetGuildBindingsRequest).GuildId = "g-1" },
	"UpdateWhitelist": func(m proto.Message) {
		r := m.(*pb.UpdateWhitelistRequest)
		r.Nick, r.Action, r.GuildId = "Notch", "add", "g-1"
	},
	"SetAutoTopUpSettings": func(m proto.Message) {
		m.(*pb.SetAutoTopUpSettingsRequest).Settings = &pb.AutoTopUpSettings{}
	},
}

// limitedDecoder fills a request message with the ids under test: any string
// field named account_id gets acc, and id/server_id gets the server the member
// may NOT reach. Everything else stays zero unless limitedValidRequest patches
// it, so a handler that gates first is gated on exactly those ids.
func limitedDecoder(method, acc, srvID string) func(any) error {
	return func(v any) error {
		m, ok := v.(proto.Message)
		if !ok {
			return nil
		}
		fields := m.ProtoReflect().Descriptor().Fields()
		for i := 0; i < fields.Len(); i++ {
			f := fields.Get(i)
			if f.Kind() != protoreflect.StringKind || f.IsList() {
				continue
			}
			name := string(f.Name())
			switch {
			case name == "account_id":
				m.ProtoReflect().Set(f, protoreflect.ValueOfString(acc))
			// "*_server_id" as well as the bare forms: CreateNetwork gates on
			// proxy_server_id, and a new RPC naming its target the same way must
			// not sail through the walk on an empty id.
			case name == "id" || name == "server_id" || strings.HasSuffix(name, "_server_id"):
				m.ProtoReflect().Set(f, protoreflect.ValueOfString(srvID))
			}
		}
		if fix, ok := limitedValidRequest[method]; ok {
			fix(m)
		}
		return nil
	}
}

// limitedSvcUnscoped builds a Service whose account owns one server, one owner
// (owner-1, used only by the owner probe below) and one limited member (lim-1)
// with an EMPTY server scope.
func limitedSvcUnscoped() *Service {
	fc := &fakeCache{m: map[string]store.Server{
		"srv-a": {ID: "srv-a", AccountID: "acc-1", State: "hibernated"},
	}}
	fm := &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "lim-1": "limited"},
	}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{
			// An account with no user is not a reachable state; without this the
			// account-scoped auth RPCs fail on a missing row and look "refused".
			"u-owner": {ID: "u-owner", AccountID: "acc-1", Email: "owner@example.test", EmailVerified: true},
		}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// invokeAs runs one unary handler as userID and renders the outcome as a single
// comparable string. A panic on a nil dependency is NOT an infrastructure
// problem here: it means the handler executed past the gate, which is exactly
// the failure this walk exists to catch, so it is reported as an outcome like
// any other.
func invokeAs(svc *Service, m grpc.MethodDesc, acc, srvID, userID string) (code codes.Code, detail string) {
	defer func() {
		if r := recover(); r != nil {
			code, detail = codes.Unknown, "panicked past the gate: "+trimPanic(r)
		}
	}()
	_, err := m.Handler(svc, userCtx(acc, userID), limitedDecoder(m.MethodName, acc, srvID), nil)
	return status.Code(err), status.Code(err).String() + ": " + status.Convert(err).Message()
}

// callLimited reports whether m refused an unscoped limited member BECAUSE of
// the caller's role.
//
// PermissionDenied is unambiguous — only an authorization gate produces it, so
// it is proof on its own (including "admin only", which refuses an owner too:
// the limited member is still refused).
//
// NotFound is ambiguous: it is what ownServer deliberately returns to mask a
// server outside the caller's scope, but it is ALSO what a handler returns for
// a genuinely missing row, an unknown template id, or a status page that does
// not exist — none of which prove anything about gating. It is therefore
// disambiguated by re-running the same call as the account's OWNER on a FRESH
// service (fresh, so a mutating handler cannot leak state into later subtests):
// if the owner hits the identical NotFound, the error was about the data, not
// the caller, and the method counts as unproven and must be classified.
func callLimited(svc *Service, m grpc.MethodDesc, acc, srvID string) (refused bool, detail string) {
	code, detail := invokeAs(svc, m, acc, srvID, "lim-1")
	switch code {
	case codes.PermissionDenied:
		return true, detail
	case codes.NotFound:
		if _, ownerDetail := invokeAs(limitedSvcUnscoped(), m, acc, srvID, "owner-1"); ownerDetail == detail {
			return false, detail + " — but an OWNER gets the identical error, so this is about the data, not the caller"
		}
		return true, detail
	default:
		return false, detail
	}
}

func TestLimitedMemberIsRefusedByEveryUnclassifiedRPC(t *testing.T) {
	svc := limitedSvcUnscoped()

	for _, m := range pb.ControlPlane_ServiceDesc.Methods {
		name := m.MethodName
		t.Run(name, func(t *testing.T) {
			if why, ok := limitedAllowed[name]; ok {
				if strings.TrimSpace(why) == "" {
					t.Fatalf("%s is allowlisted without a reason", name)
				}
				return
			}
			refused, detail := callLimited(svc, m, "acc-1", "srv-a")
			if why, ok := limitedBotPlane[name]; ok {
				if strings.TrimSpace(why) == "" {
					t.Fatalf("%s is recorded as bot-plane without a reason", name)
				}
				if refused {
					t.Fatalf("%s now refuses an unscoped limited member (%s) — it is no longer the "+
						"ungated bot-plane RPC limitedBotPlane claims it is; reclassify it", name, detail)
				}
				return
			}
			if why, ok := limitedKnownGaps[name]; ok {
				if strings.TrimSpace(why) == "" {
					t.Fatalf("%s is recorded as a known gap without a reason", name)
				}
				if refused {
					t.Fatalf("%s now refuses an unscoped limited member (%s) — the gap is closed, "+
						"delete its limitedKnownGaps entry", name, detail)
				}
				return
			}
			if !refused {
				t.Fatalf("%s: limited member got %s; want PermissionDenied or NotFound, or an entry in "+
					"limitedAllowed (legitimate) / limitedBotPlane (ungated by design, service-key only) / "+
					"limitedKnownGaps (a gating hole)", name, detail)
			}
		})
	}
}

// TestLimitedClassificationHasNoStaleEntries keeps the classification honest in
// the other direction: a renamed or deleted RPC must not leave a dangling entry
// behind, and no method may sit in more than one of the three buckets — they
// carry different assertions (allowed never fails; bot-plane and known-gap both
// fail the day the method starts refusing), so a method in two of them would be
// asserting two contradictory things about itself.
func TestLimitedClassificationHasNoStaleEntries(t *testing.T) {
	known := make(map[string]bool, len(pb.ControlPlane_ServiceDesc.Methods))
	for _, m := range pb.ControlPlane_ServiceDesc.Methods {
		known[m.MethodName] = true
	}
	buckets := []struct {
		label string
		m     map[string]string
	}{
		{"limitedAllowed", limitedAllowed},
		{"limitedBotPlane", limitedBotPlane},
		{"limitedKnownGaps", limitedKnownGaps},
	}
	for i, b := range buckets {
		for name := range b.m {
			if !known[name] {
				t.Errorf("%s names %q, which is not a registered unary RPC", b.label, name)
			}
			for _, other := range buckets[i+1:] {
				if _, dup := other.m[name]; dup {
					t.Errorf("%q is in BOTH %s and %s — decide which it is", name, b.label, other.label)
				}
			}
		}
	}
	for name := range limitedValidRequest {
		if !known[name] {
			t.Errorf("limitedValidRequest names %q, which is not a registered unary RPC", name)
		}
	}
}

// trimPanic renders a recovered value on one line.
func trimPanic(r any) string {
	return strings.TrimSpace(strings.SplitN(fmt.Sprint(r), "\n", 2)[0])
}
