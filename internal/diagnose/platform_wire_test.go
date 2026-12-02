package diagnose_test

import (
	"reflect"
	"testing"

	"mchost/internal/diagnose"
	clusterv1 "mchost/internal/genpb/cluster/v1"
)

// platformFieldWireStatus records one diagnose.Platform field's wire fate —
// EVERY field, exported or not (see TestPlatformFieldsAreAccountedForOnTheWire's
// doc comment for why unexported fields are in scope too). wireFields, when
// non-empty, names the clusterv1.DiagnosticSnapshot field(s) that carry it
// (checked, reflectively, to actually exist — a typo or a renamed wire field
// fails this test too, not just a silently-stale claim). reason is REQUIRED
// when wireFields is empty: an intentional exception must say why.
type platformFieldWireStatus struct {
	wireFields []string
	reason     string
}

// platformFieldWireMap is the explicit decision table
// TestPlatformFieldsAreAccountedForOnTheWire (below) enforces. Every field
// diagnose.Platform currently has — exported AND unexported — MUST appear
// here; that test fails by field name otherwise.
var platformFieldWireMap = map[string]platformFieldWireStatus{
	"Block": {
		reason: "structural, not measurement data: Block.Absent already maps 1:1 to " +
			"DiagnosticSnapshot.PlatformAbsent (remote.go's mapDiagnostic / " +
			"nodeserver.go's diagnosticSnapshotToWire — checked separately, not " +
			"as a Platform field); Block.MeasuredAt has NO wire field by design — " +
			"mapDiagnostic's own doc comment says the wire carries no per-block " +
			"timestamp of its own, and stamps it from the RPC's own return time " +
			"instead.",
	},
	"WindowSeconds": {wireFields: []string{"WindowSeconds"}},
	"ThrottledPeriods": {
		wireFields: []string{"ThrottledPct"},
		reason: "carried as a derived percentage (ThrottledPeriods/Periods), not " +
			"the raw counter pair — mapDiagnostic reconstructs an arbitrary " +
			"nonzero sentinel denominator (throttledDenom) on the way back, " +
			"since ThrottledPct's own ok-gate only checks Periods != 0, never a " +
			"specific value.",
	},
	"Periods": {
		wireFields: []string{"ThrottledPct"},
		reason:     "see ThrottledPeriods above — same derived wire field, same reconstruction.",
	},
	"GCSeconds": {
		wireFields: []string{"GcWallPct"},
		reason: "carried as a derived percentage (GCSeconds/WindowSeconds), not " +
			"the raw seconds — mapDiagnostic multiplies back by WindowSeconds.",
	},
	"CPUQuotaCores": {
		wireFields: []string{"CpuQuotaCores"},
		reason:     "R23 (Task 8c): added a dedicated wire field, no ok-gate needed — see NewMeasuredPlatform's doc comment.",
	},
	"HeapUsedBytes": {wireFields: []string{"HeapUsedBytes"}},
	"HeapMaxBytes":  {wireFields: []string{"HeapMaxBytes"}},
	"gcOk": {
		reason: "R23 review (Important finding): not carried as its own field — " +
			"reconstructed from GcWallPct's own nil-ness on the wire (nil = not " +
			"measured, non-nil = measured): remote.go's mapDiagnostic sets " +
			"gcOk := resp.GcWallPct != nil. Gates GCSeconds (see that entry " +
			"above); the two travel together, not gcOk on its own.",
	},
	"heapOk": {
		reason: "R23 review (Important finding): not carried as its own field — " +
			"reconstructed from HeapUsedBytes/HeapMaxBytes both being non-nil: " +
			"remote.go's mapDiagnostic sets heapOk := resp.HeapUsedBytes != nil " +
			"&& resp.HeapMaxBytes != nil (requiring BOTH, since the agent side " +
			"always sets them together from the same Platform.Heap() ok bit — " +
			"see nodeserver.go's diagnosticSnapshotToWire). Gates HeapUsedBytes/ " +
			"HeapMaxBytes (see those entries above); the three travel together, " +
			"not heapOk on its own.",
	},
}

