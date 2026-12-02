package api

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// playersRouter wraps fakeRouter and lets tests override ReadFile and RunCommand
// via swappable func fields, mirroring the consoleRouter pattern in console_test.go.
type playersRouter struct {
	fakeRouter
	readFile   func(ctx context.Context, id, path string) ([]byte, bool, error)
	writeFile  func(ctx context.Context, id, path string, content []byte) error
	runCommand func(ctx context.Context, id, cmd string) (string, error)
}

func (f *playersRouter) ReadFile(ctx context.Context, id, path string) ([]byte, bool, error) {
	if f.readFile != nil {
		return f.readFile(ctx, id, path)
	}
	return f.fakeRouter.ReadFile(ctx, id, path)
}

func (f *playersRouter) WriteFile(ctx context.Context, id, path string, content []byte) error {
	if f.writeFile != nil {
		return f.writeFile(ctx, id, path, content)
	}
	return f.fakeRouter.WriteFile(ctx, id, path, content)
}

func (f *playersRouter) RunCommand(ctx context.Context, id, cmd string) (string, error) {
	if f.runCommand != nil {
		return f.runCommand(ctx, id, cmd)
	}
	return f.fakeRouter.RunCommand(ctx, id, cmd)
}

// newFakeCache constructs an empty fakeCache.
func newFakeCache() *fakeCache {
	return &fakeCache{m: map[string]store.Server{}}
}

// put seeds a server entry into the cache.
func (f *fakeCache) put(id, accountID, state string) {
	f.m[id] = store.Server{ID: id, AccountID: accountID, State: state}
}

// playersSvc builds a Service wired to the given cache and router, mirroring consoleSvc.
func playersSvc(fc *fakeCache, r RouterPort) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, r)
}

func TestGetServerPlayersSleeping(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &playersRouter{fakeRouter: fakeRouter{}}
	fr.readFile = func(ctx context.Context, id, path string) ([]byte, bool, error) {
		if path == "whitelist.json" {
			return []byte(`[{"uuid":"u","name":"Notch"}]`), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	fr.runCommand = func(ctx context.Context, id, cmd string) (string, error) {
		t.Fatalf("RCON must NOT run on sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	s := playersSvc(fc, fr)
	out, err := s.GetServerPlayers(ownerCtx("acct"), &pb.GetServerPlayersRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Whitelist) != 1 || out.Whitelist[0].Name != "Notch" {
		t.Fatalf("whitelist=%+v", out.Whitelist)
	}
	if out.Running || len(out.Online) != 0 {
		t.Fatalf("sleeping server must be not-running + empty online")
	}
}

func TestGetServerPlayersNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &playersRouter{})
	if _, err := s.GetServerPlayers(ownerCtx("other"), &pb.GetServerPlayersRequest{Id: "s1"}); err == nil {
		t.Fatal("expected NotFound for non-owner")
	}
}

// TestSetWhitelistEntrySleepingWritesFile: sleeping server + offline mode → resolver
// uses pure offline UUID (no network), writes whitelist.json, does NOT call RCON.
func TestSetWhitelistEntrySleepingWritesFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	// Set online-mode=false so the real resolver takes the offline (no-network) branch.
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"online-mode": "false"}
	fc.m["s1"] = srv

	fr := &playersRouter{}
	var wrotePath string
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, path string, content []byte) error {
		wrotePath = path
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetWhitelistEntry(ownerCtx("acct"), &pb.SetWhitelistEntryRequest{Id: "s1", Name: "Notch", Allowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if wrotePath != whitelistFile {
		t.Fatalf("wrote path=%q, want %q", wrotePath, whitelistFile)
	}
	if !strings.Contains(string(wroteContent), "Notch") {
		t.Fatalf("written content does not contain Notch: %s", wroteContent)
	}
}

// TestSetWhitelistEntryRunningUsesRCON: running server → RCON called with whitelist add,
// file NOT written. (loadPlayerLists also issues "list" for the online-players query;
// we capture all commands and assert the whitelist command was among them.)
func TestSetWhitelistEntryRunningUsesRCON(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	fr := &playersRouter{}
	var cmds []string
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("running path must not write file directly")
		return nil
	}
	// For loadPlayerLists re-read after RCON.
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	if _, err := s.SetWhitelistEntry(ownerCtx("acct"), &pb.SetWhitelistEntryRequest{Id: "s1", Name: "Notch", Allowed: true}); err != nil {
		t.Fatal(err)
	}
	// The first RCON call must be the whitelist mutation (before loadPlayerLists).
	if len(cmds) == 0 || cmds[0] != "whitelist add Notch" {
		t.Fatalf("cmds=%v, want first cmd to be %q", cmds, "whitelist add Notch")
	}
}

// TestSetWhitelistEntryInvalidName: name with space → InvalidArgument, no router calls.
func TestSetWhitelistEntryInvalidName(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &playersRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		t.Fatal("readFile must not be called on invalid name")
		return nil, false, nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("writeFile must not be called on invalid name")
		return nil
	}
	fr.runCommand = func(_ context.Context, _, _ string) (string, error) {
		t.Fatal("runCommand must not be called on invalid name")
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetWhitelistEntry(ownerCtx("acct"), &pb.SetWhitelistEntryRequest{Id: "s1", Name: "a b", Allowed: true})
	if err == nil {
		t.Fatal("expected error for invalid name")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v, want InvalidArgument", status.Code(err))
	}
}

// TestSetWhitelistEntryNonOwner: different account → NotFound.
func TestSetWhitelistEntryNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &playersRouter{})
	_, err := s.SetWhitelistEntry(ownerCtx("other"), &pb.SetWhitelistEntryRequest{Id: "s1", Name: "Notch", Allowed: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code=%v, want NotFound", status.Code(err))
	}
}

