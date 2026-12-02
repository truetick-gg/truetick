---
title: "Minecraft server out of memory: what actually causes it"
metaTitle: "Minecraft server out of memory: real causes"
slug: minecraft-server-out-of-memory
description: "Exit code 137, OutOfMemoryError and silent restarts are three different failures. How to tell them apart, and why a heap equal to your tier causes most of them."
date: 2026-08-12
updated: 2026-08-12
related: [pre-tuned-server-configs, how-to-make-a-minecraft-server]
steps:
  - "Read the exit code: 137 is the kernel killing the container, not Java running out of heap"
  - "Check whether the log ends with java.lang.OutOfMemoryError or just stops"
  - "Compare the JVM heap (-Xmx) against the container's memory limit — they must not be equal"
  - "Leave headroom for non-heap memory: metaspace, thread stacks, GC structures, Netty buffers, page cache"
  - "Only then consider a larger tier"
---

"Out of memory" is three unrelated failures wearing the same words, and the fix for one makes the others worse. Before you buy a bigger tier, work out which one you have.

## The three failures, and how to tell them apart

**1. `java.lang.OutOfMemoryError: Java heap space` in the log.** The JVM asked for heap it was not allowed to have. The world, entities and plugin state did not fit in `-Xmx`. This is the one where more memory is the right answer.

**2. The container exits with code 137, and the log just stops.** There is no Java stack trace and no `OutOfMemoryError`, and the last line is often mid-chunk-load. The kernel killed the process because the *cgroup* went over its memory limit. Java never got the chance to complain. This is the common one, and buying a bigger tier often does not fix it, because the same misconfiguration scales up with you.

**3. Long freezes, then recovery.** This one is not out of memory at all. It is garbage collection, or CPU contention. If TPS sags every evening and recovers overnight, read [why your Minecraft server lags at 8pm](/blog/why-your-minecraft-server-lags-at-8pm) instead; RAM is not your problem.

## Why exit 137 happens when the heap "fits"

Your server's memory tier is the limit on the **whole container**, not on the Java heap. The same cgroup is also charged for everything Java allocates outside the heap:

- JVM non-heap: metaspace, thread stacks, JIT code cache, and G1's own bookkeeping (remembered sets, card table)
- direct and Netty byte buffers, which Minecraft's networking uses heavily
- the OS page cache for memory-mapped region files, plus socket buffers

Set `-Xmx` equal to the container limit and there is, by definition, nothing left for any of that. The server looks fine at idle. Then someone flies with a high render distance, chunk I/O spikes the page cache, the cgroup tips over its limit, and the kernel kills the process. The heap was never full, which is why the log contains no `OutOfMemoryError`.

We know this because we shipped it ourselves. Our own configuration once set the heap equal to the container limit, and a 16 GB server was OOM-killed by the kernel (`CONSTRAINT_MEMCG`) with a working set well under the heap size. What fixed it was a smaller heap rather than more memory.

## How much headroom to leave

The rule we settled on (recorded as ADR-0040 and enforced in `internal/provision/heap.go`) reserves a fifth of the tier, with a floor of 1 GB because the overhead is roughly fixed at small sizes, then rounds the heap down to a clean boundary:

| Memory tier | JVM heap (`-Xmx`) | Reserved for non-heap |
|---|---|---|
| 2 GB | 1024 MB | 1024 MB |
| 4 GB | 3072 MB | 1024 MB |
| 8 GB | 6144 MB | 2048 MB |
| 16 GB | 12800 MB | 3584 MB |

Servers here already start this way, so you don't have to set it yourself. If you self-host or run somewhere else, the number to check is the gap between your `-Xmx` and whatever memory ceiling the container or machine enforces.

Two things worth knowing while you tune it. A bigger heap is not free: G1 has more to scan, and pause times grow with it, so oversizing trades a crash for stutter. And the memory figure your panel shows may be heap usage rather than the container's total footprint. The two differ by up to the headroom above, and confusing them makes a healthy server look near its limit.

## When the heap is too small

If the log does end in `java.lang.OutOfMemoryError`, check the cause before you resize, because a leak scales with you:

- A plugin or mod holding references it never releases. Restarting fixes it for a few hours, which is the tell.
- Very high view or simulation distance, which multiplies loaded chunks and every entity in them.
- Large numbers of persistent entities (item frames, armour stands, mob farms), all of which live in the heap for as long as their chunks are loaded.

Modded servers start at 4 GB here for this reason, and heavy kitchen-sink packs are usually happier at 8-16 GB. There is no single correct number for every world. That is why the tick is the thing to watch rather than a recommendation from a pricing page, and why you can resize from the panel yourself instead of opening a ticket.
