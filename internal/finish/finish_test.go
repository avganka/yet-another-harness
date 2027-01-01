package finish_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/agentrt"
	"yah/internal/core"
	"yah/internal/finish"
	"yah/internal/workspace"
)

func setupAcceptedFeature(t *testing.T) (mainDir, wtDir, baseSHA, endSHA string, state *core.FlowState, hctx *core.Context) {
	t.Helper()
	base := t.TempDir()
	mainDir = filepath.Join(base, "main")
	wtDir = filepath.Join(base, "wt")
	_ = os.MkdirAll(mainDir, 0o755)
	git := core.NewExecGitRunner()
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

	_, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/demo", wtDir, baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	mainDir = core.ResolveClean(mainDir)
	wtDir = core.ResolveClean(wtDir)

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
	summary := "# Summary\nDone\n"

	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(spec), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte(analysis), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(impl), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(review), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte(summary), 0o644)

	state = &core.FlowState{
		Stage:          "accepted",
		Rev:            "1",
		Spec:           core.BytesDigest([]byte(spec)),
		Implementation: core.BytesDigest([]byte(impl)),
		Report:         core.BytesDigest([]byte(review)),
		End:            endSHA,
	}
	hctx = core.NewContext(wtDir, git, nil, core.NewSingleRepoScope(wtDir, "main"), nil, core.DefaultGateConfig())
	return mainDir, wtDir, baseSHA, endSHA, state, hctx
}

func TestFinishPlanEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("advanced main without conflict merges cleanly", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		_ = os.WriteFile(filepath.Join(mainDir, "other.go"), []byte("package app\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", "other.go")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "advance main")

		plan, err := finish.Plan(ctx, hctx, "demo", state)
		if err != nil {
			t.Fatalf("expected clean plan with advanced main, got %v", err)
		}
		if plan["main_commits"] == "" {
			t.Fatalf("expected main_commits populated")
		}
		fp, _ := finish.Fingerprint(plan)
		if _, err := finish.Merge(ctx, hctx, "demo", state, fp); err != nil {
			t.Fatalf("merge with advanced main failed: %v", err)
		}
	})

	t.Run("dirty checkout and stale fingerprint rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		plan, err := finish.Plan(ctx, hctx, "demo", state)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := finish.Fingerprint(plan)

		// Dirty main blocks plan & merge.
		_ = os.WriteFile(filepath.Join(mainDir, "dirty.txt"), []byte("x"), 0o644)
		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "несохранённые изменения") {
			t.Fatalf("expected dirty main rejection, got %v", err)
		}
		_ = os.Remove(filepath.Join(mainDir, "dirty.txt"))

		// Advancing main invalidates old fingerprint!
		_ = os.WriteFile(filepath.Join(mainDir, "other.go"), []byte("package app\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", "other.go")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "advance")
		if _, err := finish.Merge(ctx, hctx, "demo", state, fp); err == nil || !strings.Contains(err.Error(), "План изменился") {
			t.Fatalf("expected stale fingerprint error, got %v", err)
		}
	})

	t.Run("main touching feature folder is rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		p := filepath.Join(mainDir, "docs/features/demo/note.md")
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("conflict\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", ".")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "touch feature dir")

		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "изменила docs/features/demo") {
			t.Fatalf("expected main-touched-feature-folder error, got %v", err)
		}
	})

	t.Run("rewritten main history is rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "--amend", "-m", "rewritten init")
		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "история переписана") {
			t.Fatalf("expected rewritten main error, got %v", err)
		}
	})
}

