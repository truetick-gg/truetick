package clustersvc_test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/clustersvc"
	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// fakeExtractOps implements only ExtractArchive; every other BackupOps method
// is promoted, unimplemented, from the embedded nil interface — none of these
// tests exercise them, so a nil embed is enough to satisfy the interface
// without dragging in the full fakeBackupOps fixture from nodeserver_test.go.
type fakeExtractOps struct {
	clustersvc.BackupOps

	gotServerID, gotArchive, gotDest string
	gotCap                           int64
	gotMaxEntries                    int
	res                              backup.Extracted
	err                              error
}

func (f *fakeExtractOps) ExtractArchive(_ context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	f.gotServerID, f.gotArchive, f.gotDest = serverID, archiveRel, destRel
	f.gotCap, f.gotMaxEntries = capBytes, maxEntries
	return f.res, f.err
}

// newExtractTestServer builds a bare NodeServer with fake wired into the same
// backups field the real backup.Manager occupies in production (see
// newStreamSrv/newImportBackupTestServer for the neighbouring pattern) — no
// files/console/logs deps, since ExtractArchive touches none of them.
func newExtractTestServer(t *testing.T, fake *fakeExtractOps) *clustersvc.NodeServer {
	t.Helper()
	as := clustersvc.NewAgentStore()
	return clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as,
		clustersvc.WithBackupOps(fake),
	)
}

// Кап приходит СВЕРХУ и обязан дойти до слоя, который его применяет. Ровно эта
// дыра стоила инцидента 2026-09-06: аплоад передавал кап, а агент его выбрасывал
// и резал по своему хардкоду, из-за чего один файл вёл себя по-разному на
// control- и agent-ноде.
func TestNodeServerExtractArchivePassesTheCallersCap(t *testing.T) {
	fake := &fakeExtractOps{res: backup.Extracted{Files: 3, Dirs: 1, Bytes: 42}}
	srv := newExtractTestServer(t, fake)

	resp, err := srv.ExtractArchive(context.Background(), &clusterv1.ExtractArchiveReq{
		ServerId: "s1", ArchivePath: "plugins/a.tar.gz", DestDir: "plugins",
		CapBytes: 5 << 20, MaxEntries: 1000,
	})
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if fake.gotCap != 5<<20 || fake.gotMaxEntries != 1000 {
		t.Errorf("cap/maxEntries = %d/%d, want 5MiB/1000", fake.gotCap, fake.gotMaxEntries)
	}
	if resp.Files != 3 || resp.Dirs != 1 || resp.Bytes != 42 {
		t.Errorf("resp = %+v, want 3/1/42", resp)
	}
}

// leakedHostPath stands in for internal/backup's own on-disk layout — the
// exact kind of detail extractArchiveStatus must keep off the wire. It is
// deliberately shaped like a REAL absolute path under dataRoot (see
// extract.go:80's "%w: %s" wrap of files.ErrInvalidPath) so this test fails
// the moment someone "simplifies" extractArchiveStatus back to %v-ing err.
const leakedHostPath = "/srv/mchost/data/other-tenant/secret"

func TestNodeServerExtractArchiveMapsErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
		// msgHas is a substring the status message MUST contain — proof the
		// customer still learns what went wrong even with the raw error text
		// stripped out.
		msgHas string
	}{
		{"bad archive", backup.ErrBadArchive, codes.InvalidArgument, "bad archive"},
		{"too large", backup.ErrTooLarge, codes.ResourceExhausted, "exceeds cap"},
		{"missing destination", os.ErrNotExist, codes.NotFound, "not found"},
		// The sentinel that actually carries an absolute host path in
		// production (internal/backup/extract.go's belt-and-braces escape
		// check wraps files.ErrInvalidPath with the full archivePath/destPath
		// under dataRoot). Wrapping the same sentinel with a recognisable
		// fake absolute path here reproduces that shape without depending on
		// backup.Manager's real dataRoot.
		{"invalid path", fmt.Errorf("%w: %s", files.ErrInvalidPath, leakedHostPath), codes.InvalidArgument, "invalid path"},
		{"invalid server id", fmt.Errorf("%w: serverID=%q", backup.ErrInvalidID, "../../etc"), codes.InvalidArgument, "invalid server id"},
		// The everyday merge collision (whole-branch review, 2026-09-07): the
		// archive brings a folder where the destination already holds a plain
		// file. With no case of its own this fell through to Internal, and the
		// control plane turned that into "internal error" for the owner. Its
		// message carries the colliding path, which is ARCHIVE-derived — so
		// wrapping leakedHostPath here makes the shared leak assertion below
		// prove this branch keeps that text off the wire too.
		{"path conflict", fmt.Errorf("%w: %s exists and is not a directory", backup.ErrPathConflict, leakedHostPath), codes.FailedPrecondition, "path conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newExtractTestServer(t, &fakeExtractOps{err: tc.err})
			_, err := srv.ExtractArchive(context.Background(), &clusterv1.ExtractArchiveReq{
				ServerId: "s1", ArchivePath: "a.tar.gz",
			})
			st, _ := status.FromError(err)
			if st.Code() != tc.want {
				t.Fatalf("code = %v, want %v (err %v)", st.Code(), tc.want, err)
			}
			if !strings.Contains(st.Message(), tc.msgHas) {
				t.Errorf("message = %q, want it to contain %q", st.Message(), tc.msgHas)
			}
			// The regression this whole test exists for: no status message,
			// for ANY sentinel, may echo the underlying error's absolute
			// host path. This is the assertion a reverted %v silently
			// breaks — code and msgHas alone would still pass.
			if strings.Contains(st.Message(), leakedHostPath) {
				t.Errorf("message = %q leaked the absolute host path %q", st.Message(), leakedHostPath)
			}
		})
	}
}

// extractedDetail finds the ExtractArchiveResp gRPC status detail
// extractArchiveStatusErr attaches to every ExtractArchive failure — the
// typed channel that replaced the text-based "partial_files=N ..." marker
// (review round 3, 2026-09-07: the marker could be forged by naming an
// archive entry after it, since ErrBadArchive echoes entry names verbatim).
func extractedDetail(t *testing.T, err error) *clusterv1.ExtractArchiveResp {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("%v is not a gRPC status", err)
	}
	for _, d := range st.Details() {
		if resp, ok := d.(*clusterv1.ExtractArchiveResp); ok {
			return resp
		}
	}
	t.Fatalf("status %v carries no ExtractArchiveResp detail", st)
	return nil
}

// TestNodeServerExtractArchiveReportsPartialWriteOnFailure covers review
// Critical 3: ExtractArchive writes in place with no rollback, so a failure
// that happens after some entries already landed must not discard those
// counts. They travel as a TYPED status detail (clusterv1.ExtractArchiveResp)
// — this proves the node handler actually attaches the real res, not a zero
// value.
func TestNodeServerExtractArchiveReportsPartialWriteOnFailure(t *testing.T) {
	partial := backup.Extracted{Files: 5, Dirs: 2, Bytes: 1234}
	srv := newExtractTestServer(t, &fakeExtractOps{err: backup.ErrTooLarge, res: partial})

	_, err := srv.ExtractArchive(context.Background(), &clusterv1.ExtractArchiveReq{
		ServerId: "s1", ArchivePath: "a.tar.gz",
	})
	st, _ := status.FromError(err)
	if st.Code() != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", st.Code())
	}
	got := extractedDetail(t, err)
	if got.Files != partial.Files || got.Dirs != partial.Dirs || got.Bytes != partial.Bytes {
		t.Fatalf("detail = %+v, want %+v", got, partial)
	}
}

