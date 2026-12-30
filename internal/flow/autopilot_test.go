package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yah/internal/core"
	"yah/internal/flow"
	"yah/internal/plugins"
	"yah/internal/role"
)

type stubRuntime struct {
	name             string
	headless         bool
	plannerNotified  []string
	dispatchedTokens []string
}

func (r *stubRuntime) Name() string { return r.name }
func (r *stubRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{
		InteractiveChats: !r.headless && r.name == "orca",
		HeadlessDispatch: r.headless,
	}
}
func (r *stubRuntime) PrepareWorktree(_ context.Context, _ core.WorktreeRequest) (core.WorktreeInfo, error) {
	return core.WorktreeInfo{}, nil
}
func (r *stubRuntime) ShowWorktree(_ context.Context, _ string) (core.WorktreeInfo, error) {
	return core.WorktreeInfo{}, nil
}
func (r *stubRuntime) RemoveWorktree(_ context.Context, _ string, _ core.WorktreeInfo, _ bool) (map[string]any, error) {
	return nil, nil
}
func (r *stubRuntime) FindPlannerSession(_ context.Context, _, _ string) (string, error) {
	return "planner-1", nil
}
func (r *stubRuntime) NotifyPlanner(_ context.Context, _, _, _, message string) error {
	r.plannerNotified = append(r.plannerNotified, message)
	return nil
}
func (r *stubRuntime) DispatchRole(_ context.Context, _ *core.Context, _ core.DispatchRequest, _ func(bool) (string, error)) (core.DispatchResult, error) {
	return core.DispatchResult{}, nil
}
func (r *stubRuntime) OpenPreview(_ context.Context, _, _, _ string) (bool, string, string) {
	return false, "", ""
}

func setupAutoHarness(t *testing.T, rt core.Runtime) (mainDir, wtDir, baseSHA string, hctx *core.Context, stdout, stderr *bytes.Buffer) {
	t.Helper()
	mainDir, wtDir, baseSHA, git := setupMainAndWorktree(t)
	stdout = &bytes.Buffer{}
	stderr = &bytes.Buffer{}
	hctx = &core.Context{
		Root:    wtDir,
		Git:     git,
		Orca:    &stubOrca{worktreePath: wtDir, worktreeID: "wt-1", branch: "feature/demo"},
		Runtime: rt,
		Store:   core.NewFileStateStore(git),
		Scope:   core.NewSingleRepoScope(wtDir, "main"),
		Hooks:   core.NewHookBus(),
		Config:  core.DefaultGateConfig(),
		Now:     time.Now,
		Stdout:  stdout,
		Stderr:  stderr,
	}
	if err := plugins.RegisterAll(hctx, func(string) (string, bool) { return "stub", true }); err != nil {
		t.Fatal(err)
	}
	specDir := filepath.Join(wtDir, "docs", "features", "demo")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	specText := "# Спецификация\n\n- Ревизия — 1\n- Состояние — согласована\n- Цель фичи — Demo\n\n## Критерии приёмки\n\n- [ ] Работает\n"
	if err := os.WriteFile(filepath.Join(specDir, "spec.md"), []byte(specText), 0o644); err != nil {
		t.Fatal(err)
	}
	analysisText := fmt.Sprintf("# Анализ\n\n- Базовый SHA всей фичи — %s\n", baseSHA)
	if err := os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte(analysisText), 0o644); err != nil {
		t.Fatal(err)
	}
	return mainDir, wtDir, baseSHA, hctx, stdout, stderr
}

func commitBuilderArtifact(t *testing.T, git core.GitRunner, wtDir, baseSHA, fileName, content string) string {
	t.Helper()
	ctx := context.Background()
	fullPath := filepath.Join(wtDir, fileName)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, wtDir, "add", fileName); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, wtDir, "commit", "-m", "impl"); err != nil {
		t.Fatal(err)
	}
	endSHA, err := git.Run(ctx, wtDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	impl := fmt.Sprintf("# Реализация\n\n- Состояние — готова к ревью\n- Ревизия spec.md — 1\n- Ветка реализации (если есть) — feature/demo\n- Базовый SHA всей фичи — %s\n- Итоговый SHA кода — %s\n- Что реализовано и где — ok\n- Выполнение критериев приёмки — ok\n- Команды проверок и их результаты — ok\n", baseSHA, endSHA)
	if err := os.WriteFile(filepath.Join(wtDir, "docs", "features", "demo", "implementation.md"), []byte(impl), 0o644); err != nil {
		t.Fatal(err)
	}
	return endSHA
}