func TestConfiguredFinish(t *testing.T) {
	for _, strategy := range []string{"squash", "ff-only", "no-ff", "manual"} {
		t.Run(strategy, func(t *testing.T) {
			main, wt, base, _, s, h := setupAcceptedFeature(t)
			ctx := context.Background()
			if _, err := h.Git.Run(ctx, main, "branch", "-m", "develop"); err != nil {
				t.Fatal(err)
			}
			h.Scope = core.NewSingleRepoScope(wt, "develop")
			s.Ticket = "APP-42"
			h.Config.Git = &core.GitConfig{DefaultBranch: "develop", MergeStrategy: strategy, MergeMessageTemplate: "chore: [{ticket}] merge {branch}", ArtifactsCommitMessage: "docs: [{ticket}] {slug}"}
			if strategy == "manual" {
				h.Config.Git.FinishMode = "manual"
			}
			plan, err := finish.Plan(ctx, h, "demo", s)
			if err != nil {
				t.Fatal(err)
			}
			fp, _ := finish.Fingerprint(plan)
			res, err := finish.Merge(ctx, h, "demo", s, fp)
			if err != nil {
				t.Fatal(err)
			}
			tip, _ := h.Git.Run(ctx, main, "rev-parse", "HEAD")
			if strategy == "manual" {
				if tip != base || res["commands"] == nil {
					t.Fatal(res)
				}
				return
			}
			subject, _ := h.Git.Run(ctx, main, "log", "-1", "--format=%s")
			want := "chore: [APP-42] merge feature/demo"
			if strategy == "ff-only" {
				want = "docs: [APP-42] demo"
			}
			if subject != want || tip != res["commit"] {
				t.Fatal(subject, res)
			}
			if strategy == "squash" {
				count, _ := h.Git.Run(ctx, main, "rev-list", "--count", base+"..HEAD")
				if count != "1" {
					t.Fatal(count)
				}
			}
		})
	}
}

