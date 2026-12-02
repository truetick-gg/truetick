package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type fakeAuth struct {
	users              map[string]store.User
	lastCredit         int64             // records signupCreditMicros from the last CreateUserAccount call
	lastReferral       string            // records referralSource from the last CreateUserAccount call
	lastReferralCode   string            // records referralCode from the last CreateUserAccount call
	lastMaxPerReferrer int               // records maxPerReferrer from the last CreateUserAccount call
	tokens             map[string]string // verify token -> email (issued on signup/resend)
	verified           map[string]bool   // accountID -> email-verified
	epochs             map[string]int64  // accountID -> session epoch (bumps on password change)
	lastBonus          int64             // records refereeBonusMicros from the last VerifyEmailByToken call
	resetTokens        map[string]string // reset token -> email (issued by SetPasswordResetToken)
	changeTokens       map[string]string // email-change token -> email (issued by RequestEmailChange); email == accountID's pending new address
	changeAccount      map[string]string // email-change token -> accountID (issued by RequestEmailChange)
	touchedLogins      []string          // user IDs passed to TouchUserLogin, in call order
	lastUTM            store.SignupUTM   // utm passed to the last SetSignupUTM call
	utmCalls           int               // SetSignupUTM call count
	utmErr             error             // returned by SetSignupUTM when set
}

func (f *fakeAuth) SetSignupUTM(_ context.Context, _ string, utm store.SignupUTM) error {
	f.utmCalls++
	f.lastUTM = utm
	return f.utmErr
}

func (f *fakeAuth) CreateUserAccount(_ context.Context, email, hash string, signupCreditMicros int64, referralSource string, referralCode string, maxPerReferrer int) (string, string, string, error) {
	f.lastCredit = signupCreditMicros
	f.lastReferral = referralSource
	f.lastReferralCode = referralCode
	f.lastMaxPerReferrer = maxPerReferrer
	if _, ok := f.users[email]; ok {
		return "", "", "", store.ErrEmailTaken
	}
	acc := "acct_" + email
	uid := "u_" + email
	f.users[email] = store.User{ID: uid, Email: email, PasswordHash: hash, AccountID: acc, Role: "user"}
	token := "verify_" + email
	if f.tokens != nil {
		f.tokens[token] = email
	}
	return acc, uid, token, nil
}
func (f *fakeAuth) GetUserByEmail(_ context.Context, email string) (store.User, error) {
	u, ok := f.users[email]
	if !ok {
		return store.User{}, errors.New("not found")
	}
	return u, nil
}
func (f *fakeAuth) EmailVerified(_ context.Context, accountID string) (bool, error) {
	if f.verified == nil {
		return false, nil
	}
	return f.verified[accountID], nil
}
func (f *fakeAuth) VerifyEmailByToken(_ context.Context, token string, refereeBonusMicros int64) (store.User, error) {
	f.lastBonus = refereeBonusMicros
	if f.tokens == nil {
		return store.User{}, store.ErrInvalidToken
	}
	email, ok := f.tokens[token]
	if !ok {
		return store.User{}, store.ErrInvalidToken
	}
	u := f.users[email]
	u.EmailVerified = true
	f.users[email] = u
	delete(f.tokens, token) // one-time
	if f.verified != nil {
		f.verified[u.AccountID] = true
	}
	return store.User{ID: u.ID, AccountID: u.AccountID, Email: u.Email, Role: u.Role, EmailVerified: true}, nil
}
func (f *fakeAuth) SetVerifyToken(_ context.Context, email, token string) error {
	if f.tokens == nil {
		f.tokens = map[string]string{}
	}
	f.tokens[token] = email
	return nil
}
func (f *fakeAuth) GetUserByAccount(_ context.Context, accountID string) (store.User, error) {
	for _, u := range f.users {
		if u.AccountID == accountID {
			return u, nil
		}
	}
	return store.User{}, errors.New("not found")
}
func (f *fakeAuth) UpdateUserPassword(_ context.Context, accountID, hash string) error {
	for email, u := range f.users {
		if u.AccountID == accountID {
			u.PasswordHash = hash
			f.users[email] = u
			if f.epochs == nil {
				f.epochs = map[string]int64{}
			}
			f.epochs[accountID]++ // mirror password_changed_at bumping the epoch
			return nil
		}
	}
	return errors.New("not found")
}

