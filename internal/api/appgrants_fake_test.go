package api

import (
	"context"
	"strings"
	"sync"
	"time"

	"mchost/internal/store"
)

type fakeTok struct {
	user, client string
	scopes       []string
}

// fakeAppGrants implements DeviceCodes for the app-grant tests: one map row per
// device_code, plus issued tokens. Behaviour mirrors the store contracts in
// internal/store/apptokens.go (single-use poll, pending-only approve/deny).
type fakeAppGrants struct {
	mu         sync.Mutex
	clients    map[string]store.AppClient
	userCode   map[string]string // device_code -> user_code
	client     map[string]string // device_code -> client_id ("" = CLI)
	scopes     map[string][]string
	status     map[string]string // pending | approved | consumed | denied | expired
	secret     map[string]string
	approvedBy map[string]string
	tokens     map[string]fakeTok
	lastClient string
	lastScopes []string
	// Forced store failures (not sentinel "not found" errors): the handlers
	// must answer these as a server error, never as a judgment about the
	// client or the code (ADR-0084 final review, M1).
	clientErr       error // GetAppClient
	codeClientErr   error // DeviceCodeClient
	pollErr         error // PollDeviceCode
	createDeviceErr error // CreateDeviceCode (CLI grant)
	createAppErr    error // CreateAppDeviceCode (app grant)
}

func newFakeAppGrants() *fakeAppGrants {
	return &fakeAppGrants{
		clients: map[string]store.AppClient{}, userCode: map[string]string{}, client: map[string]string{},
		scopes: map[string][]string{}, status: map[string]string{}, secret: map[string]string{},
		approvedBy: map[string]string{}, tokens: map[string]fakeTok{},
	}
}

// appCode seeds a pending app grant for client "test-launcher".
func (f *fakeAppGrants) appCode(dev, scope string) {
	f.clients["test-launcher"] = store.AppClient{ClientID: "test-launcher", Name: "Test Launcher", AllowedScopes: strings.Fields(scope)}
	f.userCode[dev], f.client[dev], f.scopes[dev], f.status[dev] = strings.ToUpper(dev)+"-0000", "test-launcher", strings.Fields(scope), "pending"
}
func (f *fakeAppGrants) cliCode(dev, user string) {
	f.userCode[dev], f.client[dev], f.status[dev] = user, "", "pending"
}
func (f *fakeAppGrants) approve(dev, secret string) {
	f.status[dev], f.secret[dev] = "approved", secret
}
func (f *fakeAppGrants) userCodeOf(dev string) string  { return f.userCode[dev] }
func (f *fakeAppGrants) approvedFor(dev string) string { return f.approvedBy[dev] }
func (f *fakeAppGrants) devOf(user string) (string, bool) {
	for d, u := range f.userCode {
		if u == user {
			return d, true
		}
	}
	return "", false
}

func (f *fakeAppGrants) CreateDeviceCode(_ context.Context, dev, user string, _ time.Duration) error {
	if f.createDeviceErr != nil {
		return f.createDeviceErr
	}
	f.cliCode(dev, user)
	f.lastClient, f.lastScopes = "", nil
	return nil
}
func (f *fakeAppGrants) HasPendingDeviceCode(_ context.Context, user string) (bool, error) {
	d, ok := f.devOf(user)
	return ok && f.client[d] == "" && f.status[d] == "pending", nil
}
func (f *fakeAppGrants) ApproveDeviceCode(_ context.Context, user, _, secret string) error {
	d, ok := f.devOf(user)
	if !ok || f.client[d] != "" || f.status[d] != "pending" {
		return store.ErrDeviceCodeNotFound
	}
	f.approve(d, secret)
	return nil
}
func (f *fakeAppGrants) PollDeviceCode(_ context.Context, dev string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pollErr != nil {
		return "", "", f.pollErr
	}
	st, ok := f.status[dev]
	if !ok {
		return "", "", store.ErrDeviceCodeNotFound
	}
	if st == "approved" {
		f.status[dev] = "consumed"
		sec := f.secret[dev]
		f.secret[dev] = ""
		return "approved", sec, nil
	}
	return st, "", nil
}
func (f *fakeAppGrants) GetAppClient(_ context.Context, id string) (store.AppClient, error) {
	if f.clientErr != nil {
		return store.AppClient{}, f.clientErr
	}
	c, ok := f.clients[id]
	if !ok || c.Disabled {
		return store.AppClient{}, store.ErrAppClientUnknown
	}
	return c, nil
}
func (f *fakeAppGrants) CreateAppDeviceCode(_ context.Context, dev, user, client string, scopes []string, _ time.Duration) error {
	if f.createAppErr != nil {
		return f.createAppErr
	}
	f.userCode[dev], f.client[dev], f.scopes[dev], f.status[dev] = user, client, scopes, "pending"
	f.lastClient, f.lastScopes = client, scopes
	return nil
}
func (f *fakeAppGrants) DeviceCodeClient(_ context.Context, dev string) (string, []string, error) {
	if f.codeClientErr != nil {
		return "", nil, f.codeClientErr
	}
	if _, ok := f.status[dev]; !ok {
		return "", nil, store.ErrDeviceCodeNotFound
	}
	return f.client[dev], f.scopes[dev], nil
}
func (f *fakeAppGrants) GetPendingDeviceGrant(_ context.Context, user string) (store.DeviceGrant, bool, error) {
	d, ok := f.devOf(user)
	if !ok || f.status[d] != "pending" {
		return store.DeviceGrant{}, false, nil
	}
	c := f.clients[f.client[d]]
	return store.DeviceGrant{ClientID: f.client[d], ClientName: c.Name, Scopes: f.scopes[d]}, true, nil
}
func (f *fakeAppGrants) ApproveAppDeviceCode(_ context.Context, user, userID string) error {
	d, ok := f.devOf(user)
	if !ok || f.client[d] == "" || f.status[d] != "pending" {
		return store.ErrDeviceCodeNotFound
	}
	f.approvedBy[d] = userID
	f.approve(d, "tta_fake_"+d)
	f.tokens["tok-"+d] = fakeTok{user: userID, client: f.client[d], scopes: f.scopes[d]}
	return nil
}
func (f *fakeAppGrants) DenyDeviceCode(_ context.Context, user string) error {
	d, ok := f.devOf(user)
	if !ok || f.client[d] == "" || f.status[d] != "pending" {
		return store.ErrDeviceCodeNotFound
	}
	f.status[d] = "denied"
	return nil
}
func (f *fakeAppGrants) ListAppTokens(_ context.Context, userID string) ([]store.AppToken, error) {
	var out []store.AppToken
	for id, t := range f.tokens {
		if t.user == userID {
			out = append(out, store.AppToken{ID: id, ClientID: t.client, Scopes: t.scopes})
		}
	}
	return out, nil
}
func (f *fakeAppGrants) RevokeAppToken(_ context.Context, id, userID string) error {
	t, ok := f.tokens[id]
	if !ok || t.user != userID {
		return store.ErrApiKeyNotFound
	}
	delete(f.tokens, id)
	return nil
}
