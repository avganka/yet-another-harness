package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/installer"
)

func TestCmdInstallFlagsDiagnosticsAndSyncCompat(t *testing.T) {
	ctx := t.Context()

	// 1. Deleted --git-flow flag returns diagnostic hint.
	for _, args := range [][]string{
		{"--git-flow", "release"},
		{"--git-flow=trunk"},
	} {
		err := cmdInstall(ctx, args)
		if err == nil || !strings.Contains(err.Error(), "Флаг --git-flow удалён") {
			t.Fatalf("cmdInstall(%v) = %v, want --git-flow removal hint", args, err)
		}
	}

	// 2. Legacy workspace flags keep pointing to `yah workspace ...`.
	for _, flag := range []string{"--register", "--unregister", "--migrate-from", "--sync", "--list", "--status"} {
		err := cmdInstall(ctx, []string{flag})
		if err == nil || !strings.Contains(err.Error(), "yah workspace") {
			t.Fatalf("cmdInstall(%s) = %v, want yah workspace redirect", flag, err)
		}
	}

	// 3. Clean git repo with --dry-run creates nothing.
	git := core.NewExecGitRunner()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmdInstall(ctx, []string{dir, "--dry-run"}); err != nil {
		t.Fatalf("cmdInstall --dry-run failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("--dry-run must not create AGENTS.md")
	}

	// 4. Non-interactive --yes installs templates, does not write .yah.json, and is compatible with cmdSync.
	if err := cmdInstall(ctx, []string{dir, "--yes"}); err != nil {
		t.Fatalf("cmdInstall --yes failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatalf("cmdInstall --yes missing AGENTS.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".yah.json")); !os.IsNotExist(err) {
		t.Fatalf("cmdInstall --yes must not create .yah.json")
	}
	// Update AGENTS.md managed block on cmdSync --yes.
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("# Keep\n"+installer.AgentsStartMarker+"\nstale\n"+installer.AgentsEndMarker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdSync(ctx, []string{dir, "--yes", "--no-commit"}); err != nil {
		t.Fatalf("cmdSync --yes failed: %v", err)
	}
	got, _ := os.ReadFile(agentsPath)
	if !strings.HasPrefix(string(got), "# Keep\n") || strings.Contains(string(got), "\nstale\n") {
		t.Fatalf("cmdSync did not update managed block cleanly: %q", string(got))
	}

	// 5. Non-git directory with --yes --with-hooks --no-commit does not fail.
	nonGit := t.TempDir()
	if err := cmdInstall(ctx, []string{nonGit, "--yes", "--with-hooks", "--no-commit"}); err != nil {
		t.Fatalf("cmdInstall outside git failed: %v", err)
	}

	// 6. --yes must NOT create .claude/settings.json, while --with-claude-hook does (and respects --dry-run).
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("cmdInstall --yes must not create .claude/settings.json")
	}
	if err := cmdInstall(ctx, []string{dir, "--with-claude-hook", "--dry-run"}); err != nil {
		t.Fatalf("cmdInstall --with-claude-hook --dry-run failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("cmdInstall --with-claude-hook --dry-run must not create .claude/settings.json")
	}
	if err := cmdInstall(ctx, []string{dir, "--with-claude-hook", "--no-commit"}); err != nil {
		t.Fatalf("cmdInstall --with-claude-hook failed: %v", err)
	}
	if st, err := installer.InspectClaudeSessionStartHook(dir); err != nil || st != installer.ClaudeHookConnected {
		t.Fatalf("expected ClaudeHookConnected after --with-claude-hook, got %q err=%v", st, err)
	}
}