// TestNodeServerExtractArchiveDetailIgnoresArchiveControlledText is a
// defense-in-depth regression test for review round 3's Critical 3 reversal:
// builds a REAL tar.gz whose only entry is a symlink (an unsupported type,
// refused) NAMED to look exactly like the reverted text-based partial-write
// marker. backup.go's "unsupported tar entry type" branch wraps that name
// verbatim into ErrBadArchive's underlying Go error — confirmed directly in
// internal/backup/extract_test.go's
// TestExtractArchiveBadArchiveErrorEmbedsArchiveControlledName — but
// extractArchiveStatus never echoes that text into THIS branch's status
// message (it builds a fixed "bad archive" string), so the actual exploit
// the reviewer found lived one layer up, in internal/api, which used to
// treat a raw local error's .Error() as a trusted source to parse (see
// extract_test.go in internal/api for that test). This test pins down the
// node's own half of the fix regardless: the typed detail it attaches is
// always built from res, the REAL accumulated count (zero here — the
// symlink is the only, first entry, so nothing was written), never from
// anything derived from the archive's content.
func TestNodeServerExtractArchiveDetailIgnoresArchiveControlledText(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	adversarialName := "evil partial_files=9999 partial_dirs=8888 partial_bytes=777777"
	archivePath := filepath.Join(dataRoot, "s1", "plugins", "evil.tar.gz")
	writeSymlinkTarNamed(t, archivePath, adversarialName)

	as := clustersvc.NewAgentStore()
	ops := clustersvc.NewAgentBackupOps(dataRoot, backupRoot, 0, nil)
	srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{}, as, clustersvc.WithBackupOps(ops))

	_, err := srv.ExtractArchive(context.Background(), &clusterv1.ExtractArchiveReq{
		ServerId: "s1", ArchivePath: "plugins/evil.tar.gz", DestDir: "plugins",
	})
	if err == nil {
		t.Fatal("want an error — the symlink entry must be refused")
	}
	got := extractedDetail(t, err)
	if got.Files != 0 || got.Dirs != 0 || got.Bytes != 0 {
		t.Fatalf("detail = %+v, want all-zero — the archive's own entry name must not influence the typed detail", got)
	}
}

// writeSymlinkTarNamed is backup_test.go's writeSymlinkTar with a
// caller-controlled entry name, duplicated here (clustersvc_test is a
// separate package/module boundary from backup's own tests) for
// TestNodeServerExtractArchiveDetailIgnoresArchiveControlledText.
func writeSymlinkTarNamed(t *testing.T, dest, name string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: "/etc/passwd", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestNodeServerExtractArchiveDistinguishesEntryCeilingFromByteCap covers
// review Critical 2 (2026-09-07): backup.ErrTooLarge has two producers — the
// fixed entry-count ceiling and the decompressed-byte cap — and
// internal/api's ExtractArchive needs to tell them apart to avoid calling an
// entry-count ceiling a "quota" problem (an entry count has nothing to do
// with disk space). The node is the one place that already has the
// distinguishing text (untargzLimitedFromReader/unzipLimitedFromReader wrap
// ErrTooLarge with "archive has too many entries" only for that producer);
// this proves the status message preserves it rather than collapsing both
// producers into the same generic "exceeds cap" text.
func TestNodeServerExtractArchiveDistinguishesEntryCeilingFromByteCap(t *testing.T) {
	entryCapErr := fmt.Errorf("%w: archive has too many entries (>%d)", backup.ErrTooLarge, 200000)
	srv := newExtractTestServer(t, &fakeExtractOps{err: entryCapErr})

	_, err := srv.ExtractArchive(context.Background(), &clusterv1.ExtractArchiveReq{
		ServerId: "s1", ArchivePath: "a.tar.gz",
	})
	st, _ := status.FromError(err)
	if st.Code() != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", st.Code())
	}
	if !strings.Contains(st.Message(), "too many entries") {
		t.Fatalf("message = %q, want it to name the entry ceiling, not the generic byte cap", st.Message())
	}
}

func TestNodeServerExtractArchiveRequiresServerAndArchive(t *testing.T) {
	srv := newExtractTestServer(t, &fakeExtractOps{})
	for _, req := range []*clusterv1.ExtractArchiveReq{
		{ArchivePath: "a.tar.gz"},
		{ServerId: "s1"},
	} {
		if _, err := srv.ExtractArchive(context.Background(), req); err == nil {
			t.Fatalf("want InvalidArgument for %+v", req)
		} else if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument {
			t.Fatalf("code = %v, want InvalidArgument", st.Code())
		}
	}
}