// TestSetWhitelistEnforcedPersistsAndLive: running server → props persisted with
// white-list=true, and RCON "whitelist on" is the first command called (loadPlayerLists
// subsequently calls "list" for the online-players query).
func TestSetWhitelistEnforcedPersistsAndLive(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")

	fr := &playersRouter{}
	var cmds []string
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}
	// For loadPlayerLists re-read.
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	_, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true})
	if err != nil {
		t.Fatal(err)
	}
	// Check that the cache was updated with white-list=true.
	stored := fc.m["s1"]
	if stored.Properties["white-list"] != "true" {
		t.Fatalf("white-list prop=%q, want true", stored.Properties["white-list"])
	}
	// First RCON command must be "whitelist on" (enforcement), before "list" from loadPlayerLists.
	if len(cmds) == 0 || cmds[0] != "whitelist on" {
		t.Fatalf("cmds=%v, want first cmd to be %q", cmds, "whitelist on")
	}
}

// TestSetWhitelistEnforcedSleepingNoCON: sleeping server → props persisted, no RCON.
func TestSetWhitelistEnforcedSleepingNoCON(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &playersRouter{}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	_, err := s.SetWhitelistEnforced(ownerCtx("acct"), &pb.SetWhitelistEnforcedRequest{Id: "s1", Enforced: true})
	if err != nil {
		t.Fatal(err)
	}
	stored := fc.m["s1"]
	if stored.Properties["white-list"] != "true" {
		t.Fatalf("white-list prop=%q, want true", stored.Properties["white-list"])
	}
}

// --- SetOpEntry tests ---

// TestSetOpEntrySleepingWritesFile: hibernated server, offline-mode=false → resolver uses
// offline UUID (no network), writes ops.json with Notch + level 4 (default), no RCON.
func TestSetOpEntrySleepingWritesFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"online-mode": "false"}
	fc.m["s1"] = srv

	fr := &playersRouter{}
	var wrotePath string
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, path string, content []byte) error {
		wrotePath = path
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetOpEntry(ownerCtx("acct"), &pb.SetOpEntryRequest{Id: "s1", Name: "Notch", Op: true})
	if err != nil {
		t.Fatal(err)
	}
	if wrotePath != opsFile {
		t.Fatalf("wrote path=%q, want %q", wrotePath, opsFile)
	}
	body := string(wroteContent)
	if !strings.Contains(body, "Notch") {
		t.Fatalf("written content does not contain Notch: %s", body)
	}
	// UUID must be a dashed offline UUID (contains hyphens, not empty).
	if !strings.Contains(body, "-") {
		t.Fatalf("written content does not contain a dashed UUID: %s", body)
	}
	if !strings.Contains(body, `"level": 4`) {
		t.Fatalf("written content does not contain level 4: %s", body)
	}
}

// TestSetOpEntryRunningUsesRCON: running server → RCON "op Notch" called, no file write.
func TestSetOpEntryRunningUsesRCON(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")

	fr := &playersRouter{}
	var cmds []string
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("running path must not write file directly")
		return nil
	}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	if _, err := s.SetOpEntry(ownerCtx("acct"), &pb.SetOpEntryRequest{Id: "s1", Name: "Notch", Op: true}); err != nil {
		t.Fatal(err)
	}
	// First RCON call must be "op Notch" (before loadPlayerLists issues "list").
	if len(cmds) == 0 || cmds[0] != "op Notch" {
		t.Fatalf("cmds=%v, want first cmd to be %q", cmds, "op Notch")
	}
}

