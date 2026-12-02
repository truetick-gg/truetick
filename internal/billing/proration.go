package billing

import "time"

// DailyMicros is the flat per-day charge for ramMB at rateMicrosPerGBMonth:
// ramMB × rate / (1024 × 30), single division last so nothing truncates
// (4096 MB at $3 → exactly 400000 µ$). Exported so the API quote/proration
// paths price with the same arithmetic as the biller — one source of price
// (ADR-0045).
func DailyMicros(ramMB int, rateMicrosPerGBMonth int64) int64 {
	return int64(ramMB) * rateMicrosPerGBMonth / (1024 * 30)
}

// ProrateRemainderOfDay is the ADR-0045 flat-upsize charge: the daily price
// difference scaled by the seconds left in now's UTC day, rounded down (in
// the user's favor). Downsize, no-op, or a zero diff → 0.
func ProrateRemainderOfDay(oldRamMB, newRamMB int, rateMicrosPerGBMonth int64, now time.Time) int64 {
	diff := DailyMicros(newRamMB, rateMicrosPerGBMonth) - DailyMicros(oldRamMB, rateMicrosPerGBMonth)
	if diff <= 0 {
		return 0
	}
	u := now.UTC()
	nextMidnight := time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
	secsLeft := int64(nextMidnight.Sub(u) / time.Second)
	return diff * secsLeft / 86400
}
