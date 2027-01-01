package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/flow"
	"yah/internal/plugins"
	"yah/internal/role"
)

type stubOrca struct {
	sentMessages []string
	worktreePath string
	worktreeID   string
	branch       string
	removed      bool
}

func (s *stubOrca) Executable() (string, error) { return "/fake/orca", nil }
func (s *stubOrca) JSON(_ context.Context, _ string, args ...string) (map[string]any, error) {
	if len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return map[string]any{
			"agents": []any{
				map[string]any{
					"title":         "Planner · demo",
					"kind":          "chat",
					"agent":         "antigravity",
					"orcaSessionId": "planner-1",
					"worktreeId":    s.worktreeID,
				},
			},
		}, nil
	}
	if len(args) >= 2 && args[0] == "agent" && args[1] == "send" {
		for i, a := range args {
			if a == "--text" && i+1 < len(args) {
				s.sentMessages = append(s.sentMessages, args[i+1])
			}
		}
		return map[string]any{"ok": true}, nil
	}
	if len(args) >= 2 && args[0] == "worktree" && args[1] == "show" {
		return map[string]any{
			"worktree": map[string]any{
				"id":     s.worktreeID,
				"path":   s.worktreePath,
				"branch": s.branch,
			},
		}, nil
	}
	if len(args) >= 2 && args[0] == "worktree" && args[1] == "rm" {
		s.removed = true
		return map[string]any{
			"worktree": map[string]any{"id": s.worktreeID, "path": s.worktreePath, "branch": s.branch},
		}, nil
	}
	return map[string]any{}, nil
}

func setupMainAndWorktree(t *testing.T) (mainDir, wtDir, baseSHA string, git core.GitRunner) {
	t.Helper()
	base := t.TempDir()
	mainDir = filepath.Join(base, "main-repo")
	wtDir = filepath.Join(base, "wt-demo")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	git = core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, mainDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(mainDir, "app.go"), []byte("package app\n"), 0o644)
	_, _ = git.Run(ctx, mainDir, "add", ".")
	_, _ = git.Run(ctx, mainDir, "commit", "-m", "init")
	baseSHA, _ = git.Run(ctx, mainDir, "rev-parse", "HEAD")

	if _, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/demo", wtDir, baseSHA); err != nil {
		t.Fatal(err)
	}
	if r, err := filepath.EvalSymlinks(wtDir); err == nil {
		wtDir = r
	}
	if r, err := filepath.EvalSymlinks(mainDir); err == nil {
		mainDir = r
	}
	return mainDir, wtDir, baseSHA, git
}

