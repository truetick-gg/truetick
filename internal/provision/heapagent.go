package provision

import (
	"fmt"

	"mchost/internal/lifecycle"
)

// HeapAgent describes the read-only JMX exporter mounted into a game
// container. Paths are CONTAINER-side (the host paths live in Config and are
// turned into a read-only mount by the Provisioner).
//
// We scrape exactly two gauges from it (mchost_heap_used_bytes/_max_bytes), but
// the endpoint serves considerably more: the client library's built-in JVM
// instrumentation is not gated by our includeObjectNames/rules — measured 39
// metric families / 96 series against assets/heap-exporter.yaml, of which 2 are
// ours (see that file's header for the inventory and for why
// excludeJvmMetrics is not a fix). What it does NOT expose is MBean
// operations: it is read-only by construction, unlike raw JMX, which offers
// exec/write to anything that can reach the port — and every game container
// shares the default docker bridge with icc enabled. That difference, not the
// number of series, is why the exporter was chosen (ADR-0054).
type HeapAgent struct {
	JarPath    string
	ConfigPath string
}

// JVMOpts renders the -javaagent argument. The "<PORT>:<CONFIG>" form binds
// the exporter's HTTP server on 0.0.0.0 inside the container; the host side is
// published on loopback only (lifecycle.ContainerSpec.HeapHostPort).
func (a HeapAgent) JVMOpts() string {
	return fmt.Sprintf("-javaagent:%s=%d:%s", a.JarPath, lifecycle.HeapExporterPort, a.ConfigPath)
}
