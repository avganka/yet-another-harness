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

	t.Run("non_token_turn_and_visible_metrics", func(t *testing.T) {
		claudeRaw := `{"type":"user","message":{"role":"user","content":"hi"}}` + "\n" +
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"1"},{"type":"tool_use","id":"2"},{"type":"text","text":"hello"}]}}` + "\n" +
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"1"}]}}` + "\n" +
			`{"type":"result","num_turns":1,"usage":{"input_tokens":10,"output_tokens":5}}` + "\n"
		cu := parseClaudeUsage(claudeRaw)
		if cu.UserTurns != 1 || cu.ToolTurns != 1 || cu.VisibleChars != 5 {
			t.Fatalf("unexpected claude non-token metrics: %+v", cu)
		}

		ocRaw := `{"type":"tool_use"}` + "\n" +
			`{"type":"text","part":{"text":"world!"}}` + "\n" +
			`{"type":"step_finish","part":{"tokens":{"input":10,"output":5}}}` + "\n"
		ou := parseOpenCodeUsage(ocRaw)
		if ou.ToolTurns != 1 || ou.VisibleChars != 6 {
			t.Fatalf("unexpected opencode non-token metrics: %+v", ou)
		}

		codexRaw := `{"type":"turn.started"}` + "\n" +
			`{"type":"item.completed","item":{"type":"command_execution"}}` + "\n" +
			`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}` + "\n"
		xu := parseCodexUsage(codexRaw)
		if xu.UserTurns != 1 || xu.ToolTurns != 1 || xu.VisibleChars != 4 {
			t.Fatalf("unexpected codex non-token metrics: %+v", xu)
		}
	})
}
