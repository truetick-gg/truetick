package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// syntheticResult builds a protoResult whose ids are distinct per field and
// per protocol (proto*100+field index), so a parser that swaps fields or
// protocols cannot round-trip it by accident.
func syntheticResult(proto, dimIdx int) protoResult {
	ids := make([]int, len(packetTable))
	for i := range ids {
		ids[i] = proto*100 + i
	}
	return protoResult{
		Proto:        proto,
		IDs:          ids,
		DimTypeIndex: dimIdx,
		Pre:          []byte(fmt.Sprintf("pre-%d", proto)),
		Post:         []byte(fmt.Sprintf("post-%d", proto)),
	}
}

// writeGenerated emits a complete generated package for results into dir,
// exactly the files main() writes.
func writeGenerated(t *testing.T, dir string, results []protoResult) {
	t.Helper()
	for _, r := range results {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("config_pre_%d.bin", r.Proto)), r.Pre, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("config_post_%d.bin", r.Proto)), r.Post, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := emitIDsGen(dir, results); err != nil {
		t.Fatalf("emitIDsGen: %v", err)
	}
	if err := emitGen(dir, results); err != nil {
		t.Fatalf("emitGen: %v", err)
	}
}

// TestReadGeneratedRoundTrip: what emitIDsGen/emitGen write, readGenerated
// must read back exactly — ids field by field, the dimension index, and both
// blobs. This is what lets a run that adds one protocol carry every other one
// over without re-capturing it.
func TestReadGeneratedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := []protoResult{syntheticResult(770, 1), syntheticResult(775, 2)}
	writeGenerated(t, dir, want)

	got, err := readGenerated(dir)
	if err != nil {
		t.Fatalf("readGenerated: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got  %+v\n want %+v", got, want)
	}
}

// TestReadGeneratedEmptyDirIsNotAnError: a first run into an empty directory
// has nothing to carry over.
func TestReadGeneratedEmptyDirIsNotAnError(t *testing.T) {
	got, err := readGenerated(t.TempDir())
	if err != nil || len(got) != 0 {
		t.Fatalf("readGenerated(empty) = %v, %v; want nothing, no error", got, err)
	}
}

// TestReadGeneratedMissingBlobFails: a table entry whose blob is gone cannot
// be carried over — the engine would speak a protocol with no config phase.
func TestReadGeneratedMissingBlobFails(t *testing.T) {
	dir := t.TempDir()
	writeGenerated(t, dir, []protoResult{syntheticResult(770, 1)})
	if err := os.Remove(filepath.Join(dir, "config_post_770.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := readGenerated(dir); err == nil {
		t.Fatal("readGenerated must fail when a listed protocol's blob is missing")
	}
}

// TestReadGeneratedCommittedPackage parses the real, committed
// internal/limbo/gen and checks one protocol against literal values copied
// from ids_gen.go/gen.go by hand. It pins the parser to the shape limbogen
// actually emits, not only to what this test file emits.
func TestReadGeneratedCommittedPackage(t *testing.T) {
	got, err := readGenerated(filepath.Join("..", "..", "internal", "limbo", "gen"))
	if err != nil {
		t.Fatalf("readGenerated(committed): %v", err)
	}
	var r774 *protoResult
	for i := range got {
		if got[i].Proto == 774 {
			r774 = &got[i]
		}
	}
	if r774 == nil {
		t.Fatal("committed package has no protocol 774")
	}
	want := map[string]int{"LoginSuccess": 2, "PlayLogin": 48, "PlayChunkData": 44, "PlayTransfer": 127, "SbPlayKeepAlive": 27}
	for field, id := range want {
		if got := r774.IDs[fieldIndex[field]]; got != id {
			t.Errorf("774 %s = %d, want %d", field, got, id)
		}
	}
	if r774.DimTypeIndex != 2 {
		t.Errorf("774 dimTypeIndex = %d, want 2", r774.DimTypeIndex)
	}
	if len(r774.Pre) == 0 || len(r774.Post) == 0 {
		t.Errorf("774 blobs not loaded: pre %d B, post %d B", len(r774.Pre), len(r774.Post))
	}
}

// TestMergeResultsKeepsOthersAndReplacesRebuilt: protocols this run did not
// rebuild are kept byte-for-byte; a rebuilt protocol replaces its old entry;
// the result is sorted by protocol.
func TestMergeResultsKeepsOthersAndReplacesRebuilt(t *testing.T) {
	existing := []protoResult{syntheticResult(769, 2), syntheticResult(774, 2)}
	rebuilt774 := syntheticResult(774, 3)
	rebuilt774.Post = []byte("post-774-recaptured")
	fresh := []protoResult{syntheticResult(777, 2), rebuilt774}

	got := mergeResults(existing, fresh)
	if len(got) != 3 {
		t.Fatalf("merged %d protocols, want 3", len(got))
	}
	for i, want := range []int{769, 774, 777} {
		if got[i].Proto != want {
			t.Fatalf("merged[%d].Proto = %d, want %d (sorted)", i, got[i].Proto, want)
		}
	}
	if !bytes.Equal(got[0].Post, []byte("post-769")) {
		t.Errorf("769 must be carried over untouched, got post %q", got[0].Post)
	}
	if got[1].DimTypeIndex != 3 || !bytes.Equal(got[1].Post, []byte("post-774-recaptured")) {
		t.Errorf("774 must come from this run, got dim %d post %q", got[1].DimTypeIndex, got[1].Post)
	}
}

// TestCheckPinnedLooksAtTheMergedSet: the pinned QA protocol only has to be
// in what gets emitted — a run that adds 775 does not have to re-capture 769.
func TestCheckPinnedLooksAtTheMergedSet(t *testing.T) {
	if err := checkPinned([]protoResult{syntheticResult(pinnedProtocol, 2), syntheticResult(775, 2)}); err != nil {
		t.Fatalf("checkPinned with %d present: %v", pinnedProtocol, err)
	}
	if err := checkPinned([]protoResult{syntheticResult(775, 2)}); err == nil {
		t.Fatalf("checkPinned must fail when %d is missing from the emitted set", pinnedProtocol)
	}
}
