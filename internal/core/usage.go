package core

import "math"

// TokenUsage holds normalized LLM token counts across providers.
// InputTokens always represents UN-CACHED input tokens so that:
//   TotalInput()  = InputTokens + CacheReadTokens + CacheWriteTokens
//   TotalTokens() = TotalInput() + OutputTokens + ReasoningTokens
//   CacheHitPercent() = CacheReadTokens / TotalInput() * 100
type TokenUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens,omitempty"`
	Turns            int   `json:"turns,omitempty"`
	UserTurns        int   `json:"user_turns,omitempty"`
	ToolTurns        int   `json:"tool_turns,omitempty"`
	VisibleChars     int64 `json:"visible_chars,omitempty"`
}

// Add accumulates other into u.
func (u *TokenUsage) Add(other TokenUsage) {
	u.InputTokens += other.InputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.Turns += other.Turns
	u.UserTurns += other.UserTurns
	u.ToolTurns += other.ToolTurns
	u.VisibleChars += other.VisibleChars
}

// TotalOutput returns output + reasoning tokens.
func (u TokenUsage) TotalOutput() int64 {
	return u.OutputTokens + u.ReasoningTokens
}

// OutputPerTurn returns average TotalOutput per turn (0 when Turns <= 0).
func (u TokenUsage) OutputPerTurn() int64 {
	if u.Turns <= 0 {
		return 0
	}
	return u.TotalOutput() / int64(u.Turns)
}

// VisibleCharsPerTurn returns average VisibleChars per turn (0 when Turns <= 0).
func (u TokenUsage) VisibleCharsPerTurn() int64 {
	if u.Turns <= 0 {
		return 0
	}
	return u.VisibleChars / int64(u.Turns)
}

// TotalInput returns total prompt/input tokens including cached reads and writes.
func (u TokenUsage) TotalInput() int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// TotalTokens returns all input, cache, output, and reasoning tokens.
func (u TokenUsage) TotalTokens() int64 {
	return u.TotalInput() + u.OutputTokens + u.ReasoningTokens
}

// CacheHitPercent returns cache_read_tokens / total_input_tokens * 100, rounded to 1 decimal place.
func (u TokenUsage) CacheHitPercent() float64 {
	in := u.TotalInput()
	if in <= 0 || u.CacheReadTokens <= 0 {
		return 0
	}
	pct := float64(u.CacheReadTokens) * 100.0 / float64(in)
	return math.Round(pct*10) / 10
}

// IsZero reports whether all token counters are zero.
func (u TokenUsage) IsZero() bool {
	return u.InputTokens == 0 &&
		u.CacheReadTokens == 0 &&
		u.CacheWriteTokens == 0 &&
		u.OutputTokens == 0 &&
		u.ReasoningTokens == 0
}

// NormalizeCodexUsage converts Codex/OpenAI token counts (where input_tokens includes
// cached + cache_write and output_tokens includes reasoning_output_tokens) into normalized TokenUsage.
func NormalizeCodexUsage(inTotal, cached, cacheWrite, outTotal, reasoning int64, turns int) TokenUsage {
	uncached := inTotal - cached - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	out := outTotal
	if reasoning > 0 && out >= reasoning {
		out -= reasoning
	}
	return TokenUsage{
		InputTokens:      uncached,
		CacheReadTokens:  cached,
		CacheWriteTokens: cacheWrite,
		OutputTokens:     out,
		ReasoningTokens:  reasoning,
		Turns:            turns,
	}
}
