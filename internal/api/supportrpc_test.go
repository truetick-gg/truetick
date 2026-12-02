package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

// supportFakeMailer implements both Send and SendReplyTo, recording the last call.
type supportFakeMailer struct {
	to, replyTo, subject, text string
	sends                      int
	err                        error
}

func (m *supportFakeMailer) Send(to, subject, textBody, htmlBody string) error {
	m.sends++
	m.to, m.replyTo, m.subject, m.text = to, "", subject, textBody
	return m.err
}
func (m *supportFakeMailer) SendReplyTo(to, replyTo, subject, textBody, htmlBody string) error {
	m.sends++
	m.to, m.replyTo, m.subject, m.text = to, replyTo, subject, textBody
	return m.err
}

// plainFakeMailer has NO SendReplyTo — exercises the fallback branch.
type plainFakeMailer struct{ supportFakeMailer }

func (m *plainFakeMailer) SendReplyTo(to, replyTo, subject, textBody, htmlBody string) error {
	panic("must not be called: plainFakeMailer fallback test")
}

func supportSvc(m interface {
	Send(to, subject, textBody, htmlBody string) error
}) *Service {
	s := &Service{mailer: m}
	s.SetSupportEmail("support@truetick.gg")
	return s
}

func supportReq() *pb.SubmitSupportRequestRequest {
	return &pb.SubmitSupportRequestRequest{
		Email: "user@example.com", Message: "How do modpacks work?",
		Page: "/pricing", AccountId: "acc-1", ClientIp: "1.2.3.4",
	}
}

func TestSubmitSupportSendsWithReplyTo(t *testing.T) {
	m := &supportFakeMailer{}
	svc := supportSvc(m)
	if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); err != nil {
		t.Fatal(err)
	}
	if m.to != "support@truetick.gg" || m.replyTo != "user@example.com" {
		t.Fatalf("to=%q replyTo=%q", m.to, m.replyTo)
	}
	for _, want := range []string{"acc-1", "/pricing", "How do modpacks work?"} {
		if !strings.Contains(m.text, want) {
			t.Fatalf("body %q lacks %q", m.text, want)
		}
	}
}

// TestSubmitSupportAcceptsLongMultibyteMessage guards the rune-vs-byte length
// check: 3000 Cyrillic characters is 6000 bytes (over supportMessageMaxLen in
// bytes) but only 3000 runes (well under it) — must be accepted.
func TestSubmitSupportAcceptsLongMultibyteMessage(t *testing.T) {
	m := &supportFakeMailer{}
	svc := supportSvc(m)
	r := supportReq()
	r.Message = strings.Repeat("я", 3000)
	if _, err := svc.SubmitSupportRequest(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitSupportUnconfigured(t *testing.T) {
	for _, svc := range []*Service{
		{},                             // no mailer at all
		{mailer: &supportFakeMailer{}}, // mailer but SetSupportEmail never called
	} {
		if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("want FailedPrecondition, got %v", err)
		}
	}
}

func TestSubmitSupportValidation(t *testing.T) {
	svc := supportSvc(&supportFakeMailer{})
	cases := []*pb.SubmitSupportRequestRequest{
		{Email: "not-an-email", Message: "hi"},
		{Email: "Name <user@example.com>", Message: "hi"}, // display-name form rejected
		{Email: "user@example.com", Message: ""},
		{Email: "user@example.com", Message: strings.Repeat("x", 5001)},
		{Email: "user@example.com", Message: strings.Repeat("я", 5001)}, // 5001 runes, 10002 bytes
	}
	for i, r := range cases {
		if _, err := svc.SubmitSupportRequest(context.Background(), r); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("case %d: want InvalidArgument, got %v", i, err)
		}
	}
}

func TestSubmitSupportRateLimit(t *testing.T) {
	m := &supportFakeMailer{}
	svc := supportSvc(m)
	for i := 0; i < 5; i++ {
		if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("6th same-account send: want ResourceExhausted, got %v", err)
	}
	// A different key (anonymous, other IP) is NOT affected.
	anon := supportReq()
	anon.AccountId, anon.ClientIp = "", "9.9.9.9"
	if _, err := svc.SubmitSupportRequest(context.Background(), anon); err != nil {
		t.Fatalf("other-key send blocked: %v", err)
	}
}

func TestSubmitSupportAnonymousMarker(t *testing.T) {
	m := &supportFakeMailer{}
	svc := supportSvc(m)
	r := supportReq()
	r.AccountId = ""
	if _, err := svc.SubmitSupportRequest(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.text, "(anonymous)") {
		t.Fatalf("body %q lacks anonymous marker", m.text)
	}
}

func TestSubmitSupportMailerErrorIsInternal(t *testing.T) {
	svc := supportSvc(&supportFakeMailer{err: errors.New("smtp down")})
	if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); status.Code(err) != codes.Internal {
		t.Fatalf("want Internal, got %v", err)
	}
}

func TestSubmitSupportFallbackWithoutReplyTo(t *testing.T) {
	m := &plainFakeMailer{}
	// Interface trick: pass only the Send-capable half so the type-assert fails
	// and the fallback branch runs. plainFakeMailer panics if SendReplyTo is hit.
	svc := &Service{mailer: sendOnly{m}}
	svc.SetSupportEmail("support@truetick.gg")
	if _, err := svc.SubmitSupportRequest(context.Background(), supportReq()); err != nil {
		t.Fatal(err)
	}
	if m.sends != 1 {
		t.Fatalf("fallback Send not used, sends=%d", m.sends)
	}
}

// sendOnly hides every method except Send so the replyToSender assert fails.
type sendOnly struct{ inner *plainFakeMailer }

func (s sendOnly) Send(to, subject, textBody, htmlBody string) error {
	return s.inner.supportFakeMailer.Send(to, subject, textBody, htmlBody)
}