// TestSetOpEntryDeopSleeping: hibernated server with one seeded op entry → deop removes it.
func TestSetOpEntryDeopSleeping(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &playersRouter{}
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if path == opsFile {
			return []byte(`[{"uuid":"u","name":"Notch","level":4,"bypassesPlayerLimit":false}]`), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, _ string, content []byte) error {
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetOpEntry(ownerCtx("acct"), &pb.SetOpEntryRequest{Id: "s1", Name: "Notch", Op: false})
	if err != nil {
		t.Fatal(err)
	}
	body := string(wroteContent)
	if strings.Contains(body, "Notch") {
		t.Fatalf("written content still contains Notch after deop: %s", body)
	}
}

// TestSetOpEntryCustomLevel: op-permission-level=2 → written level should be 2.
func TestSetOpEntryCustomLevel(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"online-mode": "false", "op-permission-level": "2"}
	fc.m["s1"] = srv

	fr := &playersRouter{}
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, _ string, content []byte) error {
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetOpEntry(ownerCtx("acct"), &pb.SetOpEntryRequest{Id: "s1", Name: "Notch", Op: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wroteContent), `"level": 2`) {
		t.Fatalf("written content does not contain level 2: %s", wroteContent)
	}
}

// TestSetOpEntryNonOwner: different account → NotFound.
func TestSetOpEntryNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &playersRouter{})
	_, err := s.SetOpEntry(ownerCtx("other"), &pb.SetOpEntryRequest{Id: "s1", Name: "Notch", Op: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code=%v, want NotFound", status.Code(err))
	}
}

// --- SetBanEntry tests ---

// TestSetBanEntrySleepingWritesFile: hibernated server, offline-mode=false → writes
// banned-players.json with Source=TrueTick, Expires=forever, reason, dashed UUID, Created != "".
func TestSetBanEntrySleepingWritesFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"online-mode": "false"}
	fc.m["s1"] = srv

	fr := &playersRouter{}
	var wrotePath string
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, path string, content []byte) error {
		wrotePath = path
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetBanEntry(ownerCtx("acct"), &pb.SetBanEntryRequest{Id: "s1", Name: "Griefer", Banned: true, Reason: "griefing"})
	if err != nil {
		t.Fatal(err)
	}
	if wrotePath != bansFile {
		t.Fatalf("wrote path=%q, want %q", wrotePath, bansFile)
	}
	body := string(wroteContent)
	if !strings.Contains(body, "Griefer") {
		t.Fatalf("written content does not contain Griefer: %s", body)
	}
	if !strings.Contains(body, `"source": "TrueTick"`) {
		t.Fatalf("written content does not contain source TrueTick: %s", body)
	}
	if !strings.Contains(body, `"expires": "forever"`) {
		t.Fatalf("written content does not contain expires forever: %s", body)
	}
	if !strings.Contains(body, "griefing") {
		t.Fatalf("written content does not contain reason: %s", body)
	}
	// UUID must be a dashed offline UUID (contains hyphens, not empty).
	if !strings.Contains(body, "-") {
		t.Fatalf("written content does not contain a dashed UUID: %s", body)
	}
	// Created must be non-empty — exact timestamp varies so we just check the key exists.
	if !strings.Contains(body, `"created": "`) {
		t.Fatalf("written content missing created field: %s", body)
	}
}

// TestSetBanEntryRunningUsesRCON: running server → RCON "ban Griefer griefing", no file write.
func TestSetBanEntryRunningUsesRCON(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")

	fr := &playersRouter{}
	var cmds []string
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("running path must not write file directly")
		return nil
	}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	if _, err := s.SetBanEntry(ownerCtx("acct"), &pb.SetBanEntryRequest{Id: "s1", Name: "Griefer", Banned: true, Reason: "griefing"}); err != nil {
		t.Fatal(err)
	}
	// First RCON call must be the ban command (before loadPlayerLists issues "list").
	if len(cmds) == 0 || cmds[0] != "ban Griefer griefing" {
		t.Fatalf("cmds=%v, want first cmd to be %q", cmds, "ban Griefer griefing")
	}
}

// TestSetBanEntryNonOwner: different account → NotFound.
func TestSetBanEntryNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &playersRouter{})
	_, err := s.SetBanEntry(ownerCtx("other"), &pb.SetBanEntryRequest{Id: "s1", Name: "Griefer", Banned: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code=%v, want NotFound", status.Code(err))
	}
}

