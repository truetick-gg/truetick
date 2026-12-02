package api

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type fakeDiscord struct {
	codes  map[string]string // code -> account
	links  map[string]string // discordUser -> account
	notifs []store.Notification

	// Guild binding fields (Discord community bot epic, Task 3): see the
	// UpsertGuildBinding/GetGuildBinding/... methods in discordguild_test.go.
	bindings   map[string]store.GuildBinding // serverID -> binding
	stale      map[string]bool               // serverID -> force ErrGuildBindingStale on Get
	guildCodes map[string]guildCodeEntry     // guild-link code -> (serverID, accountID)
}

func newFakeDiscord() *fakeDiscord {
	return &fakeDiscord{
		codes: map[string]string{}, links: map[string]string{},
		bindings: map[string]store.GuildBinding{}, stale: map[string]bool{}, guildCodes: map[string]guildCodeEntry{},
	}
}

func (f *fakeDiscord) CreateDiscordLinkCode(_ context.Context, code, acc string, _ time.Time) error {
	f.codes[code] = acc
	return nil
}
func (f *fakeDiscord) RedeemDiscordLinkCode(_ context.Context, user, code string) (string, error) {
	acc, ok := f.codes[code]
	if !ok {
		return "", store.ErrInvalidLinkCode
	}
	delete(f.codes, code)
	f.links[user] = acc
	return acc, nil
}
func (f *fakeDiscord) ResolveDiscordAccount(_ context.Context, user string) (string, error) {
	acc, ok := f.links[user]
	if !ok {
		return "", store.ErrInvalidLinkCode // any not-found sentinel; api maps to NotFound
	}
	return acc, nil
}
func (f *fakeDiscord) GetDiscordLinkByAccount(_ context.Context, acc string) (store.DiscordLink, error) {
	for u, a := range f.links {
		if a == acc {
			return store.DiscordLink{DiscordUserID: u, AccountID: acc, CreatedAt: time.Now()}, nil
		}
	}
	return store.DiscordLink{}, store.ErrInvalidLinkCode
}
func (f *fakeDiscord) DeleteDiscordLink(_ context.Context, acc string) (int64, error) {
	for u, a := range f.links {
		if a == acc {
			delete(f.links, u)
			return 1, nil
		}
	}
	return 0, nil
}
func (f *fakeDiscord) InsertNotification(_ context.Context, n store.Notification) error {
	f.notifs = append(f.notifs, n)
	return nil
}
func (f *fakeDiscord) ListPendingNotifications(_ context.Context, lim int32) ([]store.PendingNotification, error) {
	out := []store.PendingNotification{}
	for i, n := range f.notifs {
		if n.AccountID == "" { // delivered marker: cleared below
			continue
		}
		out = append(out, store.PendingNotification{Notification: store.Notification{ID: int64(i + 1), AccountID: n.AccountID, Kind: n.Kind, ServerID: n.ServerID, Payload: n.Payload}, DiscordUserID: "u-" + n.AccountID})
		if len(out) >= int(lim) {
			break
		}
	}
	return out, nil
}
func (f *fakeDiscord) MarkNotificationsDelivered(_ context.Context, ids []int64) error {
	for _, id := range ids {
		if int(id-1) < len(f.notifs) {
			f.notifs[id-1].AccountID = "" // tombstone
		}
	}
	return nil
}

func TestDiscordLinkRPCRoundTrip(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	ctx := ownerCtx("acc1")

	// mint a code
	cr, err := s.CreateDiscordLinkCode(ctx, &pb.CreateDiscordLinkCodeRequest{AccountId: "acc1"})
	if err != nil || cr.Code == "" || cr.ExpiresInSeconds <= 0 {
		t.Fatalf("create code: %+v err %v", cr, err)
	}
	// redeem wrong code -> NotFound
	if _, err := s.RedeemDiscordLinkCode(ctx, &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: "u1", Code: "NOPE-0000"}); status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for bad code, got %v", err)
	}
	// redeem real code
	rr, err := s.RedeemDiscordLinkCode(ctx, &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: "u1", Code: cr.Code})
	if err != nil || rr.AccountId != "acc1" {
		t.Fatalf("redeem: %+v err %v", rr, err)
	}
	// resolve
	res, err := s.ResolveDiscordAccount(ctx, &pb.ResolveDiscordAccountRequest{DiscordUserId: "u1"})
	if err != nil || res.AccountId != "acc1" {
		t.Fatalf("resolve: %+v err %v", res, err)
	}
	// status linked
	st, err := s.GetDiscordLinkStatus(ctx, &pb.GetDiscordLinkStatusRequest{AccountId: "acc1"})
	if err != nil || !st.Linked {
		t.Fatalf("status: %+v err %v", st, err)
	}
	// unlink
	if _, err := s.UnlinkDiscord(ctx, &pb.UnlinkDiscordRequest{AccountId: "acc1"}); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if _, err := s.ResolveDiscordAccount(ctx, &pb.ResolveDiscordAccountRequest{DiscordUserId: "u1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound after unlink, got %v", err)
	}
	// status after unlink -> not linked, no error
	st, err = s.GetDiscordLinkStatus(ctx, &pb.GetDiscordLinkStatusRequest{AccountId: "acc1"})
	if err != nil || st.Linked {
		t.Fatalf("status after unlink: %+v err %v", st, err)
	}
}

