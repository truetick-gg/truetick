package task

import "testing"

func TestParseAckTokens(t *testing.T) {
	msg := "feat: re-tier cpu\n\nbody text\nHonesty-Invariant-Change: cpuTiers per ADR-0022\n" +
		"\ncommit two subject\nHonesty-Invariant-Change:   trimmed value  \n"
	got := parseAckTokens(msg)
	if len(got) != 2 {
		t.Fatalf("want 2 tokens, got %d: %+v", len(got), got)
	}
	if got[0] != "cpuTiers per ADR-0022" || got[1] != "trimmed value" {
		t.Errorf("tokens = %+v", got)
	}
}

func TestParseAckTokensNone(t *testing.T) {
	if got := parseAckTokens("feat: x\n\nno trailer here\n"); len(got) != 0 {
		t.Fatalf("want none, got %+v", got)
	}
}

func TestParseOracleTokens(t *testing.T) {
	msg := "feat: reverse flat-only rule\n\nbody text\nTest-Oracle-Change: ADR-0055 reverses flat-only rule\n" +
		"\ncommit two subject\ntest-oracle-change:   trimmed value  \n" +
		"\ncommit three subject\nTEST-ORACLE-CHANGE:\n"
	got := parseOracleTokens(msg)
	if len(got) != 2 {
		t.Fatalf("want 2 tokens (empty trailer ignored), got %d: %+v", len(got), got)
	}
	if got[0] != "ADR-0055 reverses flat-only rule" || got[1] != "trimmed value" {
		t.Errorf("tokens = %+v", got)
	}
}

func TestParseOracleTokensNone(t *testing.T) {
	if got := parseOracleTokens("feat: x\n\nno trailer here\n"); len(got) != 0 {
		t.Fatalf("want none, got %+v", got)
	}
}

// TestTrailerParsersAreIndependent guards against the two trailers being
// confused for one another: a commit carrying only one of them must not
// populate the other's token list.
func TestTrailerParsersAreIndependent(t *testing.T) {
	msg := "fix: x\n\nHonesty-Invariant-Change: cpuTiers reason\n"
	if got := parseOracleTokens(msg); len(got) != 0 {
		t.Fatalf("Honesty-Invariant-Change must not populate oracle tokens, got %+v", got)
	}
	msg2 := "fix: y\n\nTest-Oracle-Change: ADR-0055 reason\n"
	if got := parseAckTokens(msg2); len(got) != 0 {
		t.Fatalf("Test-Oracle-Change must not populate ack tokens, got %+v", got)
	}
}
