package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mchost/internal/apikey"
	"mchost/internal/store/sqlc"
)

var (
	ErrAppClientUnknown = errors.New("app client unknown or disabled")
	ErrAppScope         = errors.New("scope not allowed for app client")
)

// AppClient is a registered third-party public client (ADR-0084).
type AppClient struct {
	ClientID, Name, HomepageURL string
	AllowedScopes               []string
	Disabled                    bool
}

// AppTokenAuth is the resolved identity behind a tta_ bearer.
type AppTokenAuth struct {
	UserID, ClientID string
	Scopes           []string
}

// AppToken is a live token as listed to its owner (secret never returned).
type AppToken struct {
	ID, ClientID, ClientName, Prefix string
	Scopes                           []string
	CreatedAt                        time.Time
	LastUsedAt                       *time.Time
}

// DeviceGrant is a pending grant as the consent screen sees it. ClientID ""
// means a CLI grant (ttk_ path).
type DeviceGrant struct {
	ClientID, ClientName, HomepageURL string
	Scopes                            []string
}

func (s *Store) GetAppClient(ctx context.Context, clientID string) (AppClient, error) {
	r, err := s.q.GetAppClient(ctx, clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return AppClient{}, ErrAppClientUnknown
	}
	if err != nil {
		return AppClient{}, err
	}
	if r.Disabled {
		return AppClient{}, ErrAppClientUnknown
	}
	return AppClient{ClientID: r.ClientID, Name: r.Name, HomepageURL: r.HomepageUrl.String,
		AllowedScopes: splitScopes(r.AllowedScopes)}, nil
}

func (s *Store) CreateAppDeviceCode(ctx context.Context, deviceCode, userCode, clientID string, scopes []string, ttl time.Duration) error {
	return s.q.InsertAppDeviceCode(ctx, sqlc.InsertAppDeviceCodeParams{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ExpiresAt:  pgtype.Timestamptz{Time: time.Now().Add(ttl), Valid: true},
		ClientID:   pgtype.Text{String: clientID, Valid: true},
		Scope:      pgtype.Text{String: strings.Join(scopes, " "), Valid: true},
	})
}

func (s *Store) GetPendingDeviceGrant(ctx context.Context, userCode string) (DeviceGrant, bool, error) {
	r, err := s.q.GetPendingDeviceGrant(ctx, userCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceGrant{}, false, nil
	}
	if err != nil {
		return DeviceGrant{}, false, err
	}
	return DeviceGrant{ClientID: r.ClientID.String, ClientName: r.ClientName.String,
		HomepageURL: r.HomepageUrl.String, Scopes: splitScopes(r.Scope.String)}, true, nil
}

// ApproveAppDeviceCode mints the tta_ token and binds it to the grant in ONE
// transaction: the row lock on the pending grant serializes concurrent
// approvals, so a lost race leaves no orphan token. Scopes are re-intersected
// with the client's CURRENT allowed_scopes (the client may have been narrowed
// since device/start).
func (s *Store) ApproveAppDeviceCode(ctx context.Context, userCode, userID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	g, err := q.LockPendingAppGrant(ctx, userCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDeviceCodeNotFound
	}
	if err != nil {
		return err
	}
	if g.Disabled {
		return ErrAppClientUnknown
	}
	scopes := intersectScopes(splitScopes(g.Scope.String), splitScopes(g.AllowedScopes))
	if len(scopes) == 0 {
		return ErrAppScope
	}
	secret, prefix, hash, err := apikey.GenerateWith(apikey.AppPrefix)
	if err != nil {
		return err
	}
	if err := q.InsertAppToken(ctx, sqlc.InsertAppTokenParams{
		ID: randID(), UserID: userID, ClientID: g.ClientID.String,
		Prefix: prefix, TokenHash: hash, Scopes: strings.Join(scopes, " "),
	}); err != nil {
		return err
	}
	n, err := q.MarkAppGrantApproved(ctx, sqlc.MarkAppGrantApprovedParams{
		UserCode: userCode,
		UserID:   pgtype.Text{String: userID, Valid: true},
		Secret:   pgtype.Text{String: secret, Valid: true},
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDeviceCodeNotFound
	}
	return tx.Commit(ctx)
}

// DenyDeviceCode declines a pending APP grant (DenyAppDeviceCode is fenced on
// client_id IS NOT NULL). A CLI code (client_id NULL) never matches — it
// returns ErrDeviceCodeNotFound, same as an unknown/expired/already-resolved
// user_code.
func (s *Store) DenyDeviceCode(ctx context.Context, userCode string) error {
	n, err := s.q.DenyAppDeviceCode(ctx, userCode)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDeviceCodeNotFound
	}
	return nil
}

func (s *Store) DeviceCodeClient(ctx context.Context, deviceCode string) (string, []string, error) {
	r, err := s.q.GetDeviceCodeClient(ctx, deviceCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrDeviceCodeNotFound
	}
	if err != nil {
		return "", nil, err
	}
	return r.ClientID.String, splitScopes(r.Scope.String), nil
}

func (s *Store) ResolveAppToken(ctx context.Context, secret string) (AppTokenAuth, bool, error) {
	hash := apikey.Hash(secret)
	r, err := s.q.ResolveAppToken(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return AppTokenAuth{}, false, nil
	}
	if err != nil {
		return AppTokenAuth{}, false, err
	}
	_ = s.q.TouchAppToken(ctx, hash) // best-effort, like TouchApiKey
	return AppTokenAuth{UserID: r.UserID, ClientID: r.ClientID, Scopes: splitScopes(r.Scopes)}, true, nil
}

func (s *Store) ListAppTokens(ctx context.Context, userID string) ([]AppToken, error) {
	rows, err := s.q.ListAppTokensByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]AppToken, 0, len(rows))
	for _, r := range rows {
		t := AppToken{ID: r.ID, ClientID: r.ClientID, ClientName: r.ClientName, Prefix: r.Prefix,
			Scopes: splitScopes(r.Scopes), CreatedAt: r.CreatedAt.Time}
		if r.LastUsedAt.Valid {
			lu := r.LastUsedAt.Time
			t.LastUsedAt = &lu
		}
		out = append(out, t)
	}
	return out, nil
}

// RevokeAppToken is user-scoped in SQL (id AND user_id): a foreign id is
// indistinguishable from a missing one.
func (s *Store) RevokeAppToken(ctx context.Context, id, userID string) error {
	n, err := s.q.RevokeAppToken(ctx, sqlc.RevokeAppTokenParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrApiKeyNotFound
	}
	return nil
}

func intersectScopes(want, allowed []string) []string {
	ok := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		ok[a] = true
	}
	var out []string
	for _, w := range want {
		if ok[w] {
			out = append(out, w)
		}
	}
	return out
}