func writeReviewArtifact(t *testing.T, wtDir, baseSHA, endSHA, verdict, issue string) {
	t.Helper()
	specLine := "- spec.md:9 — выполнено\n"
	if issue != "" {
		specLine = "- spec.md:9 — " + issue + "\n"
	}
	rev := fmt.Sprintf("# Ревью\n\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — %s\n- Итоговый SHA кода — %s\n- Проверенный диапазон — %s..%s\n- Вердикт — %s\n\n## Spec\n\n%s- Итог Spec — %s\n\n## Standards\n\n- Итог Standards — замечаний нет\n", baseSHA, endSHA, baseSHA, endSHA, verdict, specLine, verdict)
	if err := os.WriteFile(filepath.Join(wtDir, "docs", "features", "demo", "review.md"), []byte(rev), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOrcaAutopilotAsyncChainAndStalled(t *testing.T) {
	ctx := context.Background()
	rt := &stubRuntime{name: "orca", headless: false}
	_, wtDir, baseSHA, hctx, stdout, stderr := setupAutoHarness(t, rt)

	var dispatched []string
	dispatchFn := func(_ context.Context, _ *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		dispatched = append(dispatched, opts.Role+":"+opts.DispatchToken)
		return map[string]any{"session": "s1"}, nil
	}

	var nowSec int64 = 1000
	nowFn := func() int64 { return nowSec }

	// 1. build --auto starts building, warns about missing routine_checks.
	if err := flow.Run(ctx, hctx, flow.Options{
		Slug:       "demo",
		Action:     "build",
		Auto:       true,
		Until:      "accepted",
		NowFn:      nowFn,
		DispatchFn: dispatchFn,
	}); err != nil {
		t.Fatalf("build --auto failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "[yah warn]") {
		t.Fatalf("expected [yah warn] for missing routine_checks, got %q", stderr.String())
	}
	if len(dispatched) != 1 || !strings.HasPrefix(dispatched[0], "builder:") {
		t.Fatalf("expected 1 builder dispatch, got %v", dispatched)
	}

	// Verify stalled=true when step_timeout exceeded.
	nowSec += 15*60 + 1
	stdout.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "status", NowFn: nowFn}); err != nil {
		t.Fatal(err)
	}
	var statusPayload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &statusPayload); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if statusPayload["stalled"] != true {
		t.Fatalf("expected stalled=true, got %v", statusPayload)
	}

	// 2. FLOW done from Builder -> ready -> auto-approve -> reviewing (Planner NOT notified).
	tok1 := strings.TrimPrefix(dispatched[0], "builder:")
	end1 := commitBuilderArtifact(t, hctx.Git, wtDir, baseSHA, "feat.go", "package app\nfunc f() int { return 1 }\n")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tok1, NowFn: nowFn, DispatchFn: dispatchFn}); err != nil {
		t.Fatalf("done building failed: %v", err)
	}
	if len(rt.plannerNotified) != 0 {
		t.Fatalf("Planner should not be notified on ready in autopilot, got %v", rt.plannerNotified)
	}
	if len(dispatched) != 2 || !strings.HasPrefix(dispatched[1], "reviewer:") {
		t.Fatalf("expected reviewer dispatch after ready, got %v", dispatched)
	}

	// 3. FLOW done from Reviewer (нужны правки) -> changes -> auto-fix -> fixing (Planner NOT notified).
	tok2 := strings.TrimPrefix(dispatched[1], "reviewer:")
	writeReviewArtifact(t, wtDir, baseSHA, end1, "нужны правки", "add test")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tok2, NowFn: nowFn, DispatchFn: dispatchFn}); err != nil {
		t.Fatalf("done reviewing (changes) failed: %v", err)
	}
	if len(rt.plannerNotified) != 0 || len(dispatched) != 3 || !strings.HasPrefix(dispatched[2], "builder:") {
		t.Fatalf("expected builder fix dispatch without Planner wakeup, notified=%v dispatched=%v", rt.plannerNotified, dispatched)
	}

	// 4. FLOW done from Builder -> fixed -> auto-recheck -> reviewing.
	tok3 := strings.TrimPrefix(dispatched[2], "builder:")
	end2 := commitBuilderArtifact(t, hctx.Git, wtDir, baseSHA, "feat_test.go", "package app\nimport \"testing\"\nfunc TestF(t *testing.T) {}\n")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tok3, NowFn: nowFn, DispatchFn: dispatchFn}); err != nil {
		t.Fatalf("done fixing failed: %v", err)
	}
	if len(rt.plannerNotified) != 0 || len(dispatched) != 4 || !strings.HasPrefix(dispatched[3], "reviewer:") {
		t.Fatalf("expected reviewer recheck dispatch, notified=%v dispatched=%v", rt.plannerNotified, dispatched)
	}

	// 5. FLOW done from Reviewer (принято) -> accepted -> Planner notified once!
	tok4 := strings.TrimPrefix(dispatched[3], "reviewer:")
	writeReviewArtifact(t, wtDir, baseSHA, end2, "принято", "")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tok4, NowFn: nowFn, DispatchFn: dispatchFn}); err != nil {
		t.Fatalf("done reviewing (accepted) failed: %v", err)
	}
	if len(rt.plannerNotified) != 1 || !strings.Contains(rt.plannerNotified[0], "accepted") {
		t.Fatalf("expected 1 Planner notification on accepted, got %v", rt.plannerNotified)
	}
}

