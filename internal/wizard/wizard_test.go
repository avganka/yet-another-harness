package wizard

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/agentrt"
	"yah/internal/core"
	"yah/internal/installer"
)

func initRepo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	_ = os.MkdirAll(dir, 0o755)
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
	for rel, body := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(body), 0o644)
	}
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	return core.ResolveClean(dir)
}

func TestWizardQuickOneEnterInstallAndCoreHooksPath(t *testing.T) {
	dir := initRepo(t, filepath.Join(t.TempDir(), "app"), map[string]string{
		"go.mod": "module demo\ngo 1.24\n",
		// Existing custom hook and unknown field must survive ApplySyncUpgrade.
		".yah.json": `{"custom_keep":123,"hooks":{"validate_done":[{"command":"echo keep-me"}]}}`,
	})

	var out, errOut bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target:   dir,
		In:       strings.NewReader("\n"), // 1 Enter!
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatalf("wizard.Run failed: %v\nerr:\n%s", err, errOut.String())
	}
	if plan.Cancelled || !plan.WithHooks || !plan.AutoCommit {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	outStr := out.String()
	// Card must be human-readable without raw JSON or Go map dumps.
	if strings.Contains(outStr, "map[") {
		t.Fatalf("summary card must not contain Go map dumps, got:\n%s", outStr)
	}
	for _, want := range []string{"Сводка настройки YAH", "Single-repo", "включены (pre-commit, pre-push)", "go test", "Обновить с текущими настройками"} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("expected %q in output, got:\n%s", want, outStr)
		}
	}
	commitIdx := strings.Index(outStr, "Автокоммит —")
	doneIdx := strings.Index(outStr, "Готово! Харнесс настроен")
	if commitIdx < 0 || doneIdx < 0 || commitIdx >= doneIdx {
		t.Fatalf("expected single autocommit before final summary, got:\n%s", outStr)
	}

	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("ConfigVersion = %d, want %d", cfg.ConfigVersion, core.CurrentConfigVersion)
	}
	if len(cfg.RoutineChecks) == 0 {
		t.Fatalf("expected autodetected routine_checks to be saved")
	}
	if len(cfg.Hooks["validate_done"]) != 1 || cfg.Hooks["validate_done"][0].Command != "echo keep-me" {
		t.Fatalf("existing hooks were lost: %+v", cfg.Hooks)
	}
	rawData, _ := os.ReadFile(filepath.Join(dir, ".yah.json"))
	if !strings.Contains(string(rawData), `"custom_keep": 123`) {
		t.Fatalf("unknown field custom_keep was lost:\n%s", string(rawData))
	}

	// Verify core.hooksPath is detected and shown as skipped on the card.
	git := core.NewExecGitRunner()
	if _, err := git.Run(context.Background(), dir, "config", "core.hooksPath", ".husky"); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	plan2, err := Run(context.Background(), Options{
		Target:   dir,
		In:       strings.NewReader("3\n"), // Cancel
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan2.Cancelled || plan2.WithHooks || plan2.CoreHooksPath != ".husky" {
		t.Fatalf("expected cancelled plan with core.hooksPath=.husky, got: %+v", plan2)
	}
	if !strings.Contains(out.String(), "пропущены (настроен core.hooksPath=.husky)") || !strings.Contains(out.String(), "Обновить с текущими настройками") {
		t.Fatalf("expected core.hooksPath status and update label, got:\n%s", out.String())
	}
}

func TestWizardOrcaRequiresRoleModelsBeforeApply(t *testing.T) {
	dir := initRepo(t, filepath.Join(t.TempDir(), "orca-app"), map[string]string{
		"README.md": "hello\n",
	})
	fakeModels := []agentrt.DiscoveredModel{
		{Agent: "codex", ID: "gpt-6.3-astra", Label: "GPT-6.3-Astra", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "orca"},
		{Agent: "antigravity", ID: "gemini-4-neon", Label: "Gemini Neon", Efforts: []string{"low", "medium"}, DefaultEffort: "medium", Source: "orca"},
	}

	// 1 (apply) -> triggers mandatory role_models for orca:
	// planner: /gemini -> 1 (gemini-4-neon) -> 2 (medium) -> n (no fallback)
	// builder: 1 (gpt-6.3-astra) -> 3 (high) -> n
	// reviewer: 1 -> 2 -> n
	// researcher: Enter (skip)
	input := strings.NewReader("1\n/gemini\n1\n2\nn\n1\n3\nn\n1\n2\nn\n\n")
	var out, errOut bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target:   dir,
		In:       input,
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "orca", Available: true}}, "orca", nil
		},
		DiscoverModels: func(context.Context, string) ([]agentrt.DiscoveredModel, string) {
			return fakeModels, "fake-orca"
		},
	})
	if err != nil {
		t.Fatalf("orca wizard failed: %v\nerr:\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "Установить с этими настройками") {
		t.Fatalf("expected clean repo to show 'Установить с этими настройками', got:\n%s", out.String())
	}
	if len(plan.RoleModels["planner"]) != 1 || plan.RoleModels["planner"][0].Agent != "antigravity" {
		t.Fatalf("unexpected planner role_models: %+v", plan.RoleModels["planner"])
	}
	if len(plan.RoleModels["builder"]) != 1 || plan.RoleModels["builder"][0].Effort != "high" {
		t.Fatalf("unexpected builder role_models: %+v", plan.RoleModels["builder"])
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.RoleModels["planner"]) != 1 {
		t.Fatalf("role_models not persisted in .yah.json: %+v", cfg.RoleModels)
	}
}

