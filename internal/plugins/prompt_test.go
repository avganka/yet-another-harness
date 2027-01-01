package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/role"
)

func seedWorkflowDocs(t *testing.T, root string) {
	t.Helper()
	wfDir := filepath.Join(root, "docs", "agent-workflow")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"critical-thinking.md": "# Critical Thinking\nNo flattery. Treat proposals as hypotheses.\n",
		"planner-grilling.md":  "# Planner Grilling\n",
		"domain-modeling.md":  "# Domain Modeling\n",
		"to-spec.md":          "# To Spec\n",
		"implement.md":        "# Implement\n",
		"tdd.md":              "# TDD\n",
		"code-review.md":      "# Code Review\n",
		"grilling.md":         "# Grilling\n",
		"research.md":         "# Research\n",
		"interview.md":        "# Interview\n",
		"role-planner.md":     "Planner rules for docs/features/<slug>/spec.md\n",
		"role-builder.md":     "Builder rules for docs/features/<slug>/implementation.md\n",
		"role-reviewer.md":    "Reviewer rules for docs/features/<slug>/review.md\n",
		"role-researcher.md":  "Researcher rules for docs/research/<slug>.md\n",
		"feature.md":          "General guide\n## Шаблоны файлов\n### `analysis.md`\nA\n### `spec.md`\nS\n### `implementation.md`\nI\n### `review.md`\nR\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(wfDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	uiSkill := filepath.Join(root, ".agents", "skills", "ui-design", "SKILL.md")
	_ = os.MkdirAll(filepath.Dir(uiSkill), 0o755)
	_ = os.WriteFile(uiSkill, []byte("# UI Design Skill\nNo AI slop.\n"), 0o644)
}

func TestPromptCacheStaticPrefixIdenticalAcrossFeatures(t *testing.T) {
	dir, _ := initRepo(t, t.TempDir(), map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
	})
	seedWorkflowDocs(t, dir)

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(
		NewPromptCorePlugin(nil),
		NewWorkspaceContextPlugin(),
		NewDomainPacksPlugin(nil),
		NewFreshContextPlugin(),
	); err != nil {
		t.Fatal(err)
	}

	for _, roleName := range []string{"planner", "builder", "reviewer"} {
		ev1 := &core.PromptEvent{Role: roleName, Slug: "csv-export", Branch: "feature/csv-export", Root: dir, Task: "Build CSV export"}
		ev2 := &core.PromptEvent{Role: roleName, Slug: "dark-mode", Branch: "feature/dark-mode", Root: dir, Task: "Add dark mode"}

		static1, dyn1, full1, err := role.AssemblePrompt(context.Background(), hctx, ev1, false)
		if err != nil {
			t.Fatalf("%s ev1: %v", roleName, err)
		}
		static2, dyn2, full2, err := role.AssemblePrompt(context.Background(), hctx, ev2, false)
		if err != nil {
			t.Fatalf("%s ev2: %v", roleName, err)
		}

		if static1 == "" || static1 != static2 {
			t.Fatalf("%s static prefix must be byte-for-byte identical across features!\n---1---\n%s\n---2---\n%s", roleName, static1, static2)
		}
		if strings.Contains(static1, "csv-export") || strings.Contains(static1, "dark-mode") {
			t.Fatalf("%s static prefix must not leak feature slug", roleName)
		}
		if !strings.Contains(static1, "<!-- yah:worker role="+roleName+" -->") {
			t.Fatalf("%s static prefix missing worker marker <!-- yah:worker role=%s -->", roleName, roleName)
		}
		if !strings.Contains(static1, "# UI Design Skill") {
			t.Fatalf("%s static prefix should include ui-design/SKILL.md for frontend repo", roleName)
		}
		if roleName == "planner" && !strings.Contains(static1, "# Critical Thinking") {
			t.Fatalf("planner static prefix must include critical-thinking.md")
		}
		if roleName == "builder" && strings.Contains(static1, "# Critical Thinking") {
			t.Fatalf("builder static prefix should not include critical-thinking.md")
		}
		if !strings.HasPrefix(full1, static1) || !strings.HasPrefix(full2, static2) {
			t.Fatalf("%s full prompt must start with static prefix", roleName)
		}
		if !strings.Contains(dyn1, "csv-export") || !strings.Contains(dyn2, "dark-mode") {
			t.Fatalf("%s dynamic tail must contain concrete feature slug", roleName)
		}
	}
}

