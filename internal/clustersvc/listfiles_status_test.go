package clustersvc_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// ListFiles is asked about folders that do not exist yet as a matter of
// course: a server that has never started has no mods/ or plugins/ folder
// (provision creates the data dir alone), and the catalog's dependency gate
// lists exactly those folders. On the control node the store's own
// os.ErrNotExist reaches internal/api, which reads it as an empty folder; on
// an agent node this handler used to wrap it — and every other error — as
// Internal, so the same fresh server would read as "could not list" and every
// catalog add that brought a dependency would be refused with a retry that
// never helped (an unshipped state of the dependency gate, caught before it
// ran in production). Through fileOpStatus the error crosses the hop as what
// it is, like it already does for StatPath, Rename, Mkdir, Copy and CreateFile.
func TestNodeServer_ListFiles_MapsFileErrorsLikeTheOtherFileHandlers(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		// The shape files.FileStore.List really returns for a missing folder:
		// the os.Root error, wrapped, not the bare sentinel.
		{"missing folder", fmt.Errorf("openat mods: %w", os.ErrNotExist), codes.NotFound},
		{"path outside the data dir", files.ErrInvalidPath, codes.InvalidArgument},
		{"anything else", fmt.Errorf("readdirent mods: input/output error"), codes.Internal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newSrvWithDeps(&fakeController{}, &fakeProvisioner{}, &fakeFileOps{listErr: tc.err}, nil, nil, nil)
			_, err := srv.ListFiles(context.Background(), &clusterv1.FilesListRequest{ServerId: "s1", Path: "mods"})
			if got := status.Code(err); got != tc.want {
				t.Fatalf("ListFiles(%v): code %v, want %v (%v)", tc.err, got, tc.want, err)
			}
		})
	}
}