func TestReleaseTarget(t *testing.T) {
	for _, strategy := range []string{"no-ff", "ff-only", "squash", "open"} {
		t.Run(strategy, func(t *testing.T) {
			main, _, base, end, s, h := setupAcceptedFeature(t)
			ctx := context.Background()
			run := func(args ...string) string {
				out, err := h.Git.Run(ctx, main, args...)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			s.TargetBranch = "release/v3"
			s.WorkType = "feature"
			run("branch", s.TargetBranch)
			run("branch", "stable/v2")
			h.Config.Git = &core.GitConfig{CommitArtifacts: "never", MergeMessageTemplate: "merge {target_branch} {default_branch}", MergeStrategy: strategy, Branches: map[string]core.BranchConfig{"feature": {Branch: "feature/{slug}", Into: "release", Backport: []string{"stable"}}, "release": {Branch: "release/v*"}, "stable": {Branch: "stable/v*"}}}
			os.WriteFile(filepath.Join(main, "dirty"), []byte("keep"), 0644)
			var dir string
			if strategy == "open" {
				h.Config.Git.MergeStrategy = "no-ff"
				dir = filepath.Join(filepath.Dir(main), "release checkout")
				run("worktree", "add", dir, s.TargetBranch)
				dirty := filepath.Join(dir, "dirty")
				os.WriteFile(dirty, []byte("x"), 0644)
				if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
					t.Fatal("dirty target accepted")
				}
				os.Remove(dirty)
			}
			plan, err := finish.Plan(ctx, h, "demo", s)
			if err != nil {
				t.Fatal(err)
			}
			if plan["merge_message"] != "merge release/v3 release/v3" {
				t.Fatal(plan)
			}
			fp, _ := finish.Fingerprint(plan)
			res, err := finish.Merge(ctx, h, "demo", s, fp)
			if err != nil {
				t.Fatal(err)
			}
			if run("rev-parse", "HEAD") != base || run("rev-parse", s.TargetBranch) != res["commit"] || run("rev-parse", s.TargetBranch+"^{tree}") != plan["tree"] || res["backport_hints"].([]string)[0] != "stable/v2" {
				t.Fatal(res)
			}
			if strategy == "ff-only" && res["commit"] != end {
				t.Fatal(res)
			}
			parents := strings.Fields(run("log", "-1", "--format=%P", s.TargetBranch))
			if (len(parents) == 2) != (strategy == "no-ff" || strategy == "open") {
				t.Fatal(parents)
			}
			if dir != "" {
				if _, err := os.Stat(filepath.Join(dir, "feat.go")); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRemoteOnlyTargetAndUnrelatedMainCheckoutCleanup(t *testing.T) {
	ctx := context.Background()

	t.Run("remote-only target branch merges atomically and cleans up without null backport_hints", func(t *testing.T) {
		mainDir, wtDir, base, _, s, h := setupAcceptedFeature(t)
		run := func(args ...string) string {
			out, err := h.Git.Run(ctx, mainDir, args...)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		// Simulate origin/release/v4 existing without local refs/heads/release/v4.
		run("update-ref", "refs/remotes/origin/release/v4", base)
		s.TargetBranch = "release/v4"
		s.WorkType = "feature"
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		h.Config.Git = &core.GitConfig{
			CommitArtifacts: "never",
			Branches: map[string]core.BranchConfig{
				"feature": {Branch: "feature/{slug}", Into: "release", Backport: []string{"stable"}},
				"release": {Branch: "release/v*"},
				"stable":  {Branch: "stable/v*"},
			},
		}
		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("plan on remote-only target failed: %v", err)
		}
		if _, hasBackport := plan["backport_hints"]; hasBackport {
			t.Fatalf("expected backport_hints omitted when empty, got %#v", plan["backport_hints"])
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatalf("merge on remote-only target failed: %v", err)
		}
		commitSHA, _ := res["commit"].(string)
		if got := run("rev-parse", "refs/heads/release/v4"); got != commitSHA {
			t.Fatalf("expected local refs/heads/release/v4 created at %s, got %s", commitSHA, got)
		}
		_ = os.RemoveAll(filepath.Join(wtDir, "docs"))
		s.Stage = "merged"
		s.Merged = res
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
			t.Fatalf("cleanup after remote-only target merge failed: %v", err)
		}
		if refs, _ := h.Git.Run(ctx, mainDir, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
			t.Fatalf("expected feature/demo ref deleted, got %q", refs)
		}
	})

	t.Run("cleanup deletes legacy merged branch even when main checkout is on another branch", func(t *testing.T) {
		mainDir, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		h.Config.Git = &core.GitConfig{CommitArtifacts: "never"}
		// Switch main checkout off `main` onto `experiment` so atomic merge + cleanup cannot rely on main HEAD.
		if _, err := h.Git.Run(ctx, mainDir, "checkout", "-b", "experiment"); err != nil {
			t.Fatal(err)
		}
		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.RemoveAll(filepath.Join(wtDir, "docs"))
		commitSHA, _ := res["commit"].(string)
		s.Stage = "merged"
		s.Merged = res
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
			t.Fatalf("cleanup failed when main checkout was on experiment: %v", err)
		}
		if refs, _ := h.Git.Run(ctx, mainDir, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
			t.Fatalf("expected feature/demo ref deleted, got %q", refs)
		}
	})

	t.Run("closed squash without tree changes does not create empty commit", func(t *testing.T) {
		mainDir, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		h.Config.Git = &core.GitConfig{CommitArtifacts: "never", MergeStrategy: "squash"}
		// Switch main checkout off `main` so `main` is closed.
		if _, err := h.Git.Run(ctx, mainDir, "checkout", "-b", "experiment"); err != nil {
			t.Fatal(err)
		}
		// Revert feature commit in feature worktree so tree matches `main` identically.
		featHead, _ := h.Git.Run(ctx, wtDir, "rev-parse", "HEAD")
		if _, err := h.Git.Run(ctx, wtDir, "revert", "--no-edit", featHead); err != nil {
			t.Fatal(err)
		}
		newHead, _ := h.Git.Run(ctx, wtDir, "rev-parse", "HEAD")
		s.End = newHead
		s.ReposEnd = map[string]string{"repo": newHead}
		mainBefore, _ := h.Git.Run(ctx, mainDir, "rev-parse", "refs/heads/main")

		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatal(err)
		}
		if res["commit"] != mainBefore {
			t.Fatalf("expected no empty squash commit when tree unchanged: got %v, want %s", res["commit"], mainBefore)
		}
	})

	t.Run("lagging closed local target fast-forwards via CAS; open or diverged errors clearly", func(t *testing.T) {
		mainDir, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		h.Config.Git = &core.GitConfig{CommitArtifacts: "never"}
		ctx := t.Context()
		runMain := func(args ...string) string {
			out, err := h.Git.Run(ctx, mainDir, args...)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		localMain := runMain("rev-parse", "refs/heads/main")
		// Advance origin/main ahead of local main, and move main checkout to `experiment` (closed).
		runMain("checkout", "-b", "advance")
		runMain("commit", "--allow-empty", "-m", "remote advance")
		remoteMain := runMain("rev-parse", "HEAD")
		runMain("update-ref", "refs/remotes/origin/main", remoteMain)

		// 1. Open lagging checkout on `main` -> clear error (not "история переписана").
		runMain("checkout", "main")
		if _, err := finish.Plan(ctx, h, "demo", s); err == nil || !strings.Contains(err.Error(), "отстаёт") {
			t.Fatalf("expected lagging open checkout error, got %v", err)
		}

		// 2. Closed lagging `main` -> Plan uses origin/main and records main_local; Merge CAS fast-forwards `main`.
		runMain("checkout", "advance")
		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("plan on closed lagging main failed: %v", err)
		}
		if plan["main"] != remoteMain || plan["main_local"] != localMain {
			t.Fatalf("expected main=%s main_local=%s, got main=%v main_local=%v", remoteMain, localMain, plan["main"], plan["main_local"])
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatalf("merge on closed lagging main failed: %v", err)
		}
		commitSHA, _ := res["commit"].(string)
		if got := runMain("rev-parse", "refs/heads/main"); got != commitSHA {
			t.Fatalf("expected refs/heads/main advanced to %s, got %s", commitSHA, got)
		}
		if anc, err := h.Git.Run(ctx, mainDir, "merge-base", "--is-ancestor", remoteMain, commitSHA); err != nil {
			t.Fatalf("expected remoteMain %s to be ancestor of %s: %v %s", remoteMain, commitSHA, err, anc)
		}

		// 3. Diverged local vs remote -> clear diverged error.
		_ = wtDir
		runMain("checkout", "-b", "div-remote", localMain)
		runMain("commit", "--allow-empty", "-m", "remote diverge")
		divRemote := runMain("rev-parse", "HEAD")
		runMain("update-ref", "refs/remotes/origin/main", divRemote)
		runMain("checkout", "advance")
		if _, err := finish.Plan(ctx, h, "demo", s); err == nil || !strings.Contains(err.Error(), "разошлись") {
			t.Fatalf("expected diverged error, got %v", err)
		}
	})

	t.Run("multi-repo remote-only target with has_changes false", func(t *testing.T) {
		ctx := t.Context()
		git := core.NewExecGitRunner()
		base := t.TempDir()
		wsMain := filepath.Join(base, "ws-main")
		wsWT := filepath.Join(base, "ws-wt")
		svcMain := filepath.Join(base, "svc-api")

		initRepo := func(dir, branch string) {
			_ = os.MkdirAll(dir, 0o755)
			for _, args := range [][]string{
				{"init", "-b", branch},
				{"config", "user.name", "Test"},
				{"config", "user.email", "test@example.com"},
			} {
				if _, err := git.Run(ctx, dir, args...); err != nil {
					t.Fatal(err)
				}
			}
		}
		initRepo(wsMain, "main")
		initRepo(svcMain, "main")
		if _, err := git.Run(ctx, svcMain, "commit", "--allow-empty", "-m", "svc init"); err != nil {
			t.Fatal(err)
		}
		svcHead, _ := git.Run(ctx, svcMain, "rev-parse", "HEAD")
		// Create remote-only target branch on custom remote "upstream" (no local refs/heads/release/v4).
		if _, err := git.Run(ctx, svcMain, "update-ref", "refs/remotes/upstream/release/v4", svcHead); err != nil {
			t.Fatal(err)
		}

		// Configure workspace root with remote="upstream" and service api.
		_ = os.WriteFile(filepath.Join(wsMain, ".gitignore"), []byte("repos/\n"), 0o644)
		_ = os.WriteFile(filepath.Join(wsMain, ".yah.json"), []byte(`{"git":{"remote":"upstream","commit_artifacts":"never"}}`), 0o644)
		_ = os.WriteFile(filepath.Join(wsMain, "workspace.json"), []byte(`{"version":1,"default_branch":"main","repos":{"api":{"path":"`+filepath.ToSlash(svcMain)+`","kind":"backend"}}}`), 0o644)
		if _, err := git.Run(ctx, wsMain, "add", ".gitignore", ".yah.json", "workspace.json"); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, wsMain, "commit", "-m", "ws init"); err != nil {
			t.Fatal(err)
		}
		wsBase, _ := git.Run(ctx, wsMain, "rev-parse", "HEAD")
		if _, err := git.Run(ctx, wsMain, "worktree", "add", "-b", "feature/demo", wsWT, "HEAD"); err != nil {
			t.Fatal(err)
		}
		// Mount service worktree at repos/api on feature/demo at svcHead (has_changes == false against upstream/release/v4).
		svcWT := filepath.Join(wsWT, "repos", "api")
		if _, err := git.Run(ctx, svcMain, "worktree", "add", "-b", "feature/demo", svcWT, svcHead); err != nil {
			t.Fatal(err)
		}
		// Add a root workspace change so root has_changes == true while svc has_changes == false.
		_ = os.WriteFile(filepath.Join(wsWT, "README.md"), []byte("demo\n"), 0o644)
		if _, err := git.Run(ctx, wsWT, "add", "README.md"); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, wsWT, "commit", "-m", "ws feature"); err != nil {
			t.Fatal(err)
		}
		wsEnd, _ := git.Run(ctx, wsWT, "rev-parse", "HEAD")

		featDir := filepath.Join(wsWT, "docs", "features", "demo")
		_ = os.MkdirAll(featDir, 0o755)
		spec := "# Spec\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n"
		analysis := "# Analysis\n- Базовый SHA всей фичи — " + wsBase + "\n"
		impl := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + wsBase + "\n- Итоговый SHA кода — api:" + svcHead + ", workspace:" + wsEnd + "\n"
		review := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + wsBase + "\n- Итоговый SHA кода — api:" + svcHead + ", workspace:" + wsEnd + "\n- Вердикт — принято\n"
		summary := "# Summary\nDone\n"
		_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(spec), 0o644)
		_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte(analysis), 0o644)
		_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(impl), 0o644)
		_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(review), 0o644)
		_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte(summary), 0o644)

		// Move wsMain off `main` so main is closed.
		if _, err := git.Run(ctx, wsMain, "checkout", "-b", "unrelated"); err != nil {
			t.Fatal(err)
		}

		cfg, err := core.LoadGateConfig(wsWT)
		if err != nil {
			t.Fatal(err)
		}
		s := &core.FlowState{
			Stage:          "accepted",
			Rev:            "1",
			Spec:           core.BytesDigest([]byte(spec)),
			Implementation: core.BytesDigest([]byte(impl)),
			Report:         core.BytesDigest([]byte(review)),
			End:            wsEnd,
			RepoTargets:    map[string]string{"api": "release/v4"},
			Repos: map[string]core.RepoState{
				workspace.WorkspaceRepoName: {Branch: "feature/demo", Base: wsBase, TargetBranch: "main"},
				"api":                       {Branch: "feature/demo", Base: svcHead, TargetBranch: "release/v4"},
			},
			ReposEnd: map[string]string{
				workspace.WorkspaceRepoName: wsEnd,
				"api":                       svcHead,
			},
		}
		wsCfg, err := workspace.LoadConfig(ctx, git, wsWT)
		if err != nil {
			t.Fatal(err)
		}
		scope := workspace.NewWorkspaceRepoScope(wsWT, wsCfg)
		h := core.NewContext(wsWT, git, nil, scope, core.NewFileStateStore(git), cfg)
		h.Runtime = agentrt.NewManualRuntime(git)

		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("multi-repo plan on remote-only target failed: %v", err)
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatalf("multi-repo merge on remote-only target failed: %v", err)
		}
		_ = os.RemoveAll(filepath.Join(wsWT, "docs"))
		commitSHA, _ := res["commit"].(string)
		s.Stage = "merged"
		s.Merged = res
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
			t.Fatalf("multi-repo cleanup on remote-only target failed: %v", err)
		}
		if refs, _ := git.Run(ctx, svcMain, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
			t.Fatalf("expected service feature/demo ref deleted, got %q", refs)
		}
	})
}

