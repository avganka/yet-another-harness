package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

func TestLargeWorkspaceCompactPromptCacheAndFSObservation(t *testing.T) {
	base := t.TempDir()
	wsDir, wsBase := initRepo(t, filepath.Join(base, "ws"), map[string]string{
		"README.md": "large ws\n",
	})
	seedWorkflowDocs(t, wsDir)

	reposDir := filepath.Join(base, "services")
	_ = os.MkdirAll(reposDir, 0o755)
	const totalRepos = 20
	const feCount = 4

	paths := make([]string, 0, totalRepos)
	for i := 0; i < totalRepos; i++ {
		if i < feCount {
			name := fmt.Sprintf("fe-%02d", i+1)
			d, _ := initRepo(t, filepath.Join(reposDir, name), map[string]string{
				"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
				"DESIGN.md":    "# Design\n",
				"App.tsx":      "export const App = () => null\n",
			})
			paths = append(paths, d)
		} else {
			name := fmt.Sprintf("be-%02d", i-feCount+1)
			d, _ := initRepo(t, filepath.Join(reposDir, name), map[string]string{
				"go.mod":  fmt.Sprintf("module example.com/%s\n", name),
				"main.go": "package main\n",
				"api.go":  "package main\n// contract\n",
			})
			paths = append(paths, d)
		}
	}

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.EnsureGitignore(wsDir)
	if _, err := workspace.AddReposBulk(ctx, git, wsDir, paths, workspace.AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}

	// Set domains so compact overview includes domain summary.
	var raw map[string]any
	b, _ := os.ReadFile(workspace.ConfigPath(wsDir))
	_ = json.Unmarshal(b, &raw)
	rmap := raw["repos"].(map[string]any)
	rmap["be-01"].(map[string]any)["domain"] = "checkout"
	rmap["fe-01"].(map[string]any)["domain"] = "checkout"
	outBytes, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(workspace.ConfigPath(wsDir), append(outBytes, '\n'), 0o644)
	if _, err := workspace.SyncWorkspace(ctx, git, wsDir); err != nil {
		t.Fatal(err)
	}

	cfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	scope := workspace.NewWorkspaceRepoScope(wsDir, cfg)
	hctx := core.NewContext(wsDir, git, nil, scope, nil, core.DefaultGateConfig())
	if err := hctx.Register(
		NewPromptCorePlugin(nil),
		NewWorkspaceContextPlugin(),
		NewFrontendUIPlugin(nil),
		NewFreshContextPlugin(),
		NewFSObservationPlugin(),
	); err != nil {
		t.Fatal(err)
	}

	// 1. Planner & Researcher compact prompts must cache workspace overview in PromptStatic
	//    and avoid enumerating all 20 repos in PromptDynamic.
	for _, rName := range []string{"planner", "researcher"} {
		ev1 := &core.PromptEvent{Role: rName, Slug: "csv-export", Branch: "feature/csv-export", Root: wsDir, Task: "Export orders"}
		ev2 := &core.PromptEvent{Role: rName, Slug: "dark-mode", Branch: "feature/dark-mode", Root: wsDir, Task: "Add dark mode"}

		s1, d1, full1, err := role.AssemblePrompt(ctx, hctx, ev1, false)
		if err != nil {
			t.Fatalf("%s ev1: %v", rName, err)
		}
		s2, _, full2, err := role.AssemblePrompt(ctx, hctx, ev2, false)
		if err != nil {
			t.Fatalf("%s ev2: %v", rName, err)
		}
		if s1 != s2 {
			t.Fatalf("%s compact static prefix must be identical across features!", rName)
		}
		if !strings.Contains(s1, "agent-flow workspace find") || !strings.Contains(s1, "agent-flow workspace grep") {
			t.Fatalf("%s compact static prefix missing discovery commands:\n%s", rName, s1)
		}
		if strings.Contains(d1, "be-16") || strings.Contains(d1, "fe-04") {
			t.Fatalf("%s compact dynamic prompt must NOT enumerate all repos:\n%s", rName, d1)
		}
		if !strings.HasPrefix(full1, s1) || !strings.HasPrefix(full2, s2) {
			t.Fatalf("%s full prompt must start with static prefix", rName)
		}
	}

	// 2. Builder with 2 affected repos (be-01 + fe-01) must NOT list 18 read-only repos,
	//    and MUST include ui-design/SKILL.md ONLY because fe-01 is affected.
	be01Base, _ := git.Run(ctx, cfg.Repos["be-01"].MainPath, "rev-parse", "HEAD")
	fe01Base, _ := git.Run(ctx, cfg.Repos["fe-01"].MainPath, "rev-parse", "HEAD")
	stFE := &core.FlowState{
		Repos: map[string]core.RepoState{
			"be-01": {Base: be01Base, Branch: "feature/demo", DefaultBranch: "main", MainPath: cfg.Repos["be-01"].MainPath},
			"fe-01": {Base: fe01Base, Branch: "feature/demo", DefaultBranch: "main", MainPath: cfg.Repos["fe-01"].MainPath},
		},
	}
	sB1, dB1, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "builder", Slug: "demo", Branch: "feature/demo", Root: wsDir, State: stFE, Task: "Implement feature",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sB1, "# UI Design Skill") {
		t.Fatalf("expected ui-design skill when frontend fe-01 is affected")
	}
	if strings.Contains(dB1, "be-16") || strings.Contains(dB1, "fe-04") {
		t.Fatalf("builder compact prompt must not list read-only repos:\n%s", dB1)
	}
	if !strings.Contains(dB1, "Остальные 18 сервисов") {
		t.Fatalf("expected compact readonly count in builder dynamic tail:\n%s", dB1)
	}

	// Backend-only Builder (only be-01 affected) must NOT load ui-design/SKILL.md.
	stBE := &core.FlowState{
		Repos: map[string]core.RepoState{
			"be-01": {Base: be01Base, Branch: "feature/be-only", DefaultBranch: "main", MainPath: cfg.Repos["be-01"].MainPath},
		},
	}
	sBE, _, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "builder", Slug: "be-only", Branch: "feature/be-only", Root: wsDir, State: stBE, Task: "Backend fix",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sBE, "# UI Design Skill") {
		t.Fatalf("backend-only builder must not include ui-design/SKILL.md")
	}

	// 3. FSObservationPlugin in lazy mode must validate read-only contracts against clean ref
	//    even when MainPath is switched to a dirty WIP branch where api.go was deleted and
	//    an untracked dirty-only.go exists!
	be10Dir := cfg.Repos["be-10"].MainPath
	_, _ = git.Run(ctx, be10Dir, "checkout", "-b", "wip/local-mess")
	_ = os.Remove(filepath.Join(be10Dir, "api.go"))
	_ = os.WriteFile(filepath.Join(be10Dir, "dirty-only.go"), []byte("package main\n"), 0o644)

	reposState, _, err := workspace.EnsureFeatureWorktrees(ctx, git, wsDir, "obs-demo", []string{"be-01"}, "feature/obs-demo", nil)
	if err != nil {
		t.Fatal(err)
	}
	featDir := filepath.Join(wsDir, "docs/features/obs-demo")
	_ = os.MkdirAll(featDir, 0o755)
	// Reference both affected be-01:main.go AND unmounted read-only be-10:api.go (exists on clean main)!
	implBody := "# Impl\n\n## Проверенные файлы и контракты\n- `be-01:main.go` — affected repo\n- `be-10:api.go` — unmounted read-only contract on clean main\n"
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(implBody), 0o644)

	evDone := &core.TransitionEvent{
		Slug:      "obs-demo",
		FromStage: "building",
		BaseSHA:   wsBase,
		EndSHA:    "be-01:" + be01Base,
		EndMap:    map[string]string{"be-01": be01Base},
		State:     &core.FlowState{Repos: reposState},
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, evDone); err != nil {
		t.Fatalf("fs-observation should accept clean-ref read-only contract despite dirty MainPath, got: %v", err)
	}

	// Dirty untracked file in MainPath (absent from clean main) must be rejected by fs-observation!
	dirtyImpl := "# Impl\n\n## Проверенные файлы и контракты\n- `be-01:main.go` — ok\n- `be-10:dirty-only.go` — dirty local only\n"
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(dirtyImpl), 0o644)
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, evDone); err == nil {
		t.Fatalf("fs-observation must reject dirty untracked file absent from clean ref")
	}

	// Missing file in read-only repo must still fail fs-observation!
	badImpl := "# Impl\n\n## Проверенные файлы и контракты\n- `be-01:main.go` — ok\n- `be-10:does-not-exist.go` — hallucinated\n"
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(badImpl), 0o644)
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, evDone); err == nil {
		t.Fatalf("fs-observation must reject nonexistent file in read-only repo")
	}

	_, _ = workspace.RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
}
