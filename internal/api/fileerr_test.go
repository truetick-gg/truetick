package api

import (
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// remoteHostPath is what an agent node's error text actually looks like: it is
// built by clustersvc.fileOpStatus("stat path", id, err), which embeds the raw
// store error, and an os error carries the data plane's absolute host path.
// A tenant must never see this string.
const remoteHostPath = "/srv/mchost/data/s1/x"

// TestFileErrMapsRemoteStatusCodes drives fileErr through a real file RPC.
//
// Two things are under test at once, and they pull in opposite directions:
//
//  1. The CODE must survive the cluster hop. Before this, every gRPC status
//     coming back from an agent node fell into fileErr's default branch, so a
//     missing path answered NotFound for a server on the control node and
//     "internal error" for the same request against a server on an agent node —
//     which is where most of the fleet lives.
//  2. The MESSAGE must NOT survive it. Passing the node's text through would
//     hand the caller our host layout.
func TestFileErrMapsRemoteStatusCodes(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantMsg  string
	}{
		{
			name:     "remote NotFound keeps its code, loses its message",
			err:      status.Errorf(codes.NotFound, "stat path s1: not found: stat %s: no such file or directory", remoteHostPath),
			wantCode: codes.NotFound,
			wantMsg:  "not found",
		},
		{
			name:     "remote InvalidArgument",
			err:      status.Errorf(codes.InvalidArgument, "stat path s1: invalid path: %s", remoteHostPath),
			wantCode: codes.InvalidArgument,
			wantMsg:  "invalid path",
		},
		{
			name:     "remote FailedPrecondition",
			err:      status.Errorf(codes.FailedPrecondition, "copy s1: exceeds disk quota: %s", remoteHostPath),
			wantCode: codes.FailedPrecondition,
			wantMsg:  quotaExceededText,
		},
		{
			// files.ErrDestinationExists (S2b-2b Task 2 review finding: a
			// directory on either side of a rename/copy collision) forwarded
			// from an agent node — must keep AlreadyExists, not fall to
			// Internal, the same way it does for a server on the control node.
			name:     "remote AlreadyExists",
			err:      status.Errorf(codes.AlreadyExists, "copy s1: destination exists and can't be replaced this way: %s", remoteHostPath),
			wantCode: codes.AlreadyExists,
			wantMsg:  destinationExistsText,
		},
		{
			// The pre-existing Unimplemented case must keep winning: an agent
			// older than the RPC is a rollout state, not a caller mistake.
			name:     "remote Unimplemented still means the node is updating",
			err:      status.Errorf(codes.Unimplemented, "unknown method StatPath %s", remoteHostPath),
			wantCode: codes.FailedPrecondition,
			wantMsg:  nodeUpdatingText,
		},
		{
			// Proves the new code-matching cases did not shadow the sentinels:
			// a LOCAL os error carries no gRPC status, so it must still be
			// classified by errors.Is, not by status.Code (which would say
			// Unknown and drop it into default).
			name:     "local os.ErrNotExist still maps by sentinel",
			err:      os.ErrNotExist,
			wantCode: codes.NotFound,
			wantMsg:  "not found",
		},
		{
			// ErrServerMoving is itself a FailedPrecondition. It is raised
			// LOCALLY by cluster.Router before any RPC leaves the box
			// (router.go:121, wrapped with %w), so errors.Is matches it and it
			// must keep its own specific busy text rather than being swallowed
			// by the generic remote FailedPrecondition message.
			name:     "ErrServerMoving keeps its specific busy text",
			err:      lifecycle.ErrServerMoving,
			wantCode: codes.FailedPrecondition,
			wantMsg:  lifecycle.ErrServerMovingBusyText,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := ownerCtx("a")
			fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
			svc := filesSvc(fc, &filesRouter{statErr: tc.err})

			_, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1", Path: "x"})
			if err == nil {
				t.Fatalf("StatPath returned no error for %v", tc.err)
			}
			st, ok := status.FromError(err)
			if !ok {
				t.Fatalf("StatPath returned a non-status error: %v", err)
			}
			if st.Code() != tc.wantCode {
				t.Errorf("code = %v, want %v (err: %v)", st.Code(), tc.wantCode, err)
			}
			// Equality, not "contains": a substring assertion would pass on a
			// message that also carried the remote text appended to it.
			if st.Message() != tc.wantMsg {
				t.Errorf("message = %q, want %q", st.Message(), tc.wantMsg)
			}
		})
	}
}

// TestFileErrNeverLeaksTheRemoteMessage is the leak guard, kept separate so it
// cannot be weakened by a change to the mapping table above. Every code that now
// crosses the boundary is checked, because the leak is in the message and the
// message is what changes per code.
func TestFileErrNeverLeaksTheRemoteMessage(t *testing.T) {
	remoteCodes := []codes.Code{
		codes.NotFound,
		codes.InvalidArgument,
		codes.FailedPrecondition,
		codes.AlreadyExists,
		codes.Unimplemented,
		codes.Internal, // unmapped: falls to default, must not leak either
	}
	for _, c := range remoteCodes {
		t.Run(c.String(), func(t *testing.T) {
			ctx := ownerCtx("a")
			fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
			remote := status.Errorf(c, "stat path s1: open %s: permission denied", remoteHostPath)
			svc := filesSvc(fc, &filesRouter{statErr: remote})

			_, err := svc.StatPath(ctx, &pb.StatPathRequest{Id: "s1", Path: "x"})
			if err == nil {
				t.Fatal("StatPath returned no error")
			}
			// Guard against a vacuous pass: if the fixture ever stopped
			// containing the host path, "absent from the reply" would be
			// trivially true and this test would protect nothing.
			if !strings.Contains(remote.Error(), remoteHostPath) {
				t.Fatalf("fixture no longer carries %q — the assertion below would be vacuous", remoteHostPath)
			}
			if strings.Contains(err.Error(), remoteHostPath) {
				t.Fatalf("the node's host path leaked to the caller: %v", err)
			}
			// Same for the node-side operation prefix: "stat path s1: ..." is
			// our internal wording and has no business in a tenant's reply.
			if strings.Contains(err.Error(), "permission denied") {
				t.Fatalf("the node's raw error text leaked to the caller: %v", err)
			}
		})
	}
}
