package api

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/mcversions"
	"mchost/internal/templates"
)

// ListTemplates returns the curated server-template catalog. Unscoped (no
// ownership required): the catalog is global, not account-specific.
func (s *Service) ListTemplates(_ context.Context, _ *pb.ListTemplatesRequest) (*pb.ListTemplatesResponse, error) {
	out := &pb.ListTemplatesResponse{}
	for _, t := range templates.Catalog() {
		out.Templates = append(out.Templates, &pb.Template{
			Id:          t.ID,
			Name:        t.Name,
			Description: t.Description,
			ServerType:  t.ServerType,
			Version:     t.Version,
			RamMb:       int32(t.RamMb),
			Plan:        t.Plan,
			Properties:  t.Properties,
			Motd:        t.Motd,
			Modpack: &pb.TemplateModpack{
				Platform: t.Modpack.Platform,
				Ref:      t.Modpack.Ref,
				Version:  t.Modpack.Version,
			},
		})
	}
	return out, nil
}

// CreateServerFromTemplate creates a server from the named template, deriving
// the id/hostname/container from the caller-supplied Name and applying any
// overrides. Delegates to CreateServer for the actual provisioning.
func (s *Service) CreateServerFromTemplate(ctx context.Context, r *pb.CreateServerFromTemplateRequest) (*pb.Server, error) {
	acc := callerAccount(ctx)
	if acc == "" {
		return nil, status.Error(codes.PermissionDenied, "missing caller account")
	}
	tpl, ok := templates.Get(r.GetTemplateId())
	if !ok {
		return nil, status.Error(codes.NotFound, "unknown template")
	}
	id := templates.ParseLabel(r.GetName())
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "name must contain letters or numbers")
	}
	hostname := id
	if s.domain != "" {
		hostname = id + "." + s.domain
	}
	ov := r.GetOverrides()
	req := &pb.CreateServerRequest{
		Id:              id,
		Hostname:        hostname,
		Container:       "mc_" + id,
		Addr:            "",
		AccountId:       acc,
		Type:            tpl.ServerType,
		Region:          firstNonEmpty(ov.GetRegion(), "na"),
		Plan:            firstNonEmpty(ov.GetPlan(), tpl.Plan),
		Motd:            tpl.Motd,
		Properties:      tpl.Properties,
		ModpackPlatform: tpl.Modpack.Platform,
		ModpackRef:      tpl.Modpack.Ref,
		ModpackVersion:  tpl.Modpack.Version,
	}
	if ov.GetRamMb() > 0 {
		req.RamMb = ov.GetRamMb()
	} else {
		req.RamMb = int32(tpl.RamMb)
	}
	req.Version = firstNonEmpty(ov.GetVersion(), tpl.Version)
	if req.Version == "" {
		req.Version = s.newestVersion(ctx)
	}
	return s.CreateServer(ctx, req)
}

// newestVersion resolves the latest MC release via the configured version
// source, or the static fallback when no source is wired.
func (s *Service) newestVersion(ctx context.Context) string {
	if s.mcversions == nil {
		return mcversions.DefaultFallback[0]
	}
	_, latest, err := s.mcversions.Versions(ctx)
	if err != nil || latest == "" {
		return mcversions.DefaultFallback[0]
	}
	return latest
}

// firstNonEmpty returns the first non-empty string from vs, or "" if all are empty.
func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
