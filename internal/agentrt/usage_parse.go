package agentrt

import (
	"context"
	"encoding/json"
	"strings"

	"yah/internal/core"
	"yah/internal/usage"
)

type usageLineParser func(obj map[string]any) core.TokenUsage

func parseJSONLinesUsage(raw string, parseLine usageLineParser) core.TokenUsage {
	var total core.TokenUsage
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			continue
		}
		if u := parseLine(obj); !u.IsZero() {
			total.Add(u)
		}
	}
	return total
}

func parseClaudeUsage(raw string) core.TokenUsage {
	return parseJSONLinesUsage(raw, func(obj map[string]any) core.TokenUsage {
		if typ, _ := obj["type"].(string); typ == "assistant" {
			if msg, ok := obj["message"].(map[string]any); ok {
				if content, ok := msg["content"].([]any); ok {
					var extra core.TokenUsage
					for _, b := range content {
						bm, ok := b.(map[string]any)
						if !ok {
							continue
						}
						switch bm["type"] {
						case "tool_use":
							extra.ToolTurns++
						case "text":
							if txt, _ := bm["text"].(string); txt != "" {
								extra.VisibleChars += int64(len(txt))
							}
						}
					}
					return extra
				}
			}
		}
		if typ, _ := obj["type"].(string); typ == "user" {
			if isMeta, _ := obj["isMeta"].(bool); !isMeta {
				return core.TokenUsage{UserTurns: 1}
			}
		}
		uMap, ok := obj["usage"].(map[string]any)
		if !ok {
			return core.TokenUsage{}
		}
		u := core.TokenUsage{
			InputTokens:      asInt64(uMap["input_tokens"]),
			CacheReadTokens:  asInt64(uMap["cache_read_input_tokens"]),
			CacheWriteTokens: asInt64(uMap["cache_creation_input_tokens"]),
			OutputTokens:     asInt64(uMap["output_tokens"]),
		}
		if details, ok := uMap["output_tokens_details"].(map[string]any); ok {
			if thinking := asInt64(details["thinking_tokens"]); thinking > 0 {
				u.ReasoningTokens = thinking
				if u.OutputTokens >= thinking {
					u.OutputTokens -= thinking
				}
			}
		}
		if !u.IsZero() {
			u.Turns = int(asInt64(obj["num_turns"]))
			if u.Turns <= 0 {
				u.Turns = 1
			}
		}
		return u
	})
}

func parseCodexUsage(raw string) core.TokenUsage {
	var total core.TokenUsage
	sawToolInTurn := false
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			continue
		}
		evType, _ := obj["type"].(string)
		switch evType {
		case "item.completed":
			if item, ok := obj["item"].(map[string]any); ok {
				itemType, _ := item["type"].(string)
				switch itemType {
				case "command_execution", "mcp_tool_call", "function_call", "custom_tool_call":
					sawToolInTurn = true
				case "agent_message":
					if txt, _ := item["text"].(string); txt != "" {
						total.VisibleChars += int64(len(txt))
					}
				}
			}
		case "turn.started":
			total.UserTurns++
		case "turn.completed":
			if uMap, ok := obj["usage"].(map[string]any); ok {
				u := core.NormalizeCodexUsage(
					asInt64(uMap["input_tokens"]),
					asInt64(uMap["cached_input_tokens"]),
					asInt64(uMap["cache_write_input_tokens"]),
					asInt64(uMap["output_tokens"]),
					asInt64(uMap["reasoning_output_tokens"]),
					1,
				)
				if sawToolInTurn {
					u.ToolTurns = 1
					sawToolInTurn = false
				}
				total.Add(u)
			}
		}
	}
	return total
}

func parseOpenCodeUsage(raw string) core.TokenUsage {
	return parseJSONLinesUsage(raw, func(obj map[string]any) core.TokenUsage {
		evType, _ := obj["type"].(string)
		switch evType {
		case "tool_use":
			return core.TokenUsage{ToolTurns: 1}
		case "text":
			if part, ok := obj["part"].(map[string]any); ok {
				if txt, _ := part["text"].(string); txt != "" {
					return core.TokenUsage{VisibleChars: int64(len(txt))}
				}
			}
			return core.TokenUsage{}
		case "step_finish":
			part, ok := obj["part"].(map[string]any)
			if !ok {
				return core.TokenUsage{}
			}
			tok, ok := part["tokens"].(map[string]any)
			if !ok {
				return core.TokenUsage{}
			}
			u := core.TokenUsage{
				InputTokens:     asInt64(tok["input"]),
				OutputTokens:    asInt64(tok["output"]),
				ReasoningTokens: asInt64(tok["reasoning"]),
				Turns:           1,
			}
			if cache, ok := tok["cache"].(map[string]any); ok {
				u.CacheReadTokens = asInt64(cache["read"])
				u.CacheWriteTokens = asInt64(cache["write"])
			}
			return u
		}
		return core.TokenUsage{}
	})
}

func attachDispatchUsage(ctx context.Context, git core.GitRunner, req core.DispatchRequest, provider, sid, model string, u core.TokenUsage, res *core.DispatchResult) {
	if u.IsZero() {
		return
	}
	res.Usage = &u
	_ = usage.RecordDispatchUsage(ctx, git, req.Worktree.Path, usage.DispatchUsageRecord{
		Slug:      req.Slug,
		Role:      req.Role,
		Provider:  provider,
		SessionID: sid,
		Model:     model,
		Usage:     u,
	})
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	return 0
}
