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

func TestWizardSingleRepoWithModelFilterEffortAndConfigMerge(t *testing.T) {
	dir := initRepo(t, filepath.Join(t.TempDir(), "app"), map[string]string{
		"go.mod": "module demo\ngo 1.24\n",
		// Existing custom hook must be preserved when wizard merges .yah.json!
		".yah.json": `{"hooks":{"validate_done":[{"command":"echo keep-me"}]}}`,
	})

	fakeModels := []agentrt.DiscoveredModel{
		{Agent: "codex", ID: "gpt-6.3-astra", Label: "GPT-6.3-Astra", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "orca"},
		{Agent: "antigravity", ID: "gemini-4-neon", Label: "Gemini Neon", Efforts: []string{"low", "medium"}, DefaultEffort: "medium", Source: "orca"},
		{Agent: "opencode", ID: "opencode-go/glm-5.4", Source: "orca"},
	}

	// Simulated interactive user answers:
	// 1. Target: Enter (default dir)
	// 2. Mode: 1 (single-repo)
	// 3. Runtime: 2 (orca)
	// 4. Configure models? y
	//    - planner: /gemini -> 1 (gemini-4-neon) -> 2 (medium)
	//    - builder: 1 (gpt-6.3-astra) -> 3 (high)
	//    - reviewer: /glm -> 1 (opencode-go/glm-5.4, no efforts)
	//    - researcher: Enter (keep default)
	// 5. Policies:
	//    - git hooks? y
	//    - fresh-context: 2 (always)
	//    - fs-observation: 2 (always)
	//    - routine_checks: Enter (accept auto-suggested "go test ./...")
	//    - auto-commit? y
	// 6. Confirm apply? y
	input := strings.Join([]string{
		"",        // target
		"1",       // single-repo
		"2",       // orca runtime
		"y",       // configure models
		"/gemini", // filter planner
		"1",       // pick gemini-4-neon
		"2",       // effort medium
		"y",       // add fallback model for planner
		"/glm",    // filter planner fallback
		"1",       // pick opencode-go/glm-5.4 as planner fallback
		"",        // no more planner fallbacks
		"1",       // pick gpt-6.3-astra for builder
		"3",       // effort high
		"",        // no builder fallback
		"/glm",    // filter reviewer
		"1",       // pick opencode-go/glm-5.4
		"",        // no reviewer fallback
		"",        // researcher skip
		"y",       // git hooks
		"2",       // fresh_builder_on_fix = always
		"2",       // fs_observation = always
		"",        // accept suggested "go test ./..."
		"",        // Git defaults
		"y",       // auto-commit
		"y",       // confirm apply
		"",
	}, "\n")

	var out, errBuf bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target: dir,
		In:     strings.NewReader(input),
		Out:    &out,
		Err:    &errBuf,
		DiscoverModels: func(context.Context, string) ([]agentrt.DiscoveredModel, string) {
			return fakeModels, "orca agent models"
		},
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{
				{Name: "orca", Available: true, Active: true},
				{Name: "opencode", Available: true},
			}, "orca", nil
		},
	})
	if err != nil {
		t.Fatalf("wizard.Run failed: %v\noutput:\n%s", err, out.String())
	}
	if plan.Runtime != "orca" || plan.FreshBuilderOnFix != "always" || plan.FSObservation != "always" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "agent-workflow", "workspace-services-guide.md")); !os.IsNotExist(err) {
		t.Fatalf("single-repo wizard must not install workspace-services-guide.md")
	}

	// Verify merged .yah.json kept existing hook AND wrote all wizard selections!
	rawBytes, err := os.ReadFile(filepath.Join(dir, ".yah.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(rawBytes, &saved); err != nil {
		t.Fatal(err)
	}
	if _, hasHooks := saved["hooks"]; !hasHooks {
		t.Fatalf("existing hooks in .yah.json must be preserved! got: %s", string(rawBytes))
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime != "orca" || cfg.FreshBuilderOnFix != "always" || cfg.FSObservation != "always" {
		t.Fatalf("unexpected loaded GateConfig: %+v", cfg)
	}
	if len(cfg.RoutineChecks) != 1 || cfg.RoutineChecks[0] != "go test ./..." {
		t.Fatalf("expected auto-suggested go test ./..., got %v", cfg.RoutineChecks)
	}
	if len(cfg.RoleModels["planner"]) != 2 || cfg.RoleModels["planner"][0].Model != "gemini-4-neon" || cfg.RoleModels["planner"][1].Model != "opencode-go/glm-5.4" {
		t.Fatalf("unexpected planner RoleModels (expected primary + fallback): %+v", cfg.RoleModels["planner"])
	}
	if len(cfg.RoleModels["builder"]) != 1 || cfg.RoleModels["builder"][0].Model != "gpt-6.3-astra" || cfg.RoleModels["builder"][0].Effort != "high" {
		t.Fatalf("unexpected builder RoleModels: %+v", cfg.RoleModels["builder"])
	}
	if len(cfg.RoleModels["reviewer"]) != 1 || cfg.RoleModels["reviewer"][0].Model != "opencode-go/glm-5.4" {
		t.Fatalf("unexpected reviewer RoleModels: %+v", cfg.RoleModels["reviewer"])
	}
}

func TestWizardMultiRepoWithOpenCodeAndServiceRegistration(t *testing.T) {
	base := t.TempDir()
	wsDir := initRepo(t, filepath.Join(base, "ws"), map[string]string{"README.md": "ws\n"})
	svcDir := initRepo(t, filepath.Join(base, "api"), map[string]string{"api.go": "package api\n"})

	ocModels := []agentrt.DiscoveredModel{
		{Agent: "opencode", ID: "opencode-go/glm-5.4", Source: "opencode"},
		{Agent: "opencode", ID: "opencode-go/deepseek-v4-pro", Source: "opencode"},
	}

	input := strings.Join([]string{
		"",     // target wsDir
		"2",    // multi-repo workspace
		"y",    // register services now
		svcDir, // first service
		"",     // done adding services
		"3",    // runtime = opencode
		"y",    // configure models
		"",     // planner default
		"1",    // builder -> opencode-go/glm-5.4
		"2",    // reviewer -> opencode-go/deepseek-v4-pro
		"",     // researcher default
		"y",    // git hooks
		"",     // fresh-context default (auto)
		"",     // fs-observation default (workspace)
		"",     // Git defaults
		"y",    // auto-commit
		"y",    // confirm
		"",
	}, "\n")

	var out bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target: wsDir,
		In:     strings.NewReader(input),
		Out:    &out,
		Err:    &out,
		DiscoverModels: func(context.Context, string) ([]agentrt.DiscoveredModel, string) {
			return ocModels, "opencode models"
		},
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{
				{Name: "opencode", Available: true, Active: true},
			}, "opencode", nil
		},
	})
	if err != nil {
		t.Fatalf("multi-repo wizard failed: %v\n%s", err, out.String())
	}
	if !plan.WorkspaceMode || plan.Runtime != "opencode" {
		t.Fatalf("unexpected multi-repo plan: %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs", "agent-workflow", "workspace-services-guide.md")); err != nil {
		t.Fatalf("multi-repo wizard should install workspace-services-guide.md")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "workspace.json")); err != nil {
		t.Fatalf("workspace.json not created")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs", "workspace-services.md")); err != nil {
		t.Fatalf("docs/workspace-services.md not generated for registered api service")
	}
	cfg, err := core.LoadGateConfig(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime != "opencode" || cfg.RuntimeModels["builder"] != "opencode-go/glm-5.4" || cfg.RuntimeModels["reviewer"] != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("unexpected CLI runtime_models config: %+v", cfg)
	}
}