// TouchUserLogin mirrors store.Store.TouchUserLogin: records the call (so
// tests can assert whether/which user was stamped) and, if the id matches a
// seeded user, sets its LastLoginAt — same no-op-on-unknown-id semantics as
// the real UPDATE ... WHERE id = $1.
func (f *fakeAuth) TouchUserLogin(_ context.Context, userID string) error {
	f.touchedLogins = append(f.touchedLogins, userID)
	for email, u := range f.users {
		if u.ID == userID {
			ts := time.Now()
			u.LastLoginAt = &ts
			f.users[email] = u
			break
		}
	}
	return nil
}

func (f *fakeAuth) AccountSecurity(_ context.Context, accountID string) (string, int64, error) {
	for _, u := range f.users {
		if u.AccountID == accountID {
			return u.Role, f.epochs[accountID], nil
		}
	}
	return "", 0, errors.New("not found")
}

// SetPasswordResetToken mirrors store.Store.SetPasswordResetToken: found=false
// (no error) when the email isn't registered — anti-enumeration.
func (f *fakeAuth) SetPasswordResetToken(_ context.Context, email, token string, _ time.Time) (bool, error) {
	if _, ok := f.users[email]; !ok {
		return false, nil
	}
	if f.resetTokens == nil {
		f.resetTokens = map[string]string{}
	}
	f.resetTokens[token] = email
	return true, nil
}

// ResetPassword mirrors store.Store.ResetPassword: consumes the token
// (single-use) and bumps the session epoch, same as UpdateUserPassword.
func (f *fakeAuth) ResetPassword(_ context.Context, token, hash string) error {
	email, ok := f.resetTokens[token]
	if !ok {
		return store.ErrInvalidToken
	}
	u := f.users[email]
	u.PasswordHash = hash
	f.users[email] = u
	if f.epochs == nil {
		f.epochs = map[string]int64{}
	}
	f.epochs[u.AccountID]++
	delete(f.resetTokens, token)
	return nil
}

// RequestEmailChange mirrors store.Store.RequestEmailChange: stages a
// pending new email under the token, without touching the live email.
func (f *fakeAuth) RequestEmailChange(_ context.Context, accountID, newEmail, token string, _ time.Time) error {
	if f.changeTokens == nil {
		f.changeTokens = map[string]string{}
		f.changeAccount = map[string]string{}
	}
	f.changeTokens[token] = newEmail
	f.changeAccount[token] = accountID
	return nil
}

// ConfirmEmailChange mirrors store.Store.ConfirmEmailChange: consumes the
// token (single-use), switches the live email, marks it verified, and bumps
// the session epoch — unless the staged address was taken by someone else
// in the meantime (store.ErrEmailTaken), in which case the token is left
// intact (mirrors the real store's rolled-back transaction).
func (f *fakeAuth) ConfirmEmailChange(_ context.Context, token string) (string, error) {
	accountID, ok := f.changeAccount[token]
	if !ok {
		return "", store.ErrInvalidToken
	}
	newEmail := f.changeTokens[token]
	for email, u := range f.users {
		if u.AccountID != accountID && email == newEmail {
			return "", store.ErrEmailTaken
		}
	}
	var oldEmail string
	var u store.User
	for email, cand := range f.users {
		if cand.AccountID == accountID {
			oldEmail, u = email, cand
			break
		}
	}
	if oldEmail == "" {
		return "", store.ErrInvalidToken
	}
	delete(f.users, oldEmail)
	u.Email = newEmail
	u.EmailVerified = true
	f.users[newEmail] = u
	if f.verified != nil {
		f.verified[accountID] = true
	}
	if f.epochs == nil {
		f.epochs = map[string]int64{}
	}
	f.epochs[accountID]++
	delete(f.changeTokens, token)
	delete(f.changeAccount, token)
	return accountID, nil
}

