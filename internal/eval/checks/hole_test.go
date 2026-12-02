package checks

import (
	"context"
	"testing"

	"mchost/internal/eval/task"
)

func TestHoleCheckNames(t *testing.T) {
	if GoVet().Name() != "go-vet" {
		t.Errorf("GoVet name = %q", GoVet().Name())
	}
	if WebTypecheck().Name() != "web-typecheck" {
		t.Errorf("WebTypecheck name = %q", WebTypecheck().Name())
	}
}

func TestWebTypecheckSkipsWithoutNodeModules(t *testing.T) {
	dir := t.TempDir() // no web/node_modules inside
	chk := WebTypecheck()
	if chk.Name() != "web-typecheck" {
		t.Fatalf("unexpected name %q", chk.Name())
	}
	res := chk.Run(context.Background(), &task.Candidate{Dir: dir})
	if res.Status != StatusSkip {
		t.Errorf("want StatusSkip, got %q (detail: %s)", res.Status, res.Detail)
	}
	if len(res.Findings) != 0 {
		t.Errorf("want 0 findings, got %d", len(res.Findings))
	}
}
