package api

import (
	"context"
	"strings"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// While TrueTick shuts down every door that creates something is shut before
// it touches anything: a zero Service (no store, no checkout) proves the gate
// comes first, and the error names the day and what is closed.
func TestServiceClosingShutsTheDoors(t *testing.T) {
	ServiceClosing = true
	t.Cleanup(func() { ServiceClosing = false })
	s := &Service{}
	ctx := context.Background()
	check := func(name, what string, err error) {
		t.Helper()
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("%s: code %v (%v), want FailedPrecondition", name, status.Code(err), err)
		}
		if msg := status.Convert(err).Message(); !strings.Contains(msg, ServiceClosesOn) || !strings.Contains(msg, what) {
			t.Fatalf("%s: message %q lacks the day or %q", name, msg, what)
		}
	}
	_, err := s.Signup(ctx, &pb.SignupRequest{Email: "a@example.com", Password: "longenough"})
	check("Signup", "sign-ups", err)
	_, err = s.signupAndMintKey(ctx, "a@example.com", "longenough", "", "k")
	check("signupAndMintKey", "sign-ups", err)
	_, err = s.CreateServer(ctx, &pb.CreateServerRequest{AccountId: "acc"})
	check("CreateServer", "new servers", err)
	_, err = s.CreateCheckoutLink(ctx, &pb.CreateCheckoutLinkRequest{AmountUsd: 10})
	check("CreateCheckoutLink", "top-ups", err)
}