func TestWizardOrcaManualEntryRequiresAgentPrefixAndDeduplicates(t *testing.T) {
	dir := initRepo(t, filepath.Join(t.TempDir(), "manual-orca"), map[string]string{"go.mod": "module demo\ngo 1.24\n"})
	input := strings.Join([]string{
		"",              // target
		"1",             // single-repo
		"2",             // orca
		"y",             // configure models
		"missing-agent", // rejected for orca (lacks agent:)
		"codex:gpt-5.4", // accepted for planner
		"y",             // add fallback
		"codex:gpt-5.4", // duplicate -> ignored
		"",              // done planner
		"",              // skip builder
		"",              // skip reviewer
		"",              // skip researcher
		"n",             // hooks
		"1",             // fresh auto
		"1",             // fs_observation workspace
		"-",             // skip routine checks
		"n",             // custom git
		"n",             // auto-commit
		"y",             // confirm
		"",
	}, "\n")

	var out bytes.Buffer
	plan, err := Run(context.Background(), Options{
		Target: dir,
		In:     strings.NewReader(input),
		Out:    &out,
		Err:    &out,
		DiscoverModels: func(context.Context, string) ([]agentrt.DiscoveredModel, string) {
			return nil, "unavailable"
		},
		InspectRuntimes: func(context.Context, string) ([]agentrt.RuntimeInfo, string, error) {
			return []agentrt.RuntimeInfo{{Name: "orca", Available: true, Active: true}}, "orca", nil
		},
	})
	if err != nil {
		t.Fatalf("wizard failed: %v\n%s", err, out.String())
	}
	if len(plan.RoleModels["planner"]) != 1 || plan.RoleModels["planner"][0].Agent != "codex" || plan.RoleModels["planner"][0].Model != "gpt-5.4" {
		t.Fatalf("expected single deduplicated codex/gpt-5.4 for planner, got %+v", plan.RoleModels["planner"])
	}
}

func TestWizardGitFlowPresets(t *testing.T) {
	for preset, into := range map[string]string{"trunk": "", "gitflow": "develop", "release": "release", "env": "dev"} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"git":{"branch_template":"old/{slug}","finish_mode":"manual"}}`), 0644)
		fields, err := installer.GitFlowPreset(preset, "master", true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writeMergedGateConfig(&Plan{Target: dir, Git: fields}); err != nil {
			t.Fatal(err)
		}
		cfg, err := core.LoadGateConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		g := cfg.Git
		if g.DefaultBranch != "master" || g.FinishMode != "manual" || g.Branches["feature"].Into != into || g.ForTask("feature").RenderBranchName("demo", "APP-42") != "feature/APP-42-demo" {
			t.Fatal(preset, g)
		}
		if preset != "trunk" && (g.BranchTemplate != "" || g.Branches["hotfix"].Into != "master" || g.ForTask("hotfix").RenderBranchName("x", "APP-42") != "hotfix/APP-42-x") {
			t.Fatal(g)
		}
	}
}
