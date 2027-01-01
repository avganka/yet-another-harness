package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yah/internal/core"
)

func createGitRepo(t *testing.T, dir, branch string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", branch},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	return resolveClean(dir)
}

func TestDetectRepoKindAutoAndOverride(t *testing.T) {
	feDir := t.TempDir()
	pkg := `{"dependencies":{"react":"^19.0.0","@radix-ui/react-dialog":"^1.0.0"},"devDependencies":{"@playwright/test":"^1.0.0"}}`
	if err := os.WriteFile(filepath.Join(feDir, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(feDir, "vite.config.ts"), []byte("export default {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := DetectRepoKind(feDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsFrontend || info.Kind != "frontend" || info.KindSource != "auto" {
		t.Fatalf("expected auto frontend, got %+v", info)
	}
	if len(info.BrowserTools) != 1 || info.BrowserTools[0] != "playwright" {
		t.Fatalf("expected playwright browser tool, got %+v", info.BrowserTools)
	}

	override, err := DetectRepoKind(feDir, "backend")
	if err != nil {
		t.Fatal(err)
	}
	if override.IsFrontend || override.Kind != "backend" || override.KindSource != "config" {
		t.Fatalf("expected backend override, got %+v", override)
	}
}

func TestWorkspaceRegisterSyncWorktreesScopeAndUnregister(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "workspace\n",
	})
	apiDir := createGitRepo(t, filepath.Join(base, "api"), "main", map[string]string{
		"ARCHITECTURE.md":                    "# API\nClean Go API service\n",
		".agents/skills/api-deploy/SKILL.md": "# API deploy skill\n",
	})
	webDir := createGitRepo(t, filepath.Join(base, "web"), "develop", map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0","tailwindcss":"^4.0.0"}}`,
		"DESIGN.md":    "# Design\n",
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()

	if _, _, created, err := InitWorkspaceFile(wsDir, false); err != nil || !created {
		t.Fatalf("InitWorkspaceFile: created=%v err=%v", created, err)
	}
	if added, err := EnsureGitignore(wsDir); err != nil || len(added) != 3 {
		t.Fatalf("EnsureGitignore: added=%v err=%v", added, err)
	}

	apiReg, err := AddRepo(ctx, git, wsDir, apiDir, AddRepoOptions{WithHooks: true})
	if err != nil {
		t.Fatalf("AddRepo api: %v", err)
	}
	if apiReg["is_frontend"] != false {
		t.Fatalf("expected api not frontend: %v", apiReg)
	}
	if skills := ListServiceSkills(wsDir, "api"); len(skills) != 1 || skills[0] != "api--api-deploy" {
		t.Fatalf("expected synced skill api--api-deploy, got %v", skills)
	}

	webReg, err := AddRepo(ctx, git, wsDir, webDir, AddRepoOptions{})
	if err != nil {
		t.Fatalf("AddRepo web: %v", err)
	}
	if webReg["is_frontend"] != true || webReg["default_branch"] != "develop" {
		t.Fatalf("unexpected web registration: %v", webReg)
	}

	docBytes, err := os.ReadFile(filepath.Join(wsDir, ServicesDoc))
	if err != nil {
		t.Fatal(err)
	}
	docText := string(docBytes)
	if !strings.Contains(docText, "## api") || !strings.Contains(docText, "## web") || !strings.Contains(docText, "`$api--api-deploy`") {
		t.Fatalf("unexpected services doc:\n%s", docText)
	}

	// Commit workspace config so feature worktree sees workspace.json.
	_, _ = git.Run(ctx, wsDir, "add", ".")
	_, _, _, _ = git.RunWithEnv(ctx, wsDir, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", "commit", "-m", "ws setup")

	// Default mount_mode for <= 15 repos is "eager" (auto): PrepareReadonly mounts all repos cleanly.
	mounted, err := PrepareReadonly(ctx, git, wsDir, nil)
	if err != nil {
		t.Fatalf("PrepareReadonly (default eager): %v", err)
	}
	if len(mounted) != 2 {
		t.Fatalf("expected 2 mounted repos in default auto/eager mode, got %v", mounted)
	}

	// EnsureFeatureWorktrees promotes api onto feature/demo while keeping web read-only.
	reposState, roHeads, err := EnsureFeatureWorktrees(ctx, git, wsDir, "demo", []string{"api"}, "feature/demo", nil)
	if err != nil {
		t.Fatalf("EnsureFeatureWorktrees: %v", err)
	}
	if _, ok := reposState["api"]; !ok {
		t.Fatalf("expected api in reposState")
	}
	if _, ok := roHeads["web"]; !ok {
		t.Fatalf("expected web in readonly_heads")
	}

	// Verify WorkspaceRepoScope.
	cfg, err := LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EffectiveMountMode() != "eager" {
		t.Fatalf("expected default EffectiveMountMode=eager for 2 repos, got %q", cfg.EffectiveMountMode())
	}
	scope := NewWorkspaceRepoScope(wsDir, cfg)
	apiWT := RepoWorktreePath(wsDir, cfg, "api")
	apiHead, _ := git.Run(ctx, apiWT, "rev-parse", "HEAD")
	st := &core.FlowState{Repos: reposState, ReadonlyHeads: roHeads}
	endMap, canonical, err := scope.ResolveEnds(ctx, git, "api:"+apiHead[:7], st)
	if err != nil {
		t.Fatalf("ResolveEnds: %v", err)
	}
	if endMap["api"] != apiHead || canonical != "api:"+apiHead {
		t.Fatalf("unexpected ResolveEnds: %v %s", endMap, canonical)
	}
	targets := scope.Targets(st, endMap, "", "")
	if len(targets) != 1 || targets[0].Name != "api" || targets[0].EndSHA != apiHead {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	roTargets := scope.ReadonlyTargets(st)
	if len(roTargets) != 1 || roTargets[0].Name != "web" {
		t.Fatalf("unexpected readonly targets: %+v", roTargets)
	}

	// Clean up mounted worktrees, then verify explicit mount_mode="lazy" mounts 0 repos on PrepareReadonly
	// and allows on-demand MountReadonly.
	removed, err := RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
	if err != nil {
		t.Fatalf("RemoveMountedWorktrees: %v", err)
	}
	if len(removed) != 2 {
		t.Fatalf("expected 2 removed worktrees, got %v", removed)
	}

	var rawCfg map[string]any
	cfgData, _ := os.ReadFile(ConfigPath(wsDir))
	_ = json.Unmarshal(cfgData, &rawCfg)
	rawCfg["mount_mode"] = "lazy"
	updatedCfg, _ := json.MarshalIndent(rawCfg, "", "  ")
	_ = os.WriteFile(ConfigPath(wsDir), append(updatedCfg, '\n'), 0o644)

	lazyMounted, err := PrepareReadonly(ctx, git, wsDir, nil)
	if err != nil {
		t.Fatalf("PrepareReadonly (lazy): %v", err)
	}
	if len(lazyMounted) != 0 {
		t.Fatalf("expected 0 mounted repos in lazy mode, got %v", lazyMounted)
	}
	mountedWeb, err := MountReadonly(ctx, git, wsDir, []string{"web"}, nil)
	if err != nil {
		t.Fatalf("MountReadonly web: %v", err)
	}
	if len(mountedWeb) != 1 || mountedWeb["web"] == nil {
		t.Fatalf("expected only web mounted, got %v", mountedWeb)
	}
	removedLazy, err := RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
	if err != nil {
		t.Fatalf("RemoveMountedWorktrees (lazy): %v", err)
	}
	if len(removedLazy) != 1 {
		t.Fatalf("expected 1 removed lazy worktree, got %v", removedLazy)
	}
	unreg, err := RemoveRepo(ctx, git, wsDir, "api", false)
	if err != nil {
		t.Fatalf("RemoveRepo: %v", err)
	}
	if unreg["removed"] != "api" {
		t.Fatalf("unexpected unreg: %v", unreg)
	}
	if skills := ListServiceSkills(wsDir, "api"); len(skills) != 0 {
		t.Fatalf("expected api skills cleaned up, got %v", skills)
	}
}

func TestWorkspaceLocalOverride(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"workspace.json": `{"repos_dir":"repos","repos":{"svc":{"path":"../svc","default_branch":"main"}}}`,
	})
	svcDir := createGitRepo(t, filepath.Join(base, "svc"), "develop", map[string]string{
		"app.txt": "ok\n",
	})
	_ = svcDir
	overrideJSON, _ := json.Marshal(map[string]any{
		"repos": map[string]any{
			"svc": map[string]any{"default_branch": "develop"},
		},
	})
	if err := os.WriteFile(filepath.Join(wsDir, LocalConfigName), overrideJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	cfg, err := LoadConfig(context.Background(), git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repos["svc"].DefaultBranch != "develop" {
		t.Fatalf("expected local override default_branch=develop, got %+v", cfg.Repos["svc"])
	}
}

func TestWorkspaceRepoInheritsTopLevelDefaultBranch(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "develop", map[string]string{
		"workspace.json": `{"repos_dir":"repos","default_branch":"develop","repos":{"svc":{"path":"../svc"}}}`,
	})
	git := core.NewExecGitRunner()
	cfg, err := LoadConfig(context.Background(), git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultBranch != "develop" || cfg.Repos["svc"].DefaultBranch != "develop" {
		t.Fatalf("expected svc to inherit workspace default_branch=develop, got cfg=%q svc=%q", cfg.DefaultBranch, cfg.Repos["svc"].DefaultBranch)
	}
}

func TestWorkspaceYahJsonIsSingleSourceOfTruthForDefaultBranch(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "develop", map[string]string{
		".yah.json":      `{"git":{"default_branch":"develop"}}`,
		"workspace.json": `{"repos_dir":"repos","default_branch":"main","repos":{"api":{"path":"../api"},"legacy":{"path":"../legacy","default_branch":"main"}}}`,
	})
	_ = createGitRepo(t, filepath.Join(base, "api"), "develop", map[string]string{
		"README.md": "api\n",
	})
	_ = createGitRepo(t, filepath.Join(base, "legacy"), "trunk", map[string]string{
		".yah.json": `{"git":{"default_branch":"trunk"}}`,
	})

	git := core.NewExecGitRunner()
	cfg, err := LoadConfig(context.Background(), git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	// Root .yah.json wins over workspace.json top-level default_branch and is inherited by api.
	if cfg.DefaultBranch != "develop" || cfg.Repos["api"].DefaultBranch != "develop" {
		t.Fatalf("expected root .yah.json default_branch=develop inherited by api, got root=%q api=%q", cfg.DefaultBranch, cfg.Repos["api"].DefaultBranch)
	}
	// Service .yah.json wins over workspace.json entry default_branch.
	if cfg.Repos["legacy"].DefaultBranch != "trunk" {
		t.Fatalf("expected legacy/.yah.json default_branch=trunk to override workspace.json, got %q", cfg.Repos["legacy"].DefaultBranch)
	}

	// Registering a new service on workspace default_branch does not clutter workspace.json with redundant default_branch.
	extraDir := createGitRepo(t, filepath.Join(base, "extra"), "develop", map[string]string{"a.txt": "1\n"})
	reg, err := AddRepo(context.Background(), git, wsDir, extraDir, AddRepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if reg["default_branch"] != "develop" {
		t.Fatalf("expected reported default_branch=develop, got %v", reg["default_branch"])
	}
	rawWS, err := os.ReadFile(ConfigPath(wsDir))
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawWS, &parsed); err != nil {
		t.Fatal(err)
	}
	extraEntry := parsed["repos"].(map[string]any)["extra"].(map[string]any)
	if _, duplicated := extraEntry["default_branch"]; duplicated {
		t.Fatalf("expected workspace.json not to duplicate default_branch matching root .yah.json: %v", extraEntry)
	}
}

func TestMigrateSingleRepoToWorkspace(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "ws\n",
	})
	_, _, _, _ = InitWorkspaceFile(wsDir, false)

	managedContent := "# Managed role\n"
	managedDigest := core.BytesDigest([]byte(managedContent))
	srcDir := createGitRepo(t, filepath.Join(base, "billing"), "main", map[string]string{
		"docs/agent-workflow/role-builder.md": managedContent,
		"docs/agent-workflow/custom-local.md": "custom user note\n",
		"docs/features/feat-1/spec.md":        "# Spec\n",
		".yah/research/topic-1.md":           "# Topic 1\n",
		".yah/slop.json":                     `{"rules":[]}` + "\n",
		"ARCHITECTURE.md":                     "# Billing\nHandles invoices\n",
		".agents/skills/billing-cli/SKILL.md": "# Custom skill\n",
	})

	git := core.NewExecGitRunner()
	res, err := MigrateSingleRepo(context.Background(), git, wsDir, srcDir, MigrateOptions{
		KnownHashes: map[string]map[string]bool{
			"docs/agent-workflow/role-builder.md": {managedDigest: true},
		},
	})
	if err != nil {
		t.Fatalf("MigrateSingleRepo failed: %v", err)
	}
	if res["dry_run"] != false {
		t.Fatalf("expected dry_run=false")
	}
	// Untouched managed file removed, custom file skipped/kept, feature moved to workspace.
	if isFile(filepath.Join(srcDir, "docs/agent-workflow/role-builder.md")) {
		t.Fatalf("managed file should have been removed from source")
	}
	if !isFile(filepath.Join(srcDir, "docs/agent-workflow/custom-local.md")) {
		t.Fatalf("custom file should be preserved in source")
	}
	if !isFile(filepath.Join(wsDir, "docs/features/feat-1/spec.md")) {
		t.Fatalf("feature artifact should be moved to workspace")
	}
	if isFile(filepath.Join(srcDir, "docs/features/feat-1/spec.md")) {
		t.Fatalf("feature artifact should be removed from source when keep_artifacts=false")
	}
	if !isFile(filepath.Join(wsDir, ".yah/research/topic-1.md")) {
		t.Fatalf(".yah/research artifact should be moved to workspace")
	}
	if isFile(filepath.Join(srcDir, ".yah/research/topic-1.md")) {
		t.Fatalf(".yah/research artifact should be removed from source when keep_artifacts=false")
	}
	if !isFile(filepath.Join(srcDir, ".yah/slop.json")) {
		t.Fatalf(".yah/slop.json must remain untouched in source")
	}
	if skills := ListServiceSkills(wsDir, "billing"); len(skills) != 1 || skills[0] != "billing--billing-cli" {
		t.Fatalf("expected custom skill synced, got %v", skills)
	}
}

func TestListCustomSkillsExcludesCoreSkillsIncludingMigrate(t *testing.T) {
	dir := t.TempDir()
	for _, skill := range []string{"builder", "planner", "project-init", "migrate", "backend-safety", "council", "custom-api"} {
		p := filepath.Join(dir, ".agents", "skills", skill, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# "+skill+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := ListCustomSkills(dir)
	if len(got) != 1 || got[0] != "custom-api" {
		t.Fatalf("expected only custom-api, got %v", got)
	}
}

func TestBackendSafetyRecommendationInAddRepoAndServicesDoc(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	base := t.TempDir()
	ws := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{"README.md": "ws\n"})
	if _, _, _, err := InitWorkspaceFile(ws, false); err != nil {
		t.Fatal(err)
	}

	apiDir := createGitRepo(t, filepath.Join(base, "api"), "main", map[string]string{
		"go.mod": "module example.com/api\nrequire github.com/gin-gonic/gin v1.10.0\n",
	})
	fullDir := createGitRepo(t, filepath.Join(base, "fullstack"), "main", map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0","express":"^4.21.0"}}`,
	})

	apiReg, err := AddRepo(ctx, git, ws, apiDir, AddRepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	apiRec, _ := apiReg["recommended_skills"].([]string)
	if !reflect.DeepEqual(apiRec, []string{"backend-safety"}) {
		t.Fatalf("api recommended_skills = %v, want [backend-safety]", apiRec)
	}

	fullReg, err := AddRepo(ctx, git, ws, fullDir, AddRepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fullRec, _ := fullReg["recommended_skills"].([]string)
	if !reflect.DeepEqual(fullRec, []string{"ui-design", "de-slop", "backend-safety"}) {
		t.Fatalf("fullstack recommended_skills = %v, want [ui-design de-slop backend-safety]", fullRec)
	}

	docBytes, err := os.ReadFile(filepath.Join(ws, ServicesDoc))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(docBytes)
	if !strings.Contains(doc, "`$backend-safety`") {
		t.Fatalf("expected $backend-safety in %s:\n%s", ServicesDoc, doc)
	}
}

func TestServiceTaskTargets(t *testing.T) {
	base := t.TempDir()
	ws := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{"README.md": "workspace"})
	git := core.NewExecGitRunner()
	ctx := t.Context()
	if _, _, _, err := InitWorkspaceFile(ws, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "web"} {
		dir := createGitRepo(t, filepath.Join(base, name), "main", map[string]string{".yah.json": `{"git":{"branches":{"feature":{"branch":"task/{ticket}-{slug}","into":"release"},"release":{"branch":"release/*"}}}}`})
		if _, err := AddRepo(ctx, git, ws, dir, AddRepoOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, dir, "branch", "release/1"); err != nil {
			t.Fatal(err)
		}
		if name == "web" {
			if _, err := git.Run(ctx, dir, "branch", "release/2"); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := &core.FlowState{Ticket: "APP-42", RepoTargets: map[string]string{"web": "release/2"}}
	repos, _, err := EnsureTaskWorktrees(ctx, git, ws, "demo", []string{"api", "web"}, "feature/demo", s)
	if err != nil || repos["api"].Target() != "release/1" || repos["web"].Target() != "release/2" || repos["web"].Branch != "task/APP-42-demo" {
		t.Fatal(repos, err)
	}

	// ResolveSelection accepts service-only --type and validates --target repo=branch early.
	rootCfg, err := core.LoadGateConfig(ws)
	if err != nil {
		t.Fatal(err)
	}
	sel := core.TaskSelection{WorkType: "feature", RepoTargets: map[string]string{"web": "release/2"}}
	if err := ResolveSelection(ctx, git, ws, rootCfg.EffectiveGit(), &sel); err != nil {
		t.Fatalf("expected service-defined --type feature to resolve on workspace, got %v", err)
	}
	badType := core.TaskSelection{WorkType: "unknown-type"}
	if err := ResolveSelection(ctx, git, ws, rootCfg.EffectiveGit(), &badType); err == nil {
		t.Fatal("expected unknown --type across workspace and services to fail")
	}
	badTarget := core.TaskSelection{WorkType: "feature", RepoTargets: map[string]string{"web": "main"}}
	if err := ResolveSelection(ctx, git, ws, rootCfg.EffectiveGit(), &badTarget); err == nil {
		t.Fatal("expected mismatched --target web=main for into=release to fail")
	}
}

func TestAuditWorkspaceNestedInstructions(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	base := t.TempDir()
	ws := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "workspace\n",
	})
	if _, _, _, err := InitWorkspaceFile(ws, false); err != nil {
		t.Fatal(err)
	}

	apiAgents := "<!-- yah:start -->\n# Orchestrator\n<!-- yah:end -->\n"
	apiDir := createGitRepo(t, filepath.Join(base, "api"), "main", map[string]string{
		"AGENTS.md": apiAgents,
	})

	webClaude := "# Web UI Standards\nUse strict TypeScript.\n"
	webDir := createGitRepo(t, filepath.Join(base, "web"), "main", map[string]string{
		"CLAUDE.md": webClaude,
	})

	if _, err := AddRepo(ctx, git, ws, apiDir, AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := AddRepo(ctx, git, ws, webDir, AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}

	// Non-service workspace subdir with orchestrator conflict, plus ignored service dirs.
	toolsDir := filepath.Join(ws, "tools", "helper")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolsDir, "GEMINI.md"), []byte("Follow role-orchestrator.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ignored := range []string{"docs/sub", "node_modules/pkg", ".hidden/sub"} {
		p := filepath.Join(ws, filepath.FromSlash(ignored))
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "AGENTS.md"), []byte("yah doc orchestrator\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	syncRes, err := SyncWorkspace(ctx, git, ws)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(ctx, git, ws)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := LoadOrBuildIndex(ctx, git, ws, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Version != 3 {
		t.Fatalf("expected indexVersion=3, got %d", idx.Version)
	}
	if len(idx.Repos["api"].InstructionFiles) != 1 || !idx.Repos["api"].InstructionFiles[0].Conflict {
		t.Fatalf("expected conflict instruction finding for api, got %+v", idx.Repos["api"].InstructionFiles)
	}
	if len(idx.Repos["web"].InstructionFiles) != 1 || idx.Repos["web"].InstructionFiles[0].Conflict {
		t.Fatalf("expected non-conflict local instruction finding for web, got %+v", idx.Repos["web"].InstructionFiles)
	}

	findings, ok := syncRes["nested_instructions"].([]NestedInstructionFinding)
	if !ok || len(findings) != 3 {
		t.Fatalf("expected 3 nested instruction findings (api, web, tools/helper/GEMINI.md), got %#v", syncRes["nested_instructions"])
	}
	if conflicts, _ := syncRes["instruction_conflicts"].(int); conflicts != 2 {
		t.Fatalf("expected 2 instruction conflicts, got %#v", syncRes["instruction_conflicts"])
	}

	// Service files must not be modified.
	if got, _ := os.ReadFile(filepath.Join(apiDir, "AGENTS.md")); string(got) != apiAgents {
		t.Fatalf("api AGENTS.md was modified")
	}
	if got, _ := os.ReadFile(filepath.Join(webDir, "CLAUDE.md")); string(got) != webClaude {
		t.Fatalf("web CLAUDE.md was modified")
	}
}
