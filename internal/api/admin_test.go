package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

type fakeAdmin struct {
	users, usersNew int64
	sums            map[string]int64 // kind -> micros
	accounts        []store.AdminAccount
	emails          map[string]string
	roles           map[string]string // accountID -> platform role (seeds fakeMembers.userSecurityData)
	adjusted        []struct {
		Account string
		Micros  int64
		Note    string
	}
	balance         int64
	lastDays        int32
	createPromoErr  error
	disablePromoErr error
	deletePromoErr  error
	promos          []store.PromoSummary
	lastPromoCode   string
	// maxRam is the per-account RAM ceiling returned by AccountMaxRam.
	// Zero means use the default (16384 MB).
	maxRam int32
	// maxServers records the last value SetAccountMaxServers was called with
	// (final review #3, 2026-08-16 — mirrors maxRam/SetAccountMaxRam).
	maxServers int32
	// nodes is returned by ListNodes for AdminListNodes tests.
	nodes []store.Node
	// paddleTopups, when non-nil, is the value SumPaddleTopupsSince returns —
	// DISTINCT from sums["topup"] so tests can prove AdminGetStats.TopupMicros
	// comes from the paddle-only sum, not the raw "topup" ledger kind (which
	// also counts promo/admin/signup/referral credit). nil falls back to
	// sums["topup"] so every pre-existing test (which only sets `sums`) keeps
	// its prior behavior unchanged.
	paddleTopups *int64
	// discount* record the last SetAccountDiscount call (ADR-0076).
	discountAccount string
	discountBps     int32
	discountUntil   *time.Time
	discountNote    string
	discountErr     error
}

func (f *fakeAdmin) CountUsers(context.Context) (int64, error) { return f.users, nil }
func (f *fakeAdmin) CountUsersSince(_ context.Context, days int32) (int64, error) {
	f.lastDays = days
	return f.usersNew, nil
}
func (f *fakeAdmin) SumLedgerKindSince(_ context.Context, kind string, days int32) (int64, error) {
	f.lastDays = days
	return f.sums[kind], nil
}
func (f *fakeAdmin) SumPaddleTopupsSince(_ context.Context, days int32) (int64, error) {
	f.lastDays = days
	if f.paddleTopups != nil {
		return *f.paddleTopups, nil
	}
	return f.sums["topup"], nil
}
func (f *fakeAdmin) AdminListAccounts(context.Context) ([]store.AdminAccount, error) {
	return f.accounts, nil
}
func (f *fakeAdmin) ListUserEmails(context.Context) (map[string]string, error) { return f.emails, nil }
func (f *fakeAdmin) AdjustWallet(_ context.Context, acc string, micros int64, note string) (int64, error) {
	f.adjusted = append(f.adjusted, struct {
		Account string
		Micros  int64
		Note    string
	}{acc, micros, note})
	f.balance += micros
	return f.balance, nil
}
func (f *fakeAdmin) CreatePromo(_ context.Context, code string, _ int64, _ string, _ int32, _ *time.Time) error {
	f.lastPromoCode = code
	return f.createPromoErr
}
func (f *fakeAdmin) ListPromos(_ context.Context) ([]store.PromoSummary, error) {
	return f.promos, nil
}
func (f *fakeAdmin) DisablePromo(_ context.Context, code string) error {
	f.lastPromoCode = code
	return f.disablePromoErr
}
func (f *fakeAdmin) DeletePromo(_ context.Context, code string) error {
	f.lastPromoCode = code
	return f.deletePromoErr
}
func (f *fakeAdmin) AccountMaxRam(_ context.Context, _ string) (int32, error) {
	if f.maxRam == 0 {
		return 16384, nil
	}
	return f.maxRam, nil
}
func (f *fakeAdmin) SetAccountMaxRam(_ context.Context, _ string, mb int32) error {
	f.maxRam = mb
	return nil
}
func (f *fakeAdmin) SetAccountMaxServers(_ context.Context, _ string, n int32) error {
	f.maxServers = n
	return nil
}
func (f *fakeAdmin) SetAccountDiscount(_ context.Context, accountID string, bps int32, until *time.Time, note string) error {
	if f.discountErr != nil {
		return f.discountErr
	}
	f.discountAccount, f.discountBps, f.discountUntil, f.discountNote = accountID, bps, until, note
	return nil
}
func (f *fakeAdmin) ListNodes(_ context.Context) ([]store.Node, error) {
	return f.nodes, nil
}

