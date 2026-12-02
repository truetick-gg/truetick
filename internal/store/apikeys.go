package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/apikey"
	"mchost/internal/store/sqlc"
)

var ErrApiKeyNotFound = errors.New("api key not found")

// ApiKey is the domain model for a per-account API key (secret never returned after creation).
type ApiKey struct {
	ID, AccountID, Name, Prefix string
	Scopes                      []string
	CreatedAt                   time.Time
	LastUsedAt                  *time.Time
	Revoked                     bool
}

// ApiKeyAuth carries the resolved identity for an inbound API key bearer.
type ApiKeyAuth struct {
	AccountID string
	Scopes    []string
}

// CreateApiKey mints a fresh secret, stores only its sha256 hash, and returns
// the plaintext secret exactly once (together with its id and display prefix).
func (s *Store) CreateApiKey(ctx context.Context, accountID, name string, scopes []string) (id, secret, prefix string, err error) {
	secret, prefix, hash, err := apikey.Generate()
	if err != nil {
		return "", "", "", err
	}
	id = randID()
	err = s.q.InsertApiKey(ctx, sqlc.InsertApiKeyParams{
		ID:        id,
		AccountID: accountID,
		Name:      name,
		Prefix:    prefix,
		KeyHash:   hash,
		Scopes:    strings.Join(scopes, " "),
	})
	if err != nil {
		return "", "", "", err
	}
	return id, secret, prefix, nil
}

// ResolveApiKey looks up an unrevoked key by the plaintext secret's sha256 hash.
// Returns ok=false for unknown or revoked keys; best-effort touches last_used_at.
func (s *Store) ResolveApiKey(ctx context.Context, secret string) (ApiKeyAuth, bool, error) {
	hash := apikey.Hash(secret)
	row, err := s.q.GetApiKeyByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ApiKeyAuth{}, false, nil
		}
		return ApiKeyAuth{}, false, err
	}
	_ = s.q.TouchApiKey(ctx, hash) // best-effort; ignore error
	return ApiKeyAuth{AccountID: row.AccountID, Scopes: splitScopes(row.Scopes)}, true, nil
}

// ListApiKeys returns all keys for the given account, newest first.
// The secret/hash is never returned.
func (s *Store) ListApiKeys(ctx context.Context, accountID string) ([]ApiKey, error) {
	rows, err := s.q.ListApiKeysByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]ApiKey, 0, len(rows))
	for _, r := range rows {
		k := ApiKey{
			ID:        r.ID,
			AccountID: accountID,
			Name:      r.Name,
			Prefix:    r.Prefix,
			Scopes:    splitScopes(r.Scopes),
			CreatedAt: r.CreatedAt.Time,
			Revoked:   r.RevokedAt.Valid,
		}
		if r.LastUsedAt.Valid {
			t := r.LastUsedAt.Time
			k.LastUsedAt = &t
		}
		out = append(out, k)
	}
	return out, nil
}

// RevokeApiKey sets revoked_at on the key identified by (accountID, id).
// Returns ErrApiKeyNotFound if no unrevoked key matches — cross-account revokes
// are indistinguishable from unknown keys (IDOR-safe).
func (s *Store) RevokeApiKey(ctx context.Context, accountID, id string) error {
	n, err := s.q.RevokeApiKey(ctx, sqlc.RevokeApiKeyParams{ID: id, AccountID: accountID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrApiKeyNotFound
	}
	return nil
}

func splitScopes(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.Fields(s)
}
