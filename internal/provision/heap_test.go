package provision

import "testing"

func TestHeapMBLeavesHeadroomBelowContainer(t *testing.T) {
	// Every tier's heap must sit strictly below the container limit (ram_mb) so
	// the JVM's non-heap + the cgroup's page cache have room — the historical
	// heap==limit config OOM-killed servers under chunk I/O (CONSTRAINT_MEMCG).
	cases := []struct {
		ram  int
		heap int
	}{
		{2048, 1024},
		{4096, 3072},
		{6144, 4608},
		{8192, 6144},
		{16384, 12800},
		{24576, 19456},
		{32768, 26112},
	}
	for _, c := range cases {
		got := HeapMB(c.ram)
		if got != c.heap {
			t.Errorf("HeapMB(%d)=%d want %d", c.ram, got, c.heap)
		}
		if got >= c.ram {
			t.Errorf("HeapMB(%d)=%d must be < container limit %d", c.ram, got, c.ram)
		}
		if reserved := c.ram - got; reserved < heapHeadroomFloorMB {
			t.Errorf("HeapMB(%d) reserves only %d MB, want >= %d", c.ram, reserved, heapHeadroomFloorMB)
		}
	}
}

func TestHeapMBRoundsToCleanBoundary(t *testing.T) {
	for _, ram := range []int{2048, 6144, 10240, 16384, 24576, 32768} {
		if h := HeapMB(ram); h%heapRoundMB != 0 {
			t.Errorf("HeapMB(%d)=%d not a multiple of %d", ram, h, heapRoundMB)
		}
	}
}

func TestHeapMBNeverBelowHardFloor(t *testing.T) {
	// Tiny/odd tiers must still produce a bootable heap.
	for _, ram := range []int{512, 1024, 1280} {
		if h := HeapMB(ram); h < heapMinMB {
			t.Errorf("HeapMB(%d)=%d below hard floor %d", ram, h, heapMinMB)
		}
	}
}