func TestNotificationRPCs(t *testing.T) {
	fd := newFakeDiscord()
	fd.notifs = []store.Notification{{AccountID: "acc1", Kind: "server_woke", ServerID: "s1", Payload: map[string]string{"hostname": "demo"}}}
	s := &Service{discord: fd}
	ctx := context.Background()

	resp, err := s.ListPendingNotifications(ctx, &pb.ListPendingNotificationsRequest{Limit: 10})
	if err != nil || len(resp.Notifications) != 1 {
		t.Fatalf("list: %+v err %v", resp, err)
	}
	n := resp.Notifications[0]
	if n.Kind != "server_woke" || n.DiscordUserId != "u-acc1" || n.Payload["hostname"] != "demo" {
		t.Fatalf("bad notification: %+v", n)
	}
	if _, err := s.MarkNotificationsDelivered(ctx, &pb.MarkNotificationsDeliveredRequest{Ids: []int64{n.Id}}); err != nil {
		t.Fatalf("mark: %v", err)
	}
	resp, _ = s.ListPendingNotifications(ctx, &pb.ListPendingNotificationsRequest{Limit: 10})
	if len(resp.Notifications) != 0 {
		t.Fatalf("want 0 after mark, got %d", len(resp.Notifications))
	}
}

func TestGenLinkCodeFormat(t *testing.T) {
	// Deterministic incrementing reader exercises a spread of byte values
	// (including ones above the rejection threshold) across many calls.
	r := &incReader{}
	for i := 0; i < 100; i++ {
		c, err := genLinkCode(r)
		if err != nil {
			t.Fatalf("genLinkCode: %v", err)
		}
		if len(c) != 9 || c[4] != '-' {
			t.Fatalf("bad code format %q", c)
		}
		for j, ch := range c {
			if j == 4 {
				continue
			}
			if !strings.ContainsRune(linkCodeAlphabet, ch) {
				t.Fatalf("ambiguous/invalid char %q in %q", ch, c)
			}
		}
	}
}

// incReader yields an endless 0,1,2,...,255,0,... stream, one byte per Read.
type incReader struct{ n byte }

func (r *incReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.n
		r.n++
	}
	return len(p), nil
}

func TestGenLinkCodeFailsOnRNGError(t *testing.T) {
	c, err := genLinkCode(failReader{})
	if err == nil {
		t.Fatalf("want error on RNG failure, got code %q", c)
	}
	if c != "" {
		t.Fatalf("want empty code on RNG failure, got %q", c)
	}
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("rng down") }

// sanity: a deterministic all-zero reader still produces a valid, formatted code.
func TestGenLinkCodeDeterministicReader(t *testing.T) {
	c, err := genLinkCode(bytes.NewReader(bytes.Repeat([]byte{0}, 64)))
	if err != nil {
		t.Fatalf("genLinkCode: %v", err)
	}
	if c != "AAAA-AAAA" {
		t.Fatalf("want AAAA-AAAA for all-zero reader, got %q", c)
	}
}

func TestRedeemRateLimited(t *testing.T) {
	fd := newFakeDiscord()
	s := &Service{discord: fd}
	s.redeemLimit = 3 // small threshold for the test
	ctx := ownerCtx("acc1")

	// N failed attempts (invalid code) are allowed.
	for i := 0; i < 3; i++ {
		if _, err := s.RedeemDiscordLinkCode(ctx, &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: "u1", Code: "NOPE-0000"}); status.Code(err) != codes.NotFound {
			t.Fatalf("attempt %d: want NotFound, got %v", i, err)
		}
	}
	// The N+1th is throttled.
	if _, err := s.RedeemDiscordLinkCode(ctx, &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: "u1", Code: "NOPE-0000"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted after limit, got %v", err)
	}
	// A different discord user is unaffected.
	if _, err := s.RedeemDiscordLinkCode(ctx, &pb.RedeemDiscordLinkCodeRequest{DiscordUserId: "u2", Code: "NOPE-0000"}); status.Code(err) != codes.NotFound {
		t.Fatalf("other user should not be throttled, got %v", err)
	}
}
