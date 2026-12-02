package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// ApproveDeviceCode is called from the logged-in panel: it mints a full-scope
// (AllScopes) ttk_ key for the CLI — app grants never reach here (the store
// fences CLI queries to client_id IS NULL).
// Owner-session only (in keyDenied — a ttk_ key must NOT be able to self-approve).
func (s *Service) ApproveDeviceCode(ctx context.Context, r *pb.ApproveDeviceCodeRequest) (*pb.ApproveDeviceCodeResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if r.UserCode == "" {
		return nil, status.Error(codes.InvalidArgument, "user_code required")
	}
	// Pre-check a live pending grant exists BEFORE minting: a typo/guess must not
	// leave an orphan full-scope key (mint is a durable bcrypt insert). This is a
	// cheap existence probe; the bind below still re-guards on status='pending', so
	// the rare check-then-consume race (the code expires/gets claimed in between)
	// is caught there and the minted key is simply never bound.
	ok, err := s.deviceCodes.HasPendingDeviceCode(ctx, r.UserCode)
	if err != nil {
		log.Printf("ApproveDeviceCode: pending probe %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if !ok {
		return nil, status.Error(codes.NotFound, "code not found or expired")
	}
	secret, err := s.mintCliKey(ctx, r.AccountId, "cli@device")
	if err != nil {
		return nil, err
	}
	if err := s.deviceCodes.ApproveDeviceCode(ctx, r.UserCode, r.AccountId, secret); err != nil {
		if errors.Is(err, store.ErrDeviceCodeNotFound) {
			return nil, status.Error(codes.NotFound, "code not found or expired")
		}
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.ApproveDeviceCodeResponse{}, nil
}

// deviceCodeTTL is the lifetime of a pending device grant.
const deviceCodeTTL = 10 * time.Minute

// devicePollInterval is the RFC 8628 `interval` we advertise; polling faster
// earns `slow_down` on app grants.
const devicePollInterval = 5 * time.Second

// pollGapNow is the clock the slow_down gate reads (a var for tests).
var pollGapNow = time.Now

// pollGap remembers each device_code's last poll. Entries die with the code
// (10 min TTL); the map is swept on every call past 1k entries.
type pollGap struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (g *pollGap) tooSoon(code string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := pollGapNow()
	if len(g.last) > 1000 {
		for k, t := range g.last {
			if now.Sub(t) > deviceCodeTTL {
				delete(g.last, k)
			}
		}
	}
	prev, seen := g.last[code]
	g.last[code] = now
	return seen && now.Sub(prev) < devicePollInterval
}

func writeOAuthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

// writeServerError answers a store failure. It must never be one of the
// terminal answers (invalid_client, expired_token, 404): an app told its
// client or code is dead gives up, while a DB blip is worth a retry.
func writeServerError(w http.ResponseWriter, where string, err error) {
	log.Printf("device flow: %s: %v", where, err)
	writeJSONError(w, http.StatusInternalServerError, "server_error")
}

// DeviceStartHandler handles POST /v1/public/device/start (unauthenticated).
// It generates a device_code + user_code, stores the pending grant, and returns
// both codes plus a verify_url the user pastes into their browser. An empty
// body (the CLI sends "{}") starts a CLI grant; a body carrying client_id
// starts an app grant (RFC 8628, ADR-0084) after validating the client and its
// requested scope. A scope without a client_id is invalid_request.
func (s *Service) DeviceStartHandler(lim *windowLimiter, trustedHops int, verifyBase, verifyShort string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, retryAfter := lim.allowAt(clientIP(r, trustedHops)); !ok {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		var in struct {
			ClientID string `json:"client_id"`
			Scope    string `json:"scope"`
		}
		if r.Body != nil {
			// An empty body (the CLI sends "{}") is the CLI grant; only a malformed
			// non-empty body is an error.
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid body")
				return
			}
		}
		if in.ClientID == "" && in.Scope != "" {
			// An app that forgot its client_id — not a CLI grant with a stray
			// field; it must not fall through to a full-scope CLI grant.
			writeOAuthError(w, "invalid_request")
			return
		}
		var scopes []string
		if in.ClientID != "" {
			c, err := s.deviceCodes.GetAppClient(r.Context(), in.ClientID)
			if errors.Is(err, store.ErrAppClientUnknown) {
				writeOAuthError(w, "invalid_client")
				return
			}
			if err != nil {
				writeServerError(w, "GetAppClient", err)
				return
			}
			scopes = strings.Fields(in.Scope)
			if len(scopes) == 0 {
				scopes = []string{ScopeServersList}
			}
			for _, sc := range scopes {
				if !hasScope(c.AllowedScopes, sc) {
					writeOAuthError(w, "invalid_scope")
					return
				}
			}
		}
		deviceCode, err1 := genDeviceCode()
		userCode, err2 := genUserCode()
		if err1 != nil || err2 != nil {
			err := err1
			if err == nil {
				err = err2
			}
			writeServerError(w, "genDeviceCode/genUserCode", err)
			return
		}
		if in.ClientID != "" {
			if err := s.deviceCodes.CreateAppDeviceCode(r.Context(), deviceCode, userCode, in.ClientID, scopes, deviceCodeTTL); err != nil {
				writeServerError(w, "CreateAppDeviceCode", err)
				return
			}
		} else if err := s.deviceCodes.CreateDeviceCode(r.Context(), deviceCode, userCode, deviceCodeTTL); err != nil {
			writeServerError(w, "CreateDeviceCode", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               deviceCode,
			"user_code":                 userCode,
			"verify_url":                verifyBase + "?code=" + userCode,
			"verification_uri":          verifyShort,
			"verification_uri_complete": verifyShort + "?code=" + userCode,
			"expires_in":                int(deviceCodeTTL / time.Second),
			"interval":                  int(devicePollInterval / time.Second),
		})
	}
}

// DevicePollHandler handles POST /v1/public/device/poll (unauthenticated).
// The CLI polls this after showing the verify_url to the user. When the user
// approves via the panel, the response transitions from "pending" to "approved"
// and carries the minted api_key exactly once. Subsequent polls return "consumed".
// An app grant (client_id set at device/start) is answered in RFC 8628 shape
// instead — see pollAppGrant.
func (s *Service) DevicePollHandler(lim *windowLimiter, trustedHops int) http.HandlerFunc {
	gap := &pollGap{last: map[string]time.Time{}}
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			DeviceCode string `json:"device_code"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.DeviceCode == "" {
			writeJSONError(w, http.StatusBadRequest, "device_code required")
			return
		}
		if ok, retryAfter := lim.allowAt(in.DeviceCode); !ok {
			w.Header().Set("Retry-After", retryAfterHeader(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "slow down")
			return
		}
		clientID, scopes, err := s.deviceCodes.DeviceCodeClient(r.Context(), in.DeviceCode)
		if errors.Is(err, store.ErrDeviceCodeNotFound) {
			writeJSONError(w, http.StatusNotFound, "unknown device code")
			return
		}
		if err != nil {
			writeServerError(w, "DeviceCodeClient", err)
			return
		}
		if clientID != "" {
			s.pollAppGrant(w, r, in.DeviceCode, scopes, gap)
			return
		}
		st, secret, err := s.deviceCodes.PollDeviceCode(r.Context(), in.DeviceCode)
		if errors.Is(err, store.ErrDeviceCodeNotFound) {
			writeJSONError(w, http.StatusNotFound, "unknown device code")
			return
		}
		if err != nil {
			writeServerError(w, "PollDeviceCode (cli)", err)
			return
		}
		out := map[string]string{"status": st}
		if secret != "" {
			out["status"] = "approved"
			out["api_key"] = secret // only present on the single approved response
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}

// pollAppGrant answers an app grant in RFC 8628 shape.
func (s *Service) pollAppGrant(w http.ResponseWriter, r *http.Request, code string, scopes []string, gap *pollGap) {
	if gap.tooSoon(code) {
		writeOAuthError(w, "slow_down")
		return
	}
	st, secret, err := s.deviceCodes.PollDeviceCode(r.Context(), code)
	if errors.Is(err, store.ErrDeviceCodeNotFound) {
		writeOAuthError(w, "expired_token")
		return
	}
	if err != nil {
		writeServerError(w, "PollDeviceCode (app)", err)
		return
	}
	switch {
	case secret != "":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"access_token": secret, "token_type": "Bearer", "scope": strings.Join(scopes, " "),
		})
	case st == "pending":
		writeOAuthError(w, "authorization_pending")
	case st == "denied":
		writeOAuthError(w, "access_denied")
	default: // expired, consumed
		writeOAuthError(w, "expired_token")
	}
}
