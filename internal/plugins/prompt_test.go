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