// --- SetIpBanEntry tests ---

// TestSetIpBanEntrySleepingWritesFile: hibernated server → writes banned-ips.json
// with canonical IP, Source=TrueTick, Expires=forever; no RCON.
func TestSetIpBanEntrySleepingWritesFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &playersRouter{}
	var wrotePath string
	var wroteContent []byte
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, path string, content []byte) error {
		wrotePath = path
		wroteContent = content
		return nil
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("no RCON on sleeping server (cmd=%q)", cmd)
		return "", nil
	}

	s := playersSvc(fc, fr)
	// Input with leading-zero octet — should canonicalize to "10.0.0.1".
	_, err := s.SetIpBanEntry(ownerCtx("acct"), &pb.SetIpBanEntryRequest{Id: "s1", Ip: "10.0.0.001", Banned: true, Reason: "spam"})
	if err != nil {
		t.Fatal(err)
	}
	if wrotePath != ipBansFile {
		t.Fatalf("wrote path=%q, want %q", wrotePath, ipBansFile)
	}
	body := string(wroteContent)
	// Canonical IP must appear (leading zero stripped).
	if !strings.Contains(body, "10.0.0.1") {
		t.Fatalf("written content does not contain canonical IP 10.0.0.1: %s", body)
	}
	if !strings.Contains(body, `"source": "TrueTick"`) {
		t.Fatalf("written content does not contain source TrueTick: %s", body)
	}
	if !strings.Contains(body, `"expires": "forever"`) {
		t.Fatalf("written content does not contain expires forever: %s", body)
	}
}

// TestSetIpBanEntryInvalidIP: invalid IP → InvalidArgument, no router calls.
func TestSetIpBanEntryInvalidIP(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &playersRouter{}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		t.Fatal("readFile must not be called on invalid IP")
		return nil, false, nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("writeFile must not be called on invalid IP")
		return nil
	}
	fr.runCommand = func(_ context.Context, _, _ string) (string, error) {
		t.Fatal("runCommand must not be called on invalid IP")
		return "", nil
	}

	s := playersSvc(fc, fr)
	_, err := s.SetIpBanEntry(ownerCtx("acct"), &pb.SetIpBanEntryRequest{Id: "s1", Ip: "not-an-ip", Banned: true})
	if err == nil {
		t.Fatal("expected error for invalid IP")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code=%v, want InvalidArgument", status.Code(err))
	}
}

// TestSetIpBanEntryNonOwner: different account → NotFound.
func TestSetIpBanEntryNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	s := playersSvc(fc, &playersRouter{})
	_, err := s.SetIpBanEntry(ownerCtx("other"), &pb.SetIpBanEntryRequest{Id: "s1", Ip: "10.0.0.1", Banned: true})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code=%v, want NotFound", status.Code(err))
	}
}

// --- KickPlayer tests ---

// TestKickPlayerRunning: running server → RCON "kick Notch spam".
func TestKickPlayerRunning(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")

	fr := &playersRouter{}
	var cmds []string
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		cmds = append(cmds, cmd)
		return "", nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("kick must not write files")
		return nil
	}
	fr.readFile = func(_ context.Context, _, _ string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}

	s := playersSvc(fc, fr)
	if _, err := s.KickPlayer(ownerCtx("acct"), &pb.KickPlayerRequest{Id: "s1", Name: "Notch", Reason: "spam"}); err != nil {
		t.Fatal(err)
	}
	if len(cmds) == 0 || cmds[0] != "kick Notch spam" {
		t.Fatalf("cmds=%v, want first cmd to be %q", cmds, "kick Notch spam")
	}
}

// TestKickPlayerSleepingFailsPrecondition: hibernated server → FailedPrecondition, no router calls.
func TestKickPlayerSleepingFailsPrecondition(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := &playersRouter{}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		t.Fatalf("runCommand must not be called on sleeping server (cmd=%q)", cmd)
		return "", nil
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		t.Fatal("writeFile must not be called on sleeping server")
		return nil
	}

	s := playersSvc(fc, fr)
	_, err := s.KickPlayer(ownerCtx("acct"), &pb.KickPlayerRequest{Id: "s1", Name: "Notch", Reason: "spam"})
	if err == nil {
		t.Fatal("expected FailedPrecondition for sleeping server")
	}
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code=%v, want FailedPrecondition", status.Code(err))
	}
}

