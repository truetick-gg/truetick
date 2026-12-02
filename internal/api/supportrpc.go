package api

import (
	"context"
	"log"
	"net/mail"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/email"
	pb "mchost/internal/genpb/controlplane/v1"
)

// supportMessageMaxLen mirrors the widget's client-side textarea cap, counted
// in runes (the textarea's maxLength counts UTF-16 units, but this bound is
// generous enough that the two only disagree deep in astral-plane territory).
const supportMessageMaxLen = 5000

// replyToSender is the optional Mailer capability used to set Reply-To on
// support mail; email.SMTPMailer implements it. A Mailer without it still
// works — the visitor's address is always embedded in the body too.
type replyToSender interface {
	SendReplyTo(to, replyTo, subject, textBody, htmlBody string) error
}

// SubmitSupportRequest relays a support-widget message to the operator inbox.
// Panel-only (keyDenied): account_id/client_ip arrive from the trusted
// gateway, not from the end user directly.
func (s *Service) SubmitSupportRequest(ctx context.Context, r *pb.SubmitSupportRequestRequest) (*pb.SubmitSupportRequestResponse, error) {
	if s.mailer == nil || s.supportEmail == "" || s.supportLimiter == nil {
		return nil, status.Error(codes.FailedPrecondition, "email channel is not configured")
	}
	raw := strings.TrimSpace(r.Email)
	addr, err := mail.ParseAddress(raw)
	// Bare address only: rejecting "Name <a@b>" forms keeps the Reply-To value
	// a plain validated address (belt to hdrSafe's braces).
	if err != nil || addr.Address != raw {
		return nil, status.Error(codes.InvalidArgument, "enter a valid email address")
	}
	msg := strings.TrimSpace(r.Message)
	if msg == "" {
		return nil, status.Error(codes.InvalidArgument, "message is empty")
	}
	if utf8.RuneCountInString(msg) > supportMessageMaxLen {
		return nil, status.Error(codes.InvalidArgument, "message is too long")
	}
	// Rate-limit key: the account when known, else the forwarded client IP.
	// An empty IP still buckets (one shared anonymous key) — never unlimited.
	key := "acct:" + r.AccountId
	if r.AccountId == "" {
		key = "ip:" + strings.TrimSpace(r.ClientIp)
	}
	if !s.supportLimiter.allow(key) {
		return nil, status.Error(codes.ResourceExhausted, "too many messages. Please try again later")
	}
	subject, text := email.SupportRequestContent(addr.Address, r.AccountId, r.Page, msg)
	var sendErr error
	if rt, ok := s.mailer.(replyToSender); ok {
		sendErr = rt.SendReplyTo(s.supportEmail, addr.Address, subject, text, "")
	} else {
		sendErr = s.mailer.Send(s.supportEmail, subject, text, "")
	}
	if sendErr != nil {
		log.Printf("SubmitSupportRequest: send: %v", sendErr)
		return nil, status.Error(codes.Internal, "could not send right now")
	}
	return &pb.SubmitSupportRequestResponse{}, nil
}
