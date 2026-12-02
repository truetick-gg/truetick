package billing

// Discounted applies a partner discount (ADR-0076) to a list price expressed
// in µ$: list × (10000 − bps) / 10000, integer arithmetic, single division
// last, so rounding is DOWN — the customer keeps the fraction. bps ≤ 0 is the
// identity (no discount); bps ≥ 10000 is zero. This is the only place the
// discount arithmetic lives: the flat biller, the meter, the resize proration
// and the resize quote all call it, so "the number on the screen" and "the
// number in the charge" cannot drift apart.
func Discounted(listMicros int64, bps int32) int64 {
	if bps <= 0 || listMicros <= 0 {
		return listMicros
	}
	if bps >= 10000 {
		return 0
	}
	return listMicros * int64(10000-bps) / 10000
}
