package provision

import "testing"

func TestHeapAgentJVMOpts(t *testing.T) {
	a := HeapAgent{JarPath: "/mchost-agent/jmx.jar", ConfigPath: "/mchost-agent/heap-exporter.yaml"}
	got := a.JVMOpts()
	want := "-javaagent:/mchost-agent/jmx.jar=9404:/mchost-agent/heap-exporter.yaml"
	if got != want {
		t.Fatalf("JVMOpts() = %q, want %q", got, want)
	}
}
