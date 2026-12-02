package assistant

// Prices are µ$ per 1M tokens for one model, from config — never from code:
// a hardcoded price starts lying silently the day it changes.
type Prices struct {
	InputPerMTok      int64 `yaml:"inputPerMTok"`
	OutputPerMTok     int64 `yaml:"outputPerMTok"`
	CacheWritePerMTok int64 `yaml:"cacheWritePerMTok"`
	CacheReadPerMTok  int64 `yaml:"cacheReadPerMTok"`
}

// Cost is the µ$ charge for u, rounded UP: rounding down would under-count
// our own spend, and cache reads cost a fraction of a µ$ per token.
func (p Prices) Cost(u Usage) int64 {
	num := u.InputTokens*p.InputPerMTok + u.OutputTokens*p.OutputPerMTok +
		u.CacheWriteTokens*p.CacheWritePerMTok + u.CacheReadTokens*p.CacheReadPerMTok
	return (num + 999_999) / 1_000_000
}

// BudgetPolicy: the month's budget is a share of what the account consumes,
// clamped — so the assistant can never cost more than a fraction of what the
// account pays. All four numbers are starting config, not measurements.
type BudgetPolicy struct {
	CoefBps    int64 `yaml:"coefBps"`
	MinMicros  int64 `yaml:"minMicros"`
	MaxMicros  int64 `yaml:"maxMicros"`
	FreeMicros int64 `yaml:"freeMicros"`
}

func (b BudgetPolicy) MonthBudget(consumptionMicros int64, freeOnly bool) int64 {
	if freeOnly {
		return b.FreeMicros
	}
	v := consumptionMicros * b.CoefBps / 10_000
	if v < b.MinMicros {
		return b.MinMicros
	}
	if v > b.MaxMicros {
		return b.MaxMicros
	}
	return v
}
