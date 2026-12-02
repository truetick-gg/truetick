package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func TestSetDomain(t *testing.T) {
	svc, _ := newAlertSvc()
	svc.SetDomain("truetick.gg")
	if svc.domain != "truetick.gg" {
		t.Fatalf("domain=%q", svc.domain)
	}
}

func TestListTemplates(t *testing.T) {
	svc, _ := newAlertSvc()
	res, err := svc.ListTemplates(ownerCtx("a"), &pb.ListTemplatesRequest{})
	if err != nil || len(res.Templates) == 0 {
		t.Fatalf("ListTemplates: n=%d err=%v", len(res.GetTemplates()), err)
	}
}

func TestCreateFromTemplateDerivesAndDelegates(t *testing.T) {
	svc, _ := newAlertSvc()
	svc.SetDomain("truetick.gg")

	// unknown template → NotFound
	if _, err := svc.CreateServerFromTemplate(ownerCtx("a"), &pb.CreateServerFromTemplateRequest{TemplateId: "nope", Name: "x"}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown: want NotFound got %v", status.Code(err))
	}

	// empty name (all non-alphanumeric) → InvalidArgument
	if _, err := svc.CreateServerFromTemplate(ownerCtx("a"), &pb.CreateServerFromTemplateRequest{TemplateId: "paper-survival", Name: "***"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty name: want InvalidArgument got %v", status.Code(err))
	}

	// happy path delegates to CreateServer (which the test svc backs with a fake store/provision);
	// assert the derived id/hostname reached the create path.
	srv, err := svc.CreateServerFromTemplate(ownerCtx("a"), &pb.CreateServerFromTemplateRequest{TemplateId: "paper-survival", Name: "My Server"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if srv.Id != "my-server" || srv.Hostname != "my-server.truetick.gg" {
		t.Fatalf("derived id=%q hostname=%q", srv.Id, srv.Hostname)
	}
}
