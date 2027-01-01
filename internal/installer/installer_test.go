package installer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func initGitProject(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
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
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644)
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	return dir
}

func TestInstallSingleRepoAndWorkspaceAndZeroPythonFiles(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// single-repo (all skills & format templates, without multi-repo guide)
	stdDir := initGitProject(t, filepath.Join(t.TempDir(), "single"))
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: stdDir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("single-repo install: %v", err)
	}
	for _, rel := range []string{
		".agents/skills/planner/SKILL.md",
		".agents/skills/backend-safety/SKILL.md",
		".agents/skills/backend-safety/references/db-migration.md",
		".agents/skills/ui-design/SKILL.md",
		".agents/skills/ui-design/references/signs.md",
		".agents/skills/migrate/SKILL.md",
		"docs/agent-workflow/ADR-FORMAT.md",
		"docs/agent-workflow/backendskills-LICENSE.txt",
		"docs/agent-workflow/unslop-LICENSE.txt",
	} {
		if _, err := os.Stat(filepath.Join(stdDir, rel)); err != nil {
			t.Fatalf("single-repo install missing %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(stdDir, "docs/agent-workflow/flow.py")); !os.IsNotExist(err) {
		t.Fatalf("must not install any .py files")
	}
	if _, err := os.Stat(filepath.Join(stdDir, "docs/agent-workflow/workspace-services-guide.md")); !os.IsNotExist(err) {
		t.Fatalf("single-repo install must not install workspace-services-guide.md")
	}

	// multi-repo workspace (automatically includes workspace-services-guide.md)
	wsDir := initGitProject(t, filepath.Join(t.TempDir(), "ws"))
	out.Reset()
	if err := Run(ctx, git, Options{Target: wsDir, WorkspaceMode: true, WithHooks: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("workspace install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs/agent-workflow/workspace-services-guide.md")); err != nil {
		t.Fatalf("workspace install should include workspace-services-guide.md")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "workspace.json")); err != nil {
		t.Fatalf("workspace install missing workspace.json")
	}

	// Re-running Run without --workspace on an existing workspace must keep workspace-services-guide.md.
	out.Reset()
	if err := Run(ctx, git, Options{Target: wsDir, NoCommit: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("re-install on existing workspace failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs/agent-workflow/workspace-services-guide.md")); err != nil {
		t.Fatalf("re-install on existing workspace should preserve workspace-services-guide.md")
	}
}

func TestInstallAutoCommitPreservesUnrelatedChangesAndSupportsNoCommit(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := initGitProject(t, filepath.Join(t.TempDir(), "proj"))

	// Create an unrelated modified file before install.
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("user wip\n"), 0o644)
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if !strings.Contains(out.String(), "Автокоммит —") {
		t.Fatalf("expected auto-commit notice, got:\n%s", out.String())
	}
	// Unrelated README.md must remain dirty in working tree (not committed!).
	st, _ := git.Run(ctx, dir, "status", "--porcelain", "README.md")
	if strings.TrimSpace(st) == "" {
		t.Fatalf("unrelated README.md should not have been committed")
	}
	// Managed files must be clean!
	stManaged, _ := git.Run(ctx, dir, "status", "--porcelain", "docs/agent-workflow", ".agents")
	if strings.TrimSpace(stManaged) != "" {
		t.Fatalf("managed files should be committed cleanly, got:\n%s", stManaged)
	}

	// Verify --no-commit skips committing.
	dir2 := initGitProject(t, filepath.Join(t.TempDir(), "proj2"))
	out.Reset()
	if err := Run(ctx, git, Options{Target: dir2, NoCommit: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Автокоммит") {
		t.Fatalf("--no-commit must not auto-commit")
	}
}

func TestUpgradeUpdatesManagedTemplatesPreservesAgentsAndLeavesPythonUntouched(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := initGitProject(t, filepath.Join(t.TempDir(), "upgrade"))

	wfDir := filepath.Join(dir, "docs", "agent-workflow")
	_ = os.MkdirAll(wfDir, 0o755)
	oldRoles := []byte("# old roles.md\n")
	_ = os.WriteFile(filepath.Join(wfDir, "roles.md"), oldRoles, 0o644)
	_ = os.WriteFile(filepath.Join(wfDir, "flow.py"), []byte("# existing flow.py\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wfDir, "gates.py"), []byte("# user customized gates.py\n"), 0o644)
	manifest := core.BytesDigest(oldRoles) + " docs/agent-workflow/roles.md\n"
	_ = os.WriteFile(filepath.Join(wfDir, "installed-files.txt"), []byte(manifest), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Custom AGENTS\n"), 0o644)

	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("upgrade install failed: %v", err)
	}
	rolesBytes, err := os.ReadFile(filepath.Join(wfDir, "roles.md"))
	if err != nil || bytes.Equal(rolesBytes, oldRoles) {
		t.Fatalf("managed roles.md should have been updated during upgrade")
	}
	if data, err := os.ReadFile(filepath.Join(wfDir, "flow.py")); err != nil || string(data) != "# existing flow.py\n" {
		t.Fatalf("existing flow.py must not be removed or modified during upgrade, got err=%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(wfDir, "gates.py")); err != nil || string(data) != "# user customized gates.py\n" {
		t.Fatalf("existing gates.py must be preserved during upgrade, got err=%v", err)
	}
	agentsBytes, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if string(agentsBytes) != "# Custom AGENTS\n" {
		t.Fatalf("existing AGENTS.md must be preserved")
	}
}

func TestSyncRequiresInstalledHarness(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	err := Sync(context.Background(), nil, SyncOptions{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	})
	if err == nil || !strings.Contains(err.Error(), "Харнесс не установлен") {
		t.Fatalf("expected not-installed error, got: %v", err)
	}
}

func TestSyncMatchesProjectMode(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := Run(context.Background(), nil, Options{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatalf("initial install failed: %v", err)
	}
	buf.Reset()
	if err := Sync(context.Background(), nil, SyncOptions{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatalf("Sync failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "agent-workflow", "ADR-FORMAT.md")); err != nil {
		t.Fatalf("Sync should include full template set (ADR-FORMAT.md)")
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "agent-workflow", "workspace-services-guide.md")); err == nil {
		t.Fatalf("single-repo Sync must not add workspace-services-guide.md")
	}
}

func TestSelfHostAndLegacyEmbeddedDocsSync(t *testing.T) {
	// 1. Self-host (YAH repo) skips templates, AGENTS.md, and config_version bump.
	srcDir := t.TempDir()
	os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module yah\n"), 0o644)
	os.MkdirAll(filepath.Join(srcDir, "internal/templates/files"), 0o755)
	os.WriteFile(filepath.Join(srcDir, "internal/templates/files/AGENTS.md"), []byte("source"), 0o644)
	os.WriteFile(filepath.Join(srcDir, ".yah.json"), []byte(`{"routine_checks":["go test ./..."]}`), 0o644)

	var buf bytes.Buffer
	if err := Run(t.Context(), nil, Options{Target: srcDir, Stdout: &buf}); err != nil {
		t.Fatal(err)
	}
	if err := Sync(t.Context(), nil, SyncOptions{Target: srcDir, Stdout: &buf}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".agents/skills", "docs/agent-workflow", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(srcDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("self-host must not create %s", rel)
		}
	}
	if cfg, err := core.LoadGateConfig(srcDir); err != nil || cfg.ConfigVersion != 0 {
		t.Fatalf("self-host must not bump config_version, got %+v err=%v", cfg, err)
	}

	// 2. External project with legacy "embedded_docs": true installs templates, updates AGENTS.md managed block,
	//    emits warning, and preserves "embedded_docs" in config without silent deletion.
	extDir := initGitProject(t, t.TempDir())
	os.WriteFile(filepath.Join(extDir, ".yah.json"), []byte(`{"embedded_docs":true}`), 0o644)
	os.WriteFile(filepath.Join(extDir, "AGENTS.md"), []byte("<!-- yah:start -->\nold yah doc block\n<!-- yah:end -->\n\n# House Rules\n"), 0o644)
	buf.Reset()
	rep, err := SyncWithReport(t.Context(), core.NewExecGitRunner(), SyncOptions{Target: extDir, NoCommit: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".agents/skills", "docs/agent-workflow"} {
		if _, err := os.Stat(filepath.Join(extDir, rel)); err != nil {
			t.Fatalf("expected standard template %s installed for legacy embedded_docs project: %v", rel, err)
		}
	}
	agentsData, err := os.ReadFile(filepath.Join(extDir, "AGENTS.md"))
	if err != nil || !strings.Contains(string(agentsData), "docs/agent-workflow/role-orchestrator.md") || !strings.Contains(string(agentsData), "# House Rules") {
		t.Fatalf("expected AGENTS.md managed block updated to standard template preserving house rules, got:\n%s", string(agentsData))
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "embedded_docs") {
		t.Fatalf("expected warning about removed embedded_docs mode, got: %v", rep.Warnings)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(extDir, ".yah.json"))
	if !strings.Contains(string(rawCfg), `"embedded_docs":true`) {
		t.Fatalf("expected embedded_docs key not silently removed from .yah.json, got:\n%s", string(rawCfg))
	}

	// 3. Fallback docs/agent-workflow/config.json with embedded_docs: true also triggers warning and templates.
	fbDir := t.TempDir()
	os.MkdirAll(filepath.Join(fbDir, "docs/agent-workflow"), 0o755)
	os.WriteFile(filepath.Join(fbDir, "docs/agent-workflow/config.json"), []byte(`{"embedded_docs":true}`), 0o644)
	buf.Reset()
	fbRep, err := SyncWithReport(t.Context(), nil, SyncOptions{Target: fbDir, NoCommit: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(fbRep.Warnings, "\n"), "embedded_docs") {
		t.Fatalf("expected warning for fallback config with embedded_docs: true, got: %v", fbRep.Warnings)
	}

	// 4. Multi-repo Sync with legacy embedded_docs: true still runs workspace.SyncWorkspace.
	wsDir := initGitProject(t, t.TempDir())
	initGitProject(t, filepath.Join(wsDir, "repos", "api"))
	os.WriteFile(filepath.Join(wsDir, ".yah.json"), []byte(`{"embedded_docs":true}`), 0o644)
	os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(`{"version":1,"default_branch":"main","repos":{"api":{"path":"repos/api","kind":"backend"}}}`), 0o644)
	var wsBuf bytes.Buffer
	if err := Sync(t.Context(), core.NewExecGitRunner(), SyncOptions{Target: wsDir, NoCommit: true, Stdout: &wsBuf, Stderr: &wsBuf}); err != nil {
		t.Fatalf("workspace Sync failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs", "workspace-services.md")); err != nil {
		t.Fatalf("expected docs/workspace-services.md generated during workspace Sync: %v", err)
	}
}

func TestSyncPrintsCriticalThinkingHintEvenWithHooksInstalled(t *testing.T) {
	dir := initGitProject(t, t.TempDir())
	git := core.NewExecGitRunner()
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Run(ctx, git, Options{
		Target:    dir,
		WithHooks: true,
		NoCommit:  true,
		Stdout:    &buf,
		Stderr:    &buf,
	}); err != nil {
		t.Fatalf("initial install with hooks failed: %v", err)
	}
	// Simulate an older project AGENTS.md without critical-thinking.md reference.
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Legacy AGENTS\nARCHITECTURE.md\nrole-orchestrator.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := Sync(ctx, git, SyncOptions{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatalf("Sync with hooks failed: %v", err)
	}
	if !strings.Contains(buf.String(), "critical-thinking.md") {
		t.Fatalf("expected Sync with installed hooks to print critical-thinking.md hint, got:\n%s", buf.String())
	}
}

func TestPrimaryBranchForPresetAndCollisionProtection(t *testing.T) {
	git := core.NewExecGitRunner()
	ctx := t.Context()
	for preset, headBranch := range map[string]string{
		"gitflow": "develop",
		"env":     "dev",
		"release": "release/v1",
	} {
		dir := initGitProject(t, t.TempDir())
		if _, err := git.Run(ctx, dir, "checkout", "-b", headBranch); err != nil {
			t.Fatal(err)
		}
		got := PrimaryBranchForPreset(dir, preset)
		if got != "main" {
			t.Fatalf("preset %s on HEAD %s: got primary %q, want main", preset, headBranch, got)
		}
		fields, err := GitFlowPreset(preset, headBranch, false)
		if err != nil {
			t.Fatalf("GitFlowPreset(%s, %s) failed: %v", preset, headBranch, err)
		}
		if fields["default_branch"] != "main" {
			t.Fatalf("GitFlowPreset(%s, %s) default_branch=%v, want main", preset, headBranch, fields["default_branch"])
		}
	}
	// Master fallback when main does not exist.
	dirMaster := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "master"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"commit", "--allow-empty", "-m", "init"},
		{"checkout", "-b", "stage"},
	} {
		if _, err := git.Run(ctx, dirMaster, args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := PrimaryBranchForPreset(dirMaster, "env"); got != "master" {
		t.Fatalf("expected master fallback, got %q", got)
	}
}

func TestRunHumanReadableHooksOutputAndCoreHooksPath(t *testing.T) {
	git := core.NewExecGitRunner()
	ctx := t.Context()

	// Case 1: custom pre-push preserved + pre-commit installed.
	dir1 := initGitProject(t, t.TempDir())
	hooksDir := filepath.Join(dir1, ".git", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-push"), []byte("#!/usr/bin/env bash\necho custom\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out1 bytes.Buffer
	if err := Run(ctx, git, Options{
		Target:    dir1,
		WithHooks: true,
		NoCommit:  true,
		Stdout:    &out1,
		Stderr:    &out1,
	}); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	got1 := out1.String()
	if strings.Contains(got1, `{"pre-commit"`) {
		t.Fatalf("expected human-readable hook output instead of raw JSON, got:\n%s", got1)
	}
	if !strings.Contains(got1, "Git-хук pre-commit — установлен") || !strings.Contains(got1, "сохранён") {
		t.Fatalf("expected human-readable installed/preserved messages, got:\n%s", got1)
	}

	// Case 2: core.hooksPath=.husky -> skipped with clear warning.
	dir2 := initGitProject(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir2, ".husky"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir2, "config", "core.hooksPath", ".husky"); err != nil {
		t.Fatal(err)
	}
	var out2 bytes.Buffer
	if err := Run(ctx, git, Options{
		Target:    dir2,
		WithHooks: true,
		NoCommit:  true,
		Stdout:    &out2,
		Stderr:    &out2,
	}); err != nil {
		t.Fatalf("Run with core.hooksPath failed: %v", err)
	}
	got2 := out2.String()
	if !strings.Contains(got2, "core.hooksPath=.husky") {
		t.Fatalf("expected core.hooksPath=.husky warning, got:\n%s", got2)
	}
}

func TestPrintOptionalHintsProjectInitEmbeddedAndHookCandidates(t *testing.T) {
	git := core.NewExecGitRunner()
	ctx := t.Context()

	// Normal project with hook candidates and no ARCHITECTURE.md.
	dir := initGitProject(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, ".husky"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".husky", "pre-commit"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "buf.yaml"), []byte("version: v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, NoCommit: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"$project-init",
		"cp docs/agent-workflow/ARCHITECTURE-TEMPLATE.md ARCHITECTURE.md",
		".husky/pre-commit",
		"buf.yaml",
		"docs/plugins-and-hooks.md",
		"yah gates install-hooks",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in hints, got:\n%s", want, got)
		}
	}

	// Suppresses hook candidates when .yah.json already configures hooks.
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"hooks":{"validate_done":[{"command":"echo ok"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	PrintOptionalHints(ctx, git, dir, false, false, &out)
	if strings.Contains(out.String(), "кандидаты проектных hooks") {
		t.Fatalf("expected hook candidates hint suppressed when hooks configured, got:\n%s", out.String())
	}

	// SkipHints suppresses hints in Run.
	out.Reset()
	if err := Run(ctx, git, Options{Target: dir, NoCommit: true, SkipHints: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("Run with SkipHints failed: %v", err)
	}
	if strings.Contains(out.String(), "Опциональные настройки") {
		t.Fatalf("expected no hints when SkipHints=true, got:\n%s", out.String())
	}
}

func TestInstallUnificationAndNonInteractiveDefaults(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// 1. Clean repo: Run without WithHooks must not install hooks, must not set config_version or routine_checks,
	// and must print hints strictly after the single autocommit.
	dir := initGitProject(t, filepath.Join(t.TempDir(), "clean"))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("Run clean failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".yah.json")); !os.IsNotExist(err) {
		t.Fatalf("expected non-interactive Run not to create .yah.json, but it exists")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "pre-commit")); !os.IsNotExist(err) {
		t.Fatalf("expected non-interactive Run without WithHooks not to install git hooks")
	}
	outStr := out.String()
	commitIdx := strings.Index(outStr, "Автокоммит —")
	hintsIdx := strings.Index(outStr, "Опциональные настройки для этого проекта:")
	if commitIdx < 0 || hintsIdx < 0 || commitIdx >= hintsIdx {
		t.Fatalf("expected autocommit before hints, got:\n%s", outStr)
	}

	// 2. Re-running Run updates managed AGENTS.md block while preserving user text,
	// and updates already-installed managed hooks even without WithHooks.
	agentsPath := filepath.Join(dir, "AGENTS.md")
	customAgents := "# User Header\n\n" + AgentsStartMarker + "\nold\n" + AgentsEndMarker + "\n# User Footer\n"
	if err := os.WriteFile(agentsPath, []byte(customAgents), 0o644); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hookPath, []byte("#!/usr/bin/env bash\n# yah-git-guardrail\nold body\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Run(ctx, git, Options{Target: dir, NoCommit: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("Run re-install failed: %v", err)
	}
	gotAgents, _ := os.ReadFile(agentsPath)
	if !strings.HasPrefix(string(gotAgents), "# User Header\n\n") || !strings.HasSuffix(string(gotAgents), "\n# User Footer\n") {
		t.Fatalf("outer AGENTS.md text was modified: %q", string(gotAgents))
	}
	if strings.Contains(string(gotAgents), "\nold\n") {
		t.Fatalf("AGENTS.md managed block was not updated: %q", string(gotAgents))
	}
	gotHook, _ := os.ReadFile(hookPath)
	if strings.Contains(string(gotHook), "old body") || !strings.Contains(string(gotHook), "# yah-git-guardrail") {
		t.Fatalf("managed hook was not upgraded on re-run without WithHooks: %q", string(gotHook))
	}

	// 3. Non-git directory with WithHooks: true must not fail.
	nonGitDir := t.TempDir()
	out.Reset()
	if err := Run(ctx, git, Options{Target: nonGitDir, WithHooks: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("Run outside git repo failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nonGitDir, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md in non-git dir: %v", err)
	}
}

func TestApplySyncUpgradeLegacyConfigAndRuntimeFields(t *testing.T) {
	dir := t.TempDir()
	legacyDir := filepath.Join(dir, "docs", "agent-workflow")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(legacyDir, "config.json")
	if err := os.WriteFile(legacyPath, []byte(`{"custom_field":"keep","timeout_seconds":90}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ApplySyncUpgrade(dir, SyncUpgradeInput{
		Runtime: "orca",
		RoleModels: map[string][]core.RoleModelConfig{
			"builder": {{Model: "test-model"}},
		},
		RuntimeModels: map[string]core.RuntimeModelConfig{"codex": {Model: "gpt-5"}},
		ConfigVersion: 1,
	})
	if err != nil {
		t.Fatalf("ApplySyncUpgrade failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".yah.json")); !os.IsNotExist(err) {
		t.Fatalf("expected ApplySyncUpgrade not to create shadowing .yah.json when docs/agent-workflow/config.json exists")
	}
	if len(res.RootTouched) != 1 || res.RootTouched[0] != "docs/agent-workflow/config.json" {
		t.Fatalf("RootTouched = %v, want [docs/agent-workflow/config.json]", res.RootTouched)
	}
	data, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{`"custom_field": "keep"`, `"runtime": "orca"`, `"role_models"`, `"runtime_models"`, `"config_version": 1`} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %s in legacy config, got:\n%s", want, s)
		}
	}

	gotCLIs := DetectCouncilCLIs(func(bin string) (string, error) {
		if bin == "agy" || bin == "codex" {
			return "/usr/bin/" + bin, nil
		}
		return "", os.ErrNotExist
	})
	if len(gotCLIs) != 2 || gotCLIs[0] != "codex" || gotCLIs[1] != "antigravity" {
		t.Fatalf("DetectCouncilCLIs = %v, want [codex antigravity]", gotCLIs)
	}

	t.Setenv("YAH_AGY_BIN", "/custom/bin/agy-dev")
	gotEnvCLIs := DetectCouncilCLIs(func(bin string) (string, error) {
		if bin == "/custom/bin/agy-dev" {
			return bin, nil
		}
		return "", os.ErrNotExist
	})
	if len(gotEnvCLIs) != 1 || gotEnvCLIs[0] != "antigravity" {
		t.Fatalf("DetectCouncilCLIs with YAH_AGY_BIN = %v, want [antigravity]", gotEnvCLIs)
	}
}

func TestApplyBaseLayerGitignoreResearchDir(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// 1. Single-repo: dry-run does not create .gitignore, real run adds .yah/research/ and RootTouched, second run does not touch .gitignore.
	singleDir := initGitProject(t, filepath.Join(t.TempDir(), "single"))
	var dryBuf bytes.Buffer
	resDry, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{Target: singleDir, DryRun: true, Stdout: &dryBuf})
	if err != nil {
		t.Fatalf("single dry-run failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(singleDir, ".gitignore")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not create .gitignore")
	}
	if len(resDry.RootTouched) != 0 {
		t.Fatalf("dry-run RootTouched = %v, want empty", resDry.RootTouched)
	}

	var runBuf bytes.Buffer
	res1, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{Target: singleDir, Stdout: &runBuf})
	if err != nil {
		t.Fatalf("single ApplyBaseLayer failed: %v", err)
	}
	giData, err := os.ReadFile(filepath.Join(singleDir, ".gitignore"))
	if err != nil || !strings.Contains(string(giData), core.ResearchGitignoreEntry) {
		t.Fatalf("expected %q in .gitignore, err=%v data=%q", core.ResearchGitignoreEntry, err, string(giData))
	}
	foundGI := false
	for _, p := range res1.RootTouched {
		if p == ".gitignore" {
			foundGI = true
		}
	}
	if !foundGI {
		t.Fatalf("expected .gitignore in RootTouched, got %v", res1.RootTouched)
	}

	// Second run: .gitignore must NOT be in RootTouched.
	res2, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{Target: singleDir, Stdout: &runBuf})
	if err != nil {
		t.Fatalf("second ApplyBaseLayer failed: %v", err)
	}
	for _, p := range res2.RootTouched {
		if p == ".gitignore" {
			t.Fatalf("did not expect .gitignore in RootTouched on idempotent rerun: %v", res2.RootTouched)
		}
	}

	// .yah/slop.json remains trackable by git (not ignored by .yah/research/).
	slopPath := filepath.Join(singleDir, ".yah", "slop.json")
	_ = os.MkdirAll(filepath.Dir(slopPath), 0o755)
	_ = os.WriteFile(slopPath, []byte("{}\n"), 0o644)
	resFile := filepath.Join(singleDir, core.ResearchDirRel, "note.md")
	_ = os.MkdirAll(filepath.Dir(resFile), 0o755)
	_ = os.WriteFile(resFile, []byte("# note\n"), 0o644)
	status, err := core.StatusPaths(ctx, git, singleDir)
	if err != nil {
		t.Fatal(err)
	}
	hasSlop := false
	for _, p := range status {
		if p == ".yah/slop.json" {
			hasSlop = true
		}
		if strings.HasPrefix(p, core.ResearchDirRel) {
			t.Fatalf("expected %s to be gitignored, got status %v", p, status)
		}
	}
	if !hasSlop {
		t.Fatalf("expected .yah/slop.json to remain tracked/unignored, status=%v", status)
	}

	// 2. selfHost: .gitignore is not touched even if missing.
	selfDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(selfDir, "internal", "templates", "files"), 0o755)
	_ = os.WriteFile(filepath.Join(selfDir, "internal", "templates", "files", "AGENTS.md"), []byte("# self\n"), 0o644)
	_ = os.WriteFile(filepath.Join(selfDir, "go.mod"), []byte("module yah\n"), 0o644)
	if _, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{Target: selfDir, Stdout: &runBuf}); err != nil {
		t.Fatalf("selfHost ApplyBaseLayer failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(selfDir, ".gitignore")); !os.IsNotExist(err) {
		t.Fatal("selfHost must not create or touch .gitignore")
	}

	// 3. Multi-repo workspace init adds repos/, workspace.local.json, and .yah/research/.
	wsDir := initGitProject(t, filepath.Join(t.TempDir(), "ws"))
	if err := Run(ctx, git, Options{Target: wsDir, WorkspaceMode: true, NoCommit: true, SkipHints: true, Stdout: &runBuf, Stderr: &runBuf}); err != nil {
		t.Fatalf("Run WorkspaceMode failed: %v", err)
	}
	wsGI, err := os.ReadFile(filepath.Join(wsDir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"repos/", "workspace.local.json", core.ResearchGitignoreEntry} {
		if !strings.Contains(string(wsGI), want) {
			t.Fatalf("expected %q in workspace .gitignore, got:\n%s", want, string(wsGI))
		}
	}
}
