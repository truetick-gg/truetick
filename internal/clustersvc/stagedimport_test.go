package clustersvc_test

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// stageStream is a StageWorldImport upload of body for server id.
func stageStream(ctx context.Context, id string, body []byte) *fakeImportStream {
	return &fakeImportStream{ctx: ctx, chunks: []*clusterv1.WorldChunk{
		{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: id}}},
		{Msg: &clusterv1.WorldChunk_Data{Data: body}},
	}}
}

// The first phase of a world import (R-N4 B7b) hands the whole upload to
// StageArchive and nothing to the calls that replace /data: those wait for
// the commit, after the control plane's snapshot.
func TestStageWorldImportStagesWithoutReplacingData(t *testing.T) {
	backups := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, backups)
	if err := srv.StageWorldImport(stageStream(context.Background(), "s1", []byte("PK\x03\x04 world"))); err != nil {
		t.Fatalf("StageWorldImport: %v", err)
	}
	if backups.stagedServerID != "s1" || string(backups.stagedContent) != "PK\x03\x04 world" {
		t.Fatalf("staged %q for %q, want the upload for s1", backups.stagedContent, backups.stagedServerID)
	}
	if backups.importedServerID != "" || len(backups.committed) != 0 {
		t.Fatalf("staging replaced /data (import %q, commits %v)", backups.importedServerID, backups.committed)
	}
}

// The archive's own faults come back as ImportWorld's do — InvalidArgument,
// ImportArchiveRefusal and the reason — which the control plane shows the
// owner; a host-side failure does not.
func TestStageWorldImportRefusalsCarryTheReason(t *testing.T) {
	for _, stErr := range []error{
		fmt.Errorf("%w: zip: not a valid zip file", backup.ErrBadArchive),
		fmt.Errorf("%w: archive has too many entries (>200000)", backup.ErrTooLarge),
	} {
		srv := newStreamSrv(t, nil, &fakeBackupOps{stageErr: stErr})
		st := status.Convert(srv.StageWorldImport(stageStream(context.Background(), "s1", []byte("PK\x03\x04"))))
		if st.Code() != codes.InvalidArgument || st.Message() != clustersvc.ImportArchiveRefusal+stErr.Error() {
			t.Errorf("refusal for %q = %v %q, want InvalidArgument %q", stErr, st.Code(), st.Message(), clustersvc.ImportArchiveRefusal+stErr.Error())
		}
	}
	srv := newStreamSrv(t, nil, &fakeBackupOps{stageErr: fmt.Errorf("mkdir /srv/mc/s1.import: no space left on device")})
	if st := status.Convert(srv.StageWorldImport(stageStream(context.Background(), "s1", []byte("PK\x03\x04")))); st.Code() != codes.Internal {
		t.Errorf("host-side failure = %v %q, want Internal", st.Code(), st.Message())
	}
}

// A malformed id is refused before the upload is spooled.
func TestStageWorldImportRejectsAMalformedID(t *testing.T) {
	backups := &fakeBackupOps{}
	srv := newStreamSrv(t, nil, backups)
	if st := status.Convert(srv.StageWorldImport(stageStream(context.Background(), "../escaped", []byte("PK\x03\x04")))); st.Code() != codes.InvalidArgument {
		t.Fatalf("got %v %q, want InvalidArgument", st.Code(), st.Message())
	}
	if backups.stagedServerID != "" {
		t.Fatal("a malformed id reached StageArchive")
	}
}

