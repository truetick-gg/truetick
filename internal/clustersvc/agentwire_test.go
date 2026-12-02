package clustersvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/backup"
)

// Снапшот на agent-ноде обязан брать мир с приостановленным автосейвом:
// без этого tar идёт по файлам, которые сервер в этот момент пишет.
func TestAgentBackupOpsQuiescesBeforeSnapshot(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	q := func(serverID string) (func(), error) {
		calls = append(calls, "quiesce:"+serverID)
		return func() { calls = append(calls, "release:"+serverID) }, nil
	}
	ops := NewAgentBackupOps(dataRoot, backupRoot, 3, q)
	if _, err := ops.Create(context.Background(), "s1", ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(calls) != 2 || calls[0] != "quiesce:s1" || calls[1] != "release:s1" {
		t.Fatalf("calls = %v, want quiesce then release", calls)
	}
}

// Недоступный RCON не должен стоить клиенту снапшота: пишем в лог и
// снимаем как есть (тот же контракт, что на control-ноде).
func TestAgentBackupOpsSnapshotsWhenQuiesceFails(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	ops := NewAgentBackupOps(dataRoot, backupRoot, 3, func(string) (func(), error) {
		return nil, errors.New("rcon down")
	})
	if _, err := ops.Create(context.Background(), "s1", ""); err != nil {
		t.Fatalf("create must succeed despite quiesce failure: %v", err)
	}
}

// An agent labels an operation's safety snapshot for the offsite mirror
// (ADR-0102 §6, R-N4 B6): its archive carries backup.SnapshotMtime.
func TestAgentBackupOpsLabelsASafetySnapshot(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	ops := NewAgentBackupOps(dataRoot, backupRoot, 3, nil)
	info, err := ops.Create(context.Background(), "s1", backup.KindPreop)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	fi, err := os.Stat(filepath.Join(backupRoot, "s1", info.ID+".tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(backup.SnapshotMtime) {
		t.Fatalf("snapshot mtime = %v, want the label %v", fi.ModTime(), backup.SnapshotMtime)
	}
	if info.CreatedAt.Equal(backup.SnapshotMtime) {
		t.Fatal("the snapshot's CreatedAt is the label — the node's answer keeps the real time")
	}
}

// NewAgentBackupOps(nil) must behave exactly like before the quiescer was
// wired in: no quiesce call attempted at all, snapshot still succeeds.
func TestAgentBackupOpsNilQuiesce(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	ops := NewAgentBackupOps(dataRoot, backupRoot, 3, nil)
	if _, err := ops.Create(context.Background(), "s1", ""); err != nil {
		t.Fatalf("create with nil quiescer: %v", err)
	}
}

// Ошибка установки модпака на agent-ноде обязана уйти на control-ноду: до
// 2026-09-25 SetServerInstallError был no-op, и панель показывала голый
// install_failed без причины (atm-10 на na-3). Пустая строка (успех) — тоже
// уходит: она сбрасывает прошлую ошибку.
func TestAgentInstallStatesReportsInstallError(t *testing.T) {
	type call struct{ id, msg string }
	var calls []call
	st := NewAgentInstallStates(NewAgentStore(), func(id, msg string) { calls = append(calls, call{id, msg}) })
	if err := st.SetServerInstallError(context.Background(), "s1", "installer exited with code 1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetServerInstallError(context.Background(), "s1", ""); err != nil {
		t.Fatal(err)
	}
	want := []call{{"s1", "installer exited with code 1"}, {"s1", ""}}
	if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] {
		t.Fatalf("calls = %+v, want %+v", calls, want)
	}
	// nil report — без паники (тесты/сборки без control-клиента).
	if err := NewAgentInstallStates(NewAgentStore(), nil).SetServerInstallError(context.Background(), "s1", "x"); err != nil {
		t.Fatal(err)
	}
}
