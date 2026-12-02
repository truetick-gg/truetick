package provision

// JVM heap sizing (ADR-0040).
//
// A server's tier (store.Server.RamMB) is the TOTAL memory its container is
// allowed — the cgroup memory limit (ContainerSpec.MemoryMB) and the unit we
// bill and admit capacity on. The Java heap (-Xms/-Xmx, emitted via itzg's
// MEMORY env) must sit BELOW that total, because the same memory cgroup is
// charged for things that live OUTSIDE the heap:
//   - JVM non-heap: metaspace, thread stacks, GC structures (G1 remembered
//     sets/card table), JIT code cache, direct/Netty byte buffers.
//   - OS page cache for the memory-mapped region files, plus socket buffers.
//
// The historical config set the heap EQUAL to the container limit (MEMORY =
// RamMB), leaving zero room for any of the above. Under chunk-load I/O the
// cgroup tipped over its limit and the kernel OOM-killed the server
// (CONSTRAINT_MEMCG) — observed live on a 16 GB server with the working set
// well under the heap size. The fix is purely to shrink the heap; RamMB (what
// the customer is allocated and billed for) is unchanged, so capacity, density
// and billing are untouched.
const (
	// heapHeadroomDivisor reserves RamMB/divisor (=20%) of the tier for the
	// JVM/OS overhead described above.
	heapHeadroomDivisor = 5
	// heapHeadroomFloorMB is the minimum reserve: the overhead is roughly fixed
	// (~1 GB) at small tiers, so a flat percentage alone would starve them.
	heapHeadroomFloorMB = 1024
	// heapRoundMB rounds the heap DOWN to a clean boundary — nicer to read and
	// errs toward slightly more headroom.
	heapRoundMB = 512
	// heapMinMB is a hard floor so tiny/odd tiers still yield a bootable heap.
	heapMinMB = 512
)

// HeapMB returns the JVM heap size (MB) for a server whose tier / container
// memory limit is ramMB. The result is always strictly below ramMB. See the
// package-level rationale above (ADR-0040).
func HeapMB(ramMB int) int {
	headroom := ramMB / heapHeadroomDivisor
	if headroom < heapHeadroomFloorMB {
		headroom = heapHeadroomFloorMB
	}
	heap := ramMB - headroom
	heap -= heap % heapRoundMB // round down to a clean boundary
	if heap < heapMinMB {
		heap = heapMinMB
	}
	return heap
}
