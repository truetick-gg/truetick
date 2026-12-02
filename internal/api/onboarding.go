package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// mintedAuth is the result of a successful signup or login that also mints a
// CLI key. The Secret is a full ttk_… token (show once; caller must persist).
type mintedAuth struct {
	Secret        string
	AccountID     string
	Email         string
	EmailVerified bool
}

// signupAndMintKey creates an account (reusing the exact validation and
// CreateUserAccount + verification-email logic from Signup) and mints a ttk_
// key for it carrying every scope (AllScopes) — full reach over the public
// API, not a least-privilege key. Used by the unauthenticated public signup
// endpoint — the account was just created by this call, so minting its first
// key needs no separate authorization.
func (s *Service) signupAndMintKey(ctx context.Context, email, password, ref, keyName string) (*mintedAuth, error) {
	if ServiceClosing {
		return nil, closedForShutdown("sign-ups")
	}
	// Validate + canonicalize FIRST (same order and same helper as Signup): this
	// is a second door into the same identity table, so it has to agree with the
	// panel about which account an address means. A malformed address is also the
	// header-injection source for the verification email — rejected at the door.
	email, err := canonicalEmail(email)
	if err != nil {
		return nil, err
	}
	if len(password) < 8 {
		return nil, status.Error(codes.InvalidArgument, "password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("signupAndMintKey: hash: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	ref = strings.TrimSpace(ref)
	if rs := []rune(ref); len(rs) > maxReferralLen {
		ref = string(rs[:maxReferralLen])
	}
	// referral_code is not yet exposed on this endpoint (lands in a later task);
	// pass "" for now — a no-op inbound attach — while still threading the
	// configured per-referrer cap through.
	acc, _, token, err := s.auth.CreateUserAccount(ctx, email, string(hash), s.signupCredit(), ref, "", s.referralMaxPerReferrer)
	if errors.Is(err, store.ErrEmailTaken) {
		return nil, status.Error(codes.AlreadyExists, "email already registered")
	}
	if err != nil {
		log.Printf("signupAndMintKey: create account %q: %v", email, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.compNewAccount(ctx, acc)
	// Send the verification email when a mailer is configured (no-op otherwise,
	// same behaviour as Signup). A send failure is logged but does not fail the
	// signup — the user can request a resend.
	s.sendVerification(email, token)
	secret, err := s.mintCliKey(ctx, acc, keyName)
	if err != nil {
		return nil, err
	}
	return &mintedAuth{Secret: secret, AccountID: acc, Email: email, EmailVerified: false}, nil
}

// loginAndMintKey verifies credentials in constant time (no enumeration: the
// same Unauthenticated code is returned for an unknown email and a wrong
// password) and mints a ttk_ key using AllScopes for an account the user OWNS.
// Used by the unauthenticated public login endpoint (--password / CI).
//
// The key acts for the whole account (x-actor-kind=account passes every owner
// gate, caller.go), so it is minted only where the user holds an owner
// membership row — never on users.account_id alone. That "home" column is not
// touched when a co-owner removes or demotes the account's creator (only
// account_members is), so trusting it handed a removed creator owner power back.
func (s *Service) loginAndMintKey(ctx context.Context, email, password, keyName string) (*mintedAuth, error) {
	u, err := s.auth.GetUserByEmail(ctx, lookupEmail(email))
	hash := dummyHash
	if err == nil {
		hash = []byte(u.PasswordHash)
	}
	// Always run the bcrypt compare (real hash if the user exists, dummy
	// otherwise) before deciding — same timing-equalization as Login.
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid email or password")
	}
	// Same last_login_at stamp as the RPC Login door (authrpc.go) — this is
	// the CLI/onboarding login door, and the rebalance signal must not go
	// blind for an owner who only ever authenticates through the CLI. A write
	// failure here is a metric miss, not an auth failure, so it's logged and
	// swallowed.
	if terr := s.auth.TouchUserLogin(ctx, u.ID); terr != nil {
		log.Printf("TouchUserLogin: %q: %v", u.ID, terr)
	}
	accountID, err := s.ownedLoginAccount(ctx, u)
	if err != nil {
		return nil, err
	}
	secret, err := s.mintCliKey(ctx, accountID, keyName)
	if err != nil {
		return nil, err
	}
	return &mintedAuth{
		Secret:        secret,
		AccountID:     accountID,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
	}, nil
}

// ownedLoginAccount picks the account a password login mints its key for: the
// home account while the user still owns it — everyone except a creator who was
// since removed or demoted there — else the first account they own
// (AccountsForUser lists memberships in join order). A user who owns no account
// gets FailedPrecondition. It runs only after the password check, so the
// refusal tells nothing to a caller who lacks the password.
func (s *Service) ownedLoginAccount(ctx context.Context, u store.User) (string, error) {
	role, err := s.members.Membership(ctx, u.AccountID, u.ID)
	if err != nil {
		log.Printf("loginAndMintKey: membership %q in %q: %v", u.ID, u.AccountID, err)
		return "", status.Error(codes.Internal, "internal error")
	}
	if role == "owner" {
		return u.AccountID, nil
	}
	accounts, err := s.members.AccountsForUser(ctx, u.ID)
	if err != nil {
		log.Printf("loginAndMintKey: accounts for %q: %v", u.ID, err)
		return "", status.Error(codes.Internal, "internal error")
	}
	for _, a := range accounts {
		if a.Role == "owner" {
			return a.AccountID, nil
		}
	}
	return "", status.Error(codes.FailedPrecondition, "you are not an owner of any account; CLI keys are issued only to account owners")
}

// cliKeyPrefix starts the name of every key the CLI doors mint ("cli@signup",
// "cli@login", "cli@device"). Only keys under it are revoked automatically to
// keep an account under maxApiKeysPerAccount. The name is the only mark a key
// carries, so a dashboard key the owner named "cli@…" counts as a CLI key too;
// any other key the owner made is never revoked on their behalf.
const cliKeyPrefix = "cli@"

// mintCliKey mints a ttk_ key scoped to AllScopes for the given account. It is
// the single minting point for the signup, password-login and device-approval
// paths. Every key it mints is named under cliKeyPrefix, the only mark that lets
// makeRoomForCliKey revoke it later: a name without the prefix is put under it,
// and an empty one becomes "cli@cli".
//
// It holds the account to maxApiKeysPerAccount active keys — the cap the
// CreateApiKey RPC enforces — by first revoking the CLI-minted keys that have
// gone unused longest when the account is at the cap (makeRoomForCliKey).
// That makes room for CLI mints only. The RPC revokes nothing, so once CLI keys
// fill the cap it refuses a named dashboard key until the owner revokes a key.
func (s *Service) mintCliKey(ctx context.Context, accountID, name string) (string, error) {
	if name == "" {
		name = "cli"
	}
	if !strings.HasPrefix(name, cliKeyPrefix) {
		name = cliKeyPrefix + name
	}
	if err := s.makeRoomForCliKey(ctx, accountID); err != nil {
		return "", err
	}
	_, secret, _, err := s.apiKeys.CreateApiKey(ctx, accountID, name, AllScopes)
	if err != nil {
		log.Printf("mintCliKey: account %q: %v", accountID, err)
		return "", status.Error(codes.Internal, "internal error")
	}
	return secret, nil
}

// makeRoomForCliKey frees enough slots under maxApiKeysPerAccount for one more
// key by revoking CLI-minted keys, stalest first. Staleness is the last use, or
// the creation for a key never used, so a long-lived key still in use (a CI
// secret, a workstation) outlives a newer one nobody touched. An account already
// over the cap — CLI keys minted before this check existed — is trimmed back in
// one go. When there are not enough CLI keys to get under the cap (the owner's
// own keys fill it), nothing is revoked and the mint is refused with the RPC's
// cap error, the text docs-site errors.mdx documents.
//
// CLI mints racing at the cap all list the same keys and pick the same stalest
// ones. Every revoke after the first finds its key already revoked
// (ErrApiKeyNotFound) and carries on, since the slot is free either way, and
// every racing mint still inserts its key. N racing mints can therefore leave
// the account up to N-1 keys over the cap until the next CLI mint trims it. The
// RPC has the same check-then-insert window. A strict cap would need the count,
// the revokes and the insert in one transaction under a per-account lock
// (SELECT ... FOR UPDATE on the account row, or pg_advisory_xact_lock).
func (s *Service) makeRoomForCliKey(ctx context.Context, accountID string) error {
	keys, err := s.apiKeys.ListApiKeys(ctx, accountID)
	if err != nil {
		log.Printf("mintCliKey: list keys of %q: %v", accountID, err)
		return status.Error(codes.Internal, "internal error")
	}
	active := 0
	var cliKeys []store.ApiKey
	for _, k := range keys {
		if k.Revoked {
			continue
		}
		active++
		if strings.HasPrefix(k.Name, cliKeyPrefix) {
			cliKeys = append(cliKeys, k)
		}
	}
	excess := active + 1 - maxApiKeysPerAccount
	if excess <= 0 {
		return nil
	}
	if excess > len(cliKeys) {
		return status.Errorf(codes.ResourceExhausted, "api key limit reached (max %d per account); revoke an unused key first", maxApiKeysPerAccount)
	}
	slices.SortStableFunc(cliKeys, func(a, b store.ApiKey) int {
		return lastActivity(a).Compare(lastActivity(b))
	})
	for _, k := range cliKeys[:excess] {
		err := s.apiKeys.RevokeApiKey(ctx, accountID, k.ID)
		if err != nil && !errors.Is(err, store.ErrApiKeyNotFound) {
			log.Printf("mintCliKey: revoke stale key %q of %q: %v", k.ID, accountID, err)
			return status.Error(codes.Internal, "internal error")
		}
		// revoked_at does not say who revoked a key; this line is the only trail
		// that the platform did, not the owner.
		if err == nil {
			log.Printf("mintCliKey: revoked idle key %q (%q, last active %s) of %q to stay under the %d-key cap",
				k.ID, k.Name, lastActivity(k).UTC().Format(time.RFC3339), accountID, maxApiKeysPerAccount)
		}
	}
	return nil
}

// lastActivity is when a key was last used, or when it was minted if it never was.
func lastActivity(k store.ApiKey) time.Time {
	if k.LastUsedAt != nil && k.LastUsedAt.After(k.CreatedAt) {
		return *k.LastUsedAt
	}
	return k.CreatedAt
}

// ── HTTP request / response types ────────────────────────────────────────────

type signupReq struct {
	Email          string `json:"email"`
	Password       string `json:"password"`
	ReferralSource string `json:"referral_source"`
}

type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type authResp struct {
	APIKey        string `json:"api_key"`
	AccountID     string `json:"account_id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
}

// httpStatusFor maps gRPC status codes from the mint helpers to HTTP status
// codes — the same mapping the public API documents for these codes
// (docs-site/pages/errors.mdx), so a refusal keeps its message instead of
// collapsing into the sanitized 500.
func httpStatusFor(err error) int {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition:
		return http.StatusBadRequest
	case codes.AlreadyExists:
		return http.StatusConflict
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	default:
		return http.StatusInternalServerError
	}
}

// writeJSONError writes a JSON {"error": msg} body with the given HTTP status code.
func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// PublicSignupHandler is an UNAUTHENTICATED endpoint (mounted on the public
// parentMux, bypassing the ttk_ key interceptor). It rate-limits per client IP,
// creates the account, and returns a freshly minted ttk_ key ONCE.
// The secret is written only into the JSON response body — never logged.
func (s *Service) PublicSignupHandler(lim *windowLimiter, trustedHops int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, retryAfter := lim.allowAt(clientIP(r, trustedHops)); !ok {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many signups, try again later")
			return
		}
		var in signupReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		m, err := s.signupAndMintKey(r.Context(), in.Email, in.Password, in.ReferralSource, "cli@signup")
		if err != nil {
			code := httpStatusFor(err)
			msg := status.Convert(err).Message()
			if code == http.StatusInternalServerError {
				msg = "internal error"
			}
			writeJSONError(w, code, msg)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(authResp{
			APIKey:        m.Secret,
			AccountID:     m.AccountID,
			Email:         m.Email,
			EmailVerified: m.EmailVerified,
		})
	}
}

// PublicLoginHandler is the UNAUTHENTICATED password-login endpoint (--password / CI).
// The secret is written only into the JSON response body — never logged.
func (s *Service) PublicLoginHandler(lim *windowLimiter, trustedHops int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, retryAfter := lim.allowAt(clientIP(r, trustedHops)); !ok {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many attempts, try again later")
			return
		}
		var in loginReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		m, err := s.loginAndMintKey(r.Context(), in.Email, in.Password, "cli@login")
		if err != nil {
			code := httpStatusFor(err)
			msg := status.Convert(err).Message()
			if code == http.StatusInternalServerError {
				msg = "internal error"
			}
			writeJSONError(w, code, msg)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(authResp{
			APIKey:        m.Secret,
			AccountID:     m.AccountID,
			Email:         m.Email,
			EmailVerified: m.EmailVerified,
		})
	}
}
