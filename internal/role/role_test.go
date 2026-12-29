package role

import (
	"context"
	"strings"
	"testing"
	"time"

	"yah/internal/core"
)

func TestQuotaUsagePerProviderAndBucket(t *testing.T) {
	nowMs := time.Now().UnixMilli()
	future := float64(nowMs + 3600_000)
	past := float64(nowMs - 3600_000)

	limits := map[string]any{
		"antigravity": map[string]any{
			"buckets": []any{
				map[string]any{"id": "gemini-pro", "usedPercent": 100.0, "resetsAt": future, "resetDescription": "1h"},
				map[string]any{"id": "3p-claude", "usedPercent": 35.0, "resetsAt": future},
			},
		},
		"codex": map[string]any{
			"session": map[string]any{"usedPercent": 100.0, "resetsAt": past}, // expired -> ignored!
			"weekly":  map[string]any{"usedPercent": 40.0, "resetsAt": future},
		},
		"opencodeGo": map[string]any{
			"session":    map[string]any{"usedPercent": 100.0, "resetsAt": future},
			"extraUsage": map[string]any{"enabled": true, "spentPercent": 15.0},
		},
	}

	unavail, peak, _ := QuotaUsage("antigravity", "gemini-4-neon", limits, nowMs)
	if !unavail || peak != 100.0 {
		t.Fatalf("expected gemini bucket exhausted, got unavail=%v peak=%v", unavail, peak)
	}
	unavail, peak, _ = QuotaUsage("antigravity", "claude-sonnet-5-5", limits, nowMs)
	if unavail || peak != 35.0 {
		t.Fatalf("expected claude 3p bucket at 35%%, got unavail=%v peak=%v", unavail, peak)
	}
	unavail, peak, _ = QuotaUsage("codex", "gpt-6.2-sol", limits, nowMs)
	if unavail || peak != 40.0 {
		t.Fatalf("expected expired codex session ignored -> weekly 40%%, got unavail=%v peak=%v", unavail, peak)
	}
	unavail, peak, _ = QuotaUsage("opencode", "opencode-go/glm-5.4", limits, nowMs)
	if unavail || peak != 15.0 {
		t.Fatalf("expected opencode-go extraUsage to allow launch at 15%%, got unavail=%v peak=%v", unavail, peak)
	}
}

func TestSelectCandidatesSkipsExhaustedAndNearLimitLast(t *testing.T) {
	nowMs := time.Now().UnixMilli()
	future := float64(nowMs + 3600_000)
	installed := map[string]bool{"codex": true, "antigravity": true, "opencode": true}
	limits := map[string]any{
		"codex": map[string]any{"session": map[string]any{"usedPercent": 100.0, "resetsAt": future}},
		"antigravity": map[string]any{
			"buckets": []any{
				map[string]any{"id": "gemini-1", "usedPercent": 99.0, "resetsAt": future}, // near limit -> last
				map[string]any{"id": "3p-1", "usedPercent": 20.0, "resetsAt": future},
			},
		},
		"opencodeGo": map[string]any{"session": map[string]any{"usedPercent": 10.0, "resetsAt": future}},
	}

	cfg := core.GateConfig{
		RoleModels: map[string][]core.RoleModelConfig{
			"builder": {
				{Agent: "codex", Model: "gpt-6.2-sol", Effort: "medium"},
				{Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium"},
				{Agent: "antigravity", Model: "claude-sonnet-5-5", Effort: "medium"},
				{Agent: "opencode", Model: "opencode-go/glm-5.4"},
			},
		},
	}
	cands, err := SelectCandidates("builder", installed, limits, nil, nil, nowMs, cfg)
	if err != nil {
		t.Fatalf("SelectCandidates failed: %v", err)
	}
	if len(cands) != 3 {
		t.Fatalf("expected 3 candidates (codex skipped), got %+v", cands)
	}
	if cands[0].Model != "claude-sonnet-5-5" || cands[1].Model != "opencode-go/glm-5.4" || cands[2].Model != "gemini-4-neon" {
		t.Fatalf("unexpected candidate order: %+v", cands)
	}
}

func TestSelectCandidatesRequiresConfiguredRoleModels(t *testing.T) {
	_, err := SelectCandidates("builder", map[string]bool{"codex": true}, nil, nil, nil, 0, core.DefaultGateConfig())
	if !IsChatSelectionError(err) {
		t.Fatalf("expected ChatSelectionError when role_models is unset, got %v", err)
	}
	if !strings.Contains(err.Error(), "role_models") || !strings.Contains(err.Error(), "yah install") {
		t.Fatalf("expected actionable guidance in error, got %q", err.Error())
	}
}

func TestRoleChatRejectsAmbiguousOrTruncated(t *testing.T) {
	_, err := RoleChat(map[string]any{
		"truncated": true,
		"agents":    []any{},
	}, "builder", "demo", "wt1")
	if !IsChatSelectionError(err) {
		t.Fatalf("expected ChatSelectionError for truncated listing, got %v", err)
	}

	_, err = RoleChat(map[string]any{
		"agents": []any{
			map[string]any{"title": "Builder · demo", "kind": "chat", "agent": "codex", "orcaSessionId": "s1", "worktreeId": "wt1"},
			map[string]any{"title": "Builder · demo", "kind": "chat", "agent": "codex", "orcaSessionId": "s2", "worktreeId": "wt1"},
		},
	}, "builder", "demo", "wt1")
	if !IsChatSelectionError(err) {
		t.Fatalf("expected ChatSelectionError for duplicate chats, got %v", err)
	}
}

func TestNextArchiveTitleIncrements(t *testing.T) {
	listing := map[string]any{
		"agents": []any{
			map[string]any{"title": "Builder · demo"},
			map[string]any{"title": "Builder · demo (round-1)"},
		},
	}
	if got := NextArchiveTitle(listing, "Builder · demo", "round"); got != "Builder · demo (round-2)" {
		t.Fatalf("got %q, want round-2", got)
	}
	if got := NextArchiveTitle(listing, "Builder · demo", "fallback"); got != "Builder · demo (fallback-1)" {
		t.Fatalf("got %q, want fallback-1", got)
	}
	_ = context.Background()
}
