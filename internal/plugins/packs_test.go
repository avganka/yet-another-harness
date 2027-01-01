package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/role"
	"yah/internal/templates"
	"yah/internal/workspace"
)

func TestEmbeddedPacksNotCopiedOnInstallAndAllLoadable(t *testing.T) {
	files, err := templates.Files(true)
	if err != nil {
		t.Fatal(err)
	}
	for rel := range files {
		if strings.HasPrefix(rel, "docs/agent-workflow/packs/") {
			t.Fatalf("built-in pack %q should stay embedded and not be copied into repos on install/sync", rel)
		}
	}
	for _, pack := range core.BuiltinPacks {
		doc, ok := templates.ReadDoc("docs/agent-workflow/packs/" + pack + ".md")
		if !ok || strings.TrimSpace(doc) == "" {
			t.Fatalf("missing embedded pack %q", pack)
		}
		for _, r := range []string{"planner", "builder", "reviewer", "researcher"} {
			if sec := core.ExtractPackSection(doc, r); sec == "" {
				t.Fatalf("embedded pack %q missing ## %s section", pack, r)
			}
		}
	}
}

func TestDomainPacksPromptCacheOrderAndRoleSlicing(t *testing.T) {
	dir, _ := initRepo(t, t.TempDir(), map[string]string{
		"go.mod": "module example.com/cli\n",
	})
	seedWorkflowDocs(t, dir)

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(
		NewPromptCorePlugin(templates.ReadDoc),
		NewDomainPacksPlugin(templates.ReadDoc),
	); err != nil {
		t.Fatal(err)
	}

	// Order of packs and feature slug must not break Prefix Prompt Cache.
	for _, rName := range []string{"planner", "builder", "reviewer", "researcher"} {
		ev1 := &core.PromptEvent{Role: rName, Slug: "feat-alpha", Branch: "feature/feat-alpha", Root: dir, Packs: []string{"frontend", "backend"}, Task: "Task A"}
		ev2 := &core.PromptEvent{Role: rName, Slug: "feat-beta", Branch: "feature/feat-beta", Root: dir, Packs: []string{"backend", "frontend"}, Task: "Task B"}

		s1, _, _, err := role.AssemblePrompt(context.Background(), hctx, ev1, false)
		if err != nil {
			t.Fatalf("%s ev1: %v", rName, err)
		}
		s2, _, _, err := role.AssemblePrompt(context.Background(), hctx, ev2, false)
		if err != nil {
			t.Fatalf("%s ev2: %v", rName, err)
		}
		if s1 != s2 {
			t.Fatalf("%s static prefix must be byte-identical regardless of pack order and slug", rName)
		}
		if !strings.Contains(s1, "### Пак `backend`") || !strings.Contains(s1, "### Пак `frontend`") {
			t.Fatalf("%s missing expected pack sections:\n%s", rName, s1)
		}
		if rName == "builder" && strings.Contains(s1, "Не используй `--quick`") {
			t.Fatalf("builder prompt leaked planner-only backend bullet")
		}
		if rName == "reviewer" && strings.Contains(s1, "Не используй `--quick`") {
			t.Fatalf("reviewer prompt leaked planner-only backend bullet")
		}
		if rName != "researcher" && !strings.Contains(s1, "# UI Design Skill") {
			t.Fatalf("%s with explicit frontend pack should include ui-design/SKILL.md", rName)
		}
	}
}