// fakeMailer records Send calls for assertions; no network. err, when set,
// makes Send fail (e.g. to exercise a "mailer failure must not propagate"
// path) while still recording the attempted send.
type fakeMailer struct {
	sent []sentMail
	err  error
}
type sentMail struct{ to, subject, body, html string }

func (m *fakeMailer) Send(to, subject, textBody, htmlBody string) error {
	m.sent = append(m.sent, sentMail{to, subject, textBody, htmlBody})
	return m.err
}

func newAuthSvc(fa *fakeAuth) *Service {
	return NewService(&fakeCache{m: nil}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

func TestSignupAndLogin(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	ctx := context.Background()

	r, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"})
	if err != nil || r.AccountId == "" {
		t.Fatalf("signup: %+v %v", r, err)
	}
	if r.Role != "user" {
		t.Fatalf("signup role = %q, want %q", r.Role, "user")
	}
	// stored hash must be a bcrypt of the password
	if bcrypt.CompareHashAndPassword([]byte(fa.users["a@x.com"].PasswordHash), []byte("password1")) != nil {
		t.Fatal("password not bcrypt-hashed")
	}
	// duplicate -> AlreadyExists
	if _, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("dup signup code = %v", status.Code(err))
	}
	// short password -> InvalidArgument
	if _, err := svc.Signup(ctx, &pb.SignupRequest{Email: "b@x.com", Password: "short"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("short pw code = %v", status.Code(err))
	}
	// login ok; seed a non-default role first to pin that Login passes the
	// stored role through rather than hardcoding "user"
	u := fa.users["a@x.com"]
	u.Role = "admin"
	fa.users["a@x.com"] = u
	lr, err := svc.Login(ctx, &pb.LoginRequest{Email: "a@x.com", Password: "password1"})
	if err != nil || lr.AccountId != r.AccountId {
		t.Fatalf("login: %+v %v", lr, err)
	}
	if lr.Role != "admin" {
		t.Fatalf("login role = %q, want %q", lr.Role, "admin")
	}
	// login wrong password -> Unauthenticated
	if _, err := svc.Login(ctx, &pb.LoginRequest{Email: "a@x.com", Password: "nope"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("bad login code = %v", status.Code(err))
	}
}

// TestLoginUserId checks that Login populates AuthResponse.UserId.
func TestLoginUserId(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", PasswordHash: string(mustHash("pass123")), AccountID: "acct_a", Role: "user"},
	}}
	svc := newAuthSvc(fa)
	r, err := svc.Login(context.Background(), &pb.LoginRequest{Email: "a@x.com", Password: "pass123"})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if r.UserId != "u_a" {
		t.Fatalf("Login.UserId = %q, want %q", r.UserId, "u_a")
	}
}

// TestLoginStampsLastLoginAt proves a successful Login stamps last_login_at
// for the authenticated user — the rebalancer's "owner recently active"
// signal (spec 2026-07-28-node-rebalance, task 8).
func TestLoginStampsLastLoginAt(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", PasswordHash: string(mustHash("pass123")), AccountID: "acct_a", Role: "user"},
	}}
	svc := newAuthSvc(fa)
	if _, err := svc.Login(context.Background(), &pb.LoginRequest{Email: "a@x.com", Password: "pass123"}); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(fa.touchedLogins) != 1 || fa.touchedLogins[0] != "u_a" {
		t.Fatalf("touchedLogins = %v, want [u_a]", fa.touchedLogins)
	}
	if fa.users["a@x.com"].LastLoginAt == nil {
		t.Fatal("user's LastLoginAt still nil after a successful login")
	}
}