func TestCleanupUntrackedFeatureArtifactsWhenCommitArtifactsFalse(t *testing.T) {
	ctx := t.Context()
	mainDir, wtDir, _, _, s, h := setupAcceptedFeature(t)
	h.Runtime = agentrt.NewManualRuntime(h.Git)
	h.Config.Git = &core.GitConfig{CommitArtifacts: "never"}
	plan, err := finish.Plan(ctx, h, "demo", s)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := finish.Fingerprint(plan)
	res, err := finish.Merge(ctx, h, "demo", s, fp)
	if err != nil {
		t.Fatal(err)
	}
	commitSHA, _ := res["commit"].(string)
	s.Stage = "merged"
	s.Merged = res

	// Any stray untracked file (even inside docs/features/<slug>/) must still block Cleanup.
	stray := filepath.Join(wtDir, "docs", "features", "demo", "stray.md")
	if err := os.WriteFile(stray, []byte("stray\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err == nil {
		t.Fatal("expected Cleanup to reject stray untracked file inside docs/features/demo")
	}
	_ = os.Remove(stray)

	// A symlinked docs/features/<slug> pointing outside the worktree must be rejected and never modified.
	demoDir := filepath.Join(wtDir, "docs", "features", "demo")
	backupDir := filepath.Join(wtDir, "docs", "features", "demo.bak")
	if err := os.Rename(demoDir, backupDir); err != nil {
		t.Fatal(err)
	}
	extDir := t.TempDir()
	extSpec := filepath.Join(extDir, "spec.md")
	if err := os.WriteFile(extSpec, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, demoDir); err == nil {
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err == nil {
			t.Fatal("expected Cleanup to reject symlinked docs/features/demo directory")
		}
		if _, err := os.Stat(extSpec); err != nil {
			t.Fatalf("expected external spec.md to remain untouched, got %v", err)
		}
		_ = os.Remove(demoDir)
	}
	if err := os.Rename(backupDir, demoDir); err != nil {
		t.Fatal(err)
	}

	// With only the 5 known untracked artifacts remaining, Cleanup must succeed and remove them.
	if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
		t.Fatalf("Cleanup with 5 untracked artifacts failed: %v", err)
	}
	if refs, _ := h.Git.Run(ctx, mainDir, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
		t.Fatalf("expected feature/demo ref deleted, got %q", refs)
	}
}

