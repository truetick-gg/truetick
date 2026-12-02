package bootstrap

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"mchost/internal/nodeca"
)

// TokenStore consumes single-use join tokens. *store.Store satisfies it.
type TokenStore interface {
	ConsumeJoinToken(ctx context.Context, tokenHash string) (nodeID string, ok bool, err error)
}

// Handler signs node CSRs after validating a single-use join token.
type Handler struct {
	store           TokenStore
	signer          *nodeca.Signer
	controlEndpoint string
	serverName      string
	leafTTL         time.Duration
}

// NewHandler builds the bootstrap handler.
func NewHandler(store TokenStore, signer *nodeca.Signer, controlEndpoint, serverName string, leafTTL time.Duration) *Handler {
	return &Handler{store: store, signer: signer, controlEndpoint: controlEndpoint, serverName: serverName, leafTTL: leafTTL}
}

type bootstrapReq struct {
	Token string `json:"token"`
	CSR   string `json:"csr"`
}

type bootstrapResp struct {
	Cert            string `json:"cert"`
	CA              string `json:"ca"`
	NodeID          string `json:"node_id"`
	ControlEndpoint string `json:"control_endpoint"`
	ServerName      string `json:"server_name"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req bootstrapReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Token == "" || req.CSR == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// SECURITY: hash the raw token and look up the stored hash to get the
	// authoritative nodeID. The nodeID passed to SignCSR comes exclusively from
	// the store — never from any client-supplied field.
	nodeID, ok, err := h.store.ConsumeJoinToken(r.Context(), HashToken(req.Token))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "invalid or expired token", http.StatusUnauthorized)
		return
	}
	if !ValidNodeID(nodeID) {
		// A stored node id that isn't SAN-safe is an internal invariant
		// violation (issuance validates format), never the client's fault.
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	chain, err := h.signer.SignCSR([]byte(req.CSR), nodeID, h.leafTTL)
	if err != nil {
		http.Error(w, "csr rejected", http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(bootstrapResp{
		Cert:            string(chain),
		CA:              string(h.signer.RootCAPEM()),
		NodeID:          nodeID,
		ControlEndpoint: h.controlEndpoint,
		ServerName:      h.serverName,
	})
}
