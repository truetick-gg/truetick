package api

import (
	"context"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/mcversions"
)

// MCVersions is the subset of *mcversions.Service the API uses: the live,
// release-only Minecraft version list (newest-first) plus the latest release.
type MCVersions interface {
	Versions(ctx context.Context) (versions []string, latest string, err error)
}

// SetMCVersions wires the Minecraft version source read by ListMinecraftVersions.
// When unset, the RPC serves mcversions.DefaultFallback.
func (s *Service) SetMCVersions(m MCVersions) { s.mcversions = m }

// ListMinecraftVersions returns the release version list for the panel's version
// dropdown. Unscoped/no-ownership (like the catalog RPCs): the list is global,
// not account-specific. It never fails hard — when the source is absent or
// errors, it serves the static fallback so the dropdown is never empty (honesty
// invariant: the UI must not show a broken/empty list).
func (s *Service) ListMinecraftVersions(ctx context.Context, _ *pb.ListMinecraftVersionsRequest) (*pb.ListMinecraftVersionsResponse, error) {
	if s.mcversions == nil {
		return &pb.ListMinecraftVersionsResponse{Versions: mcversions.DefaultFallback, Latest: mcversions.DefaultFallback[0]}, nil
	}
	versions, latest, err := s.mcversions.Versions(ctx)
	if err != nil {
		// The Service degrades internally, so an error here is unexpected; serve
		// the static fallback rather than surfacing a hard failure to the panel.
		log.Printf("ListMinecraftVersions: %v", err)
		return &pb.ListMinecraftVersionsResponse{Versions: mcversions.DefaultFallback, Latest: mcversions.DefaultFallback[0]}, nil
	}
	return &pb.ListMinecraftVersionsResponse{Versions: versions, Latest: latest}, nil
}

// mcVersionChecker is the optional half of the version source that knows
// every id Mojang has published (*mcversions.Service implements it).
type mcVersionChecker interface {
	Lookup(ctx context.Context, v string) (typ, latest string, sure bool)
}

// mcVersionTypes are the cores whose version is a Minecraft version. VELOCITY
// carries its own pinned version and PUMPKIN only LATEST.
var mcVersionTypes = map[string]bool{"PAPER": true, "PURPUR": true, "VANILLA": true, "FABRIC": true, "FORGE": true, "NEOFORGE": true}

// releaseOnlyTypes build Minecraft releases only: a snapshot or a release
// candidate is in Mojang's manifest but has no Paper/Purpur build, and would
// fail in itzg exactly like an unknown id.
var releaseOnlyTypes = map[string]string{"PAPER": "Paper", "PURPUR": "Purpur"}

// checkVersionRequest is the version check of a create or a version change:
// the charset (L-22 — the version flows to the itzg VERSION env) and the
// version's existence. It needs no server, so it runs before any guard.
func (s *Service) checkVersionRequest(ctx context.Context, typ, version string) error {
	if !validMCVersion(version) {
		return status.Error(codes.InvalidArgument, "invalid version")
	}
	return s.checkMCVersionExists(ctx, typ, version)
}

// checkMCVersionExists refuses a Minecraft version Mojang never published.
// The charset check (validMCVersion) lets any well-formed string through, so
// a Bedrock number such as 1.26.44 was stored and every start then failed in
// itzg with "Requested version 1.26.44 is not available" (two customers —
// 2026-10-16). Without a fetched manifest it does not refuse: the static
// fallback is too short to judge by.
func (s *Service) checkMCVersionExists(ctx context.Context, typ, version string) error {
	if version == "" || strings.EqualFold(version, "LATEST") || strings.EqualFold(version, "SNAPSHOT") || !mcVersionTypes[typ] {
		return nil
	}
	c, ok := s.mcversions.(mcVersionChecker)
	if !ok {
		return nil
	}
	kind, latest, sure := c.Lookup(ctx, version)
	if !sure || kind == "release" {
		return nil
	}
	hint := ""
	if latest != "" {
		hint = " such as " + latest
	}
	if kind == "" {
		return status.Errorf(codes.InvalidArgument, "%q is not in Mojang's list of Minecraft Java Edition versions. Use a Java version%s", version, hint)
	}
	if name, ok := releaseOnlyTypes[typ]; ok {
		return status.Errorf(codes.InvalidArgument, "%s builds Minecraft releases only, and %q is a %s. Use a release%s", name, version, strings.ReplaceAll(kind, "_", " "), hint)
	}
	return nil
}
