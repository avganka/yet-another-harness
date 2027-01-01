package agentrt

import "testing"

func TestParseProviderUsage(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		raw := `{"type":"result","session_id":"c1","num_turns":3,"usage":{"input_tokens":120,"cache_read_input_tokens":9000,"cache_creation_input_tokens":880,"output_tokens":450,"output_tokens_details":{"thinking_tokens":150}}}`
		u := parseClaudeUsage(raw)
		if u.InputTokens != 120 || u.CacheReadTokens != 9000 || u.CacheWriteTokens != 880 || u.OutputTokens != 300 || u.ReasoningTokens != 150 || u.Turns != 3 {
			t.Fatalf("unexpected claude usage: %+v", u)
		}
		if u.CacheHitPercent() != 90.0 {
			t.Errorf("cache hit = %.1f, want 90.0", u.CacheHitPercent())
		}
	})

	t.Run("codex", func(t *testing.T) {
		raw := `{"type":"thread.started","thread_id":"t1"}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":10000,"cached_input_tokens":8000,"output_tokens":600,"reasoning_output_tokens":200}}` + "\n"
		u := parseCodexUsage(raw)
		if u.InputTokens != 2000 || u.CacheReadTokens != 8000 || u.OutputTokens != 400 || u.ReasoningTokens != 200 || u.Turns != 1 {
			t.Fatalf("unexpected codex usage: %+v", u)
		}
		if u.CacheHitPercent() != 80.0 {
			t.Errorf("cache hit = %.1f, want 80.0", u.CacheHitPercent())
		}
	})

	t.Run("opencode", func(t *testing.T) {
		raw := `{"type":"step_finish","part":{"sessionID":"s1","tokens":{"input":1000,"output":300,"reasoning":500,"cache":{"read":4000,"write":0}}}}` + "\n"
		u := parseOpenCodeUsage(raw)
		if u.InputTokens != 1000 || u.CacheReadTokens != 4000 || u.OutputTokens != 300 || u.ReasoningTokens != 500 || u.Turns != 1 {
			t.Fatalf("unexpected opencode usage: %+v", u)
		}
		if u.CacheHitPercent() != 80.0 {
			t.Errorf("cache hit = %.1f, want 80.0", u.CacheHitPercent())
		}
	})
}
