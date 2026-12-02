package api

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/metadata"
	"mchost/internal/store"
)

// fakeUserSecurity holds the seeded role/epoch for UserSecurity tests.
type fakeUserSecurity struct {
	role     string
	epoch    int64
	verified bool
}

// fakeMembers is an in-memory Members for permission tests. roles[accountID][userID]=role.
type fakeMembers struct {
	roles            map[string]map[string]string
	users            map[string]store.User
	invites          map[string]*store.Invite
	userSecurityData map[string]fakeUserSecurity // userID -> security data
	// serverScopes[accountID][userID] is the set of servers a limited member reaches.
	serverScopes map[string]map[string][]string
	// replaceScopeErr / clearScopeErr, when set, are returned instead of
	// performing the write. Both scope writes run AFTER the membership write
	// they belong to, so making them fail on demand is the only way to pin
	// what the RPC does about it (final fix wave, I1).
	replaceScopeErr error
	clearScopeErr   error
	// membershipErr, when set, is returned by Membership instead of a role.
	// The self-review check must treat a store failure as a refusal, and a
	// fake that cannot fail cannot prove that.
	membershipErr error
	// getUserErr, when set, is returned by GetUserByID. The account-holder
	// guard (ADR-0085) must fail closed on a store failure.
	getUserErr error
	// audit collects InsertAccountAudit rows in write order; auditErr, when
	// set, fails the write (it must never fail the RPC that recorded it).
	audit    []store.AccountAuditEntry
	auditErr error
}

func (f *fakeMembers) Membership(_ context.Context, accountID, userID string) (string, error) {
	if f.membershipErr != nil {
		return "", f.membershipErr
	}
	if m, ok := f.roles[accountID]; ok {
		return m[userID], nil
	}
	return "", nil
}

func (f *fakeMembers) CountOwners(_ context.Context, accountID string) (int64, error) {
	m, ok := f.roles[accountID]
	if !ok {
		return 0, nil
	}
	var n int64
	for _, role := range m {
		if role == "owner" {
			n++
		}
	}
	return n, nil
}

func (f *fakeMembers) CountMembers(_ context.Context, accountID string) (int64, error) {
	return int64(len(f.roles[accountID])), nil
}

func (f *fakeMembers) GetUserByID(_ context.Context, id string) (store.User, error) {
	if f.getUserErr != nil {
		return store.User{}, f.getUserErr
	}
	return f.users[id], nil
}

func (f *fakeMembers) AddMember(_ context.Context, accountID, userID, role string) error {
	if f.roles == nil {
		f.roles = make(map[string]map[string]string)
	}
	if f.roles[accountID] == nil {
		f.roles[accountID] = make(map[string]string)
	}
	f.roles[accountID][userID] = role
	return nil
}

func (f *fakeMembers) ListMembers(_ context.Context, accountID string) ([]store.Membership, error) {
	m := f.roles[accountID]
	out := make([]store.Membership, 0, len(m))
	for userID, role := range m {
		ms := store.Membership{UserID: userID, Role: role}
		if u, ok := f.users[userID]; ok {
			ms.Email = u.Email
		}
		out = append(out, ms)
	}
	return out, nil
}

func (f *fakeMembers) AccountsForUser(_ context.Context, userID string) ([]store.AccountMembership, error) {
	var out []store.AccountMembership
	for accountID, members := range f.roles {
		if role, ok := members[userID]; ok {
			// Name mirrors production: accounts.name is the owner's signup
			// email (internal/store/users.go), so a fake that leaves it empty
			// could not catch a leak of it (ADR-0084 final review, C1).
			out = append(out, store.AccountMembership{AccountID: accountID, Name: "owner-of-" + accountID + "@example.com", Role: role})
		}
	}
	return out, nil
}

// RemoveMember / SetMemberRole mirror the SQL: they return the role the row
// had ("" and no write when the user isn't a member — an UPDATE touches no
// row, it does not insert one).
func (f *fakeMembers) RemoveMember(_ context.Context, accountID, userID string) (string, error) {
	old := f.roles[accountID][userID]
	if old != "" {
		delete(f.roles[accountID], userID)
	}
	return old, nil
}

func (f *fakeMembers) SetMemberRole(_ context.Context, accountID, userID, role string) (string, error) {
	old := f.roles[accountID][userID]
	if old != "" {
		f.roles[accountID][userID] = role
	}
	return old, nil
}

func (f *fakeMembers) CreateInvite(_ context.Context, token, accountID, email, role, invitedBy string, scopedServerIDs []string) error {
	if f.invites == nil {
		f.invites = make(map[string]*store.Invite)
	}
	f.invites[token] = &store.Invite{
		Token:           token,
		AccountID:       accountID,
		Email:           email,
		Role:            role,
		InvitedBy:       invitedBy,
		CreatedAt:       time.Now(),
		ScopedServerIDs: scopedServerIDs,
	}
	return nil
}

