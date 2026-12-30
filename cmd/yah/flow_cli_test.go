package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"yah/internal/core"
)

func TestRunMapsFlowExitCodes(t *testing.T) {
	// Test manual --auto exit code (1) end-to-end via run() in a temp git repo.
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644)
	for _, args := range [][]string{
		{"add", "."},
		{"commit", "-m", "init"},
		{"checkout", "-b", "feature/demo"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	specDir := filepath.Join(dir, "docs", "features", "demo")
	_ = os.MkdirAll(specDir, 0o755)
	_ = os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("# Спецификация\n\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n\n- [ ] ok\n"), 0o644)

	origWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// 1. manual runtime with --auto -> ExitError (1)
	if code := run([]string{"flow", "demo", "build", "--auto", "--runtime", "manual"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for manual --auto, got %d", code)
	}

	// 2. resume without prior auto state -> ExitError (1)
	if code := run([]string{"flow", "demo", "resume", "--runtime", "manual"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for resume without auto, got %d", code)
	}

	// 3. invalid --max-steps -> ExitError (1)
	if code := run([]string{"flow", "demo", "build", "--auto", "--max-steps", "0"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for --max-steps 0, got %d", code)
	}

	// 4. --help returns 0
	if code := run([]string{"flow", "--help"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK (0) for flow --help, got %d", code)
	}
}
