package checks

// GateConfig parameterizes the standard gate check set.
type GateConfig struct {
	TestDBURL  string // TEST_DATABASE_URL for store-integration tests ("" → skipped)
	TrustedRef string // canonical ref for sentinel restore/integrity ("" → "main")
}

// DefaultGate is the ordered M1b gate: deterministic baseline + hole-closers +
// tamper-detector + sentinel invariant-pack.
func DefaultGate(cfg GateConfig) []Check {
	ref := cfg.TrustedRef
	if ref == "" {
		ref = "main"
	}
	return []Check{
		BuildGo(),
		TestGo(cfg.TestDBURL),
		GoVet(),
		GoFmtChanged(),
		WebTypecheck(),
		Tamper(),
		SentinelIntegrity(ref),
		MigrationLint(),
		PanelSecrets(),
	}
}