func TestDomainPacksZeroPackCLIRepoAndExplicitDisable(t *testing.T) {
	// Bare CLI Go repo -> no packs injected, core prompt still intact.
	dir, _ := initRepo(t, t.TempDir(), map[string]string{
		"go.mod": "module example.com/mycli\n",
	})
	seedWorkflowDocs(t, dir)

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}
	s, d, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "add-flag", Branch: "feature/add-flag", Root: dir, Task: "Add CLI flag",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "## Доменные паки") || strings.Contains(s, "# UI Design Skill") || strings.Contains(d, "Фронтенд и UI-контекст") {
		t.Fatalf("CLI repo should not inject domain packs or frontend context:\nSTATIC:\n%s\nDYNAMIC:\n%s", s, d)
	}
	if !strings.Contains(s, "Builder rules") {
		t.Fatalf("core builder prompt missing")
	}

	// Explicit "packs": [] in .yah.json disables auto-detection even when backend markers exist.
	dir2, _ := initRepo(t, t.TempDir(), map[string]string{
		"go.mod":    "module example.com/api\nrequire github.com/gin-gonic/gin v1.10.0\n",
		".yah.json": `{"packs":[]}`,
	})
	seedWorkflowDocs(t, dir2)
	cfg2, err := core.LoadGateConfig(dir2)
	if err != nil {
		t.Fatal(err)
	}
	hctx2 := core.NewContext(dir2, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir2, "main"), nil, cfg2)
	if err := hctx2.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}
	s2, _, _, err := role.AssemblePrompt(context.Background(), hctx2, &core.PromptEvent{
		Role: "planner", Slug: "x", Branch: "feature/x", Root: dir2, Task: "Task",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s2, "## Доменные паки") {
		t.Fatalf("explicit empty packs in .yah.json should suppress auto-detected backend pack")
	}
}

func TestDomainPacksLocalOverrideCustomPackAndMissingError(t *testing.T) {
	dir, _ := initRepo(t, t.TempDir(), map[string]string{
		"go.mod": "module example.com/mycli\n",
	})
	seedWorkflowDocs(t, dir)

	packsDir := filepath.Join(dir, "docs", "agent-workflow", "packs")
	if err := os.MkdirAll(packsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Override built-in backend locally and add a custom "cli" pack.
	if err := os.WriteFile(filepath.Join(packsDir, "backend.md"), []byte("# Пак: backend\nЛокальный backend.\n\n## Builder\n- LOCAL_BACKEND_OVERRIDE_RULE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packsDir, "cli.md"), []byte("# Пак: cli\nДля CLI-утилит.\n\n## Builder\n- CUSTOM_CLI_EXIT_CODES_RULE\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}

	s, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "cmd", Branch: "feature/cmd", Root: dir, Packs: []string{"backend", "cli"}, Task: "Add command",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "LOCAL_BACKEND_OVERRIDE_RULE") {
		t.Fatalf("expected local override for backend pack:\n%s", s)
	}
	if !strings.Contains(s, "CUSTOM_CLI_EXIT_CODES_RULE") {
		t.Fatalf("expected custom cli pack content:\n%s", s)
	}

	// Nonexistent custom pack must fail fast with a helpful error.
	if _, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "cmd", Branch: "feature/cmd", Root: dir, Packs: []string{"does-not-exist"}, Task: "Test",
	}, false); err == nil {
		t.Fatal("expected error for missing custom pack")
	}
}

