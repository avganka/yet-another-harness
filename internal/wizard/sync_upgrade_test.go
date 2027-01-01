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

func TestRunSyncUpgradeFullFlow(t *testing.T) {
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

	// Inputs:
	// 1. gitflow: "1" (trunk), ticket: "n"
	// 2. council: "1" (enable)
	// 3. routine_checks: "1" (yes)
	input := strings.NewReader("1\nn\n1\n1\n")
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
	if cfg.Council == nil || len(cfg.Council.Members) != 2 || len(cfg.RoutineChecks) == 0 || cfg.Git == nil || cfg.Git.DefaultBranch != "main" {
		t.Fatalf("unexpected upgraded config: %+v", cfg)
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
	// 1. gitflow: "5" (Skip later)
	input := strings.NewReader("5\n")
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
		t.Fatalf("expected CompletedAll=false when gitflow skipped")
	}
	if len(rep.SkippedSteps) != 1 || rep.SkippedSteps[0].ID != installer.StepIDGitFlow {
		t.Fatalf("expected gitflow in SkippedSteps, got: %+v", rep.SkippedSteps)
	}

	// Root config_version must remain 0 when a step was skipped.
	rootCfg, err := core.LoadGateConfig(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if rootCfg.ConfigVersion != 0 {
		t.Fatalf("expected config_version=0 after partial skip, got %d", rootCfg.ConfigVersion)
	}
}

func TestRunSyncUpgradeMultiRepoServiceOverrides(t *testing.T) {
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

	// 1. gitflow: "1" (trunk), ticket: "n", per-service overrides: "y", api: "3" (release)
	input := strings.NewReader("1\nn\ny\n3\n")
	var out, errOut bytes.Buffer
	rep, err := RunSyncUpgrade(ctx, SyncUpgradeOptions{
		Target:   wsDir,
		In:       input,
		Out:      &out,
		Err:      &errOut,
		Git:      git,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	})
	if err != nil {
		t.Fatalf("RunSyncUpgrade failed: %v", err)
	}
	if !rep.CompletedAll {
		t.Fatalf("expected CompletedAll=true, got %+v", rep)
	}
	if len(rep.ServiceGitReminders) == 0 {
		t.Fatalf("expected service git reminder for repos/api/.yah.json")
	}

	rootCfg, err := core.LoadGateConfig(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if rootCfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("expected config_version=%d, got %d", core.CurrentConfigVersion, rootCfg.ConfigVersion)
	}
	if rootCfg.Git == nil || rootCfg.Git.DefaultBranch != "main" {
		t.Fatalf("expected root git.default_branch=main, got: %+v", rootCfg.Git)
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

func TestRunSyncUpgradeTicketEnforcement(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{}`), 0o644); err != nil {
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