// adminAcct is the caller account used by the admin tests; newAdminSvc seeds it
// with role "admin" so the requireAdmin gate passes. Pair with adminCtx().
const adminAcct = "acc-admin"

// adminUserOf is the user id the admin-test fakes associate with an account.
// requireAdmin reads the role of the ACTING USER, so every admin-test caller
// needs one; deriving it from the account keeps the existing per-account
// `fa.roles` seeding as the single place a test declares who is an admin.
func adminUserOf(acc string) string { return "u-" + acc }

// platformCtx is a panel-shaped caller: an asserted account plus an acting
// user, which is exactly what web/lib/caller.ts sends. Use it wherever a test
// calls an Admin* RPC; ownerCtx (x-actor-kind: account, no user) is the ttk_/bot
// shape and is refused by the platform gates by design.
func platformCtx(acc string) context.Context { return userCtx(acc, adminUserOf(acc)) }

func adminCtx() context.Context { return platformCtx(adminAcct) }

// membersMirroringRoles seeds a fakeMembers' userSecurityData by mirroring
// fa.roles (accountID -> account-keyed role, the shape every admin-test
// fixture already declares) into the user-scoped shape the platform gates
// actually read (adminUserOf(accountID) -> role). This is the ONE place that
// translation happens; every admin-test Service constructor must build its
// members fake through this helper so a fixture that declares, say,
// "acc-user": "user" gets a caller whose ACTUAL role is "user" at the
// platform gate — not an unseeded/unknown user that is denied for a
// different reason (missing role data, not a wrong role).
func membersMirroringRoles(fa *fakeAdmin) *fakeMembers {
	sec := map[string]fakeUserSecurity{}
	for acc, role := range fa.roles {
		sec[adminUserOf(acc)] = fakeUserSecurity{role: role}
	}
	return &fakeMembers{userSecurityData: sec}
}

func newAdminSvc(fa *fakeAdmin) *Service {
	return newAdminSvcWithBilling(fa, &fakeBilling{})
}