type cleanupRuntimeStub struct {
	*agentrt.ManualRuntime
	removeFn func(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error)
}

func (r *cleanupRuntimeStub) RemoveWorktree(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error) {
	return r.removeFn(ctx, root, wt, deleteBranch)
}

func TestCleanupDetachesHeadAndDeletesRefBeforeAsyncRemoveWorktree(t *testing.T) {
	ctx := t.Context()
	mainDir, wtDir, base, endSHA, s, h := setupAcceptedFeature(t)
	if _, err := h.Git.Run(ctx, mainDir, "update-ref", "refs/remotes/origin/release/v4", base); err != nil {
		t.Fatal(err)
	}
	s.TargetBranch = "release/v4"
	s.WorkType = "feature"
	h.Config.Git = &core.GitConfig{
		CommitArtifacts: "never",
		Branches: map[string]core.BranchConfig{
			"feature": {Branch: "feature/{slug}", Into: "release"},
			"release": {Branch: "release/v*"},
		},
	}

	var called bool
	h.Runtime = &cleanupRuntimeStub{
		ManualRuntime: agentrt.NewManualRuntime(h.Git),
		removeFn: func(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error) {
			called = true
			if deleteBranch {
				t.Fatalf("expected deleteBranch=false when removeRef=true")
			}
			if refs, _ := h.Git.Run(ctx, mainDir, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
				t.Fatalf("expected feature/demo ref already deleted before RemoveWorktree, got %q", refs)
			}
			if sym, err := h.Git.Run(ctx, wtDir, "symbolic-ref", "-q", "HEAD"); err == nil {
				t.Fatalf("expected detached HEAD before RemoveWorktree, got symbolic-ref %q", sym)
			}
			head, err := h.Git.Run(ctx, wtDir, "rev-parse", "HEAD")
			if err != nil || head != endSHA {
				t.Fatalf("expected detached HEAD at %s, got %q (err=%v)", endSHA, head, err)
			}
			st, err := h.Git.Run(ctx, wtDir, "status", "--porcelain")
			if err != nil || st != "" {
				t.Fatalf("expected clean git status before RemoveWorktree, got %q (err=%v)", st, err)
			}
			return map[string]any{"removing": true, "stopsCaller": true}, nil
		},
	}

	plan, err := finish.Plan(ctx, h, "demo", s)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := finish.Fingerprint(plan)
	res, err := finish.Merge(ctx, h, "demo", s, fp)
	if err != nil {
		t.Fatal(err)
	}
	commitSHA, _ := res["commit"].(string)
	s.Stage = "merged"
	s.Merged = res

	out, err := finish.Cleanup(ctx, h, "demo", s, commitSHA)
	if err != nil {
		t.Fatalf("Cleanup failed: %v", err)
	}
	if !called {
		t.Fatal("expected RemoveWorktree to be called")
	}
	if removing, _ := out["removing"].(bool); !removing {
		t.Fatalf("expected async removing=true result, got %#v", out)
	}
	if _, err := h.Git.Run(ctx, mainDir, "worktree", "remove", wtDir); err != nil {
		t.Fatalf("expected subsequent git worktree remove without --force to succeed: %v", err)
	}
}