// TestKickPlayerNonOwner: different account → NotFound.
func TestKickPlayerNonOwner(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	s := playersSvc(fc, &playersRouter{})
	_, err := s.KickPlayer(ownerCtx("other"), &pb.KickPlayerRequest{Id: "s1", Name: "Notch"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code=%v, want NotFound", status.Code(err))
	}
}

// A server may truncate its own `list` and mark the cut with "..." (observed on
// prod: 63 claimed, 14 named). Two things must hold: the marker never becomes a
// player — the panel drew it with a working Kick button — and "N online" reports
// the count the server claims, not the number of names it happened to send back,
// which is how the panel showed a permanent "15 online" for a 63-player claim
// (ADR-0048).
func TestGetServerPlayersTruncatedListKeepsClaimedCount(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	fr := &playersRouter{fakeRouter: fakeRouter{}}
	fr.readFile = func(context.Context, string, string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
		if cmd != "list" {
			t.Fatalf("unexpected command %q", cmd)
		}
		return "There are 63 of a max of 100 players online: bot, bot2, bot3, bot4, bot5, bot6, bot7, bot8, bot9, bot10, bot11, bot12, bot13, bot14, ...", nil
	}
	s := playersSvc(fc, fr)
	out, err := s.GetServerPlayers(ownerCtx("acct"), &pb.GetServerPlayersRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Online) != 14 {
		t.Fatalf("only real names belong in Online, got %d: %v", len(out.Online), out.Online)
	}
	for _, n := range out.Online {
		if n == "..." {
			t.Fatal("truncation marker leaked into Online — panel renders it with a Kick button")
		}
	}
	if !out.OnlineCountKnown || out.OnlineCount != 63 {
		t.Fatalf("claimed count must survive truncation: OnlineCount=%d known=%v", out.OnlineCount, out.OnlineCountKnown)
	}
}

// A sleeping server runs no RCON, so there is no claim to report. The count must be
// unknown rather than a fabricated zero.
func TestGetServerPlayersSleepingHasNoClaimedCount(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	fr := &playersRouter{fakeRouter: fakeRouter{}}
	fr.readFile = func(context.Context, string, string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	s := playersSvc(fc, fr)
	out, err := s.GetServerPlayers(ownerCtx("acct"), &pb.GetServerPlayersRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.OnlineCountKnown {
		t.Fatal("a sleeping server claims nothing — count must be unknown, not zero")
	}
}

// A list plugin restyles /list on a Bukkit-family core (maple, prod
// 2026-09-25: " ❄ ᴏɴʟɪɴᴇ • ᴛʜᴇʀᴇ ᴀʀᴇ 0/300 ᴘʟᴀʏᴇʀꜱ ᴏɴʟɪɴᴇ"), and the Players tab
// had no names and no count. PAPER and PURPUR are asked `minecraft:list` first
// — the game's own answer — with the plain form as the fallback; other cores
// have no namespaced names and are asked the plain form only.
func TestGetServerPlayersAsksBukkitCoresForTheGamesOwnList(t *testing.T) {
	for _, c := range []struct {
		typ, nsAnswer string
		wantCalls     []string
	}{
		{"PAPER", "There are 2 of a max of 300 players online: alice, bob", []string{"minecraft:list"}},
		{"PURPUR", "Unknown command. Type \"/help\" for help.", []string{"minecraft:list", "list"}},
		{"FABRIC", "", []string{"list"}},
	} {
		fc := newFakeCache()
		fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "running", Type: c.typ}
		fr := &playersRouter{fakeRouter: fakeRouter{}}
		fr.readFile = func(context.Context, string, string) ([]byte, bool, error) { return nil, false, os.ErrNotExist }
		var calls []string
		fr.runCommand = func(_ context.Context, _, cmd string) (string, error) {
			calls = append(calls, cmd)
			if cmd == "minecraft:list" {
				return c.nsAnswer, nil
			}
			if c.typ == "PAPER" {
				return " ❄ ᴏɴʟɪɴᴇ • ᴛʜᴇʀᴇ ᴀʀᴇ 2/300 ᴘʟᴀʏᴇʀꜱ ᴏɴʟɪɴᴇ", nil
			}
			return "There are 2 of a max of 20 players online: alice, bob", nil
		}
		out, err := playersSvc(fc, fr).GetServerPlayers(ownerCtx("acct"), &pb.GetServerPlayersRequest{Id: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(calls, c.wantCalls) {
			t.Fatalf("%s: calls = %v, want %v", c.typ, calls, c.wantCalls)
		}
		if !out.OnlineCountKnown || out.OnlineCount != 2 || len(out.Online) != 2 {
			t.Fatalf("%s: count=%d known=%v online=%v, want 2 players", c.typ, out.OnlineCount, out.OnlineCountKnown, out.Online)
		}
	}
}