// newAdminSvcWithBilling is newAdminSvc with an explicit *fakeBilling —
// needed by GetAccountLimits tests (billing.go), which reads the per-account
// max-servers override via Billing.AccountMaxServers, not Admin (final
// review #3, 2026-08-16: the write path is on Admin, mirroring
// SetAccountMaxRam, but the read stays where it already was).
func newAdminSvcWithBilling(fa *fakeAdmin, fb *fakeBilling) *Service {
	if fa.roles == nil {
		fa.roles = map[string]string{}
	}
	if _, ok := fa.roles[adminAcct]; !ok {
		fa.roles[adminAcct] = "admin"
	}
	// Seed the auth store so the admin's email resolves server-side from the
	// authenticated caller (M-8) rather than a client-supplied field.
	auth := &fakeAuth{users: map[string]store.User{
		"admin@truetick.gg": {AccountID: adminAcct, Email: "admin@truetick.gg"},
	}}
	members := membersMirroringRoles(fa)
	return NewService(&fakeCache{m: nil}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, auth, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

func TestAdminGetStatsRequiresAdminRole(t *testing.T) {
	fa := &fakeAdmin{users: 1, roles: map[string]string{"acc-user": "user", adminAcct: "admin"}}
	svc := newAdminSvc(fa)

	// A non-admin caller is rejected with PermissionDenied.
	if _, err := svc.AdminGetStats(platformCtx("acc-user"), &pb.AdminGetStatsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin code = %v, want PermissionDenied", status.Code(err))
	}
	// A caller with no DB role (empty) is also rejected.
	if _, err := svc.AdminGetStats(platformCtx("acc-nobody"), &pb.AdminGetStatsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no-role code = %v, want PermissionDenied", status.Code(err))
	}
	// A missing caller account (no x-account-id) is rejected.
	if _, err := svc.AdminGetStats(context.Background(), &pb.AdminGetStatsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no-caller code = %v, want PermissionDenied", status.Code(err))
	}
	// An admin caller succeeds.
	if _, err := svc.AdminGetStats(adminCtx(), &pb.AdminGetStatsRequest{}); err != nil {
		t.Fatalf("admin caller: %v", err)
	}
}

func TestAdminAdjustWalletValidation(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()
	// reason required
	if _, err := svc.AdminAdjustWallet(ctx, &pb.AdminAdjustWalletRequest{AccountId: "a", AmountMicros: 100}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no-reason code = %v", status.Code(err))
	}
	// zero amount rejected
	if _, err := svc.AdminAdjustWallet(ctx, &pb.AdminAdjustWalletRequest{AccountId: "a", Reason: "x"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("zero code = %v", status.Code(err))
	}
	// missing admin_email rejected (still required by shape; its VALUE is ignored)
	if _, err := svc.AdminAdjustWallet(ctx, &pb.AdminAdjustWalletRequest{AccountId: "a", AmountMicros: 100, Reason: "refund"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("no-admin-email code = %v", status.Code(err))
	}
	// ok: note carries admin:<email>: <reason> — but the email is the AUTHENTICATED
	// admin's, NOT the client-supplied admin_email (M-8): the spoof below is ignored.
	w, err := svc.AdminAdjustWallet(ctx, &pb.AdminAdjustWalletRequest{AccountId: "a", AmountMicros: -500, Reason: "refund", AdminEmail: "spoof@evil.com"})
	if err != nil || w.BalanceMicros != -500 {
		t.Fatalf("adjust: %+v %v", w, err)
	}
	if got := fa.adjusted[0].Note; got != "admin:admin@truetick.gg: refund" {
		t.Fatalf("note = %q", got)
	}
	// CR/LF in the reason is stripped (no log/ledger injection, L-10).
	if _, err := svc.AdminAdjustWallet(ctx, &pb.AdminAdjustWalletRequest{AccountId: "a", AmountMicros: 100, Reason: "ok\r\nadmin:evil@x: spoof", AdminEmail: "x@x.com"}); err != nil {
		t.Fatal(err)
	}
	if got := fa.adjusted[1].Note; got != "admin:admin@truetick.gg: ok admin:evil@x: spoof" {
		t.Fatalf("reason CR/LF not stripped: %q", got)
	}
}

func TestAdminSetServerDiskQuotaValidation(t *testing.T) {
	fa := &fakeAdmin{}
	svc := newAdminSvc(fa)
	ctx := adminCtx()
	if _, err := svc.AdminSetServerDiskQuota(ctx, &pb.AdminSetServerDiskQuotaRequest{ServerId: "", QuotaMb: 100}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty server_id must be InvalidArgument, got %v", err)
	}
	if _, err := svc.AdminSetServerDiskQuota(ctx, &pb.AdminSetServerDiskQuotaRequest{ServerId: "s1", QuotaMb: -1}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("negative quota must be InvalidArgument, got %v", err)
	}
}

func TestAdminGetStatsAggregates(t *testing.T) {
	// "accrual" is the ledger kind the meter writes for usage charges (negative).
	fa := &fakeAdmin{users: 7, usersNew: 2, sums: map[string]int64{"topup": 30_000_000, "accrual": -12_000_000}}
	svc := newAdminSvc(fa)
	r, err := svc.AdminGetStats(adminCtx(), &pb.AdminGetStatsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if r.UsersTotal != 7 || r.UsersNew != 2 || r.Days != 30 {
		t.Fatalf("users: %+v", r)
	}
	if r.TopupMicros != 30_000_000 || r.ChargeMicros != 12_000_000 { // charge returned positive
		t.Fatalf("money: %+v", r)
	}
	if fa.lastDays != 30 {
		t.Fatalf("lastDays = %d, want 30", fa.lastDays)
	}
}

func TestAdminGetStatsIncludesFlatCharges(t *testing.T) {
	// Usage charged must include both metered accrual AND daily flat charges.
	fa := &fakeAdmin{
		users: 1, usersNew: 0,
		sums: map[string]int64{
			"topup":   0,
			"accrual": -300_000, // metered usage
			"flat":    -400_000, // flat-plan daily charges
		},
	}
	svc := newAdminSvc(fa)
	r, err := svc.AdminGetStats(adminCtx(), &pb.AdminGetStatsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// ChargeMicros must be the sum of both kinds, returned as positive spend
	if r.ChargeMicros != 700_000 {
		t.Fatalf("ChargeMicros = %d, want 700000 (accrual+flat)", r.ChargeMicros)
	}
}

func TestAdminListAccountsPassthrough(t *testing.T) {
	fa := &fakeAdmin{accounts: []store.AdminAccount{{ID: "a1", Email: "u@x.com", BalanceMicros: 5, ServersCount: 2, CreatedAt: time.Now(), EmailVerified: true}}}
	svc := newAdminSvc(fa)
	r, err := svc.AdminListAccounts(adminCtx(), &pb.AdminListAccountsRequest{})
	if err != nil || len(r.Accounts) != 1 || r.Accounts[0].Email != "u@x.com" {
		t.Fatalf("%+v %v", r, err)
	}
	if !r.Accounts[0].EmailVerified {
		t.Errorf("EmailVerified = false, want true")
	}
}

// TestAdminListAccountsEmailVerifiedFalse verifies an unverified account maps
// to email_verified=false (default zero value passthrough).
func TestAdminListAccountsEmailVerifiedFalse(t *testing.T) {
	fa := &fakeAdmin{accounts: []store.AdminAccount{{ID: "a1", Email: "u@x.com", CreatedAt: time.Now(), EmailVerified: false}}}
	svc := newAdminSvc(fa)
	r, err := svc.AdminListAccounts(adminCtx(), &pb.AdminListAccountsRequest{})
	if err != nil || len(r.Accounts) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Accounts[0].EmailVerified {
		t.Errorf("EmailVerified = true, want false")
	}
}

// TestAdminListAccountsMapsFrozen verifies a frozen account maps
// frozen=true + frozen_reason (admin-ops, slice 3, Task 3), and a
// never-frozen account (FrozenAt nil) maps frozen=false with an empty reason.
func TestAdminListAccountsMapsFrozen(t *testing.T) {
	frozenAt := time.Now()
	fa := &fakeAdmin{accounts: []store.AdminAccount{
		{ID: "a1", Email: "frozen@x.com", CreatedAt: time.Now(), FrozenAt: &frozenAt, FrozenReason: "chargeback fraud"},
		{ID: "a2", Email: "ok@x.com", CreatedAt: time.Now()},
	}}
	svc := newAdminSvc(fa)
	r, err := svc.AdminListAccounts(adminCtx(), &pb.AdminListAccountsRequest{})
	if err != nil || len(r.Accounts) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	byID := map[string]*pb.AdminAccount{}
	for _, a := range r.Accounts {
		byID[a.AccountId] = a
	}
	if a := byID["a1"]; !a.Frozen || a.FrozenReason != "chargeback fraud" {
		t.Errorf("a1 = %+v, want frozen=true reason=%q", a, "chargeback fraud")
	}
	if a := byID["a2"]; a.Frozen || a.FrozenReason != "" {
		t.Errorf("a2 = %+v, want frozen=false reason=\"\"", a)
	}
}

// F5: the legacy system "default" account (empty email, created at boot) must not
// clutter the admin account list.
func TestAdminListAccountsHidesSystemAccount(t *testing.T) {
	fa := &fakeAdmin{accounts: []store.AdminAccount{
		{ID: "default", Email: "", CreatedAt: time.Now()},
		{ID: "a1", Email: "u@x.com", BalanceMicros: 5, ServersCount: 2, CreatedAt: time.Now()},
	}}
	svc := newAdminSvc(fa)
	r, err := svc.AdminListAccounts(adminCtx(), &pb.AdminListAccountsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Accounts) != 1 || r.Accounts[0].AccountId != "a1" {
		t.Fatalf("system 'default' account must be hidden; got %+v", r.Accounts)
	}
}

func TestAdminListServersAndStates(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"a": {ID: "a", State: "running", AccountID: "acc1"},
		"b": {ID: "b", State: "running", AccountID: "acc2"},
		"c": {ID: "c", State: "hibernated", AccountID: "acc1"},
	}}
	fa := &fakeAdmin{emails: map[string]string{"acc1": "u1@x.com"}, roles: map[string]string{adminAcct: "admin"}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 12.4, MSPT: 55, Players: 2, At: time.Unix(100, 0), TickLive: true, TPSSource: serverstats.TPSSourceCore},
		// "b" running but no tick stats:
		"b": {At: time.Unix(100, 0), TickLive: false},
	}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	ctx := adminCtx()

	r, err := svc.AdminListServers(ctx, &pb.AdminListServersRequest{})
	if err != nil || len(r.Servers) != 3 {
		t.Fatalf("servers: %+v %v", r, err)
	}
	byID := map[string]*pb.AdminServer{}
	for _, v := range r.Servers {
		byID[v.Server.Id] = v
	}
	if byID["a"].OwnerEmail != "u1@x.com" || byID["b"].OwnerEmail != "" {
		t.Fatalf("owner emails: %+v", byID)
	}
	if !byID["a"].Live || byID["a"].Tps != 12.4 || byID["a"].Mspt != 55 || byID["a"].Players != 2 {
		t.Fatalf("live metrics for a: %+v", byID["a"])
	}
	if byID["b"].Live || byID["b"].Tps != 0 || byID["b"].Mspt != 0 || byID["b"].Players != 0 || byID["b"].StatsTs != nil {
		t.Fatalf("b has a sample but TickLive=false → must be live=false, tps/mspt/players=0, stats_ts unset: %+v", byID["b"])
	}
	if byID["c"].Live || byID["c"].StatsTs != nil {
		t.Fatalf("c has no sample → live=false, stats_ts unset: %+v", byID["c"])
	}

	st, err := svc.AdminGetStats(ctx, &pb.AdminGetStatsRequest{Days: 7})
	if err != nil || st.ServersTotal != 3 || st.Days != 7 {
		t.Fatalf("stats: %+v %v", st, err)
	}
	if st.ServersByState["running"] != 2 || st.ServersByState["hibernated"] != 1 {
		t.Fatalf("by state: %+v", st.ServersByState)
	}
}

// Live follows TickLive alone — restored to its original behavior after an
// earlier pass in this same review gated it on TPSSource too (overloading a
// field every consumer reads as "tick data exists" with the narrower claim "a
// TPS reading exists", which isn't the same thing: TickLive can be true with
// no TPS reading yet — first poll after start/wake, or any other
// rateTracker.Observe ok=false case). Now that the wire carries tps_source
// directly, that is the consumer's way to tell a real zero from an absence —
// not Live. Mirrors TestGetServerMetricsLiveFollowsTickLiveNotTPSSource for
// the admin listing.
func TestAdminListServersLiveFollowsTickLiveNotTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"a": {ID: "a", State: "running", AccountID: "acc1"}}}
	fa := &fakeAdmin{emails: map[string]string{"acc1": "u1@x.com"}, roles: map[string]string{adminAcct: "admin"}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 0, MSPT: 3.0, Players: 2, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(100, 0)},
	}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.AdminListServers(adminCtx(), &pb.AdminListServersRequest{})
	if err != nil || len(r.Servers) != 1 {
		t.Fatalf("servers: %+v %v", r, err)
	}
	got := r.Servers[0]
	if !got.Live || got.Mspt != 3.0 || got.Players != 2 {
		t.Fatalf("Live must follow TickLive alone, and real MSPT/players must still land: %+v", got)
	}
	if got.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("TpsSource = %v, want UNSPECIFIED", got.TpsSource)
	}
}

