package cluster

import (
	"context"
	"testing"
	"time"
)

func TestLocalNodeStatPathDelegatesToFileStore(t *testing.T) {
	ff := &fakeFiles{statRes: StatResult{Files: 7, Dirs: 2, Bytes: 4096}}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	got, err := n.StatPath(context.Background(), "s1", "plugins")
	if err != nil {
		t.Fatalf("StatPath: %v", err)
	}
	if ff.statPath != "plugins" {
		t.Errorf("store saw path %q, want %q", ff.statPath, "plugins")
	}
	if got.Files != 7 || got.Dirs != 2 || got.Bytes != 4096 || got.Truncated {
		t.Errorf("StatPath = %+v, want {7 2 4096 false}", got)
	}
}

func TestLocalNodeListFilesCarriesModTime(t *testing.T) {
	when := time.Unix(1_700_000_000, 0)
	ff := &fakeFiles{entries: []FileEntry{{Name: "server.properties", Size: 7, ModTime: when}}}
	n := NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())
	es, err := n.ListFiles(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(es) != 1 || !es[0].ModTime.Equal(when) {
		t.Fatalf("ListFiles = %+v, want ModTime %v", es, when)
	}
}

func TestRouterStatPathRoutesByNode(t *testing.T) {
	ff := &fakeFiles{statRes: StatResult{Files: 3}}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	got, err := r.StatPath(context.Background(), "s1", "world")
	if err != nil {
		t.Fatalf("StatPath: %v", err)
	}
	if got.Files != 3 {
		t.Errorf("StatPath = %+v, want Files=3", got)
	}
	if ff.statPath != "world" {
		t.Errorf("node saw path %q, want %q", ff.statPath, "world")
	}
}

func TestRouterStatPathUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	if _, err := r.StatPath(context.Background(), "s1", ""); err != ErrUnknownNode {
		t.Fatalf("StatPath err = %v, want ErrUnknownNode", err)
	}
}