func TestFreshContextPolicyAndHandoff(t *testing.T) {
	if ShouldUseFreshBuilder("auto", "", 1) {
		t.Fatalf("auto fix 1 should reuse chat")
	}
	if !ShouldUseFreshBuilder("auto", "", 2) || !ShouldUseFreshBuilder("auto", "", 3) {
		t.Fatalf("auto fix 2/3 should use fresh chat")
	}
	if !ShouldUseFreshBuilder("auto", "fresh", 1) {
		t.Fatalf("--fresh must override auto")
	}
	if ShouldUseFreshBuilder("always", "reuse", 2) {
		t.Fatalf("--reuse must override always")
	}

	dir, base := initRepo(t, t.TempDir(), map[string]string{"app.go": "package app\n"})
	seedWorkflowDocs(t, dir)
	end := commitFile(t, dir, "app.go", "package app\nfunc X() {}\n", "feat")

	featDir := filepath.Join(dir, "docs/features/demo")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte("- Базовый SHA всей фичи — "+base+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte("## Spec\n- spec.md:5 — missing edge case\n"), 0o644)

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	_ = hctx.Register(NewPromptCorePlugin(nil), NewFreshContextPlugin())

	evNormal := &core.PromptEvent{Role: "builder", Slug: "demo", Branch: "feature/demo", Root: dir, Task: "Build"}
	evFresh := &core.PromptEvent{Role: "builder", Slug: "demo", Branch: "feature/demo", Root: dir, Fresh: true, State: &core.FlowState{End: end}, Task: "Fix"}

	s1, _, _, err := role.AssemblePrompt(context.Background(), hctx, evNormal, false)
	if err != nil {
		t.Fatal(err)
	}
	s2, d2, _, err := role.AssemblePrompt(context.Background(), hctx, evFresh, false)
	if err != nil {
		t.Fatal(err)
	}
	if s1 != s2 {
		t.Fatalf("fresh-context builder must keep identical static prefix for prompt cache!")
	}
	if !strings.Contains(d2, "Fresh-context handoff") || !strings.Contains(d2, "missing edge case") || !strings.Contains(d2, "app.go") {
		t.Fatalf("fresh-context dynamic tail missing handoff details:\n%s", d2)
	}
}

type fakeOrcaClient struct {
	calls   [][]string
	handler func(args []string) (map[string]any, error)
}

func (f *fakeOrcaClient) Executable() (string, error) { return "/fake/orca", nil }
func (f *fakeOrcaClient) JSON(_ context.Context, _ string, args ...string) (map[string]any, error) {
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, cp)
	return f.handler(args)
}

func TestRoleLaunchFreshArchivesAsRoundAndLaunchesCleanChat(t *testing.T) {
	dir, base := initRepo(t, t.TempDir(), map[string]string{
		"docs/features/demo/analysis.md":       "- Базовый SHA всей фичи — init\n",
		"docs/features/demo/spec.md":           "- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n",
		"docs/features/demo/implementation.md": "- Базовый SHA всей фичи — init\n",
		"docs/features/demo/review.md":         "## Spec\n- spec.md:5 — fix me\n",
	})
	seedWorkflowDocs(t, dir)
	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _ = git.Run(ctx, dir, "checkout", "-b", "feature/demo")
	head, _ := git.Run(ctx, dir, "rev-parse", "HEAD")

	var renamedTo string
	var launchedPrompt string
	fakeOrca := &fakeOrcaClient{
		handler: func(args []string) (map[string]any, error) {
			switch args[0] + " " + args[1] {
			case "agent list":
				return map[string]any{
					"agents": []any{
						map[string]any{"title": "Builder · demo", "kind": "chat", "agent": "codex", "model": "gpt-6.2-sol", "orcaSessionId": "old-sid", "worktreeId": "wt1"},
					},
				}, nil
			case "agent installed":
				return map[string]any{"agents": []any{map[string]any{"id": "codex"}}}, nil
			case "account list":
				return map[string]any{"rateLimits": map[string]any{}}, nil
			case "chat rename":
				for i, a := range args {
					if a == "--name" && i+1 < len(args) {
						if args[3] == "old-sid" {
							renamedTo = args[i+1]
						}
					}
				}
				return map[string]any{"ok": true}, nil
			case "agent launch":
				for i, a := range args {
					if a == "--prompt" && i+1 < len(args) {
						launchedPrompt = args[i+1]
					}
				}
				return map[string]any{
					"outcome": map[string]any{"kind": "structured", "sessionId": "new-sid"},
					"prompt":  map[string]any{"outcome": "submitted"},
				}, nil
			}
			return map[string]any{}, nil
		},
	}

	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{
		"builder": {{Agent: "codex", Model: "gpt-6.2-sol", Effort: "medium"}},
	}
	hctx := core.NewContext(dir, git, fakeOrca, core.NewSingleRepoScope(dir, "main"), nil, cfg)
	hctx.Stdout = nil
	_ = hctx.Register(NewPromptCorePlugin(nil), NewFreshContextPlugin())

	res, err := role.Launch(ctx, hctx, role.LaunchOptions{
		Role:          "builder",
		Slug:          "demo",
		DispatchToken: "tok-1",
		Branch:        "feature/demo",
		Fresh:         true,
		Task:          "Fix review issues",
		WorktreeInfo: map[string]any{
			"worktree":    dir,
			"worktree_id": "wt1",
			"branch":      "feature/demo",
			"head":        head,
		},
		StateOverride: &core.FlowState{
			Stage: "fixing",
			Token: "tok-1",
			Fixes: 2,
			End:   base,
		},
	})
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	if renamedTo != "Builder · demo (round-1)" {
		t.Fatalf("expected old chat archived as round-1, got %q", renamedTo)
	}
	if res["session"] != "new-sid" || res["fresh_context"] != true || res["reused"] != false {
		t.Fatalf("unexpected launch result: %v", res)
	}
	if !strings.Contains(launchedPrompt, "Fresh-context handoff") || !strings.Contains(launchedPrompt, "fix me") {
		t.Fatalf("expected fresh handoff in launched prompt")
	}
}

