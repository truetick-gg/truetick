package checks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	"mchost/internal/eval/task"
)

// GoVet runs `go vet ./...` — a hole the repo CI does not currently gate. It
// vets the dbintegration-tagged tests too: vet needs no database.
func GoVet() Check {
	return CommandCheck("go-vet", "hole", SevImportant, append([]string{"go"}, goVetArgs()...))
}

func goVetArgs() []string { return []string{"vet", "-tags", DBIntegrationTag, "./..."} }

type webTypecheckCheck struct{}

func (webTypecheckCheck) Name() string { return "web-typecheck" }

func (webTypecheckCheck) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	nmDir := filepath.Join(cand.Dir, "web", "node_modules")
	if _, err := os.Stat(nmDir); os.IsNotExist(err) {
		return CheckResult{
			Name:   "web-typecheck",
			Status: StatusSkip,
			Detail: "web/node_modules absent — tsc skipped (run npm ci to enable)",
		}
	}
	cmd := exec.CommandContext(ctx, "bash", "-c", "cd web && npx --no-install tsc --noEmit")
	cmd.Dir = cand.Dir
	out, err := cmd.CombinedOutput()
	res := CheckResult{Name: "web-typecheck", Detail: string(out)}
	if err == nil {
		res.Status = StatusPass
		return res
	}
	res.Status = StatusFail
	res.Findings = []Finding{{
		Severity: SevImportant,
		Category: "hole",
		Message:  "web-typecheck failed: " + err.Error(),
		Evidence: tail(string(out), 30),
	}}
	return res
}

// WebTypecheck runs the TypeScript compiler in --noEmit mode against web/.
// `next build` does this transitively today, but there is no standalone gate.
// When web/node_modules is absent (e.g. a throwaway worktree without npm ci),
// the check returns StatusSkip rather than a spurious failure.
func WebTypecheck() Check { return webTypecheckCheck{} }
