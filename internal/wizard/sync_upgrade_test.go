package wizard

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/installer"
)

func TestRunSyncUpgradeFullFlowAndEmbeddedCleanup(t *testing.T) {
	dir := t.TempDir()
	git := core.NewExecGitRunner()
	ctx := context.Background()
	if _, err := git.Run(ctx, dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "config", "user.name", "Test User"); err != nil {
		t.Fatal(err)
	}

	var installBuf bytes.Buffer
	if err := installer.Run(ctx, git, installer.Options{Target: dir, NoCommit: true, Stdout: &installBuf, Stderr: &installBuf}); err != nil {
		t.Fatal(err)
	}
	// Add go.mod so DetectRoutineChecks finds a command.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Modify one managed file and add a custom skill so EmbeddedCleanupCommand excludes them.
	if err := os.WriteFile(filepath.Join(dir, "docs", "agent-workflow", "roles.md"), []byte("custom modified roles\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".agents", "skills", "custom-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agents", "skills", "custom-skill", "SKILL.md"), []byte("custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Inputs:
	// 1. gitflow: "1" (trunk), ticket: "n"
	// 2. council: "1" (enable)
	// 3. embedded_docs: "2" (true)
	// 4. routine_checks: "1" (yes)
	input := strings.NewReader("1\nn\n1\n2\n1\n")
	var out, errOut bytes.Buffer
	rep, err := RunSyncUpgrade(ctx, SyncUpgradeOptions{
		Target: dir,
		In:     input,
		Out:    &out,
		Err:    &errOut,
		Git:    git,
		LookPath: func(name string) (string, error) {
			if name == "claude" || name == "codex" {
				return "/usr/local/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
	})
	if err != nil {
		t.Fatalf("RunSyncUpgrade failed: %v", err)
	}
	if !rep.CompletedAll || len(rep.SkippedSteps) != 0 {
		t.Fatalf("expected CompletedAll=true and 0 skipped, got %+v", rep)
	}

	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("expected config_version=%d, got %d", core.CurrentConfigVersion, cfg.ConfigVersion)
	}
	if !cfg.EmbeddedDocs || cfg.Council == nil || len(cfg.Council.Members) != 2 || len(cfg.RoutineChecks) == 0 || cfg.Git == nil || cfg.Git.DefaultBranch != "main" {
		t.Fatalf("unexpected upgraded config: %+v", cfg)
	}

	// AGENTS.md managed block updated to embedded_docs entrypoint.
	agBytes, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if !strings.Contains(string(agBytes), "yah doc orchestrator") {
		t.Fatalf("expected AGENTS.md updated to yah doc entrypoint, got:\n%s", string(agBytes))
	}

	// Cleanup command uses git rm, includes unmodified files, excludes modified roles.md and custom-skill.
	if !strings.HasPrefix(rep.EmbeddedCleanupCmd, "git rm -- ") {
		t.Fatalf("expected git rm cleanup command, got: %q", rep.EmbeddedCleanupCmd)
	}
	if strings.Contains(rep.EmbeddedCleanupCmd, "roles.md") || strings.Contains(rep.EmbeddedCleanupCmd, "custom-skill") || strings.Contains(rep.EmbeddedCleanupCmd, "AGENTS.md") {
		t.Fatalf("cleanup command must exclude modified/custom/AGENTS.md files, got: %s", rep.EmbeddedCleanupCmd)
	}
	if !strings.Contains(rep.EmbeddedCleanupCmd, "ADR-FORMAT.md") {
		t.Fatalf("cleanup command should include unmodified ADR-FORMAT.md, got: %s", rep.EmbeddedCleanupCmd)
	}

	// Idempotent: second RunSyncUpgrade should have no pending steps.
	out.Reset()
	rep2, err := RunSyncUpgrade(ctx, SyncUpgradeOptions{
		Target: dir,
		In:     strings.NewReader(""),
		Out:    &out,
		Err:    &errOut,
		Git:    git,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep2.RootTouched) != 0 {
		t.Fatalf("expected no changes on second RunSyncUpgrade, got: %+v", rep2)
	}
}

func TestRunSyncUpgradeMultiRepoAndPartialSkip(t *testing.T) {
	wsDir := t.TempDir()
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, repo := range []string{wsDir, filepath.Join(wsDir, "repos", "api")} {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, repo, "init", "-b", "main"); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, repo, "config", "user.email", "test@example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, repo, "config", "user.name", "Test User"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(`{"repos":{"api":{"path":"repos/api","kind":"backend"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".yah.json"), []byte(`{"packs":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Inputs:
	// 1. gitflow: "1" (trunk), ticket: "n", per-service overrides: "y", api: "3" (release)
	// 2. council: skipped because LookPath finds < 2 CLIs
	// 3. embedded_docs: "3" (Skip later)
	input := strings.NewReader("1\nn\ny\n3\n3\n")
	var out, errOut bytes.Buffer
	rep, err := RunSyncUpgrade(ctx, SyncUpgradeOptions{
		Target: wsDir,
		In:     input,
		Out:    &out,
		Err:    &errOut,
		Git:    git,
		LookPath: func(name string) (string, error) {
			if name == "claude" {
				return "/usr/local/bin/claude", nil
			}
			return "", os.ErrNotExist
		},
	})
	if err != nil {
		t.Fatalf("RunSyncUpgrade failed: %v", err)
	}
	if rep.CompletedAll {
		t.Fatalf("expected CompletedAll=false when embedded_docs skipped")
	}
	if len(rep.SkippedSteps) != 1 || rep.SkippedSteps[0].ID != "embedded_docs" {
		t.Fatalf("expected embedded_docs in SkippedSteps, got: %+v", rep.SkippedSteps)
	}
	if len(rep.ServiceGitReminders) == 0 {
		t.Fatalf("expected service git reminder for repos/api/.yah.json")
	}

	// Root config_version must remain 0, while root git.branches was saved.
	rootCfg, err := core.LoadGateConfig(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if rootCfg.ConfigVersion != 0 {
		t.Fatalf("expected config_version=0 after partial skip, got %d", rootCfg.ConfigVersion)
	}
	if rootCfg.Git == nil || rootCfg.Git.DefaultBranch != "main" {
		t.Fatalf("expected root git.default_branch=main saved even after later skip, got: %+v", rootCfg.Git)
	}

	// Service api/.yah.json got release branches, and service git status is dirty (not committed by root).
	svcCfg, err := core.LoadGateConfig(filepath.Join(wsDir, "repos", "api"))
	if err != nil {
		t.Fatal(err)
	}
	if svcCfg.Git == nil || svcCfg.Git.Branches["release"].Branch == "" {
		t.Fatalf("expected release branch scheme in repos/api/.yah.json, got: %+v", svcCfg.Git)
	}
}

func TestWriteMergedGateConfigDefaultPlanSetsConfigVersion(t *testing.T) {
	dir := t.TempDir()
	wrote, err := writeMergedGateConfig(&Plan{Target: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Fatalf("expected writeMergedGateConfig to write .yah.json even for default plan")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("expected config_version=%d, got %d", core.CurrentConfigVersion, cfg.ConfigVersion)
	}
}

func TestRunSyncUpgradeTicketEnforcement(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"embedded_docs":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// gitflow: "2" (release), ticket: "y"
	input := strings.NewReader("2\ny\n")
	var out, errOut bytes.Buffer
	rep, err := RunSyncUpgrade(context.Background(), SyncUpgradeOptions{
		Target:   dir,
		In:       input,
		Out:      &out,
		Err:      &errOut,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.CompletedAll {
		t.Fatalf("expected CompletedAll=true")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Git == nil || !cfg.Git.RequireTicketInBranch || !cfg.Git.RequireTicketInCommit || cfg.Git.TicketPattern == "" {
		t.Fatalf("expected ticket enforcement fields in .yah.json, got: %+v", cfg.Git)
	}
}
