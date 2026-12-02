package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"

	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// clearNodeServer is an agent as far as ClearID sees one: a Deprovision that
// always answers OK — the real handler discards its provisioner's errors —
// and the two RPCs that look at the node's disk afterwards.
type clearNodeServer struct {
	clusterv1.UnimplementedNodeServiceServer
	calls       []string
	dataExists  bool
	backupsLeft int
	dirSizeErr  error
}

func (f *clearNodeServer) Deprovision(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	f.calls = append(f.calls, "Deprovision:"+req.Id)
	return &clusterv1.Empty{}, nil
}

func (f *clearNodeServer) DirSize(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.DirSizeResp, error) {
	f.calls = append(f.calls, "DirSize:"+req.Id)
	if f.dirSizeErr != nil {
		return nil, f.dirSizeErr
	}
	return &clusterv1.DirSizeResp{Exists: f.dataExists}, nil
}

func (f *clearNodeServer) ListBackups(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.BackupList, error) {
	f.calls = append(f.calls, "ListBackups:"+req.Id)
	out := &clusterv1.BackupList{}
	for i := 0; i < f.backupsLeft; i++ {
		out.Backups = append(out.Backups, &clusterv1.BackupMeta{Id: "stale", ServerId: req.Id})
	}
	return out, nil
}

// An agent's Deprovision is best effort — it logs a directory it could not
// remove and discards even the container's error, and has to stay that way for
// DeleteServer and the free-tier reaper. So ClearID, the fail-closed clear a
// server move runs on its target, verifies what went over the RPCs that look
// at the agent's disk (orphan-guard review, M-3): no data dir (DirSize), no
// archive (ListBackups). Anything left, or unknown, is an error.
func TestRemoteNodeClearIDVerifiesTheDiskAfterDeprovision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		srv     *clearNodeServer
		wantErr string
	}{
		{"clean", &clearNodeServer{}, ""},
		{"data dir left", &clearNodeServer{dataExists: true}, "data dir"},
		{"archive left", &clearNodeServer{backupsLeft: 2}, "2 backup archive"},
		{"cannot measure", &clearNodeServer{dirSizeErr: errors.New("disk measurement not configured")}, "data dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rn := NewRemoteNode(newBufconnServerFor(t, tc.srv))
			err := rn.ClearID(context.Background(), "s1")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ClearID: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ClearID = %v, want an error about %q", err, tc.wantErr)
			}
			if len(tc.srv.calls) == 0 || tc.srv.calls[0] != "Deprovision:s1" {
				t.Fatalf("calls = %v, want Deprovision(s1) first", tc.srv.calls)
			}
		})
	}
}

// An agent that cannot list backups at all is not a clean one either.
func TestRemoteNodeClearIDRefusesWhenBackupsCannotBeListed(t *testing.T) {
	rn := NewRemoteNode(newBufconnServerFor(t, &clearNoListNodeServer{}))
	if err := rn.ClearID(context.Background(), "s1"); err == nil {
		t.Fatal("ClearID = nil although the agent could not say which archives are left")
	}
}

type clearNoListNodeServer struct{ clearNodeServer }

func (f *clearNoListNodeServer) ListBackups(context.Context, *clusterv1.IdRequest) (*clusterv1.BackupList, error) {
	return nil, errors.New("backups not configured on this node")
}

// The control node's own leg is in process: ClearID is the provisioner's
// strict Clear, under the mc_<id> name every container here is created as.
func TestLocalNodeClearIDIsTheProvisionersStrictClear(t *testing.T) {
	prov := &fakeProv{clearErr: errors.New("remove <backupRoot>/s1: busy")}
	n := NewLocalNode(&fakeCtrl{}, prov, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	err := n.ClearID(context.Background(), "s1")
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("ClearID = %v, want the provisioner's error as is", err)
	}
	if prov.cleared.ID != "s1" || prov.cleared.Container != "mc_s1" {
		t.Fatalf("Clear got %+v, want s1 / mc_s1", prov.cleared)
	}
}

// ClearOnNode is addressed by node, like DeprovisionOnNode: a move calls it on
// the target while the registry still resolves the server to its source.
func TestRouterClearOnNodeGoesToTheNamedNode(t *testing.T) {
	src, dst := &captureNode{}, &captureNode{}
	r := NewRouter(
		func(string) (string, bool) { return "na-1", true },
		nil,
		map[string]NodeClient{"na-1": src, "na-2": dst},
	)
	if err := r.ClearOnNode(context.Background(), "na-2", "s1"); err != nil {
		t.Fatalf("ClearOnNode: %v", err)
	}
	if dst.cleared != "s1" || src.cleared != "" {
		t.Fatalf("cleared: source %q, target %q — want only the named target", src.cleared, dst.cleared)
	}
	if err := r.ClearOnNode(context.Background(), "eu-9", "s1"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("ClearOnNode on an unregistered node = %v, want ErrUnknownNode", err)
	}
}