func TestCleanupRollsBackRefAndHeadOnSyncRemoveWorktreeError(t *testing.T) {
	ctx := t.Context()
	mainDir, wtDir, base, endSHA, s, h := setupAcceptedFeature(t)
	if _, err := h.Git.Run(ctx, mainDir, "update-ref", "refs/remotes/origin/release/v4", base); err != nil {
		t.Fatal(err)
	}
	s.TargetBranch = "release/v4"
	s.WorkType = "feature"
	h.Config.Git = &core.GitConfig{
		CommitArtifacts: "never",
		Branches: map[string]core.BranchConfig{
			"feature": {Branch: "feature/{slug}", Into: "release"},
			"release": {Branch: "release/v*"},
		},
	}

	manual := agentrt.NewManualRuntime(h.Git)
	var attempts int
	h.Runtime = &cleanupRuntimeStub{
		ManualRuntime: manual,
		removeFn: func(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error) {
			attempts++
			if attempts == 1 {
				return nil, context.DeadlineExceeded
			}
			return manual.RemoveWorktree(ctx, root, wt, deleteBranch)
		},
	}

	plan, err := finish.Plan(ctx, h, "demo", s)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := finish.Fingerprint(plan)
	res, err := finish.Merge(ctx, h, "demo", s, fp)
	if err != nil {
		t.Fatal(err)
	}
	commitSHA, _ := res["commit"].(string)
	s.Stage = "merged"
	s.Merged = res

	if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err == nil {
		t.Fatal("expected first Cleanup call to fail on RemoveWorktree error")
	}
	if gotBranch, err := h.Git.Run(ctx, wtDir, "branch", "--show-current"); err != nil || gotBranch != "feature/demo" {
		t.Fatalf("expected HEAD restored to feature/demo after rollback, got %q (err=%v)", gotBranch, err)
	}
	if gotRef, err := h.Git.Run(ctx, mainDir, "rev-parse", "refs/heads/feature/demo"); err != nil || gotRef != endSHA {
		t.Fatalf("expected refs/heads/feature/demo restored to %s after rollback, got %q (err=%v)", endSHA, gotRef, err)
	}

	if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
		t.Fatalf("expected retry Cleanup after rollback to succeed: %v", err)
	}
	if refs, _ := h.Git.Run(ctx, mainDir, "for-each-ref", "refs/heads/feature/demo"); refs != "" {
		t.Fatalf("expected feature/demo ref deleted after retry, got %q", refs)
	}
	if _, err := os.Stat(wtDir); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory removed after retry, stat err=%v", err)
	}
}