// TestPlatformFieldsAreAccountedForOnTheWire is the class-level gate R23
// (Task 8c review) asked for. It does not test any ONE field's correctness —
// the dedicated round-trip tests in internal/cluster and internal/clustersvc
// already do that — it tests that every diagnose.Platform field, EXPORTED OR
// NOT, has been EXPLICITLY decided one way or the other: either
// platformFieldWireMap names the clusterv1.DiagnosticSnapshot field(s) that
// carry it across the wire, or it carries a written reason it deliberately
// does not.
//
// Unexported fields are IN SCOPE, not skipped. An earlier version of this
// gate excluded them on the claim that reflection cannot even read these
// from outside the package — that claim was checked empirically during
// review and is false: reflect.Type.NumField()/Field(i) enumerate
// unexported fields' names and types from any package; only
// reflect.Value.Interface() on such a field's VALUE panics, and this test
// never calls that — it only inspects reflect.Type, structural information,
// never a value. Skipping unexported fields would have quietly excluded the
// exact category of field (gcOk/heapOk today, some future private
// trust-bit tomorrow) that a Platform-field-with-no-wire-representation bug
// is most likely to hide in next, in the one place this gate claimed, in
// its own comment, to have already covered.
//
// This is the third time a Platform field shipped with no wire
// representation and no explicit "intentionally dropped" marker in this
// slice, each time found by a different reviewer looking at a different
// diff, none of whom could see the pattern because none could see the other
// two:
//   - Task 6: the heap fields were declared, never written, and sat at zero
//     under a Measured()==true block (later fixed, R2).
//   - Task 7: LoadedChunks was declared with no measured source at all — the
//     field itself was removed (R17).
//   - Task 8b: CPUQuotaCores had no wire field at all, so every remote-node
//     Diagnose silently reconstructed it as 0 under Measured()==true (fixed
//     R23, Task 8c).
//
// A per-diff reviewer sees one field in isolation. This test looks at the
// TYPE, via reflection over every one of its fields, so it catches the
// pattern instead of the instance — a future field (exported or not) that
// reflection finds with no entry in platformFieldWireMap fails this test BY
// NAME, forcing whoever added it to say, in the map, whether it travels the
// wire. The decision can no longer be made by silence.
func TestPlatformFieldsAreAccountedForOnTheWire(t *testing.T) {
	platformType := reflect.TypeOf(diagnose.Platform{})
	wireType := reflect.TypeOf(clusterv1.DiagnosticSnapshot{})

	for i := 0; i < platformType.NumField(); i++ {
		f := platformType.Field(i)
		// f.Name and f.Type are structural Type info, readable regardless of
		// export status — deliberately no IsExported() skip here (see this
		// test's doc comment).
		status, ok := platformFieldWireMap[f.Name]
		if !ok {
			t.Errorf("diagnose.Platform.%s has no entry in platformFieldWireMap — "+
				"say explicitly whether it travels the wire (name the "+
				"DiagnosticSnapshot field(s) that carry it) or why it "+
				"deliberately does not (R23: a new field must never go out "+
				"silent, see this test's doc comment for the times that "+
				"already happened)", f.Name)
			continue
		}
		if len(status.wireFields) == 0 && status.reason == "" {
			t.Errorf("diagnose.Platform.%s is marked as not carried but has no reason recorded", f.Name)
			continue
		}
		for _, wf := range status.wireFields {
			if _, found := wireType.FieldByName(wf); !found {
				t.Errorf("diagnose.Platform.%s claims to be carried via DiagnosticSnapshot.%s, "+
					"but that field does not exist on the wire type — stale mapping", f.Name, wf)
			}
		}
	}

	// Reverse direction: every map entry must still name a real Platform
	// field. An entry surviving a rename/removal would stop testing
	// anything while looking like it still does.
	for name := range platformFieldWireMap {
		if _, found := platformType.FieldByName(name); !found {
			t.Errorf("platformFieldWireMap has a stale entry %q — no such field on diagnose.Platform", name)
		}
	}
}