func TestFreshContextRecoveryPointer(t *testing.T) {
	dir, base := initRepo(t, t.TempDir(), map[string]string{"app.go": "package app\n"})
	seedWorkflowDocs(t, dir)
	end := commitFile(t, dir, "app.go", "package app\nfunc Y() {}\n", "feat")
	git := core.NewExecGitRunner()
	ctx := context.Background()

	featDir := filepath.Join(dir, "docs", "features", "demo")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte("# Spec\nline2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte("- Базовый SHA всей фичи — "+base+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte("REVIEW_BODY_MARKER: fix edge case\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "empty.md"), []byte(""), 0o644)
	_ = os.MkdirAll(filepath.Join(featDir, "subdir.md"), 0o755) // directory must be skipped

	gitDir, err := git.Run(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}

	// Create 12 prompt files for builder (r1..r12) to test numeric sorting (r10 > r2) and cap at 10.
	for i := 1; i <= 12; i++ {
		name := filepath.Join(gitDir, "yah-demo-builder-r"+string(rune('0'+i/10))+string(rune('0'+i%10))+"-prompt.md")
		if i < 10 {
			name = filepath.Join(gitDir, "yah-demo-builder-r"+string(rune('0'+i))+"-prompt.md")
		}
		_ = os.WriteFile(name, []byte("prompt round\n"), 0o600)
	}
	_ = os.WriteFile(filepath.Join(gitDir, "orca-demo-reviewer-prompt.md"), []byte("legacy\n"), 0o600)

	// Feature logs.
	_ = os.WriteFile(filepath.Join(gitDir, "yah-preview-demo-1.log"), []byte("preview log\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo-run.log"), []byte("run log\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo-events.jsonl"), []byte("{\"ev\":1}\n"), 0o600)

	// Excluded sensitive / internal / untrusted files & symlinks.
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo.json"), []byte(`{"token":"secret"}`), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo.run.lock"), []byte("123"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo.snapshot.index"), []byte("idx"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo-usage.jsonl"), []byte("{}"), 0o600)
	_ = os.MkdirAll(filepath.Join(gitDir, "yah-ext-out"), 0o700)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-ext-out", "out.txt"), []byte("untrusted"), 0o600)
	_ = os.Symlink(filepath.Join(gitDir, "yah-demo.json"), filepath.Join(featDir, "leak.md"))
	_ = os.Symlink(filepath.Join(gitDir, "yah-demo.json"), filepath.Join(gitDir, "yah-demo-leak.log"))

	hctx := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(nil), NewFreshContextPlugin()); err != nil {
		t.Fatal(err)
	}

	// Normal builder & reviewer runs: no recovery pointer.
	bNormS, bNormD, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "builder", Slug: "demo", Branch: "feature/demo", Root: dir, Task: "Build",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bNormD, "Context Recovery Pointer") {
		t.Fatalf("normal builder run must not include recovery pointer:\n%s", bNormD)
	}

	rNormS, rNormD, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "reviewer", Slug: "demo", Branch: "feature/demo", Root: dir, Task: "Review",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rNormD, "Context Recovery Pointer") {
		t.Fatalf("normal reviewer run must not include recovery pointer:\n%s", rNormD)
	}

	// Builder Fresh: Fresh-context handoff + Context Recovery Pointer.
	bFreshS, bFreshD, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "builder", Slug: "demo", Branch: "feature/demo", Root: dir, Fresh: true, State: &core.FlowState{End: end}, Task: "Fix",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if bFreshS != bNormS {
		t.Fatalf("builder static prefix changed on Fresh!")
	}
	for _, want := range []string{
		"Fresh-context handoff",
		"Context Recovery Pointer",
		"docs/features/demo/spec.md",
		"lines 1..2",
		"docs/features/demo/empty.md",
		"0 lines",
		"yah-demo-builder-r10-prompt.md",
		"yah-demo-builder-r12-prompt.md",
		"yah-preview-demo-1.log",
		"yah-demo-run.log",
		"yah-demo-events.jsonl",
	} {
		if !strings.Contains(bFreshD, want) {
			t.Fatalf("builder Fresh dynamic prompt missing %q:\n%s", want, bFreshD)
		}
	}
	// r1 and r2 should be truncated by the 10-file cap (r3..r12 + orca legacy? wait: 13 total prompts -> last 10).
	if strings.Contains(bFreshD, "yah-demo-builder-r1-prompt.md") {
		t.Fatalf("expected oldest r1 prompt to be omitted when >10 prompts exist:\n%s", bFreshD)
	}
	// Numeric order: r9 must appear before r10.
	if strings.Index(bFreshD, "yah-demo-builder-r9-prompt.md") > strings.Index(bFreshD, "yah-demo-builder-r10-prompt.md") {
		t.Fatalf("expected numeric sort r9 before r10:\n%s", bFreshD)
	}
	for _, forbidden := range []string{
		"yah-demo.json",
		"yah-demo.run.lock",
		"yah-demo.snapshot.index",
		"yah-demo-usage.jsonl",
		"yah-ext-out",
		"leak.md",
		"yah-demo-leak.log",
		"subdir.md",
	} {
		if strings.Contains(bFreshD, forbidden) {
			t.Fatalf("recovery pointer leaked forbidden entry %q:\n%s", forbidden, bFreshD)
		}
	}

	// Builder Fallback (Fresh == false): Fallback handoff + review.md + git diff --stat + Recovery Pointer.
	bFallS, bFallD, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "builder", Slug: "demo", Branch: "feature/demo", Root: dir, Fallback: true, State: &core.FlowState{End: end}, Task: "Build",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if bFallS != bNormS {
		t.Fatalf("builder static prefix changed on Fallback!")
	}
	if !strings.Contains(bFallD, "Fallback handoff") || !strings.Contains(bFallD, "REVIEW_BODY_MARKER") || !strings.Contains(bFallD, "Context Recovery Pointer") || !strings.Contains(bFallD, "app.go") {
		t.Fatalf("builder Fallback dynamic prompt missing expected sections:\n%s", bFallD)
	}

	// Reviewer Fallback: compact Context Recovery Pointer ONLY (no Builder instructions, no inlined review.md body).
	rFallS, rFallD, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "reviewer", Slug: "demo", Branch: "feature/demo", Root: dir, Fallback: true, State: &core.FlowState{End: end}, Task: "Review",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if rFallS != rNormS {
		t.Fatalf("reviewer static prefix changed on Fallback!")
	}
	if !strings.Contains(rFallD, "Context Recovery Pointer") || !strings.Contains(rFallD, "docs/features/demo/spec.md") {
		t.Fatalf("reviewer Fallback missing Context Recovery Pointer:\n%s", rFallD)
	}
	if strings.Contains(rFallD, "REVIEW_BODY_MARKER") || strings.Contains(rFallD, "перед правками") || strings.Contains(rFallD, "Fallback handoff") {
		t.Fatalf("reviewer Fallback must not include builder instructions or inlined review.md:\n%s", rFallD)
	}

	// Graceful degradation when hctx.Git == nil.
	hctxNoGit := core.NewContext(dir, nil, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	_ = hctxNoGit.Register(NewPromptCorePlugin(nil), NewFreshContextPlugin())
	_, noGitD, _, err := role.AssemblePrompt(ctx, hctxNoGit, &core.PromptEvent{
		Role: "reviewer", Slug: "demo", Branch: "feature/demo", Root: dir, Fallback: true, Task: "Review",
	}, false)
	if err != nil {
		t.Fatalf("expected graceful degradation without Git, got error: %v", err)
	}
	if !strings.Contains(noGitD, "docs/features/demo/spec.md") {
		t.Fatalf("expected feature artifacts even without Git:\n%s", noGitD)
	}
}