func (f *fakeMembers) GetInvite(_ context.Context, token string) (*store.Invite, error) {
	if f.invites == nil {
		return nil, nil
	}
	return f.invites[token], nil
}

func (f *fakeMembers) ListInvites(_ context.Context, accountID string) ([]store.Invite, error) {
	var out []store.Invite
	for _, inv := range f.invites {
		if inv.AccountID == accountID && inv.AcceptedAt == nil {
			out = append(out, *inv)
		}
	}
	return out, nil
}

func (f *fakeMembers) MarkInviteAccepted(_ context.Context, token string) error {
	if inv, ok := f.invites[token]; ok {
		t := time.Now()
		inv.AcceptedAt = &t
	}
	return nil
}

func (f *fakeMembers) RevokeInvite(_ context.Context, token string) error {
	delete(f.invites, token)
	return nil
}

func (f *fakeMembers) UserSecurity(_ context.Context, userID string) (string, int64, error) {
	if f.userSecurityData == nil {
		return "", 0, errors.New("not found")
	}
	d, ok := f.userSecurityData[userID]
	if !ok {
		return "", 0, errors.New("not found")
	}
	return d.role, d.epoch, nil
}

func (f *fakeMembers) UserEmailVerified(_ context.Context, userID string) (bool, error) {
	d, ok := f.userSecurityData[userID]
	if !ok {
		return false, errors.New("not found")
	}
	return d.verified, nil
}

// userCtx injects both x-account-id (active account) and x-user-id (acting user).
func userCtx(accountID, userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", accountID, "x-user-id", userID))
}

// grantServer grants userID access to serverID within accountID's scope.
func (f *fakeMembers) grantServer(accountID, userID, serverID string) {
	if f.serverScopes == nil {
		f.serverScopes = map[string]map[string][]string{}
	}
	if f.serverScopes[accountID] == nil {
		f.serverScopes[accountID] = map[string][]string{}
	}
	f.serverScopes[accountID][userID] = append(f.serverScopes[accountID][userID], serverID)
}

func (f *fakeMembers) ServerMemberExists(_ context.Context, serverID, userID string) (bool, error) {
	for _, byUser := range f.serverScopes {
		for u, ids := range byUser {
			if u != userID {
				continue
			}
			for _, id := range ids {
				if id == serverID {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func (f *fakeMembers) ListServerIDsForMember(_ context.Context, accountID, userID string) ([]string, error) {
	return append([]string(nil), f.serverScopes[accountID][userID]...), nil
}

func (f *fakeMembers) ReplaceServerMembers(_ context.Context, accountID, userID string, serverIDs []string) error {
	if f.replaceScopeErr != nil {
		return f.replaceScopeErr
	}
	if f.serverScopes == nil {
		f.serverScopes = map[string]map[string][]string{}
	}
	if f.serverScopes[accountID] == nil {
		f.serverScopes[accountID] = map[string][]string{}
	}
	f.serverScopes[accountID][userID] = append([]string(nil), serverIDs...)
	return nil
}

func (f *fakeMembers) ClearServerMembers(_ context.Context, accountID, userID string) error {
	if f.clearScopeErr != nil {
		return f.clearScopeErr
	}
	delete(f.serverScopes[accountID], userID)
	return nil
}

func (f *fakeMembers) ServerScopesByAccount(_ context.Context, accountID string) (map[string][]string, error) {
	out := map[string][]string{}
	for u, ids := range f.serverScopes[accountID] {
		out[u] = append([]string(nil), ids...)
	}
	return out, nil
}

func (f *fakeMembers) InsertAccountAudit(_ context.Context, e store.AccountAuditEntry) error {
	if f.auditErr != nil {
		return f.auditErr
	}
	f.audit = append(f.audit, e)
	return nil
}

// ListAccountAudit returns the account's rows newest first, emails joined from
// f.users — the same projection the SQL query makes.
func (f *fakeMembers) ListAccountAudit(_ context.Context, accountID string, limit int) ([]store.AccountAuditEntry, error) {
	var out []store.AccountAuditEntry
	for i := len(f.audit) - 1; i >= 0 && len(out) < limit; i-- {
		e := f.audit[i]
		if e.AccountID != accountID {
			continue
		}
		e.ActorEmail = f.users[e.ActorUserID].Email
		e.TargetEmail = f.users[e.TargetUserID].Email
		out = append(out, e)
	}
	return out, nil
}
