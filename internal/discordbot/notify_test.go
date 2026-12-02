package discordbot

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/bwmarrin/discordgo"

	pb "mchost/internal/genpb/controlplane/v1"
)

// fakeCP implements the full CP interface so it can stand in for both the
// notifier and (potentially) the bot. The notifier only touches ListPending /
// MarkDelivered; the rest are no-ops.
type fakeCP struct {
	pending []*pb.Notification
	marked  []int64
}

func (f *fakeCP) ListPending(_ context.Context, _ int32) ([]*pb.Notification, error) {
	return f.pending, nil
}
func (f *fakeCP) MarkDelivered(_ context.Context, ids []int64) error {
	f.marked = append(f.marked, ids...)
	return nil
}

// unused CP methods for these tests:
func (f *fakeCP) ListServers(context.Context, string) ([]*pb.Server, error) { return nil, nil }
func (f *fakeCP) GetServerMetrics(context.Context, string, string) (*pb.ServerMetrics, error) {
	return nil, nil
}
func (f *fakeCP) StartServer(context.Context, string, string) (*pb.Server, error)   { return nil, nil }
func (f *fakeCP) StopServer(context.Context, string, string) (*pb.Server, error)    { return nil, nil }
func (f *fakeCP) RestartServer(context.Context, string, string) (*pb.Server, error) { return nil, nil }
func (f *fakeCP) GetWallet(context.Context, string) (*pb.Wallet, error)             { return nil, nil }
func (f *fakeCP) ListLedger(context.Context, string, int32) ([]*pb.LedgerEntry, error) {
	return nil, nil
}
func (f *fakeCP) RedeemLinkCode(context.Context, string, string) (string, error) { return "", nil }
func (f *fakeCP) ResolveAccount(context.Context, string) (string, error)         { return "", nil }
func (f *fakeCP) Unlink(context.Context, string) error                           { return nil }

func (f *fakeCP) BindGuildServer(context.Context, string, string, string, string, []string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeCP) RedeemGuildCode(context.Context, string, string, string) (*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeCP) GetGuildBindings(context.Context, string) ([]*pb.GuildBinding, error) {
	return nil, nil
}
func (f *fakeCP) ListBridgeBindings(context.Context) ([]*pb.GuildBinding, error) { return nil, nil }
func (f *fakeCP) UnbindGuildServer(context.Context, string, string) error        { return nil }
func (f *fakeCP) MarkBindingBroken(context.Context, string) error                { return nil }
func (f *fakeCP) UpdateWhitelist(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeCP) SendChatMessage(context.Context, string, string, string) error { return nil }
func (f *fakeCP) StreamServerLogs(context.Context, string, int32) (LogStream, error) {
	return nil, nil
}

func TestDeliverPendingDMsAndMarks(t *testing.T) {
	cp := &fakeCP{pending: []*pb.Notification{
		{Id: 1, DiscordUserId: "u1", Kind: "server_woke", Payload: map[string]string{"hostname": "demo"}},
		{Id: 2, DiscordUserId: "u2", Kind: "low_balance", Payload: map[string]string{"hostname": "demo", "balanceUsd": "0.10"}},
	}}
	var dmd []string
	send := func(userID string, comps []discordgo.MessageComponent) error {
		dmd = append(dmd, userID+":"+flattenText(comps))
		return nil
	}

	n := &Notifier{cp: cp, send: send}
	n.deliverOnce(context.Background())

	if len(dmd) != 2 {
		t.Fatalf("want 2 DMs, got %v", dmd)
	}
	if len(cp.marked) != 2 {
		t.Fatalf("want 2 marked, got %v", cp.marked)
	}
}

func TestDeliverOnceKeepsTransientFailuresPending(t *testing.T) {
	// A transient failure (429/5xx/network) must NOT be marked — it'll retry next tick.
	cases := map[string]error{
		"5xx":     &discordgo.RESTError{Response: &http.Response{StatusCode: 503}},
		"429":     &discordgo.RESTError{Response: &http.Response{StatusCode: 429}},
		"network": errors.New("network"),
	}
	for name, sendErr := range cases {
		t.Run(name, func(t *testing.T) {
			cp := &fakeCP{pending: []*pb.Notification{
				{Id: 7, DiscordUserId: "u1", Kind: "server_slept", Payload: map[string]string{"hostname": "demo"}},
			}}
			n := &Notifier{cp: cp, send: func(string, []discordgo.MessageComponent) error { return sendErr }}
			n.deliverOnce(context.Background())
			if len(cp.marked) != 0 {
				t.Fatalf("transient failure must stay pending, got marked %v", cp.marked)
			}
		})
	}
}

func TestDeliverOnceMarksPermanentFailureDelivered(t *testing.T) {
	// A permanent failure (50007 cannot-DM, or non-429 4xx) is marked so we don't
	// retry forever a user who blocked DMs.
	cases := map[string]error{
		"50007":     &discordgo.RESTError{Message: &discordgo.APIErrorMessage{Code: 50007}},
		"4xx":       &discordgo.RESTError{Response: &http.Response{StatusCode: 403}},
		"4xx-nomsg": &discordgo.RESTError{Response: &http.Response{StatusCode: 400}},
	}
	for name, sendErr := range cases {
		t.Run(name, func(t *testing.T) {
			cp := &fakeCP{pending: []*pb.Notification{
				{Id: 7, DiscordUserId: "u1", Kind: "server_slept", Payload: map[string]string{"hostname": "demo"}},
			}}
			n := &Notifier{cp: cp, send: func(string, []discordgo.MessageComponent) error { return sendErr }}
			n.deliverOnce(context.Background())
			if len(cp.marked) != 1 || cp.marked[0] != 7 {
				t.Fatalf("want row 7 marked on permanent failure, got %v", cp.marked)
			}
		})
	}
}

func TestDeliverNoPendingNoMark(t *testing.T) {
	cp := &fakeCP{}
	n := &Notifier{cp: cp, send: func(string, []discordgo.MessageComponent) error { return nil }}
	n.deliverOnce(context.Background())
	if len(cp.marked) != 0 {
		t.Fatalf("want no marks for empty queue, got %v", cp.marked)
	}
}

// The Terms §8 notice is the email worker's: the bot neither DMs nor marks a
// terms_change row, so a linked owner still gets the email §8 promises.
func TestDeliverOnceLeavesTheTermsNoticeToEmail(t *testing.T) {
	cp := &fakeCP{pending: []*pb.Notification{
		{Id: 1, DiscordUserId: "u1", Kind: "terms_change", Payload: map[string]string{"effective": "2026-12-01"}},
		{Id: 2, DiscordUserId: "u2", Kind: "server_woke", Payload: map[string]string{"hostname": "demo"}},
	}}
	var dmd []string
	n := &Notifier{cp: cp, send: func(userID string, _ []discordgo.MessageComponent) error {
		dmd = append(dmd, userID)
		return nil
	}}
	n.deliverOnce(context.Background())
	if len(dmd) != 1 || dmd[0] != "u2" || len(cp.marked) != 1 || cp.marked[0] != 2 {
		t.Fatalf("DMs %v, marked %v — want only the server_woke row", dmd, cp.marked)
	}
}