func TestFullSingleRepoLifecycleWithFreshContextAndFinish(t *testing.T) {
	for _, strategy := range []string{"", "rebase"} {
		t.Run("sync-"+strategy, func(t *testing.T) { singleLifecycle(t, strategy) })
	}
}
func singleLifecycle(t *testing.T, strategy string) {
	mainDir, wtDir, baseSHA, git := setupMainAndWorktree(t)
	ctx := context.Background()
	orca := &stubOrca{worktreePath: wtDir, worktreeID: "wt-1", branch: "feature/demo"}

	var out bytes.Buffer
	hctx := core.NewContext(wtDir, git, orca, core.NewSingleRepoScope(wtDir, "main"), nil, core.DefaultGateConfig())
	hctx.Stdout = &out
	if err := plugins.RegisterAll(hctx, nil); err != nil {
		t.Fatal(err)
	}

	var dispatches []role.LaunchOptions
	dispatchStub := func(_ context.Context, _ *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		dispatches = append(dispatches, opts)
		return map[string]any{"session": "s-1"}, nil
	}

	featDir := filepath.Join(wtDir, "docs/features/demo")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte("# Analysis\n- Базовый SHA всей фичи — "+baseSHA+"\n"), 0o644)
	specDraft := "# Spec\n- Ревизия — 1\n- Состояние — черновик\n\n## Критерии приёмки\n- экспорт работает\n"
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(specDraft), 0o644)

	// 1. proposal
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "proposal"}); err != nil {
		t.Fatalf("proposal: %v", err)
	}
	var prop map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &prop); err != nil {
		t.Fatalf("parse proposal: %v (%s)", err, out.String())
	}
	draftSHA := prop["draft"].(string)

	// 2. build (approves draft -> согласована)
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "build", Arg: draftSHA, DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(dispatches) != 1 || dispatches[0].Role != "builder" || dispatches[0].Fresh {
		t.Fatalf("unexpected build dispatch: %+v", dispatches)
	}
	tok1 := dispatches[0].DispatchToken

	// Builder commits code and writes implementation.md
	_ = os.WriteFile(filepath.Join(wtDir, "app.go"), []byte("package app\nfunc Export() {}\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "app.go")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "feat: export")
	end1, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")
	writeImpl := func(sha string) {
		body := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + sha + "\n"
		_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(body), 0o644)
	}
	writeImpl(end1)

	// 3. builder done -> ready
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tok1}); err != nil {
		t.Fatalf("builder done: %v", err)
	}
	if !strings.Contains(out.String(), "ready fixes 0") {
		t.Fatalf("expected ready, got %s", out.String())
	}
	if len(orca.sentMessages) == 0 || !strings.Contains(orca.sentMessages[len(orca.sentMessages)-1], "FLOW approve SHA") {
		t.Fatalf("expected ready progressive disclosure guidance in planner notification, got: %v", orca.sentMessages)
	}
	// Verify FLOW status exposes next_guidance for resumed sessions.
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "status"}); err != nil {
		t.Fatalf("status ready: %v", err)
	}
	var stReady map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &stReady); err != nil {
		t.Fatalf("parse status ready: %v", err)
	}
	if ng, _ := stReady["next_guidance"].(string); !strings.Contains(ng, "FLOW approve SHA") {
		t.Fatalf("expected next_guidance in ready status, got: %v", stReady)
	}

	// 4. approve -> reviewing
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "approve", Arg: end1, DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	tokRev1 := dispatches[len(dispatches)-1].DispatchToken

	// Reviewer writes "нужны правки"
	writeReview := func(sha, verdict, issue string) {
		body := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + sha + "\n- Вердикт — " + verdict + "\n\n## Spec\n- spec.md:6 — " + issue + "\n- Итог Spec — " + verdict + "\n\n## Standards\n- Итог Standards — замечаний нет\n"
		_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(body), 0o644)
	}
	writeReview(end1, "нужны правки", "нет обработки пустого списка в app.go:2")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokRev1}); err != nil {
		t.Fatalf("reviewer done 1: %v", err)
	}

	// 5. fix round 1 (auto policy: fixes=1 -> reuse chat!)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "fix", DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("fix 1: %v", err)
	}
	if dispatches[len(dispatches)-1].Fresh {
		t.Fatalf("fix round 1 should NOT be fresh under auto policy")
	}
	tokFix1 := dispatches[len(dispatches)-1].DispatchToken
	_ = os.WriteFile(filepath.Join(wtDir, "app.go"), []byte("package app\nfunc Export() int { return 1 }\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "app.go")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "fix 1")
	end2, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")
	writeImpl(end2)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokFix1}); err != nil {
		t.Fatalf("fix 1 done: %v", err)
	}

	// 6. recheck -> reviewer rejects again with same issue (repeated_rejection=true!)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "recheck", DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("recheck 1: %v", err)
	}
	tokRev2 := dispatches[len(dispatches)-1].DispatchToken
	writeReview(end2, "нужны правки", "нет обработки пустого списка в app.go:10")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokRev2}); err != nil {
		t.Fatalf("reviewer done 2: %v", err)
	}
	lastMsg := orca.sentMessages[len(orca.sentMessages)-1]
	if !strings.Contains(lastMsg, "Повторный отказ") {
		t.Fatalf("expected repeated rejection escalation in planner message, got: %s", lastMsg)
	}

	// 7. fix round 2 -> auto policy triggers FRESH CONTEXT (fixes == 2)!
	// First verify ChatSelectionError restores fixes budget!
	failSelect := func(_ context.Context, _ *core.Context, _ role.LaunchOptions) (map[string]any, error) {
		return nil, &role.ChatSelectionError{Msg: "no chat"}
	}
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "fix", DispatchFn: failSelect}); err == nil {
		t.Fatalf("expected chat selection error")
	}
	// Now succeed on fix round 2 — fixes must still be 2 (not 3) and Fresh must be true!
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "fix", DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("fix 2: %v", err)
	}
	lastDisp := dispatches[len(dispatches)-1]
	if !lastDisp.Fresh || lastDisp.StateOverride.Fixes != 2 {
		t.Fatalf("expected fresh=true and fixes=2 on round 2, got fresh=%v fixes=%d", lastDisp.Fresh, lastDisp.StateOverride.Fixes)
	}
	tokFix2 := lastDisp.DispatchToken
	_ = os.WriteFile(filepath.Join(wtDir, "app.go"), []byte("package app\nfunc Export() int { return 2 }\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "app.go")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "fix 2")
	end3, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")
	writeImpl(end3)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokFix2}); err != nil {
		t.Fatalf("fix 2 done: %v", err)
	}

	// 8. recheck -> accepted!
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "recheck", DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("recheck 2: %v", err)
	}
	tokRev3 := dispatches[len(dispatches)-1].DispatchToken
	writeReview(end3, "принято", "проверено → выполнено")
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokRev3}); err != nil {
		t.Fatalf("reviewer done 3: %v", err)
	}
	accMsg := orca.sentMessages[len(orca.sentMessages)-1]
	for _, want := range []string{"FLOW finish-plan", "FLOW sync", "FLOW finish FINGERPRINT --cleanup"} {
		if !strings.Contains(accMsg, want) {
			t.Fatalf("expected accepted progressive disclosure guidance to contain %q, got: %s", want, accMsg)
		}
	}

	if strategy == "rebase" {
		hctx.Config.Git = &core.GitConfig{SyncStrategy: strategy}
		if _, err := git.Run(ctx, mainDir, "checkout", "-b", "release/v3"); err != nil {
			t.Fatal(err)
		}
		if err := (core.TaskSelection{WorkType: "feature", TargetBranch: "release/v3"}).Remember(ctx, hctx.Store, wtDir, "demo", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, mainDir, "commit", "--allow-empty", "-m", "advance"); err != nil {
			t.Fatal(err)
		}
		tip, _ := git.Run(ctx, mainDir, "rev-parse", "HEAD")
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "sync", DispatchFn: dispatchStub}); err != nil {
			t.Fatal(err)
		}
		d := dispatches[len(dispatches)-1]
		if !strings.Contains(d.Task, "git rebase "+tip) {
			t.Fatal(d.Task)
		}
		if _, err := git.Run(ctx, wtDir, "commit", "--allow-empty", "-m", "unrelated"); err != nil {
			t.Fatal(err)
		}
		wrong, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")
		writeImpl(wrong)
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: d.DispatchToken}); err == nil {
			t.Fatal("missing upstream accepted")
		}
		if _, err := git.Run(ctx, wtDir, "rebase", tip); err != nil {
			t.Fatal(err)
		}
		rebased, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")
		writeImpl(rebased)
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: d.DispatchToken}); err != nil {
			t.Fatal(err)
		}
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "approve", Arg: rebased, DispatchFn: dispatchStub}); err != nil {
			t.Fatal(err)
		}
		d = dispatches[len(dispatches)-1]
		if d.StateOverride.ReviewBase != tip || d.StateOverride.Report != "" {
			t.Fatal("old review carried over")
		}
		baseSHA = tip
		writeReview(rebased, "принято", "проверено → выполнено")
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: d.DispatchToken}); err != nil {
			t.Fatal(err)
		}
	}
	// 9. summary + finish-plan -> finish -> cleanup
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte("# Summary\nDone.\n"), 0o644)
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish-plan"}); err != nil {
		t.Fatalf("finish-plan: %v", err)
	}
	var planOut map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &planOut); err != nil {
		t.Fatalf("parse finish-plan: %v", err)
	}
	fp := planOut["fingerprint"].(string)

	out.Reset()
	var afterTransitionMergedStage string
	hctx.Hooks.OnAfterTransition(99, func(_ context.Context, _ *core.Context, ev *core.TransitionEvent) error {
		if ev.NextStage == "merged" && ev.State != nil {
			afterTransitionMergedStage = ev.State.Stage
		}
		return nil
	})
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish", Arg: fp}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if afterTransitionMergedStage != "merged" {
		t.Fatalf("expected after_transition hook to fire AFTER state.Stage==merged, got %q", afterTransitionMergedStage)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var mergedOut map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &mergedOut); err != nil {
		t.Fatalf("parse finish output: %v (%s)", err, out.String())
	}
	mergedCommit := mergedOut["commit"].(string)
	mainHead, _ := git.Run(ctx, mainDir, "rev-parse", "HEAD")
	if mainHead != mergedCommit {
		t.Fatalf("expected main HEAD %s == merged %s", mainHead, mergedCommit)
	}

	// cleanup
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "cleanup", Arg: mergedCommit}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !orca.removed {
		t.Fatalf("expected Orca worktree rm to be called")
	}
}