func TestHeadlessCLIAutopilotLoopAndLocks(t *testing.T) {
	ctx := context.Background()
	rt := &stubRuntime{name: "codex", headless: true}
	_, wtDir, baseSHA, hctx, _, _ := setupAutoHarness(t, rt)
	hctx.Config.RoutineChecks = []string{"true"}

	round := 0
	dispatchFn := func(dctx context.Context, dhctx *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		round++
		switch round {
		case 1: // building
			commitBuilderArtifact(t, dhctx.Git, wtDir, baseSHA, "a.go", "package app\nfunc A() {}\n")
			if err := flow.Run(dctx, dhctx, flow.Options{Slug: "demo", Action: "done", Arg: opts.DispatchToken}); err != nil {
				return nil, err
			}
		case 2: // reviewing -> changes
			end1, _ := dhctx.Git.Run(dctx, wtDir, "rev-parse", "HEAD")
			writeReviewArtifact(t, wtDir, baseSHA, end1, "нужны правки", "missing test")
			if err := flow.Run(dctx, dhctx, flow.Options{Slug: "demo", Action: "done", Arg: opts.DispatchToken}); err != nil {
				return nil, err
			}
		case 3: // fixing
			commitBuilderArtifact(t, dhctx.Git, wtDir, baseSHA, "a_test.go", "package app\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n")
			if err := flow.Run(dctx, dhctx, flow.Options{Slug: "demo", Action: "done", Arg: opts.DispatchToken}); err != nil {
				return nil, err
			}
		case 4: // reviewing -> accepted
			end2, _ := dhctx.Git.Run(dctx, wtDir, "rev-parse", "HEAD")
			writeReviewArtifact(t, wtDir, baseSHA, end2, "принято", "")
			if err := flow.Run(dctx, dhctx, flow.Options{Slug: "demo", Action: "done", Arg: opts.DispatchToken}); err != nil {
				return nil, err
			}
		}
		return map[string]any{"session": "cli-1"}, nil
	}

	// Verify run.lock blocks concurrent session with ExitSessionOccupied (4) while loop is active.
	var lockErr error
	wrappedDispatch := func(dctx context.Context, dhctx *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		if round == 0 {
			lockErr = flow.Run(dctx, dhctx, flow.Options{Slug: "demo", Action: "resume"})
		}
		return dispatchFn(dctx, dhctx, opts)
	}

	err := flow.Run(ctx, hctx, flow.Options{
		Slug:       "demo",
		Action:     "build",
		Auto:       true,
		Until:      "finish",
		DispatchFn: wrappedDispatch,
	})
	if err != nil {
		t.Fatalf("headless CLI autopilot failed: %v", err)
	}
	var ec core.ExitCodeError
	if !errors.As(lockErr, &ec) || ec.Code != core.ExitSessionOccupied {
		t.Fatalf("expected ExitSessionOccupied (4) on concurrent resume, got %v", lockErr)
	}
	if round != 4 {
		t.Fatalf("expected 4 rounds, got %d", round)
	}
	// stop_at=finish should have auto-generated summary.md (with git diff --stat!) and merged!
	summaryData, statErr := os.ReadFile(filepath.Join(wtDir, "docs", "features", "demo", "summary.md"))
	if statErr != nil {
		t.Fatalf("expected auto-generated summary.md: %v", statErr)
	}
	if !strings.Contains(string(summaryData), "git diff --stat") {
		t.Fatalf("expected git diff --stat section in auto-generated summary.md, got:\n%s", string(summaryData))
	}
	stPath, _ := hctx.Store.StatePath(ctx, wtDir, "demo")
	st, _ := hctx.Store.Load(stPath)
	if st.EffectiveStage() != "merged" || st.Auto.Active {
		t.Fatalf("expected merged and auto.active=false, got stage=%q active=%v", st.EffectiveStage(), st.Auto.Active)
	}
}