func TestWizardSelectiveOptionsEmbeddedMultiRepoGitFlowCouncilHooks(t *testing.T) {
	// 1. Clean project with embedded_docs: true via option 2 -> must NOT copy docs/agent-workflow/ or .agents/skills/!
	cleanDir := initRepo(t, filepath.Join(t.TempDir(), "emb-clean"), map[string]string{
		"go.mod": "module emb\ngo 1.24\n",
	})
	// Action 2 (options) -> select 3 (embedded_docs), 4 (gitflow), 5 (checks), 6 (council), 7 (hooks): "3,4,5,6,7"
	// embedded_docs: 2 (true)
	// gitflow: 2 (release), ticket: y, wantPolicies: y, sync: 1 (merge), finish: 1 (local-merge), push: 2 (feature-only)
	// checks: make check
	// council: 1 (yes)
	// hooks: n (disable)
	// Then back on card: 1 (apply)
	input := strings.NewReader("2\n3,4,5,6,7\n2\n2\ny\ny\n1\n1\n2\nmake check\n1\nn\n1\n")
	var out, errOut bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target:   cleanDir,
		NoCommit: true, // --no-commit pre-configures interactive wizard
		In:       input,
		Out:      &out,
		Err:      &errOut,
		LookPath: func(name string) (string, error) {
			if name == "claude" || name == "codex" {
				return "/usr/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatalf("selective options wizard failed: %v\nerr:\n%s", err, errOut.String())
	}
	if plan.AutoCommit || plan.WithHooks {
		t.Fatalf("expected AutoCommit=false and WithHooks=false, got %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(cleanDir, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md to be created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cleanDir, "docs", "agent-workflow", "role-orchestrator.md")); !os.IsNotExist(err) {
		t.Fatalf("embedded_docs=true on clean project must not copy docs/agent-workflow templates")
	}
	if _, err := os.Stat(filepath.Join(cleanDir, ".agents", "skills", "planner", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("embedded_docs=true on clean project must not copy .agents/skills templates")
	}
	if _, err := os.Stat(filepath.Join(cleanDir, ".git", "hooks", "pre-commit")); !os.IsNotExist(err) {
		t.Fatalf("disabled hooks must not be installed")
	}

	cfg, err := core.LoadGateConfig(cleanDir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.EmbeddedDocs {
		t.Fatalf("expected embedded_docs=true in .yah.json")
	}
	if cfg.EffectiveGit().PushPolicy != "feature-only" || !cfg.EffectiveGit().RequireTicketInBranch {
		t.Fatalf("unexpected git config: %+v", cfg.Git)
	}
	if len(cfg.RoutineChecks) != 1 || cfg.RoutineChecks[0] != "make check" {
		t.Fatalf("unexpected routine_checks: %+v", cfg.RoutineChecks)
	}
	if cfg.Council == nil || len(cfg.Council.Members) != 2 {
		t.Fatalf("expected 2 council members, got: %+v", cfg.Council)
	}

	// 2. Multi-repo workspace pre-configured via Options.WorkspaceMode + service registration.
	wsRoot := initRepo(t, filepath.Join(t.TempDir(), "ws"), map[string]string{"README.md": "ws\n"})
	svcAPI := initRepo(t, filepath.Join(wsRoot, "repos", "api"), map[string]string{"README.md": "api\n"})
	// Action 2 -> 1 (mode) -> 2 (multi) -> y (register) -> svcAPI -> Enter (done) -> 1 (apply)
	wsIn := strings.NewReader("2\n1\n2\ny\n" + svcAPI + "\n\n1\n")
	out.Reset()
	wsPlan, err := Run(context.Background(), Options{
		Target:        wsRoot,
		WorkspaceMode: true,
		In:            wsIn,
		Out:           &out,
		Err:           &errOut,
		LookPath:      func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "manual", Available: true}}, "manual", nil
		},
	})
	if err != nil {
		t.Fatalf("workspace wizard failed: %v", err)
	}
	if !wsPlan.WorkspaceMode || len(wsPlan.RegisterServices) != 1 {
		t.Fatalf("unexpected wsPlan: %+v", wsPlan)
	}
	rawWS, err := os.ReadFile(filepath.Join(wsRoot, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawWS, &parsed); err != nil {
		t.Fatal(err)
	}
	if repos, ok := parsed["repos"].(map[string]any); !ok || len(repos) != 1 {
		t.Fatalf("expected 1 registered repo in workspace.json, got %s", string(rawWS))
	}
}

func TestWizardRerunUpdateAndSwitchToEmbeddedCleanup(t *testing.T) {
	dir := initRepo(t, filepath.Join(t.TempDir(), "existing"), map[string]string{
		"README.md": "hello\n",
	})
	ctx := context.Background()

	// Initial install with templates on disk.
	var out, errOut bytes.Buffer
	_, err := Run(ctx, Options{
		Target:   dir,
		In:       strings.NewReader("1\n"),
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "manual", Available: true}}, "manual", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Re-run and switch to embedded_docs: true via option 2 -> 3 (embedded_docs) -> 2 (true) -> 1 (apply).
	out.Reset()
	_, err = Run(ctx, Options{
		Target:   dir,
		In:       strings.NewReader("2\n3\n2\n1\n"),
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "manual", Available: true}}, "manual", nil
		},
	})
	if err != nil {
		t.Fatalf("re-run switch to embedded failed: %v", err)
	}
	outStr := out.String()
	commitIdx := strings.Index(outStr, "Автокоммит —")
	cleanupIdx := strings.Index(outStr, "git rm --")
	if commitIdx < 0 || cleanupIdx < 0 || commitIdx >= cleanupIdx {
		t.Fatalf("expected EmbeddedCleanupCommand strictly after commit, got:\n%s", outStr)
	}
	agentsData, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if !strings.Contains(string(agentsData), "yah doc orchestrator") {
		t.Fatalf("expected AGENTS.md managed block updated to embedded entry, got:\n%s", string(agentsData))
	}
}

