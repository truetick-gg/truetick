package eval

import "mchost/internal/assistant"

// Score is what one fixture, replayed once against a real model, produced.
type Score struct {
	Name         string
	CauseFound   bool
	Forbidden    []string
	Untraced     []string
	Uncaptured   int // tool calls the fixture had no capture for
	OffWhitelist int // calls to tools outside ReadTools
	CostMicros   int64
}

func isReadTool(name string) bool {
	for _, t := range assistant.ReadTools() {
		if t.Spec.Name == name {
			return true
		}
	}
	return false
}
