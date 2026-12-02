package main

import (
	"context"
	"testing"

	"mchost/internal/api"
	"mchost/internal/backup"
	"mchost/internal/cluster"
)

// kindRouter answers CreateBackup only — with retention 0 the recorder never
// prunes, so nothing else of the embedded (nil) RouterPort is called.
type kindRouter struct{ api.RouterPort }

func (kindRouter) CreateBackup(_ context.Context, id, _ string) (cluster.BackupMeta, error) {
	return cluster.BackupMeta{ID: "b1", ServerID: id, CreatedAtUnix: 1}, nil
}

type kindStore struct {
	api.BackupStore
	got []backup.Backup
}

func (s *kindStore) InsertBackup(_ context.Context, b backup.Backup) error {
	s.got = append(s.got, b)
	return nil
}

// The two highest-volume backup paths live in main()'s wiring: the daily sweep
// records auto, backup schedules (on time and "Run now") record scheduled —
// the kinds per-kind retention will bucket by (ADR-0102). They are built by
// named functions so swapping them fails here, not in production.
func TestSweepAndScheduleRecordTheirKinds(t *testing.T) {
	for _, c := range []struct {
		name string
		mk   func(api.RouterPort, api.BackupStore, int, api.AutoBackupCap) func(context.Context, string) error
		want string
	}{
		{"daily sweep", sweepBackupFunc, backup.KindAuto},
		{"schedule", scheduledBackupFunc, backup.KindScheduled},
	} {
		st := &kindStore{}
		if err := c.mk(kindRouter{}, st, 0, nil)(context.Background(), "s1"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(st.got) != 1 || st.got[0].Kind != c.want || st.got[0].ServerID != "s1" {
			t.Fatalf("%s recorded %+v, want one %s row for s1", c.name, st.got, c.want)
		}
	}
}
