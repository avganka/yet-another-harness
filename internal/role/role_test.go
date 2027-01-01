package role

import (
	"context"
	"io"
	"os"
	"path/filepath"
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

	// Legacy alias "agy" + suffix "-high" in RoleModels and QuotaUsage are normalized.
	legacyCfg := core.GateConfig{
		RoleModels: map[string][]core.RoleModelConfig{
			"builder": {
				{Agent: "agy", Model: "gemini-4-neon-high"},
				{Agent: "opencode", Model: "opencode-go/glm-5.4#medium"},
			},
		},
	}
	legacyCands := CandidatesForRole("builder", legacyCfg)
	if len(legacyCands) != 2 ||
		legacyCands[0].Agent != "antigravity" || legacyCands[0].Model != "gemini-4-neon" || legacyCands[0].Effort != "high" ||
		legacyCands[1].Agent != "opencode" || legacyCands[1].Model != "opencode-go/glm-5.4" || legacyCands[1].Effort != "medium" {
		t.Fatalf("unexpected normalized legacy candidates: %+v", legacyCands)
	}
	unavailLegacy, peakLegacy, _ := QuotaUsage("agy", "gemini-4-neon-high", limits, nowMs)
	if unavailLegacy || peakLegacy != 99.0 {
		t.Fatalf("QuotaUsage(agy, gemini-4-neon-high) = (%v, %v), want (false, 99)", unavailLegacy, peakLegacy)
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

type fakeJournaledRuntime struct {
	core.Runtime
	wt core.WorktreeInfo
}

func (f *fakeJournaledRuntime) Name() string { return "orca" }
func (f *fakeJournaledRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{InteractiveChats: true, ManagedWorktrees: true}
}
func (f *fakeJournaledRuntime) PrepareWorktree(_ context.Context, _ core.WorktreeRequest) (core.WorktreeInfo, error) {
	return f.wt, nil
}
func (f *fakeJournaledRuntime) DispatchRole(_ context.Context, _ *core.Context, _ core.DispatchRequest, _ func(bool) (string, error)) (core.DispatchResult, error) {
	return core.DispatchResult{SessionID: "sess-1", Delivery: "journaled"}, nil
}

type fakeJournaledOrca struct {
	core.OrcaClient
	wt core.WorktreeInfo
}

func (f *fakeJournaledOrca) JSON(_ context.Context, _ string, args ...string) (map[string]any, error) {
	if len(args) > 0 && args[0] == "worktree" {
		wtObj := map[string]any{"id": f.wt.ID, "repoId": "repo1", "path": f.wt.Path, "branch": f.wt.Branch, "head": f.wt.Head}
		if len(args) > 1 && args[1] == "list" {
			return map[string]any{"worktrees": []any{wtObj}}, nil
		}
		return map[string]any{"worktree": wtObj}, nil
	}
	if len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return map[string]any{
			"agents": []any{
				map[string]any{"title": "Planner · demo", "kind": "chat", "agent": "codex", "orcaSessionId": "s1", "worktreeId": f.wt.ID},
			},
		}, nil
	}
	if len(args) >= 2 && args[0] == "agent" && args[1] == "send" {
		return map[string]any{"delivery": "journaled"}, nil
	}
	return map[string]any{}, nil
}
func (f *fakeJournaledOrca) Send(_ context.Context, _ string, _ ...string) error { return nil }

func TestLaunchAcceptsJournaledDelivery(t *testing.T) {
	ctx := t.Context()
	git := core.NewExecGitRunner()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
		{"checkout", "-b", "feature/demo"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	head, _ := git.Run(ctx, dir, "rev-parse", "HEAD")
	wt := core.WorktreeInfo{ID: "wt1", Path: dir, Branch: "feature/demo", Head: head}

	// 1. Runtime.DispatchRole path
	hRT := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), core.NewFileStateStore(git), core.DefaultGateConfig())
	hRT.Runtime = &fakeJournaledRuntime{wt: wt}
	hRT.Stdout = io.Discard
	resRT, err := Launch(ctx, hRT, LaunchOptions{Role: "planner", Slug: "demo", Task: "brief"})
	if err != nil {
		t.Fatalf("Runtime path rejected journaled delivery: %v", err)
	}
	if resRT["session"] != "sess-1" {
		t.Fatalf("unexpected result: %+v", resRT)
	}
	stPath, err := hRT.Store.StatePath(ctx, dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	st, err := hRT.Store.Load(stPath)
	if err != nil || st.StartedAt <= 0 {
		t.Fatalf("expected StartedAt > 0 after planner launch, got %+v (err=%v)", st, err)
	}

	// 2. Direct OrcaClient path
	_ = os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	hOrca := core.NewContext(dir, git, &fakeJournaledOrca{wt: wt}, core.NewSingleRepoScope(dir, "main"), core.NewFileStateStore(git), core.DefaultGateConfig())
	hOrca.Stdout = io.Discard
	resOrca, err := Launch(ctx, hOrca, LaunchOptions{Role: "planner", Slug: "demo", Task: "brief"})
	if err != nil {
		t.Fatalf("OrcaClient path rejected journaled delivery: %v", err)
	}
	if resOrca["session"] != "s1" {
		t.Fatalf("unexpected orca result: %+v", resOrca)
	}
}

func TestModelKeyAndPlannerQuickFallback(t *testing.T) {
	if got := ModelKey("planner", true); got != "planner_quick" {
		t.Fatalf("ModelKey(planner, true) = %q, want planner_quick", got)
	}
	if got := ModelKey("planner", false); got != "planner" {
		t.Fatalf("ModelKey(planner, false) = %q, want planner", got)
	}
	if got := ModelKey("builder", true); got != "builder" {
		t.Fatalf("ModelKey(builder, true) = %q, want builder", got)
	}

	cfgWithQuick := core.DefaultGateConfig()
	cfgWithQuick.RoleModels = map[string][]core.RoleModelConfig{
		"planner":       {{Agent: "antigravity", Model: "gemini-4-neon", Effort: "high"}},
		"planner_quick": {{Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium"}},
	}
	quickCands := CandidatesForRole(ModelKey("planner", true), cfgWithQuick)
	if len(quickCands) != 1 || quickCands[0].Effort != "medium" {
		t.Fatalf("expected planner_quick effort=medium, got %+v", quickCands)
	}
	normalCands := CandidatesForRole(ModelKey("planner", false), cfgWithQuick)
	if len(normalCands) != 1 || normalCands[0].Effort != "high" {
		t.Fatalf("expected planner effort=high, got %+v", normalCands)
	}

	cfgFallback := core.DefaultGateConfig()
	cfgFallback.RoleModels = map[string][]core.RoleModelConfig{
		"planner": {{Agent: "antigravity", Model: "gemini-4-neon", Effort: "high"}},
	}
	fbCands := CandidatesForRole(ModelKey("planner", true), cfgFallback)
	if len(fbCands) != 1 || fbCands[0].Effort != "high" {
		t.Fatalf("expected fallback to planner effort=high, got %+v", fbCands)
	}
}