// TestFailedLoginDoesNotStampLastLoginAt proves a wrong password never counts
// as owner activity — otherwise a password brute-force would look like the
// owner being active and defeat the rebalance signal's purpose.
func TestFailedLoginDoesNotStampLastLoginAt(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{
		"a@x.com": {ID: "u_a", Email: "a@x.com", PasswordHash: string(mustHash("pass123")), AccountID: "acct_a", Role: "user"},
	}}
	svc := newAuthSvc(fa)
	if _, err := svc.Login(context.Background(), &pb.LoginRequest{Email: "a@x.com", Password: "WRONG"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong password code = %v, want Unauthenticated", status.Code(err))
	}
	if len(fa.touchedLogins) != 0 {
		t.Fatalf("touchedLogins = %v, want none after a failed login", fa.touchedLogins)
	}
	// Unknown user must equally not stamp anything (no user to stamp, and no
	// enumeration side-channel through this metric either).
	if _, err := svc.Login(context.Background(), &pb.LoginRequest{Email: "nobody@x.com", Password: "whatever"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown user code = %v, want Unauthenticated", status.Code(err))
	}
	if len(fa.touchedLogins) != 0 {
		t.Fatalf("touchedLogins = %v, want none after an unknown-user login attempt", fa.touchedLogins)
	}
}

// TestSignupUserId checks that Signup populates AuthResponse.UserId.
func TestSignupUserId(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	r, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "b@x.com", Password: "password1"})
	if err != nil {
		t.Fatalf("Signup: %v", err)
	}
	if r.UserId == "" {
		t.Fatal("Signup.UserId is empty, want non-empty")
	}
	// fakeAuth sets uid = "u_" + email
	if r.UserId != "u_b@x.com" {
		t.Fatalf("Signup.UserId = %q, want %q", r.UserId, "u_b@x.com")
	}
}

// TestUserSecurity checks the self-gated UserSecurity RPC.
func TestUserSecurity(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)

	// Seed fakeMembers with a known user security profile.
	fm := svc.members.(*fakeMembers)
	fm.userSecurityData = map[string]fakeUserSecurity{
		"u1": {role: "member", epoch: 42},
	}

	// Self-access: userCtx("acc", "u1") requesting UserId="u1" → OK.
	resp, err := svc.UserSecurity(userCtx("acc", "u1"), &pb.UserSecurityRequest{UserId: "u1"})
	if err != nil {
		t.Fatalf("UserSecurity self: %v", err)
	}
	if resp.Role != "member" || resp.SessionEpoch != 42 {
		t.Fatalf("UserSecurity self: got role=%q epoch=%d, want member/42", resp.Role, resp.SessionEpoch)
	}

	// Cross-user: userCtx("acc", "u1") requesting UserId="u2" → PermissionDenied.
	if _, err := svc.UserSecurity(userCtx("acc", "u1"), &pb.UserSecurityRequest{UserId: "u2"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("UserSecurity cross-user: got %v, want PermissionDenied", status.Code(err))
	}

	// No x-user-id (ownerCtx only) → PermissionDenied.
	if _, err := svc.UserSecurity(ownerCtx("acc"), &pb.UserSecurityRequest{UserId: "u1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("UserSecurity no-user-id: got %v, want PermissionDenied", status.Code(err))
	}
}

// TestUserSecurityEmailVerified: the panel's cookie carries emailVerified from
// login time, so a user who verified on another device kept the "verify your
// email" banner until the cookie expired (UI/UX audit 2026-09-23, item F).
// UserSecurity now reports the live flag, with explicit presence.
func TestUserSecurityEmailVerified(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	fm := svc.members.(*fakeMembers)
	fm.userSecurityData = map[string]fakeUserSecurity{
		"u1": {role: "user", epoch: 1, verified: true},
		"u2": {role: "user", epoch: 1, verified: false},
	}
	for _, tc := range []struct {
		user string
		want bool
	}{{"u1", true}, {"u2", false}} {
		resp, err := svc.UserSecurity(userCtx("acc", tc.user), &pb.UserSecurityRequest{UserId: tc.user})
		if err != nil {
			t.Fatalf("%s: %v", tc.user, err)
		}
		if resp.EmailVerified == nil || *resp.EmailVerified != tc.want {
			t.Fatalf("%s: email_verified = %v, want present and %v", tc.user, resp.EmailVerified, tc.want)
		}
	}
}

func TestSignupForwardsReferral(t *testing.T) {
	svc, _ := newAlertSvc()
	fa := svc.auth.(*fakeAuth)
	_, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "a@b.com", Password: "password1", ReferralSource: "reddit"})
	if err != nil {
		t.Fatal(err)
	}
	if fa.lastReferral != "reddit" {
		t.Fatalf("referral forwarded = %q, want reddit", fa.lastReferral)
	}
}