// Staging touches nothing a running container uses, so it goes ahead while
// one runs — the commit is what refuses that — but it waits for the server's
// lock: it must never overlap a commit or a discard of the same server.
func TestStageWorldImportRunsBesideAContainerButNotBesideTheLock(t *testing.T) {
	backups := &fakeBackupOps{}
	srv, ctl, eng, _ := agentDataNode(t, &countingBackups{fakeBackupOps: backups})
	if err := eng.Start(context.Background(), "mc_s1"); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = ctl.WithServerLock("s1", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	done := make(chan error, 1)
	go func() { done <- srv.StageWorldImport(stageStream(context.Background(), "s1", []byte("PK\x03\x04"))) }()
	select {
	case err := <-done:
		t.Fatalf("staging finished (err %v) while another holder had s1's lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("staging beside a running container: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("staging never ran after the lock was released")
	}
	if backups.stagedServerID != "s1" {
		t.Fatal("nothing was staged")
	}
}

// A commit with nothing staged is NotFound — the control plane tells the owner
// to upload again — and a commit's host-side failure is Internal.
func TestCommitWorldImportAnswers(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want codes.Code
	}{
		{fmt.Errorf("%w for s1", backup.ErrNoStagedImport), codes.NotFound},
		{fmt.Errorf("%w: rename /srv/mc/s1.import: device busy", backup.ErrSwapIncomplete), codes.DataLoss},
		{fmt.Errorf("rename /srv/mc/s1.import: permission denied"), codes.Internal},
		{nil, codes.OK},
	} {
		srv := newStreamSrv(t, nil, &fakeBackupOps{commitErr: tc.err})
		_, err := srv.CommitWorldImport(context.Background(), &clusterv1.IdRequest{Id: "s1"})
		if status.Code(err) != tc.want {
			t.Errorf("commit answering %v: code %v (%v), want %v", tc.err, status.Code(err), err, tc.want)
		}
	}
}

// A discard drops the staged files under the server's lock — never from under
// a commit — whether or not the container runs; a malformed id never reaches
// the backup layer.
func TestDiscardWorldImport(t *testing.T) {
	backups := &fakeBackupOps{}
	srv, ctl, eng, _ := agentDataNode(t, &countingBackups{fakeBackupOps: backups})
	if err := eng.Start(context.Background(), "mc_s1"); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = ctl.WithServerLock("s1", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	done := make(chan error, 1)
	go func() {
		_, err := srv.DiscardWorldImport(context.Background(), &clusterv1.IdRequest{Id: "s1"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the discard finished (err %v) while another holder had s1's lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DiscardWorldImport: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the discard never ran after the lock was released")
	}
	if !reflect.DeepEqual(backups.discarded, []string{"s1"}) {
		t.Fatalf("discarded = %v, want [s1]", backups.discarded)
	}

	if _, err := srv.DiscardWorldImport(context.Background(), &clusterv1.IdRequest{Id: "../escaped"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("discard with a malformed id: %v, want InvalidArgument", err)
	}
	if len(backups.discarded) != 1 {
		t.Fatalf("a malformed id reached the backup layer: %v", backups.discarded)
	}
}

// countedStream is a stage upload that counts the frames read — safely, from
// another goroutine than the one reading them.
type countedStream struct {
	*fakeImportStream
	read atomic.Int32
}

func (s *countedStream) Recv() (*clusterv1.WorldChunk, error) {
	c, err := s.fakeImportStream.Recv()
	if err == nil {
		s.read.Add(1)
	}
	return c, err
}

func (s *countedStream) consumed() int { return int(s.read.Load()) }

// The upload is read before the server's lock is taken — an upload the owner
// is still sending must not hold a join (bak-01) — and only the extraction
// waits for the lock (B7b review, M8).
func TestStageWorldImportReadsTheUploadBeforeTheLock(t *testing.T) {
	backups := &fakeBackupOps{}
	srv, ctl, _, _ := agentDataNode(t, &countingBackups{fakeBackupOps: backups})
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = ctl.WithServerLock("s1", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	stream := &countedStream{fakeImportStream: stageStream(context.Background(), "s1", []byte("PK\x03\x04 world"))}
	done := make(chan error, 1)
	go func() { done <- srv.StageWorldImport(stream) }()
	deadline := time.Now().Add(5 * time.Second)
	for stream.consumed() < len(stream.chunks) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := stream.consumed(); n < len(stream.chunks) {
		t.Fatalf("read %d of %d frames while another holder had the lock — the upload waits for it", n, len(stream.chunks))
	}
	if backups.stagedServerID != "" {
		t.Fatal("extracted while another holder had the lock")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("StageWorldImport: %v", err)
	}
}

// A discard whose caller gave up while it waited for the lock is dropped: by
// the time the lock frees, the staged files may be a newer import's (B7b
// review, M7).
func TestDiscardWorldImportDropsACallerThatGaveUp(t *testing.T) {
	backups := &fakeBackupOps{}
	srv, ctl, _, _ := agentDataNode(t, &countingBackups{fakeBackupOps: backups})
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = ctl.WithServerLock("s1", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := srv.DiscardWorldImport(ctx, &clusterv1.IdRequest{Id: "s1"})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond) // let it reach the lock
	cancel()
	close(release)
	if err := <-done; status.Code(err) != codes.Canceled {
		t.Fatalf("discard for a caller that gave up: %v, want Canceled", err)
	}
	if len(backups.discarded) != 0 {
		t.Fatalf("discarded %v for a caller that had given up", backups.discarded)
	}
}