func TestAutopilotCircuitBreakersAndManualReject(t *testing.T) {
	ctx := context.Background()

	// 1. manual runtime rejects --auto with ExitError (1).
	manualRT := &stubRuntime{name: "manual", headless: false}
	_, _, _, hManual, _, _ := setupAutoHarness(t, manualRT)
	err := flow.Run(ctx, hManual, flow.Options{Slug: "demo", Action: "build", Auto: true})
	var ec core.ExitCodeError
	if !errors.As(err, &ec) || ec.Code != core.ExitError {
		t.Fatalf("expected ExitError (1) for manual --auto, got %v", err)
	}

	// 2. Headless CLI: missing_done -> ExitNeedsHuman (2).
	cliRT := &stubRuntime{name: "claude", headless: true}
	_, wtDir, baseSHA, hCLI, _, _ := setupAutoHarness(t, cliRT)
	err = flow.Run(ctx, hCLI, flow.Options{
		Slug:       "demo",
		Action:     "build",
		Auto:       true,
		DispatchFn: func(_ context.Context, _ *core.Context, _ role.LaunchOptions) (map[string]any, error) { return nil, nil },
	})
	if !errors.As(err, &ec) || ec.Code != core.ExitNeedsHuman {
		t.Fatalf("expected ExitNeedsHuman (2) on missing_done, got %v", err)
	}

	// 3. FLOW dismiss rejected when auto.active == true.
	err = hCLI.Store.WithLock(ctx, wtDir, "demo", func(st *core.FlowState, save func(string) error) error {
		st.Auto.Active = true
		return save("changes")
	})
	if err != nil {
		t.Fatal(err)
	}
	err = flow.Run(ctx, hCLI, flow.Options{Slug: "demo", Action: "dismiss", Arg: "some issue"})
	if !errors.As(err, &ec) || ec.Code != core.ExitError {
		t.Fatalf("expected ExitError (1) on dismiss during active autopilot, got %v", err)
	}

	// 4. FLOW auto off pauses without killing stage.
	if err := flow.Run(ctx, hCLI, flow.Options{Slug: "demo", Action: "auto", Arg: "off"}); err != nil {
		t.Fatalf("auto off failed: %v", err)
	}
	stPath, _ := hCLI.Store.StatePath(ctx, wtDir, "demo")
	st, _ := hCLI.Store.Load(stPath)
	if st.Auto.Active || st.Auto.PausedReason != "manual_off" {
		t.Fatalf("expected auto.active=false and paused_reason=manual_off, got %+v", st.Auto)
	}

	// 5. escalate_paths pauses on accepted with ExitNeedsHuman (2) WITHOUT overwriting state.Rev ("1").
	hCLI.Config.Auto = &core.AutoConfig{
		StopAt:        "finish",
		EscalatePaths: []string{"db/**"},
	}
	endSHA := commitBuilderArtifact(t, hCLI.Git, wtDir, baseSHA, "db/001.sql", "CREATE TABLE x(id INT);\n")
	writeReviewArtifact(t, wtDir, baseSHA, endSHA, "принято", "")
	err = hCLI.Store.WithLock(ctx, wtDir, "demo", func(s *core.FlowState, save func(string) error) error {
		s.Rev = "1"
		s.End = endSHA
		s.Approved = endSHA
		s.Auto.StopAt = "finish"
		return save("accepted")
	})
	if err != nil {
		t.Fatal(err)
	}
	err = flow.Run(ctx, hCLI, flow.Options{Slug: "demo", Action: "resume"})
	if !errors.As(err, &ec) || ec.Code != core.ExitNeedsHuman {
		t.Fatalf("expected ExitNeedsHuman (2) on escalate_paths, got %v", err)
	}

	// 6. manual_edit pauses on dispatch and preserves SnapshotTrees so subsequent resume succeeds!
	orcaRT := &stubRuntime{name: "orca", headless: false}
	_, wtOrca, baseOrca, hOrca, _, _ := setupAutoHarness(t, orcaRT)
	var orcaDispatched []string
	orcaDispatch := func(_ context.Context, _ *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		orcaDispatched = append(orcaDispatched, opts.Role+":"+opts.DispatchToken)
		return map[string]any{"session": "s1"}, nil
	}
	if err := flow.Run(ctx, hOrca, flow.Options{Slug: "demo", Action: "build", Auto: true, DispatchFn: orcaDispatch}); err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimPrefix(orcaDispatched[0], "builder:")
	endOrca := commitBuilderArtifact(t, hOrca.Git, wtOrca, baseOrca, "m.go", "package app\nfunc M() {}\n")
	// Inject a manual edit AFTER Builder's commit/done snapshot by modifying a tracked file on disk before done->approve.
	// First complete building -> ready (wait: EditGuard captures snapshot on done, so we simulate manual edit after done).
	// Instead, run done with Auto=false first? No, test manual edit between ready and resume by pausing on ready.
	_ = endOrca
	if err := flow.Run(ctx, hOrca, flow.Options{Slug: "demo", Action: "auto", Arg: "off"}); err != nil {
		t.Fatal(err)
	}
	if err := flow.Run(ctx, hOrca, flow.Options{Slug: "demo", Action: "done", Arg: tok, DispatchFn: orcaDispatch}); err != nil {
		t.Fatal(err)
	}
	// Make a manual edit to summary.md (allowed by Snapshot, tracked by EditGuard).
	if err := os.WriteFile(filepath.Join(wtOrca, "docs", "features", "demo", "summary.md"), []byte("# Summary\nmanual note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// resume tries to dispatch approve -> EditGuard catches manual_edit -> pauses with ExitNeedsHuman (2).
	err = flow.Run(ctx, hOrca, flow.Options{Slug: "demo", Action: "resume", DispatchFn: orcaDispatch})
	if !errors.As(err, &ec) || ec.Code != core.ExitNeedsHuman {
		t.Fatalf("expected ExitNeedsHuman (2) on manual_edit, got %v", err)
	}
	// Second resume without further edits must NOT re-trigger manual_edit (SnapshotTrees was preserved)!
	if err := flow.Run(ctx, hOrca, flow.Options{Slug: "demo", Action: "resume", DispatchFn: orcaDispatch}); err != nil {
		t.Fatalf("expected second resume after manual_edit to succeed, got %v", err)
	}
}
