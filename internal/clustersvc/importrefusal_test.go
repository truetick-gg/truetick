package clustersvc_test

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// The control plane's world-import route tells the owner why an agent refused
// an archive only when the refusal is InvalidArgument and its message is
// ImportArchiveRefusal followed by the reason (cmd/controlplane
// worldImportError, final review 2026-09-23). This pins the agent's half of
// that contract for both archive verdicts.
func TestImportWorldArchiveRefusalCarriesItsReason(t *testing.T) {
	for _, impErr := range []error{
		fmt.Errorf("%w: zip: not a valid zip file", backup.ErrBadArchive),
		fmt.Errorf("%w: archive has too many entries (>200000)", backup.ErrTooLarge),
	} {
		srv := newStreamSrv(t, nil, &fakeBackupOps{importErr: impErr})
		err := srv.ImportWorld(&fakeImportStream{
			ctx: context.Background(),
			chunks: []*clusterv1.WorldChunk{
				{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: "s1"}}},
				{Msg: &clusterv1.WorldChunk_Data{Data: []byte("PK\x03\x04")}},
			},
		})
		st, _ := status.FromError(err)
		if st.Code() != codes.InvalidArgument || st.Message() != clustersvc.ImportArchiveRefusal+impErr.Error() {
			t.Errorf("refusal for %q = %v %q, want InvalidArgument %q", impErr, st.Code(), st.Message(), clustersvc.ImportArchiveRefusal+impErr.Error())
		}
	}
	if clustersvc.ImportArchiveRefusal != "import archive: " {
		t.Errorf("ImportArchiveRefusal = %q: agents already deployed send \"import archive: \", and the control plane must keep reading it", clustersvc.ImportArchiveRefusal)
	}
}
