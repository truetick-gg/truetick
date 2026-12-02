package store

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestAnalyticsLedgerCategoryInSync pins the one ledger classification that
// query.sql has to spell out three times (sqlc has no shared fragments): the
// overview buckets, the activity feed and its type counts must classify every
// ledger row the same way, or the feed's chip counts and the overview totals
// disagree.
func TestAnalyticsLedgerCategoryInSync(t *testing.T) {
	raw, err := os.ReadFile("query.sql")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	caseRe := regexp.MustCompile(`(?s)\(CASE\s+WHEN l\.kind = 'topup' AND l\.note LIKE 'paddle:%'.*?END\)::text AS (?:category|type)`)
	norm := func(s string) string {
		s = strings.Replace(s, "AS category", "AS x", 1)
		s = strings.Replace(s, "AS type", "AS x", 1)
		return strings.Join(strings.Fields(s), " ")
	}
	for _, name := range []string{"AnalyticsLedgerBuckets", "AnalyticsActivity", "AnalyticsActivityTypeCounts"} {
		if !strings.Contains(src, "-- name: "+name+" ") {
			t.Fatalf("query %s not found", name)
		}
	}
	found := caseRe.FindAllString(src, -1)
	if len(found) != 3 {
		t.Fatalf("found %d ledger-category CASE blocks, want 3", len(found))
	}
	for i := 1; i < len(found); i++ {
		if norm(found[i]) != norm(found[0]) {
			t.Errorf("ledger-category CASE #%d differs from #1:\n%s\nvs\n%s", i+1, norm(found[i]), norm(found[0]))
		}
	}
}