func TestSummaryOptionalAndArtifactHashVerification(t *testing.T) {
	ctx := t.Context()

	t.Run("local-merge without commit_artifacts allows missing summary.md and cleans up", func(t *testing.T) {
		mainDir, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Config.Git = &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		if finish.EffectiveCommitArtifacts(h) {
			t.Fatal("expected EffectiveCommitArtifacts=false")
		}
		if !finish.SummaryOptional(h) {
			t.Fatal("expected SummaryOptional=true")
		}
		if err := os.Remove(filepath.Join(wtDir, "docs/features/demo/summary.md")); err != nil {
			t.Fatal(err)
		}
		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("Plan without summary.md failed: %v", err)
		}
		files, ok := plan["files"].(map[string]string)
		if !ok || len(files) != 4 {
			t.Fatalf("expected 4 files in plan, got %#v", plan["files"])
		}
		if _, exists := files["docs/features/demo/summary.md"]; exists {
			t.Fatal("did not expect absent summary.md in plan[files]")
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatalf("Merge failed: %v", err)
		}
		mergedFiles, ok := res["files"].(map[string]string)
		if !ok || len(mergedFiles) != 4 {
			t.Fatalf("expected 4 files in merged result, got %#v", res["files"])
		}
		s.Stage = "merged"
		s.Merged = res
		commitSHA, _ := res["commit"].(string)
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if _, err := os.Stat(wtDir); !os.IsNotExist(err) {
			t.Fatalf("expected worktree removed, got stat err=%v", err)
		}
		if head, _ := h.Git.Run(ctx, mainDir, "rev-parse", "HEAD"); head != commitSHA {
			t.Fatalf("expected main HEAD=%s, got %s", commitSHA, head)
		}
	})

	t.Run("local-merge without commit_artifacts validates present summary.md and rejects empty or symlink", func(t *testing.T) {
		_, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Config.Git = &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}
		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("Plan with valid summary.md failed: %v", err)
		}
		files := plan["files"].(map[string]string)
		if _, ok := files["docs/features/demo/summary.md"]; !ok {
			t.Fatal("expected present summary.md to be included in plan[files]")
		}

		// Empty summary.md must be rejected.
		sumPath := filepath.Join(wtDir, "docs/features/demo/summary.md")
		_ = os.WriteFile(sumPath, []byte("   \n"), 0o644)
		if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
			t.Fatal("expected empty summary.md to be rejected")
		}

		// Symlink summary.md must be rejected.
		_ = os.Remove(sumPath)
		if err := os.Symlink(filepath.Join(wtDir, "docs/features/demo/spec.md"), sumPath); err == nil {
			if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
				t.Fatal("expected symlink summary.md to be rejected")
			}
		}
	})

	t.Run("commit_artifacts=true and manual require summary.md", func(t *testing.T) {
		_, wtDir, _, _, s, h := setupAcceptedFeature(t)
		_ = os.Remove(filepath.Join(wtDir, "docs/features/demo/summary.md"))

		h.Config.Git = &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "always"}
		if finish.SummaryOptional(h) {
			t.Fatal("expected SummaryOptional=false for commit_artifacts=always")
		}
		if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
			t.Fatal("expected missing summary.md to fail when commit_artifacts=always")
		}

		h.Config.Git = &core.GitConfig{FinishMode: "manual", CommitArtifacts: "never"}
		if finish.SummaryOptional(h) {
			t.Fatal("expected SummaryOptional=false for finish_mode=manual")
		}
		if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
			t.Fatal("expected missing summary.md to fail for finish_mode=manual")
		}
	})

	t.Run("Cleanup rejects modified or newly added untracked artifacts and supports legacy Merged", func(t *testing.T) {
		_, wtDir, _, _, s, h := setupAcceptedFeature(t)
		h.Config.Git = &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}
		h.Runtime = agentrt.NewManualRuntime(h.Git)
		sumPath := filepath.Join(wtDir, "docs/features/demo/summary.md")
		_ = os.Remove(sumPath)

		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := finish.Fingerprint(plan)
		res, err := finish.Merge(ctx, h, "demo", s, fp)
		if err != nil {
			t.Fatal(err)
		}
		s.Stage = "merged"
		s.Merged = res
		commitSHA := res["commit"].(string)

		// Case 1: summary.md created after merge.
		_ = os.WriteFile(sumPath, []byte("# late summary\n"), 0o644)
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err == nil {
			t.Fatal("expected Cleanup to reject newly created summary.md after merge")
		}
		if _, err := os.Stat(wtDir); err != nil {
			t.Fatalf("expected worktree preserved on Cleanup failure: %v", err)
		}
		_ = os.Remove(sumPath)

		// Case 2: analysis.md modified after merge.
		analysisPath := filepath.Join(wtDir, "docs/features/demo/analysis.md")
		origAnalysis, _ := os.ReadFile(analysisPath)
		_ = os.WriteFile(analysisPath, append(origAnalysis, []byte("\nmodified\n")...), 0o644)
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err == nil {
			t.Fatal("expected Cleanup to reject modified analysis.md after merge")
		}
		if _, err := os.Stat(analysisPath); err != nil {
			t.Fatalf("expected modified analysis.md preserved on Cleanup failure: %v", err)
		}

		// Case 3: legacy Merged without "files" still cleans up.
		delete(s.Merged, "files")
		if _, err := finish.Cleanup(ctx, h, "demo", s, commitSHA); err != nil {
			t.Fatalf("expected legacy Cleanup without files map to succeed, got %v", err)
		}
	})

	t.Run("Plan local-merge is not blocked by ignored .yah/research report in target checkout", func(t *testing.T) {
		mainDir, _, _, _, s, h := setupAcceptedFeature(t)
		h.Config.Git = &core.GitConfig{FinishMode: "local-merge", CommitArtifacts: "never"}
		h.Runtime = agentrt.NewManualRuntime(h.Git)

		commonDir, err := core.GitCommonDir(ctx, h.Git, mainDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := core.EnsureIgnoreLines(filepath.Join(commonDir, "info", "exclude"), core.ResearchGitignoreEntry); err != nil {
			t.Fatal(err)
		}
		researchReport := filepath.Join(mainDir, core.ResearchDirRel, "spike-on-main.md")
		if err := os.MkdirAll(filepath.Dir(researchReport), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(researchReport, []byte("# Research\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		plan, err := finish.Plan(ctx, h, "demo", s)
		if err != nil {
			t.Fatalf("expected finish.Plan to ignore .yah/research report in target checkout, got: %v", err)
		}
		if _, err := finish.Fingerprint(plan); err != nil {
			t.Fatalf("expected valid finish plan fingerprint, got: %v", err)
		}
	})
}
