package api

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func withSignupComp(t *testing.T, until time.Time) {
	t.Helper()
	prev := SignupCompUntil
	SignupCompUntil = until
	t.Cleanup(func() { SignupCompUntil = prev })
}

func compSignupSvc(fa *fakeAuth, adm *fakeAdmin) *Service {
	return NewService(&fakeCache{m: nil}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, adm, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// While SignupCompUntil is ahead, a new account is comped (100 %) until it.
func TestSignupCompsNewAccount(t *testing.T) {
	until := time.Now().Add(72 * time.Hour).UTC()
	withSignupComp(t, until)
	adm := &fakeAdmin{}
	resp, err := compSignupSvc(&fakeAuth{users: map[string]store.User{}}, adm).Signup(context.Background(),
		&pb.SignupRequest{Email: "new@x.com", Password: "password1"})
	if err != nil {
		t.Fatal(err)
	}
	if adm.discountAccount != resp.AccountId || adm.discountBps != store.CompBps || adm.discountUntil == nil || !adm.discountUntil.Equal(until) {
		t.Fatalf("comp = %+v, want %s at %d until %v", adm, resp.AccountId, store.CompBps, until)
	}
	if adm.discountNote != signupCompNote {
		t.Fatalf("note = %q, want %q", adm.discountNote, signupCompNote)
	}
	if adm.maxServers != signupCompMaxServers || adm.maxRam != signupCompMaxRamMB {
		t.Fatalf("caps = %d servers / %d MB, want %d / %d", adm.maxServers, adm.maxRam, signupCompMaxServers, signupCompMaxRamMB)
	}
}

// Off (zero) or already past: no discount is written.
func TestSignupCompOffOrLapsed(t *testing.T) {
	for _, until := range []time.Time{{}, time.Now().Add(-time.Hour)} {
		withSignupComp(t, until)
		adm := &fakeAdmin{}
		if _, err := compSignupSvc(&fakeAuth{users: map[string]store.User{}}, adm).Signup(context.Background(),
			&pb.SignupRequest{Email: "new@x.com", Password: "password1"}); err != nil {
			t.Fatal(err)
		}
		if adm.discountAccount != "" || adm.maxServers != 0 || adm.maxRam != 0 {
			t.Fatalf("until=%v: comp or caps written %+v", until, adm)
		}
	}
}

// A failed comp write never fails the signup.
func TestSignupSurvivesCompError(t *testing.T) {
	withSignupComp(t, time.Now().Add(time.Hour))
	adm := &fakeAdmin{discountErr: errors.New("db down")}
	resp, err := compSignupSvc(&fakeAuth{users: map[string]store.User{}}, adm).Signup(context.Background(),
		&pb.SignupRequest{Email: "new@x.com", Password: "password1"})
	if err != nil || resp.AccountId == "" {
		t.Fatalf("signup failed on comp error: %v", err)
	}
}

// The CLI/public signup door comps the same way.
func TestCliSignupCompsNewAccount(t *testing.T) {
	until := time.Now().Add(72 * time.Hour).UTC()
	withSignupComp(t, until)
	h := newOnboardingTestService(t)
	adm := &fakeAdmin{}
	h.Service.admin = adm
	got, err := h.signupAndMintKey(context.Background(), "cli@x.com", "password1", "", "cli@signup")
	if err != nil {
		t.Fatal(err)
	}
	if adm.discountAccount != got.AccountID || adm.discountBps != store.CompBps ||
		adm.discountUntil == nil || !adm.discountUntil.Equal(until) || adm.discountNote != signupCompNote {
		t.Fatalf("comp = %+v, want account %s comped until %v", adm, got.AccountID, until)
	}
	if adm.maxServers != signupCompMaxServers || adm.maxRam != signupCompMaxRamMB {
		t.Fatalf("caps = %d / %d", adm.maxServers, adm.maxRam)
	}
}

// main turns the signup comp on, through the same date the hand comp used.
func TestMainWiresSignupComp(t *testing.T) {
	src, err := os.ReadFile("../../cmd/controlplane/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "api.SignupCompUntil = time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)") {
		t.Fatal("cmd/controlplane/main.go no longer sets api.SignupCompUntil")
	}
}
