package api

import (
	"context"
	"errors"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// prereleaseOnlyMarker is the phrase AddServerMod's pre-release refusal always
// carries. The panel (web/components/ModsManager.tsx PRERELEASE_ONLY_MARKER)
// offers the version picker when it sees it, so the two must stay identical.
const prereleaseOnlyMarker = "only pre-releases"

// ListModVersions lists the builds of one catalog project this server can pin
// (catalog.Service.ProjectVersions). It reads nothing of the account but the
// server's type and version, and is scoped like ListServerMods.
func (s *Service) ListModVersions(ctx context.Context, r *pb.ListModVersionsRequest) (*pb.ListModVersionsResponse, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	switch r.Source {
	case "modrinth":
	case "curseforge":
		if !s.catalog.CFEnabled() {
			return nil, status.Error(codes.FailedPrecondition, "curseforge is not available yet")
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "source must be modrinth or curseforge")
	}
	// Same charset as AddServerMod: the ref goes into an upstream URL path.
	if !validModRef(r.ProjectId) {
		return nil, status.Error(codes.InvalidArgument, "invalid project_id")
	}
	if !catalog.Checkable(srv.Type, srv.Version) {
		return nil, status.Errorf(codes.FailedPrecondition, "versions can't be listed for a server on %s %s: the catalog is asked by exact Minecraft version", serverTypeLabel(srv.Type), srv.Version)
	}
	listCtx, cancel := context.WithTimeout(ctx, modCompatCheckTimeout)
	defer cancel()
	list, err := s.catalog.ProjectVersions(listCtx, r.Source, r.ProjectId, srv.Type, srv.Version)
	if err != nil {
		return nil, modVersionsError(r.ProjectId, r.Source, err)
	}
	out := &pb.ListModVersionsResponse{Partial: list.Partial}
	for _, v := range list.Versions {
		pv := &pb.ModVersion{Id: v.ID, Number: v.Number, VersionType: v.Type}
		if !v.Published.IsZero() {
			pv.PublishedUnix = v.Published.Unix()
		}
		out.Versions = append(out.Versions, pv)
	}
	return out, nil
}

// pinIsABuild refuses a pin that names no build published for this server
// (catalog.PinFits: exact on both rails, not a lookup in a possibly partial
// list). Only reached where catalog.Checkable holds: on LATEST/SNAPSHOT there
// is no exact version to check against, and a pin is stored as given, as it
// was before this check existed.
//
// It returns the build's label (version number or CF file name) for the row.
func (s *Service) pinIsABuild(ctx context.Context, r *pb.AddServerModRequest, srv store.Server) (string, error) {
	build, err := s.catalog.PinFits(ctx, r.Source, r.ProjectId, r.VersionSpec, srv.Type, srv.Version)
	switch {
	case err == nil:
		return shownName(build.Number, ""), nil
	case errors.Is(err, catalog.ErrPinNotABuild):
		// Not "would stop this server from starting": a build for a nearby
		// version might run. What is known is that it is not published for
		// this one.
		return "", status.Errorf(codes.FailedPrecondition, "%s has no build %q published for %s %s on %s. Choose one of the versions listed for this server", modDisplayName(r), r.VersionSpec, serverTypeLabel(srv.Type), srv.Version, sourceLabel(r.Source))
	case errors.Is(err, catalog.ErrCFFileIDRequired):
		return "", status.Errorf(codes.FailedPrecondition, "%q is not a CurseForge file id. CurseForge builds are pinned by the numeric file id", r.VersionSpec)
	}
	return "", modVersionsError(modDisplayName(r), r.Source, err)
}

// modVersionsError maps a ProjectVersions failure. Anything that is not a
// verdict about the project fails closed as "try again": not knowing the
// builds is not permission to install one.
func modVersionsError(name, source string, err error) error {
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return status.Errorf(codes.NotFound, "%s was not found on %s", name, sourceLabel(source))
	case errors.Is(err, catalog.ErrCFNumericIDRequired):
		return status.Errorf(codes.FailedPrecondition, "%s is not a numeric CurseForge project id", name)
	}
	log.Printf("ProjectVersions %q/%q: %v", source, name, err)
	return status.Error(codes.Unavailable, "could not load versions right now. Try again in a minute")
}