// TestCleanUTM: tags normalize to lowercase slugs instead of being dropped;
// only a result over maxUTMLen is discarded.
func TestCleanUTM(t *testing.T) {
	for in, want := range map[string]string{
		"google":                "google",
		" Google ":              "google",
		"spring sale":           "spring-sale", // URLSearchParams decodes "+" to a space
		"brand | exact":         "brand-exact", // ad-platform macro output
		"<script>":              "script",
		"ok_1.2~x":              "ok_1.2~x",
		"--":                    "",
		strings.Repeat("a", 64): strings.Repeat("a", 64),
		strings.Repeat("a", 65): "",
	} {
		if got := cleanUTM(in); got != want {
			t.Errorf("cleanUTM(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSignupForwardsCleanUTM: tags reach the store normalized, and an
// oversized one is dropped field by field, never an error.
func TestSignupForwardsCleanUTM(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	_, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "a@x.com", Password: "password1",
		UtmSource: " google ", UtmMedium: "cpc", UtmCampaign: "test-2026-10"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (store.SignupUTM{Source: "google", Medium: "cpc", Campaign: "test-2026-10"}); fa.lastUTM != want {
		t.Fatalf("utm = %+v, want %+v", fa.lastUTM, want)
	}

	_, err = svc.Signup(context.Background(), &pb.SignupRequest{Email: "b@x.com", Password: "password1",
		UtmSource: "Reddit", UtmMedium: strings.Repeat("a", 65), UtmCampaign: "spring sale"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (store.SignupUTM{Source: "reddit", Campaign: "spring-sale"}); fa.lastUTM != want {
		t.Fatalf("utm = %+v, want %+v (junk dropped)", fa.lastUTM, want)
	}
}

// TestSignupSurvivesUTMStoreError: attribution is best-effort — a store
// failure is logged and the account is still created.
func TestSignupSurvivesUTMStoreError(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}, utmErr: errors.New("db down")}
	svc := newAuthSvc(fa)
	resp, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "a@x.com", Password: "password1", UtmSource: "google"})
	if err != nil {
		t.Fatalf("signup failed on utm store error: %v", err)
	}
	if resp.AccountId == "" || fa.utmCalls != 1 {
		t.Fatalf("account %q, utm calls %d", resp.AccountId, fa.utmCalls)
	}
}

// TestSignupThreadsReferralMaxPerReferrer checks that Signup forwards the
// service's configured referral cap (SetReferralConfig) into CreateUserAccount
// as maxPerReferrer, and that an absent referral_code forwards as "" (a no-op
// inbound attach).
func TestSignupThreadsReferralMaxPerReferrer(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	svc.SetReferralConfig(0, 20)

	if _, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "a@x.com", Password: "password1"}); err != nil {
		t.Fatal(err)
	}
	if fa.lastMaxPerReferrer != 20 {
		t.Fatalf("lastMaxPerReferrer = %d, want 20", fa.lastMaxPerReferrer)
	}
	if fa.lastReferralCode != "" {
		t.Fatalf("lastReferralCode = %q, want empty (no referral_code on the request)", fa.lastReferralCode)
	}
}

// TestSignupForwardsReferralCode confirms the wired SignupRequest.referral_code
// field reaches CreateUserAccount unchanged (the inbound-attach path).
func TestSignupForwardsReferralCode(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	svc.SetReferralConfig(0, 20)

	if _, err := svc.Signup(context.Background(), &pb.SignupRequest{Email: "b@x.com", Password: "password1", ReferralCode: "ABCD1234"}); err != nil {
		t.Fatal(err)
	}
	if fa.lastReferralCode != "ABCD1234" {
		t.Fatalf("lastReferralCode = %q, want ABCD1234", fa.lastReferralCode)
	}
}