// target_tps/mspt_p95/tick_status (honest-tick-metrics Task 4) must ride
// alongside tps/mspt/tps_source in the admin table too — mirrors
// TestGetServerMetricsCarriesTickDetail for AdminListServers.
func TestAdminListServersCarriesTickDetail(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"a": {ID: "a", State: "running", AccountID: "acc1"}}}
	fa := &fakeAdmin{emails: map[string]string{"acc1": "u1@x.com"}, roles: map[string]string{adminAcct: "admin"}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {
			TPS: 17.55, MSPT: 54.3, MSPTp95: 59.6, TargetTPS: 20, TickStatus: "lagging",
			TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(100, 0),
		},
	}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	r, err := svc.AdminListServers(adminCtx(), &pb.AdminListServersRequest{})
	if err != nil || len(r.Servers) != 1 {
		t.Fatalf("servers: %+v %v", r, err)
	}
	got := r.Servers[0]
	if got.TargetTps != 20 || got.MsptP95 != 59.6 || got.TickStatus != "lagging" {
		t.Fatalf("tick detail not carried: targetTps=%v msptP95=%v tickStatus=%q", got.TargetTps, got.MsptP95, got.TickStatus)
	}
}

func TestAdminListNodes(t *testing.T) {
	// Seed 2 nodes and servers on them. Verify per-node server counts and
	// that non-admin is rejected.
	nodes := []store.Node{
		{ID: "na-1", Region: "na", State: "active", Role: "baseline", Provider: "hetzner"},
		{ID: "eu-burst-1", Region: "eu", State: "active", Role: "burst", Provider: "do", CostPerHourMicros: 230_000},
	}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", State: "running", NodeID: "na-1"},
		"s2": {ID: "s2", State: "hibernated", NodeID: "na-1"},     // excluded from running count
		"s3": {ID: "s3", State: "install_failed", NodeID: "na-1"}, // excluded from running count
		"s4": {ID: "s4", State: "starting", NodeID: "eu-burst-1"}, // counts as running
	}}
	fa := &fakeAdmin{nodes: nodes, roles: map[string]string{adminAcct: "admin"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	// Non-admin rejected.
	if _, err := svc.AdminListNodes(platformCtx("acc-user"), &pb.AdminListNodesRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin: want PermissionDenied, got %v", err)
	}

	r, err := svc.AdminListNodes(adminCtx(), &pb.AdminListNodesRequest{})
	if err != nil {
		t.Fatalf("AdminListNodes: %v", err)
	}
	if len(r.Nodes) != 2 {
		t.Fatalf("nodes count = %d, want 2", len(r.Nodes))
	}
	byID := map[string]*pb.AdminNode{}
	for _, n := range r.Nodes {
		byID[n.Id] = n
	}
	na := byID["na-1"]
	if na == nil {
		t.Fatal("na-1 missing from response")
	}
	if na.ServersTotal != 3 {
		t.Errorf("na-1 ServersTotal = %d, want 3", na.ServersTotal)
	}
	if na.RunningServers != 1 { // only s1 (running); s2=hibernated, s3=install_failed are excluded
		t.Errorf("na-1 RunningServers = %d, want 1", na.RunningServers)
	}
	eu := byID["eu-burst-1"]
	if eu == nil {
		t.Fatal("eu-burst-1 missing from response")
	}
	if eu.ServersTotal != 1 {
		t.Errorf("eu-burst-1 ServersTotal = %d, want 1", eu.ServersTotal)
	}
	if eu.RunningServers != 1 { // s4=starting counts as running
		t.Errorf("eu-burst-1 RunningServers = %d, want 1", eu.RunningServers)
	}
	if eu.CostPerHourMicros != 230_000 {
		t.Errorf("eu-burst-1 CostPerHourMicros = %d, want 230000", eu.CostPerHourMicros)
	}
}

func TestAdminFleetSpendDisabled(t *testing.T) {
	// When fleet is nil (autoscaling disabled), Enabled must be false.
	svc := newAdminSvc(&fakeAdmin{})
	// svc.fleet is nil by default.

	r, err := svc.AdminFleetSpend(adminCtx(), &pb.AdminFleetSpendRequest{})
	if err != nil {
		t.Fatalf("AdminFleetSpend (disabled): %v", err)
	}
	if r.Enabled {
		t.Error("Enabled must be false when fleet manager is nil")
	}
	if r.RunRateMicrosPerHour != 0 || r.ProjectedMonthMicros != 0 || r.ActiveBurstNodes != 0 {
		t.Errorf("disabled response must be zero: %+v", r)
	}

	// Non-admin rejected.
	if _, err := svc.AdminFleetSpend(platformCtx("acc-user"), &pb.AdminFleetSpendRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-admin: want PermissionDenied, got %v", err)
	}
}
