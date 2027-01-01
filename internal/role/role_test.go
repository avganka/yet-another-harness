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

type fakeResearchRuntime struct {
	core.Runtime
	wtPath string
}

func (f *fakeResearchRuntime) Name() string { return "fake" }
func (f *fakeResearchRuntime) ShowWorktree(_ context.Context, root string) (core.WorktreeInfo, error) {
	return core.WorktreeInfo{ID: "wt-main", Path: root, Branch: "main"}, nil
}
func (f *fakeResearchRuntime) PrepareWorktree(_ context.Context, req core.WorktreeRequest) (core.WorktreeInfo, error) {
	return core.WorktreeInfo{ID: "wt-res", Path: f.wtPath, Branch: req.Branch}, nil
}
func (f *fakeResearchRuntime) DispatchRole(_ context.Context, _ *core.Context, _ core.DispatchRequest, buildPrompt func(bool) (string, error)) (core.DispatchResult, error) {
	if _, err := buildPrompt(false); err != nil {
		return core.DispatchResult{}, err
	}
	return core.DispatchResult{SessionID: "res-1", Delivery: "sent"}, nil
}

func initRoleGitRepo(t *testing.T, dir string) {
	t.Helper()
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchResearcherNoWorktreeEnsuresExcludeAndKeepsStatusClean(t *testing.T) {
	dir := t.TempDir()
	initRoleGitRepo(t, dir)
	git := core.NewExecGitRunner()
	ctx := context.Background()

	// Remove .git/info to verify directory creation as well.
	commonDir, err := core.GitCommonDir(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(filepath.Join(commonDir, "info"))

	// Create a linked worktree to verify exclude works across worktrees.
	wtDir := filepath.Join(t.TempDir(), "wt")
	if _, err := git.Run(ctx, dir, "worktree", "add", "-b", "feature/other", wtDir); err != nil {
		t.Fatal(err)
	}

	h := core.NewContext(wtDir, git, nil, core.NewSingleRepoScope(wtDir, "main"), core.NewFileStateStore(git), core.DefaultGateConfig())
	h.Runtime = &fakeResearchRuntime{}
	h.Stdout = io.Discard

	if _, err := Launch(ctx, h, LaunchOptions{
		Role:       "researcher",
		Slug:       "spike-x",
		NoWorktree: true,
		Task:       "investigate",
	}); err != nil {
		t.Fatalf("Launch researcher --no-worktree failed: %v", err)
	}

	excludePath := filepath.Join(commonDir, "info", "exclude")
	exclBytes, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("expected info/exclude to exist: %v", err)
	}
	if !strings.Contains(string(exclBytes), core.ResearchGitignoreEntry) {
		t.Fatalf("expected %q in info/exclude, got:\n%s", core.ResearchGitignoreEntry, string(exclBytes))
	}

	// Second launch is idempotent (no duplicate line).
	if _, err := Launch(ctx, h, LaunchOptions{
		Role:       "researcher",
		Slug:       "spike-x",
		NoWorktree: true,
		Task:       "investigate again",
	}); err != nil {
		t.Fatalf("second Launch failed: %v", err)
	}
	exclBytes2, _ := os.ReadFile(excludePath)
	if strings.Count(string(exclBytes2), core.ResearchGitignoreEntry) != 1 {
		t.Fatalf("expected single %q entry, got:\n%s", core.ResearchGitignoreEntry, string(exclBytes2))
	}

	// Creating .yah/research/spike-x.md keeps git status clean in both main and linked worktree.
	for _, root := range []string{dir, wtDir} {
		report := filepath.Join(root, core.ResearchDirRel, "spike-x.md")
		if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, []byte("# Findings\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		status, err := core.StatusPaths(ctx, git, root)
		if err != nil {
			t.Fatal(err)
		}
		if len(status) != 0 {
			t.Fatalf("expected clean git status in %s, got %v", root, status)
		}
	}
}

func TestLoadResearchContextPriorityAndFallback(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	mainDir := t.TempDir()
	initRoleGitRepo(t, mainDir)
	wtDir := filepath.Join(t.TempDir(), "feat-wt")
	if _, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/demo", wtDir); err != nil {
		t.Fatal(err)
	}
	resWtDir := filepath.Join(t.TempDir(), "res-wt")
	if err := os.MkdirAll(resWtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. rt == nil && orca == nil and no report -> clear error, no panic.
	if _, err := LoadResearchContext(ctx, git, nil, nil, wtDir, "missing"); err == nil {
		t.Fatal("expected error when report is missing and rt/orca are nil")
	}

	// 2. Worktree fallback when rt is provided (prefers .yah/research over docs/research).
	resWtLegacy := filepath.Join(resWtDir, core.LegacyResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(resWtLegacy), 0o755)
	_ = os.WriteFile(resWtLegacy, []byte("from-wt-legacy"), 0o644)
	rt := &fakeResearchRuntime{wtPath: resWtDir}
	got, err := LoadResearchContext(ctx, git, nil, rt, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-wt-legacy") {
		t.Fatalf("expected wt legacy fallback, got err=%v text=%q", err, got)
	}
	resWtNew := filepath.Join(resWtDir, core.ResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(resWtNew), 0o755)
	_ = os.WriteFile(resWtNew, []byte("from-wt-new"), 0o644)
	got, err = LoadResearchContext(ctx, git, nil, rt, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-wt-new") {
		t.Fatalf("expected wt new priority, got err=%v text=%q", err, got)
	}

	// 3. MainCheckout legacy > worktree fallback.
	mainLegacy := filepath.Join(mainDir, core.LegacyResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(mainLegacy), 0o755)
	_ = os.WriteFile(mainLegacy, []byte("from-main-legacy"), 0o644)
	got, err = LoadResearchContext(ctx, git, nil, nil, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-main-legacy") {
		t.Fatalf("expected main legacy, got err=%v text=%q", err, got)
	}

	// 4. Local legacy > MainCheckout legacy.
	localLegacy := filepath.Join(wtDir, core.LegacyResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(localLegacy), 0o755)
	_ = os.WriteFile(localLegacy, []byte("from-local-legacy"), 0o644)
	got, err = LoadResearchContext(ctx, git, nil, nil, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-local-legacy") {
		t.Fatalf("expected local legacy, got err=%v text=%q", err, got)
	}

	// 5. MainCheckout .yah/research > local legacy (and empty .yah/research is skipped).
	localNew := filepath.Join(wtDir, core.ResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(localNew), 0o755)
	_ = os.WriteFile(localNew, []byte("   \n"), 0o644)
	mainNew := filepath.Join(mainDir, core.ResearchDirRel, "topic.md")
	_ = os.MkdirAll(filepath.Dir(mainNew), 0o755)
	_ = os.WriteFile(mainNew, []byte("from-main-new"), 0o644)
	got, err = LoadResearchContext(ctx, git, nil, nil, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-main-new") {
		t.Fatalf("expected main new over local legacy (skipping empty local new), got err=%v text=%q", err, got)
	}

	// 6. Local .yah/research > MainCheckout .yah/research.
	_ = os.WriteFile(localNew, []byte("from-local-new"), 0o644)
	got, err = LoadResearchContext(ctx, git, nil, nil, wtDir, "topic")
	if err != nil || !strings.Contains(got, "from-local-new") {
		t.Fatalf("expected local new highest priority, got err=%v text=%q", err, got)
	}
}