func TestWorkspaceContextDownwardDiscoveryRuleCompactAndFull(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	base := t.TempDir()
	wsDir, _ := initRepo(t, filepath.Join(base, "ws"), map[string]string{
		"README.md": "ws\n",
	})
	seedWorkflowDocs(t, wsDir)
	apiDir, _ := initRepo(t, filepath.Join(base, "api"), map[string]string{
		"AGENTS.md": "# Local API rules\n",
	})
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(`{"version":1,"repos_dir":"repos","repos":{"api":{"path":"repos/api","main_path":"`+filepath.ToSlash(apiDir)+`","default_branch":"main"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"compact", "full"} {
		cfg := `{
  "workspace": {"prompt_mode": "` + mode + `"}
}`
		if err := os.WriteFile(filepath.Join(wsDir, ".yah.json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		// Ensure prompt_mode is read from workspace.json too:
		wsJSON := `{"version":1,"repos_dir":"repos","prompt_mode":"` + mode + `","repos":{"api":{"path":"repos/api","main_path":"` + filepath.ToSlash(apiDir) + `","default_branch":"main"}}}`
		if err := os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(wsJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		hctx := core.NewContext(wsDir, git, nil, core.NewSingleRepoScope(wsDir, "main"), nil, core.DefaultGateConfig())
		if err := hctx.Register(NewPromptCorePlugin(nil), NewWorkspaceContextPlugin()); err != nil {
			t.Fatal(err)
		}
		for _, r := range []string{"planner", "researcher", "builder", "reviewer"} {
			ev := &core.PromptEvent{
				Role:   r,
				Slug:   "demo",
				Branch: "feature/demo",
				Root:   wsDir,
				State:  &core.FlowState{Repos: map[string]core.RepoState{"api": {Base: "abc", Branch: "feature/demo", DefaultBranch: "main"}}},
				Task:   "Task",
			}
			static, dyn, _, err := role.AssemblePrompt(ctx, hctx, ev, false)
			if err != nil {
				t.Fatalf("mode=%s role=%s: %v", mode, r, err)
			}
			combined := static + "\n" + dyn
			if !strings.Contains(combined, "downward-discovery") || !strings.Contains(combined, "read-only") {
				t.Fatalf("mode=%s role=%s missing downward-discovery priority rule:\n%s", mode, r, combined)
			}
		}
	}
}

func TestPromptCoreResearcherDynamicHint(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	seedWorkflowDocs(t, dir)
	hctx := core.NewContext(dir, nil, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(nil)); err != nil {
		t.Fatal(err)
	}

	ev1 := &core.PromptEvent{Role: "researcher", Slug: "alpha", Branch: "main", Root: dir, Task: "t1"}
	st1, dyn1, _, err := role.AssemblePrompt(ctx, hctx, ev1, false)
	if err != nil {
		t.Fatalf("AssemblePrompt alpha: %v", err)
	}
	ev2 := &core.PromptEvent{Role: "researcher", Slug: "beta", Branch: "main", Root: dir, Task: "t2"}
	st2, dyn2, _, err := role.AssemblePrompt(ctx, hctx, ev2, false)
	if err != nil {
		t.Fatalf("AssemblePrompt beta: %v", err)
	}
	if st1 != st2 {
		t.Fatal("expected PromptStatic to stay identical across researcher slugs")
	}
	if !strings.Contains(dyn1, ".yah/research/alpha.md") || strings.Contains(dyn1, "docs/features/alpha/") {
		t.Fatalf("unexpected dynamic hint for researcher alpha:\n%s", dyn1)
	}
	if !strings.Contains(dyn2, ".yah/research/beta.md") || strings.Contains(dyn2, "docs/features/beta/") {
		t.Fatalf("unexpected dynamic hint for researcher beta:\n%s", dyn2)
	}
}
