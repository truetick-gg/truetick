package main

import (
	"strings"
	"testing"
	"time"
)

func TestAssistantConfigDisabledNeedsNothing(t *testing.T) {
	if err := (AssistantConfig{}).validate(); err != nil {
		t.Fatalf("disabled config must be valid, got %v", err)
	}
}

func TestAssistantConfigEnabledRequiresPriceForModelAndBetaList(t *testing.T) {
	good := AssistantConfig{
		Enabled: true, BetaAccounts: []string{"acc-1"}, Model: "claude-opus-5-5", Effort: "high", MaxTokens: 16000,
		Prices:       map[string]assistantPricesAlias{"claude-opus-5-5": {InputPerMTok: 4_000_000, OutputPerMTok: 20_000_000, CacheWritePerMTok: 5_000_000, CacheReadPerMTok: 200_000}},
		Budget:       assistantBudgetAlias{CoefBps: 500, MinMicros: 500_000, MaxMicros: 5_000_000, FreeMicros: 200_000},
		MaxToolCalls: 25, TurnTimeout: duration{240 * time.Second}, RetentionDays: 30,
	}
	if err := good.validate(); err != nil {
		t.Fatalf("good config rejected: %v", err)
	}
	noPrice := good
	noPrice.Prices = nil
	if err := noPrice.validate(); err == nil || !strings.Contains(err.Error(), "price") {
		t.Fatalf("missing price for the model = %v, want a price error", err)
	}
	noBeta := good
	noBeta.BetaAccounts = nil
	if err := noBeta.validate(); err == nil || !strings.Contains(err.Error(), "betaAccounts") {
		t.Fatalf("empty beta list = %v, want betaAccounts error", err)
	}
	openNoCap := noBeta
	openNoCap.AllAccounts = true
	if err := openNoCap.validate(); err == nil || !strings.Contains(err.Error(), "platformMonthCapMicros") {
		t.Fatalf("allAccounts without a platform cap = %v, want platformMonthCapMicros error", err)
	}
	open := openNoCap
	open.PlatformMonthCapMicros = 150_000_000
	if err := open.validate(); err != nil {
		t.Fatalf("allAccounts with a platform cap rejected: %v", err)
	}
	negCap := good
	negCap.PlatformMonthCapMicros = -1
	if err := negCap.validate(); err == nil || !strings.Contains(err.Error(), "platformMonthCapMicros") {
		t.Fatalf("negative platform cap = %v, want platformMonthCapMicros error", err)
	}
	longTurn := good
	longTurn.TurnTimeout = duration{300 * time.Second}
	if err := longTurn.validate(); err == nil || !strings.Contains(err.Error(), "turnTimeout") {
		t.Fatalf("300s turn = %v, want turnTimeout error (the panel's fetch cuts at 300s)", err)
	}
}

// Final review F3: two user-facing texts state a 30-day retention for
// assistant conversations (the privacy page and the assistant drawer). A
// different retentionDays would make both false, so validate refuses it and
// names the texts to change alongside it.
func TestAssistantConfigRetentionMustMatchThePublishedThirtyDays(t *testing.T) {
	cfg := AssistantConfig{
		Enabled: true, BetaAccounts: []string{"acc-1"}, Model: "m", MaxTokens: 1,
		Prices:       map[string]assistantPricesAlias{"m": {}},
		MaxToolCalls: 1, TurnTimeout: duration{time.Second}, RetentionDays: 30,
	}
	if err := cfg.validate(); err != nil {
		t.Fatalf("retentionDays 30 rejected: %v", err)
	}
	for _, days := range []int{7, 29, 31, 90} {
		cfg.RetentionDays = days
		err := cfg.validate()
		if err == nil || !strings.Contains(err.Error(), "retentionDays") ||
			!strings.Contains(err.Error(), "privacy") || !strings.Contains(err.Error(), "AssistantPanel") {
			t.Fatalf("retentionDays %d = %v, want an error naming the privacy page and the assistant drawer", days, err)
		}
	}
}