func TestGetAccountSecurity(t *testing.T) {
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := newAuthSvc(fa)
	ctx := context.Background()

	r, err := svc.Signup(ctx, &pb.SignupRequest{Email: "a@x.com", Password: "password1"})
	if err != nil {
		t.Fatalf("signup: %v", err)
	}
	acc := r.AccountId

	// Caller may read its OWN role + epoch.
	sec, err := svc.GetAccountSecurity(ownerCtx(acc), &pb.GetAccountSecurityRequest{AccountId: acc})
	if err != nil {
		t.Fatalf("GetAccountSecurity: %v", err)
	}
	if sec.Role != "user" {
		t.Fatalf("role = %q, want user", sec.Role)
	}
	epoch0 := sec.SessionEpoch

	// Changing the password bumps the epoch (so old cookies become stale).
	if _, err := svc.ChangePassword(ownerCtx(acc), &pb.ChangePasswordRequest{AccountId: acc, CurrentPassword: "password1", NewPassword: "password2"}); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	sec2, err := svc.GetAccountSecurity(ownerCtx(acc), &pb.GetAccountSecurityRequest{AccountId: acc})
	if err != nil {
		t.Fatalf("GetAccountSecurity #2: %v", err)
	}
	if sec2.SessionEpoch == epoch0 {
		t.Fatalf("epoch did not change after password change (still %d)", epoch0)
	}

	// Cross-account probing is denied: caller != requested account.
	if _, err := svc.GetAccountSecurity(ownerCtx("other"), &pb.GetAccountSecurityRequest{AccountId: acc}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("cross-account code = %v, want PermissionDenied", status.Code(err))
	}
	// Missing caller -> PermissionDenied.
	if _, err := svc.GetAccountSecurity(ctx, &pb.GetAccountSecurityRequest{AccountId: acc}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no-caller code = %v, want PermissionDenied", status.Code(err))
	}
}

func TestUserSecurityReturnsMemberRole(t *testing.T) {
	s := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-1": {"user-1": "member"}},
		userSecurityData: map[string]fakeUserSecurity{"user-1": {role: "user", epoch: 7}},
	}}
	resp, err := s.UserSecurity(userCtx("acc-1", "user-1"),
		&pb.UserSecurityRequest{UserId: "user-1", AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("UserSecurity: %v", err)
	}
	if resp.MemberRole == nil {
		t.Fatalf("MemberRole = nil (absent), want present")
	}
	if resp.GetMemberRole() != "member" {
		t.Fatalf("MemberRole = %q, want member", resp.GetMemberRole())
	}
	if resp.SessionEpoch != 7 {
		t.Fatalf("SessionEpoch = %d, want 7", resp.SessionEpoch)
	}
}

// A user who is not a member of the requested account gets "", not an error —
// the panel uses this to drop a stale cookie, and an error would be a 500 loop.
func TestUserSecurityUnknownAccountGivesEmptyRole(t *testing.T) {
	s := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-1": {"user-1": "member"}},
		userSecurityData: map[string]fakeUserSecurity{"user-1": {role: "user", epoch: 7}},
	}}
	resp, err := s.UserSecurity(userCtx("acc-1", "user-1"),
		&pb.UserSecurityRequest{UserId: "user-1", AccountId: "acc-OTHER"})
	if err != nil {
		t.Fatalf("UserSecurity: %v", err)
	}
	if resp.MemberRole == nil {
		t.Fatalf("MemberRole = nil (absent), want present-and-empty (checked, not a member)")
	}
	if resp.GetMemberRole() != "" {
		t.Fatalf("MemberRole = %q, want empty", resp.GetMemberRole())
	}
}

// A caller that doesn't ask about a specific account (AccountId == "") gets
// member_role ABSENT, not present-and-empty — "we didn't check" must never be
// indistinguishable from "checked, and you're not a member" (the latter is
// what drives the panel's reauth-on-empty-membership logout).
func TestUserSecurityNoAccountIdLeavesMemberRoleAbsent(t *testing.T) {
	s := &Service{members: &fakeMembers{
		userSecurityData: map[string]fakeUserSecurity{"user-1": {role: "user", epoch: 7}},
	}}
	resp, err := s.UserSecurity(userCtx("acc-1", "user-1"), &pb.UserSecurityRequest{UserId: "user-1"})
	if err != nil {
		t.Fatalf("UserSecurity: %v", err)
	}
	if resp.MemberRole != nil {
		t.Fatalf("MemberRole = %q, want nil (absent)", resp.GetMemberRole())
	}
}