func TestWizardReviewEdgeCases(t *testing.T) {
	ctx := context.Background()

	// 1. Explicit "routine_checks": [] must not be overwritten on 1-Enter re-run,
	//    and explicit runtime "claude" can be switched back to "auto".
	dir := initRepo(t, filepath.Join(t.TempDir(), "edge1"), map[string]string{
		"go.mod":    "module edge1\ngo 1.24\n",
		".yah.json": `{"runtime":"claude","routine_checks":[]}`,
	})
	// Option 2 -> 2 (runtime) -> 1 (auto) -> n (no models) -> 1 (apply)
	var out, errOut bytes.Buffer
	_, err := Run(ctx, Options{
		Target:   dir,
		In:       strings.NewReader("2\n2\n1\nn\n1\n"),
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatalf("edge1 failed: %v", err)
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime != "auto" {
		t.Fatalf("expected runtime switched back to auto, got %q", cfg.Runtime)
	}
	if len(cfg.RoutineChecks) != 0 {
		t.Fatalf("expected explicit empty routine_checks to be preserved, got %+v", cfg.RoutineChecks)
	}

	// 2. Skip in GitFlow step must NOT set config_version: 1,
	//    and switching single -> multi must clear autodetected routine_checks.
	dir2 := initRepo(t, filepath.Join(t.TempDir(), "edge2"), map[string]string{
		"go.mod": "module edge2\ngo 1.24\n",
	})
	// Option 2 -> 1,4 (mode + gitflow) -> 2 (multi) -> n (no services) -> 5 (skip gitflow) -> 1 (apply)
	out.Reset()
	_, err = Run(ctx, Options{
		Target:   dir2,
		In:       strings.NewReader("2\n1,4\n2\nn\n5\n1\n"),
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "manual", Available: true}}, "manual", nil
		},
	})
	if err != nil {
		t.Fatalf("edge2 failed: %v", err)
	}
	cfg2, err := core.LoadGateConfig(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.ConfigVersion != 0 {
		t.Fatalf("expected ConfigVersion=0 when gitflow step was skipped, got %d", cfg2.ConfigVersion)
	}
	if len(cfg2.RoutineChecks) != 0 {
		t.Fatalf("expected routine_checks cleared on single->multi switch, got %+v", cfg2.RoutineChecks)
	}

	// 3. Non-git directory declining git init shows hooks and autocommit unavailable on card.
	nonGit := t.TempDir()
	out.Reset()
	plan3, err := Run(ctx, Options{
		Target:   nonGit,
		In:       strings.NewReader("n\n3\n"), // decline git init -> cancel on card
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "manual", Available: true}}, "manual", nil
		},
	})
	if err != nil {
		t.Fatalf("edge3 failed: %v", err)
	}
	if plan3.IsGitRepo || plan3.WithHooks || plan3.AutoCommit {
		t.Fatalf("expected IsGitRepo=false, WithHooks=false, AutoCommit=false, got %+v", plan3)
	}
	if !strings.Contains(out.String(), "недоступны (нет Git-репозитория)") || !strings.Contains(out.String(), "недоступен (нет Git-репозитория)") {
		t.Fatalf("expected non-git unavailable labels in card, got:\n%s", out.String())
	}
}