func setupAcceptedFlow(t *testing.T, gitCfg *core.GitConfig) (mainDir, wtDir, baseSHA, endSHA string, hctx *core.Context, orca *stubOrca, out *bytes.Buffer) {
	t.Helper()
	mainDir, wtDir, baseSHA, git := setupMainAndWorktree(t)
	ctx := context.Background()
	orca = &stubOrca{worktreePath: wtDir, worktreeID: "wt-1", branch: "feature/demo"}
	out = &bytes.Buffer{}
	cfg := core.DefaultGateConfig()
	cfg.Git = gitCfg
	hctx = core.NewContext(wtDir, git, orca, core.NewSingleRepoScope(wtDir, "main"), nil, cfg)
	hctx.Stdout = out
	if err := plugins.RegisterAll(hctx, nil); err != nil {
		t.Fatal(err)
	}

	_ = os.WriteFile(filepath.Join(wtDir, "feat.go"), []byte("package app\nfunc F() {}\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "feat.go")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "feat")
	endSHA, _ = git.Run(ctx, wtDir, "rev-parse", "HEAD")

	featDir := filepath.Join(wtDir, "docs/features/demo")
	_ = os.MkdirAll(featDir, 0o755)
	spec := "# Spec\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n"
	analysis := "# Analysis\n- Базовый SHA всей фичи — " + baseSHA + "\n"
	impl := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n"
	review := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n- Вердикт — принято\n"
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(spec), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte(analysis), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(impl), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(review), 0o644)

	if err := hctx.Store.WithLock(ctx, wtDir, "demo", func(st *core.FlowState, save func(string) error) error {
		st.Rev = "1"
		st.Spec = core.BytesDigest([]byte(spec))
		st.Implementation = core.BytesDigest([]byte(impl))
		st.Report = core.BytesDigest([]byte(review))
		st.End = endSHA
		st.Approved = endSHA
		return save("accepted")
	}); err != nil {
		t.Fatal(err)
	}
	return mainDir, wtDir, baseSHA, endSHA, hctx, orca, out
}

func TestFinishWithCleanupFlag(t *testing.T) {
	ctx := t.Context()

	t.Run("success hook order and post-lock cleanup", func(t *testing.T) {
		mainDir, wtDir, _, _, hctx, orca, out := setupAcceptedFlow(t, &core.GitConfig{
			FinishMode:      "local-merge",
			CommitArtifacts: "never",
		})
		out.Reset()
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish-plan"}); err != nil {
			t.Fatalf("finish-plan: %v", err)
		}
		var plan map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &plan); err != nil {
			t.Fatal(err)
		}
		fp := plan["fingerprint"].(string)

		gitDir, err := hctx.Git.Run(ctx, wtDir, "rev-parse", "--absolute-git-dir")
		if err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(gitDir, "yah-demo.lock")

		var events []string
		var lockFreeInCleanupHook bool
		var stageInCleanupHook string

		hctx.Hooks.OnBeforeFinish(10, func(_ context.Context, _ *core.Context, ev *core.FinishEvent) error {
			events = append(events, "before_finish:"+ev.Action)
			if ev.Action == "cleanup" {
				if ev.State != nil {
					stageInCleanupHook = ev.State.Stage
				}
				if f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
					if ferr := core.FlockTryExclusive(f); ferr == nil {
						lockFreeInCleanupHook = true
						_ = core.FlockUnlock(f)
					}
					_ = f.Close()
				}
			}
			return nil
		})
		hctx.Hooks.OnAfterFinish(10, func(_ context.Context, _ *core.Context, ev *core.FinishEvent) error {
			events = append(events, "after_finish:"+ev.Action)
			return nil
		})
		hctx.Hooks.OnAfterTransition(10, func(_ context.Context, _ *core.Context, ev *core.TransitionEvent) error {
			events = append(events, "after_transition:"+ev.NextStage)
			return nil
		})
		hctx.Hooks.OnAfterCleanup(10, func(_ context.Context, _ *core.Context, ev *core.FinishEvent) error {
			events = append(events, "after_cleanup:"+ev.Action)
			return nil
		})

		out.Reset()
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish", Arg: fp, Cleanup: true}); err != nil {
			t.Fatalf("finish --cleanup: %v", err)
		}
		if !orca.removed {
			t.Fatal("expected worktree rm to be called")
		}
		if !lockFreeInCleanupHook {
			t.Fatal("expected per-feature flock to be released before before_finish(cleanup)")
		}
		if stageInCleanupHook != "merged" {
			t.Fatalf("expected stage=merged before cleanup hook, got %q", stageInCleanupHook)
		}
		wantOrder := []string{
			"before_finish:merge",
			"after_finish:merge",
			"after_transition:merged",
			"before_finish:cleanup",
			"after_cleanup:cleanup",
		}
		if strings.Join(events, ",") != strings.Join(wantOrder, ",") {
			t.Fatalf("hook order mismatch:\ngot:  %v\nwant: %v", events, wantOrder)
		}

		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		var res map[string]any
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
			t.Fatalf("parse finish --cleanup json: %v (%s)", err, out.String())
		}
		if res["commit"] == nil || res["cleanup"] == nil {
			t.Fatalf("expected commit and cleanup in JSON output, got %#v", res)
		}
		if head, _ := hctx.Git.Run(ctx, mainDir, "rev-parse", "HEAD"); head != res["commit"] {
			t.Fatalf("expected main HEAD == %v, got %s", res["commit"], head)
		}
	})

	t.Run("partial failure saves merged, outputs cleanup_error, and recovers with cleanup", func(t *testing.T) {
		_, wtDir, _, _, hctx, orca, out := setupAcceptedFlow(t, &core.GitConfig{
			FinishMode:      "local-merge",
			CommitArtifacts: "never",
		})
		commonDir, _ := core.GitCommonDir(ctx, hctx.Git, wtDir)
		_ = os.MkdirAll(filepath.Join(commonDir, "info"), 0o755)
		_ = os.WriteFile(filepath.Join(commonDir, "info", "exclude"), []byte("keep.local\n"), 0o644)
		_ = os.WriteFile(filepath.Join(wtDir, "keep.local"), []byte("important\n"), 0o644)

		out.Reset()
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish-plan"}); err != nil {
			t.Fatal(err)
		}
		var plan map[string]any
		_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &plan)
		fp := plan["fingerprint"].(string)

		out.Reset()
		err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish", Arg: fp, Cleanup: true})
		if err == nil {
			t.Fatal("expected finish --cleanup to return error on cleanup failure")
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		var res map[string]any
		if uerr := json.Unmarshal([]byte(lines[len(lines)-1]), &res); uerr != nil {
			t.Fatalf("expected JSON on stdout even on cleanup failure: %v (%s)", uerr, out.String())
		}
		commitSHA, _ := res["commit"].(string)
		if commitSHA == "" || res["cleanup_error"] == nil {
			t.Fatalf("expected commit and cleanup_error in JSON, got %#v", res)
		}
		if !strings.Contains(err.Error(), "yah flow demo cleanup "+commitSHA) {
			t.Fatalf("expected recovery hint in error, got: %v", err)
		}
		if orca.removed {
			t.Fatal("expected worktree not removed on cleanup failure")
		}

		// Fix ignored file and recover via standalone cleanup.
		_ = os.Remove(filepath.Join(wtDir, "keep.local"))
		out.Reset()
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "cleanup", Arg: commitSHA}); err != nil {
			t.Fatalf("recovery cleanup failed: %v", err)
		}
		if !orca.removed {
			t.Fatal("expected worktree removed on recovery cleanup")
		}
	})

	t.Run("rejects --cleanup for non-local-merge before before_finish hook", func(t *testing.T) {
		_, _, _, _, hctx, _, _ := setupAcceptedFlow(t, &core.GitConfig{
			FinishMode:      "manual",
			CommitArtifacts: "never",
		})
		hookCalled := false
		hctx.Hooks.OnBeforeFinish(1, func(_ context.Context, _ *core.Context, _ *core.FinishEvent) error {
			hookCalled = true
			return nil
		})
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish", Arg: "deadbeef", Cleanup: true}); err == nil {
			t.Fatal("expected --cleanup rejected for finish_mode=manual")
		}
		if hookCalled {
			t.Fatal("expected before_finish hook NOT called when --cleanup rejected")
		}
	})
}

