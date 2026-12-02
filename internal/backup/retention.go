package backup

import "sort"

// Retention is how many backups of each kind a server keeps (ADR-0102 §2).
// A server's backups are split by kind into buckets and each bucket is kept on
// its own terms, so a burst of one kind never evicts another. Before, every
// kind shared one pool of the newest dataPlane.backupRetention: a day of "Back
// up now" clicks, or an hourly backup schedule, pushed every daily backup out.
type Retention struct {
	// Daily is how many of the newest automatic backups are kept.
	Daily int
	// Weekly is how many ISO weeks (UTC) keep their newest automatic backup:
	// the most recent weeks that have one, before the week of the oldest kept
	// daily one. A week without a backup (every attempt failed) does not use
	// up a slot, so the weekly ones still reach Weekly restore points back.
	Weekly int
	// Manual, Scheduled and Recovered keep the newest N of their kind.
	Manual, Scheduled, Recovered int
	// AutoBytes caps the size of the automatic backups the daily and weekly
	// buckets keep (ADR-0106): counted from the newest, the first one that
	// takes the total past it goes, and every older one with it — except the
	// newest, which stays whatever its size. 0 is no cap. Counts alone let a
	// 43 GB world keep 11 archives of 34 GB (maple on eu-2, 2026-10-16).
	AutoBytes int64
}

// DefaultRetention is ADR-0102's policy, with daily the number of daily
// automatic backups kept (dataPlane.backupRetention, 7 in every config).
func DefaultRetention(daily int) Retention {
	return Retention{Daily: daily, Weekly: 4, Manual: 3, Scheduled: 7, Recovered: 3}
}

// Prunable returns the backups the policy does not keep, in the order given.
// rows are one server's backups, in any order.
//
// Automatic and legacy backups (recorded before kinds existed, so taken by any
// path — treated as automatic, the kind most of them are) share the daily and
// weekly buckets. A snapshot taken before an operation (KindPreop) is never
// returned: it lives out its TTL (PreopTTL) outside rotation, and the TTL
// janitor removes it (ADR-0102 §5, batch B5) — so a burst of other backups
// cannot evict the one copy a restore or a version change can be undone from.
// A reaped backup is never returned either: the free-tier reaper takes it
// right before it removes the server, and the reap email promises it is kept.
// Nor is a backup of a kind this code does not know — say one a newer release
// recorded, read by this one after a rollback: deleting fails open, keeping
// fails closed.
//
// A kept backup (PinnedAt set — Keep, ADR-0102 §4, batch B9) is neither
// returned nor counted: it sits in no bucket, so each bucket still keeps its
// full count of the others, and keeping an old daily backup does not push a
// newer one out.
func (p Retention) Prunable(rows []Backup) []Backup {
	var auto, manual, scheduled, recovered []Backup
	for _, b := range rows {
		if b.PinnedAt != nil {
			continue
		}
		switch b.Kind {
		case KindAuto, KindLegacy, "": // "" = a row written before kinds
			auto = append(auto, b)
		case KindManual:
			manual = append(manual, b)
		case KindScheduled:
			scheduled = append(scheduled, b)
		case KindAdopted:
			recovered = append(recovered, b)
		default: // KindPreop (TTL), KindReaped, and any kind not known here: never rotated
		}
	}
	drop := map[string]bool{}
	for _, bucket := range []struct {
		rows []Backup
		keep int
	}{{manual, p.Manual}, {scheduled, p.Scheduled}, {recovered, p.Recovered}} {
		for _, b := range beyondNewest(bucket.rows, bucket.keep) {
			drop[b.ID] = true
		}
	}
	for _, b := range p.autoBeyondBuckets(auto) {
		drop[b.ID] = true
	}
	var out []Backup
	for _, b := range rows {
		if drop[b.ID] {
			out = append(out, b)
		}
	}
	return out
}

// autoBeyondBuckets returns the automatic backups neither the daily nor the
// weekly bucket keeps. Daily keeps the newest p.Daily. Weekly keeps, for each
// of the p.Weekly most recent ISO weeks (UTC) that have a backup and come
// BEFORE the week of the oldest kept daily one, that week's newest backup — so
// the weekly ones reach back week by week beyond the dailies instead of
// repeating a week they cover, and an empty week does not use up a slot.
func (p Retention) autoBeyondBuckets(auto []Backup) []Backup {
	sortNewestFirst(auto)
	if len(auto) <= p.Daily {
		return p.autoBeyondBytes(auto) // the counts keep them all; the size may not
	}
	daily := p.Daily
	if daily < 0 {
		daily = 0
	}
	var cutoff isoWeek // weeks before it are the weekly bucket's
	if daily > 0 {
		cutoff = weekOf(auto[daily-1])
	}
	var out []Backup
	keep := append([]Backup(nil), auto[:daily]...) // newest first, like auto
	kept := map[isoWeek]bool{}
	for _, b := range auto[daily:] {
		w := weekOf(b)
		if (daily == 0 || w.before(cutoff)) && !kept[w] && len(kept) < p.Weekly {
			kept[w] = true // the newest backup of its week: rows are newest first
			keep = append(keep, b)
			continue
		}
		out = append(out, b)
	}
	return append(out, p.autoBeyondBytes(keep)...)
}

// autoBeyondBytes returns the automatic backups, of those the buckets keep
// (newest first), that do not fit in p.AutoBytes counted from the newest. The
// newest is never returned.
func (p Retention) autoBeyondBytes(keep []Backup) []Backup {
	if p.AutoBytes <= 0 {
		return nil
	}
	var total int64
	for i, b := range keep {
		total += b.SizeBytes
		if i > 0 && total > p.AutoBytes {
			return keep[i:]
		}
	}
	return nil
}

type isoWeek struct{ year, week int }

func weekOf(b Backup) isoWeek {
	y, w := b.CreatedAt.UTC().ISOWeek()
	return isoWeek{y, w}
}

func (w isoWeek) before(o isoWeek) bool {
	return w.year < o.year || (w.year == o.year && w.week < o.week)
}

// beyondNewest returns the rows after the newest keep of them.
func beyondNewest(rows []Backup, keep int) []Backup {
	if keep < 0 {
		keep = 0
	}
	if len(rows) <= keep {
		return nil
	}
	sortNewestFirst(rows)
	return rows[keep:]
}

// sortNewestFirst orders rows by CreatedAt, newest first; the ID breaks a tie
// so the result never depends on the order the store returned.
func sortNewestFirst(rows []Backup) {
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].CreatedAt.After(rows[j].CreatedAt)
		}
		return rows[i].ID > rows[j].ID
	})
}
