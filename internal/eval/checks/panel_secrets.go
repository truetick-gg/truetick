package checks

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mchost/internal/eval/task"
)

const allowlistPath = "web/public-env-allowlist.txt"

var nextPublicRe = regexp.MustCompile(`NEXT_PUBLIC_[A-Z0-9_]+`)

var panelSourceExt = map[string]bool{
	".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true,
}

type panelSecrets struct{}

func (panelSecrets) Name() string { return "panel-secrets" }

func (panelSecrets) Run(ctx context.Context, cand *task.Candidate) CheckResult {
	res := CheckResult{Name: "panel-secrets", Status: StatusPass}
	allow := loadAllowlist(filepath.Join(cand.Dir, filepath.FromSlash(allowlistPath)))
	byPath := map[string]FileDiff{}
	for _, d := range ParseUnifiedDiff(cand.Diff) {
		byPath[d.Path] = d
	}
	flagged := map[string]bool{} // NEXT_PUBLIC_ name → already reported
	for _, fc := range cand.Files {
		if fc.Status == "D" || !strings.HasPrefix(fc.Path, "web/") || !panelSourceExt[filepath.Ext(fc.Path)] {
			continue
		}
		// (1) server secrets must never appear in client components
		b, err := os.ReadFile(filepath.Join(cand.Dir, filepath.FromSlash(fc.Path)))
		if err == nil {
			src := string(b)
			if isClientComponent(src) &&
				(strings.Contains(src, "MCHOST_API_KEY") || strings.Contains(src, "SESSION_SECRET")) {
				res.Status = StatusFail
				res.Findings = append(res.Findings, Finding{
					Severity: SevCritical, Category: "invariant", Location: fc.Path,
					Message: "server secret (MCHOST_API_KEY/SESSION_SECRET) referenced in a \"use client\" file — " +
						"the browser must never see it (trusted-gateway rule).",
				})
			}
		}
		// (2) newly added NEXT_PUBLIC_* must be allowlisted (values are public forever)
		d, ok := byPath[fc.Path]
		if !ok {
			continue
		}
		for _, line := range d.Added {
			for _, name := range nextPublicRe.FindAllString(line, -1) {
				if flagged[name] || allowed(allow, name) {
					continue
				}
				flagged[name] = true
				res.Status = StatusFail
				res.Findings = append(res.Findings, Finding{
					Severity: SevImportant, Category: "invariant", Location: fc.Path,
					Message: name + " is not in web/public-env-allowlist.txt — NEXT_PUBLIC_ values are baked " +
						"into the public JS bundle; add it to the allowlist only if it is genuinely public.",
					Evidence: strings.TrimSpace(line),
				})
			}
		}
	}
	return res
}

// isClientComponent reports whether the "use client" directive appears in the
// first few non-empty lines (Next.js requires it before other statements).
func isClientComponent(src string) bool {
	seen := 0
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.Contains(t, `"use client"`) || strings.Contains(t, "'use client'") {
			return true
		}
		seen++
		if seen >= 5 {
			break
		}
	}
	return false
}

func loadAllowlist(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil // missing allowlist → nothing allowed (fail-safe)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		out = append(out, t)
	}
	return out
}

// allowed is prefix-matched so one entry covers dynamic families like
// NEXT_PUBLIC_PADDLE_PRICE_5 / _10 / _20.
func allowed(allow []string, name string) bool {
	for _, p := range allow {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// PanelSecrets enforces trusted-gateway env hygiene in web/.
func PanelSecrets() Check { return panelSecrets{} }