func TestWizardOptInWorktreeIncludeAndClaudeBridge(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// 1. Quick 1-Enter install must NOT create .worktreeinclude or modify CLAUDE.md.
	dir1 := initRepo(t, filepath.Join(t.TempDir(), "quick"), map[string]string{
		"go.mod":    "module quick\ngo 1.24\n",
		"CLAUDE.md": "# Existing Claude Rules\n",
	})
	if err := os.WriteFile(filepath.Join(dir1, ".env"), []byte("KEY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out1, err1 bytes.Buffer
	if _, err := Run(ctx, Options{
		Target:   dir1,
		In:       strings.NewReader("\n"),
		Out:      &out1,
		Err:      &err1,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	}); err != nil {
		t.Fatalf("quick wizard failed: %v\n%s", err, err1.String())
	}
	if _, err := os.Lstat(filepath.Join(dir1, ".worktreeinclude")); !os.IsNotExist(err) {
		t.Fatalf("1-Enter install must not create .worktreeinclude")
	}
	claude1, _ := os.ReadFile(filepath.Join(dir1, "CLAUDE.md"))
	if string(claude1) != "# Existing Claude Rules\n" {
		t.Fatalf("1-Enter install must not modify CLAUDE.md, got %q", string(claude1))
	}
	if _, err := os.Lstat(filepath.Join(dir1, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("1-Enter install must not create .claude/settings.json")
	}

	// 2. Selective options (items 7 and 8 when council is hidden) create .worktreeinclude,
	// prepend @AGENTS.md to shadowing CLAUDE.md, and include both in the single autocommit.
	dir2 := initRepo(t, filepath.Join(t.TempDir(), "optin"), map[string]string{
		"go.mod":    "module optin\ngo 1.24\n",
		"CLAUDE.md": "# Custom User Rules\nKeep me.\n",
	})
	if err := os.WriteFile(filepath.Join(dir2, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, ".npmrc"), []byte("registry=https://example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Action 2 (options) -> 7,8 -> worktreeinclude: y, Enter (accept autodetect) -> claudebridge: y -> Action 1 (apply)
	in2 := strings.NewReader("2\n7,8\ny\n\ny\n1\n")
	var out2, err2 bytes.Buffer
	plan2, err := Run(ctx, Options{
		Target:   dir2,
		In:       in2,
		Out:      &out2,
		Err:      &err2,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatalf("opt-in wizard failed: %v\n%s", err, err2.String())
	}
	if !plan2.EnableClaudeBridge || len(plan2.CreateWorktreeInclude) != 2 {
		t.Fatalf("unexpected plan2: %+v", plan2)
	}
	wtData, err := os.ReadFile(filepath.Join(dir2, ".worktreeinclude"))
	if err != nil || string(wtData) != ".env\n.npmrc\n" {
		t.Fatalf("unexpected .worktreeinclude: %q err=%v", string(wtData), err)
	}
	claude2, err := os.ReadFile(filepath.Join(dir2, "CLAUDE.md"))
	if err != nil || string(claude2) != "@AGENTS.md\n\n# Custom User Rules\nKeep me.\n" {
		t.Fatalf("unexpected CLAUDE.md: %q err=%v", string(claude2), err)
	}
	statusOut, err := git.Run(ctx, dir2, "status", "--porcelain", ".worktreeinclude", "CLAUDE.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(statusOut) != "" {
		t.Fatalf("expected .worktreeinclude and CLAUDE.md to be committed, got git status:\n%s", statusOut)
	}

	// 3. Existing .worktreeinclude is never overwritten, and absent CLAUDE.md can be created via opt-in.
	dir3 := initRepo(t, filepath.Join(t.TempDir(), "preserve"), map[string]string{
		"go.mod":          "module preserve\ngo 1.24\n",
		".worktreeinclude": "# keep existing\n.env\n",
	})
	// Action 2 -> 7,8 -> worktreeinclude (already exists, no prompt) -> claudebridge (absent -> y) -> Action 1 (apply)
	in3 := strings.NewReader("2\n7,8\ny\n1\n")
	var out3, err3 bytes.Buffer
	if _, err := Run(ctx, Options{
		Target:   dir3,
		In:       in3,
		Out:      &out3,
		Err:      &err3,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	}); err != nil {
		t.Fatalf("preserve wizard failed: %v\n%s", err, err3.String())
	}
	wt3, _ := os.ReadFile(filepath.Join(dir3, ".worktreeinclude"))
	if string(wt3) != "# keep existing\n.env\n" {
		t.Fatalf("existing .worktreeinclude was overwritten: %q", string(wt3))
	}
	claude3, err := os.ReadFile(filepath.Join(dir3, "CLAUDE.md"))
	if err != nil || string(claude3) != "@AGENTS.md\n" {
		t.Fatalf("expected minimal CLAUDE.md, got %q err=%v", string(claude3), err)
	}

	// 4. Opt-in item 9 (claudehook) creates .claude/settings.json with SessionStart compact hook.
	dir4 := initRepo(t, filepath.Join(t.TempDir(), "claudehook"), map[string]string{
		"go.mod": "module claudehook\ngo 1.24\n",
	})
	in4 := strings.NewReader("2\n9\ny\n1\n")
	var out4, err4 bytes.Buffer
	plan4, err := Run(ctx, Options{
		Target:   dir4,
		In:       in4,
		Out:      &out4,
		Err:      &err4,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "claude", Available: true}}, "claude", nil
		},
	})
	if err != nil {
		t.Fatalf("claudehook wizard failed: %v\n%s", err, err4.String())
	}
	if !plan4.EnableClaudeHook {
		t.Fatalf("expected EnableClaudeHook=true, got %+v", plan4)
	}
	if st, err := installer.InspectClaudeSessionStartHook(dir4); err != nil || st != installer.ClaudeHookConnected {
		t.Fatalf("expected ClaudeHookConnected after wizard opt-in, got %q err=%v", st, err)
	}
}