func TestAcceptedGuidanceByMode(t *testing.T) {
	ctx := t.Context()

	getStatusGuidance := func(t *testing.T, gitCfg *core.GitConfig, auto *core.AutoState) string {
		t.Helper()
		_, wtDir, _, _, hctx, _, out := setupAcceptedFlow(t, gitCfg)
		if auto != nil {
			if err := hctx.Store.WithLock(ctx, wtDir, "demo", func(st *core.FlowState, save func(string) error) error {
				st.Auto = auto
				return save("accepted")
			}); err != nil {
				t.Fatal(err)
			}
		}
		out.Reset()
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "status"}); err != nil {
			t.Fatal(err)
		}
		var st map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &st); err != nil {
			t.Fatal(err)
		}
		ng, _ := st["next_guidance"].(string)
		return ng
	}

	ngLocalNoCommit := getStatusGuidance(t, &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}, nil)
	if !strings.Contains(ngLocalNoCommit, "summary.md не требуется") || !strings.Contains(ngLocalNoCommit, "FLOW finish FINGERPRINT --cleanup") || strings.Contains(ngLocalNoCommit, "с сохранёнными артефактами") {
		t.Fatalf("unexpected local-merge !commit_artifacts guidance: %s", ngLocalNoCommit)
	}

	ngLocalCommit := getStatusGuidance(t, &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "always"}, nil)
	if !strings.Contains(ngLocalCommit, "сохрани summary.md") || !strings.Contains(ngLocalCommit, "FLOW finish FINGERPRINT --cleanup") {
		t.Fatalf("unexpected local-merge commit_artifacts guidance: %s", ngLocalCommit)
	}

	ngManual := getStatusGuidance(t, &core.GitConfig{FinishMode: "manual", CommitArtifacts: "never"}, nil)
	if !strings.Contains(ngManual, "сохрани summary.md") || strings.Contains(ngManual, "FLOW finish FINGERPRINT --cleanup") || !strings.Contains(ngManual, "сохрани worktree") {
		t.Fatalf("unexpected manual guidance: %s", ngManual)
	}

	ngAutoLocal := getStatusGuidance(t, &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}, &core.AutoState{Active: true, StopAt: "finish"})
	if !strings.Contains(ngAutoLocal, "summary.md не требуется") {
		t.Fatalf("unexpected autopilot local-merge !commit_artifacts guidance: %s", ngAutoLocal)
	}
}
