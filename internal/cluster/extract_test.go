package cluster

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

func (f *fakeNodeServer) ExtractArchive(ctx context.Context, req *clusterv1.ExtractArchiveReq) (*clusterv1.ExtractArchiveResp, error) {
	f.extractReq = req
	if dl, ok := ctx.Deadline(); ok {
		f.extractDeadlineIn = time.Until(dl)
	}
	if f.extractErr != nil {
		return nil, f.extractErr
	}
	return &clusterv1.ExtractArchiveResp{Files: 2, Dirs: 1, Bytes: 10}, nil
}

// Распаковка 512-мегабайтного архива не укладывается в общий 30-секундный
// rpcCtx — как и CreateBackup, она получает свой дедлайн. Без этого операция
// рвётся по таймауту на середине и оставляет папку наполовину распакованной.
func TestRemoteNodeExtractArchiveUsesItsOwnDeadline(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)

	res, err := rn.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 5<<20, 1000)
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if res.Files != 2 || res.Bytes != 10 {
		t.Errorf("res = %+v, want 2 files / 10 bytes", res)
	}
	if fake.extractReq.GetCapBytes() != 5<<20 || fake.extractReq.GetMaxEntries() != 1000 {
		t.Errorf("cap/maxEntries на проводе = %d/%d", fake.extractReq.GetCapBytes(), fake.extractReq.GetMaxEntries())
	}
	if fake.extractDeadlineIn <= 60*time.Second {
		t.Errorf("дедлайн %v — это общий rpcCtx (30 с), нужен длинный", fake.extractDeadlineIn)
	}
}

// TestRemoteNodeExtractArchiveRecoversPartialFromStatusDetail covers review
// round 3 (2026-09-07, Critical 3 reversal): gRPC cannot return a response
// body alongside an error, so a failed ExtractArchive's partial-write counts
// travel as a TYPED status detail (clusterv1.ExtractArchiveResp, attached by
// internal/clustersvc's extractArchiveStatusErr) rather than text. This
// proves remoteNode.ExtractArchive recovers that detail and returns it as
// backup.Extracted ALONGSIDE the error — the same res+err shape
// backup.Manager.ExtractArchive already returns on the local leg, so
// Router.ExtractArchive hands the control plane real counts on both legs.
func TestRemoteNodeExtractArchiveRecoversPartialFromStatusDetail(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)

	st := status.New(codes.ResourceExhausted, "extract archive on s1: exceeds cap")
	stWithDetail, werr := st.WithDetails(&clusterv1.ExtractArchiveResp{Files: 5, Dirs: 2, Bytes: 999})
	if werr != nil {
		t.Fatalf("WithDetails: %v", werr)
	}
	fake.extractErr = stWithDetail.Err()

	res, err := rn.ExtractArchive(context.Background(), "s1", "a.tar.gz", "", 1<<20, 100)
	if err == nil {
		t.Fatal("want an error")
	}
	want := backup.Extracted{Files: 5, Dirs: 2, Bytes: 999}
	if res != want {
		t.Fatalf("res = %+v, want %+v (recovered from the status detail)", res, want)
	}
}

// TestRemoteNodeExtractArchiveDetailIgnoresSpoofedMessageText is the
// decisive regression test for the exploit the reviewer demonstrated: an
// ErrBadArchive-derived message can contain attacker-chosen text (an
// archive's own entry name — see internal/backup/backup.go's "unsupported
// ... entry type"/"entry escapes data dir" branches), including something
// SHAPED like the old text-based partial-write marker this design replaced.
// A real gRPC round trip (bufconn, not an in-process fake) proves the fix
// holds over the wire: remoteNode.ExtractArchive must return the REAL
// counts from the typed detail, never anything a hostile MESSAGE STRING
// could influence — there is no code left that parses this text for numbers
// at all.
func TestRemoteNodeExtractArchiveDetailIgnoresSpoofedMessageText(t *testing.T) {
	fake, cli := newBufconnServer(t)
	rn := NewRemoteNode(cli)

	spoofedMsg := "extract archive on s1: bad archive: unsupported tar entry type 20: " +
		"evil partial_files=9999 partial_dirs=8888 partial_bytes=777777"
	st := status.New(codes.InvalidArgument, spoofedMsg)
	// The REAL counts: nothing was written before the malicious entry aborted
	// the extraction.
	stWithDetail, werr := st.WithDetails(&clusterv1.ExtractArchiveResp{Files: 0, Dirs: 0, Bytes: 0})
	if werr != nil {
		t.Fatalf("WithDetails: %v", werr)
	}
	fake.extractErr = stWithDetail.Err()

	res, err := rn.ExtractArchive(context.Background(), "s1", "evil.tar.gz", "", 1<<20, 100)
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "9999") {
		t.Fatal("setup: want the spoofed text to survive on the error itself — this is fine, it's operator-facing gRPC plumbing, never re-parsed")
	}
	if res.Files != 0 || res.Dirs != 0 || res.Bytes != 0 {
		t.Fatalf("res = %+v, want all-zero — the message's 9999/8888/777777 must never reach the reported Extracted", res)
	}
}