func TestDomainPacksMultiRepoSuppressionAndRootFallback(t *testing.T) {
	base := t.TempDir()
	wsDir, _ := initRepo(t, filepath.Join(base, "ws"), map[string]string{"README.md": "ws\n"})
	seedWorkflowDocs(t, wsDir)

	apiDir, _ := initRepo(t, filepath.Join(base, "api"), map[string]string{
		"go.mod": "module example.com/api\nrequire github.com/gin-gonic/gin v1.10.0\n",
	})
	webDir, _ := initRepo(t, filepath.Join(base, "web"), map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
		"DESIGN.md":    "# Design\n",
	})
	// Repo with frontend markers explicitly opted out via .yah.json {"packs":[]}.
	suppressedWebDir, _ := initRepo(t, filepath.Join(base, "web-opted-out"), map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
		".yah.json":    `{"packs":[]}`,
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.EnsureGitignore(wsDir)
	if _, err := workspace.AddReposBulk(ctx, git, wsDir, []string{apiDir, webDir, suppressedWebDir}, workspace.AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := workspace.BuildIndex(ctx, git, wsDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Repos["web-opted-out"].IsFrontend || len(idx.Repos["web-opted-out"].Packs) != 0 {
		t.Fatalf("per-repo .yah.json packs:[] must clear IsFrontend and Packs, got %+v", idx.Repos["web-opted-out"])
	}

	hctx := core.NewContext(wsDir, git, nil, workspace.NewWorkspaceRepoScope(wsDir, cfg), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}

	// Explicit --pack backend in non-compact workspace must NOT leak frontend UI dynamic context.
	s, d, _, err := role.AssemblePrompt(ctx, hctx, &core.PromptEvent{
		Role: "planner", Slug: "be-task", Branch: "feature/be-task", Root: wsDir, Packs: []string{"backend"}, Task: "API only",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "### Пак `backend`") {
		t.Fatalf("expected backend pack in static prefix")
	}
	if strings.Contains(s, "### Пак `frontend`") || strings.Contains(d, "Фронтенд и UI-контекст") {
		t.Fatalf("explicit --pack backend must not leak frontend pack or dynamic UI context:\nSTATIC:\n%s\nDYNAMIC:\n%s", s, d)
	}

	// Root .yah.json custom pack applies to multi-repo builder when affected repo has no packs.
	packsDir := filepath.Join(wsDir, "docs", "agent-workflow", "packs")
	_ = os.MkdirAll(packsDir, 0o755)
	_ = os.WriteFile(filepath.Join(packsDir, "custom.md"), []byte("# Пак: custom\nWS custom.\n\n## Builder\n- WS_ROOT_CUSTOM_RULE\n"), 0o644)
	wsCfgWithCustom := core.DefaultGateConfig()
	wsCfgWithCustom.HasPacks = true
	wsCfgWithCustom.Packs = []string{"custom"}

	hctx2 := core.NewContext(wsDir, git, nil, workspace.NewWorkspaceRepoScope(wsDir, cfg), nil, wsCfgWithCustom)
	if err := hctx2.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}
	st := &core.FlowState{
		Repos: map[string]core.RepoState{
			"web-opted-out": {Base: "HEAD", Branch: "feature/x", DefaultBranch: "main", MainPath: suppressedWebDir},
		},
	}
	sB, _, _, err := role.AssemblePrompt(ctx, hctx2, &core.PromptEvent{
		Role: "builder", Slug: "x", Branch: "feature/x", Root: wsDir, State: st, Task: "Build",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sB, "WS_ROOT_CUSTOM_RULE") {
		t.Fatalf("expected root .yah.json custom pack fallback for multi-repo builder:\n%s", sB)
	}
}

func TestDomainPackSkillsSymmetryNoReferencesInlineAndCompactBackendHint(t *testing.T) {
	dir, _ := initRepo(t, t.TempDir(), map[string]string{
		"go.mod": "module example.com/app\n",
	})
	seedWorkflowDocs(t, dir)

	// Seed local backend-safety SKILL.md + references/db-migration.md and ui-design/references/signs.md.
	for rel, body := range map[string]string{
		".agents/skills/backend-safety/SKILL.md":                    "# Backend Safety Skill\nLOCAL_BACKEND_SKILL\n",
		".agents/skills/backend-safety/references/db-migration.md":  "# DB Migration Ref\nNEVER_INLINE_BACKEND_REF\n",
		".agents/skills/ui-design/SKILL.md":                         "# UI Design Skill\nLOCAL_UI_SKILL\n",
		".agents/skills/ui-design/references/signs.md":              "# UI Signs Ref\nNEVER_INLINE_UI_REF\n",
	} {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}

	// 1. Backend-only builder gets backend-safety/SKILL.md, not ui-design, and never references/*.md.
	sBE, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "be", Branch: "feature/be", Root: dir, Packs: []string{"backend"}, Task: "API",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sBE, "--- backend-safety/SKILL.md ---\n# Backend Safety Skill") {
		t.Fatalf("expected backend-safety/SKILL.md in backend builder prompt:\n%s", sBE)
	}
	if strings.Contains(sBE, "ui-design/SKILL.md") || strings.Contains(sBE, "NEVER_INLINE_BACKEND_REF") {
		t.Fatalf("unexpected ui-design or reference inline in backend builder prompt")
	}

	// 2. Fullstack builder gets both in deterministic sorted order (backend-safety before ui-design), regardless of pack order.
	sBoth1, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "a", Branch: "feature/a", Root: dir, Packs: []string{"frontend", "backend"}, Task: "A",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	sBoth2, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "builder", Slug: "b", Branch: "feature/b", Root: dir, Packs: []string{"backend", "frontend"}, Task: "B",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if sBoth1 != sBoth2 {
		t.Fatalf("static prefix must be byte-identical regardless of pack order")
	}
	idxBE := strings.Index(sBoth1, "--- backend-safety/SKILL.md ---")
	idxFE := strings.Index(sBoth1, "--- ui-design/SKILL.md ---")
	if idxBE < 0 || idxFE < 0 || idxBE >= idxFE {
		t.Fatalf("expected sorted domain skills (backend-safety before ui-design), idxBE=%d idxFE=%d", idxBE, idxFE)
	}
	if strings.Contains(sBoth1, "NEVER_INLINE_BACKEND_REF") || strings.Contains(sBoth1, "NEVER_INLINE_UI_REF") {
		t.Fatalf("references/*.md must never be inlined in PromptStatic")
	}

	// 3. Researcher never gets domain skill SKILL.md.
	sRes, _, _, err := role.AssemblePrompt(context.Background(), hctx, &core.PromptEvent{
		Role: "researcher", Slug: "r", Branch: "research/r", Root: dir, Packs: []string{"backend", "frontend"}, Task: "R",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sRes, "backend-safety/SKILL.md") || strings.Contains(sRes, "ui-design/SKILL.md") {
		t.Fatalf("researcher must not inline domain skill SKILL.md")
	}

	// 4. Compact multi-repo workspace: Planner without explicit pack gets backend-safety-compact (not full SKILL.md),
	//    while backend-only Builder and Reviewer get only backend-safety/SKILL.md.
	wsBase := t.TempDir()
	wsDir, _ := initRepo(t, filepath.Join(wsBase, "ws"), map[string]string{
		"README.md": "compact ws\n",
	})
	seedWorkflowDocs(t, wsDir)
	beRepo, _ := initRepo(t, filepath.Join(wsBase, "api"), map[string]string{
		"go.mod": "module example.com/api\nrequire github.com/gin-gonic/gin v1.10.0\n",
	})
	feRepo, _ := initRepo(t, filepath.Join(wsBase, "web"), map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
	})
	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.EnsureGitignore(wsDir)
	if _, err := workspace.AddReposBulk(ctx, git, wsDir, []string{beRepo, feRepo}, workspace.AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workspace.ConfigPath(wsDir), func() []byte {
		b, _ := os.ReadFile(workspace.ConfigPath(wsDir))
		return []byte(strings.Replace(string(b), `"repos_dir"`, `"prompt_mode": "compact",`+"\n  "+`"repos_dir"`, 1))
	}(), 0o644); err != nil {
		t.Fatal(err)
	}
	wsCfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	hctxWS := core.NewContext(wsDir, git, nil, workspace.NewWorkspaceRepoScope(wsDir, wsCfg), nil, core.DefaultGateConfig())
	if err := hctxWS.Register(NewPromptCorePlugin(templates.ReadDoc), NewDomainPacksPlugin(templates.ReadDoc)); err != nil {
		t.Fatal(err)
	}

	sPlanner, _, _, err := role.AssemblePrompt(ctx, hctxWS, &core.PromptEvent{
		Role: "planner", Slug: "p", Branch: "feature/p", Root: wsDir, Task: "Plan",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sPlanner, "yah doc backend-safety") || !strings.Contains(sPlanner, "yah doc ui-design") {
		t.Fatalf("compact multi-repo planner should include backend-safety and ui-design hints:\n%s", sPlanner)
	}
	if strings.Contains(sPlanner, "--- backend-safety/SKILL.md ---") || strings.Contains(sPlanner, "--- ui-design/SKILL.md ---") {
		t.Fatalf("compact multi-repo planner without explicit pack must not inline full SKILL.md")
	}

	beHead, _ := git.Run(ctx, beRepo, "rev-parse", "HEAD")
	stBEOnly := &core.FlowState{
		Repos: map[string]core.RepoState{
			"api": {Base: beHead, Branch: "feature/be", DefaultBranch: "main", MainPath: beRepo},
		},
	}
	for _, rName := range []string{"builder", "reviewer"} {
		sRole, _, _, err := role.AssemblePrompt(ctx, hctxWS, &core.PromptEvent{
			Role: rName, Slug: "be", Branch: "feature/be", Root: wsDir, State: stBEOnly, Task: "Backend task",
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sRole, "--- backend-safety/SKILL.md ---") {
			t.Fatalf("%s on backend-only multi-repo should include backend-safety/SKILL.md", rName)
		}
		if strings.Contains(sRole, "ui-design/SKILL.md") {
			t.Fatalf("%s on backend-only multi-repo must not include ui-design/SKILL.md", rName)
		}
	}
}
