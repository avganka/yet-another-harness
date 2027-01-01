package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"yah/internal/core"
)

func TestRunMapsFlowExitCodes(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte("# Анализ\n\n- Базовый SHA всей фичи — HEAD\n"), 0o644)

	origWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// 0. --help returns ExitOK (0)
	if code := run([]string{"flow", "--help"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK (0) for flow --help, got %d", code)
	}

	// 1. manual runtime with --auto -> ExitError (1)
	if code := run([]string{"flow", "demo", "build", "--auto", "--runtime", "manual"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for manual --auto, got %d", code)
	}
	if code := run([]string{"flow", "demo", "resume", "--runtime", "manual"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for resume without auto, got %d", code)
	}
	if code := run([]string{"flow", "demo", "build", "--auto", "--max-steps", "0"}); code != core.ExitError {
		t.Fatalf("expected ExitError (1) for --max-steps 0, got %d", code)
	}

	git := core.NewExecGitRunner()
	store := core.NewFileStateStore(git)
	ctx := context.Background()
	headSHA, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte("# Анализ\n\n- Базовый SHA всей фичи — "+headSHA+"\n"), 0o644)

	// 2. ExitNeedsHuman (2): repeated_rejection on changes with resume.
	if err := store.WithLock(ctx, dir, "demo", func(s *core.FlowState, save func(string) error) error {
		s.Spec, _, _ = core.FileDigest(filepath.Join(specDir, "spec.md"))
		s.Rev = "1"
		s.End = headSHA
		s.Approved = headSHA
		s.RepeatedRejection = true
		s.Auto = &core.AutoState{Active: false, StopAt: "accepted", MaxWallSeconds: 1800, StepTimeoutSeconds: 900, MaxSteps: 8}
		return save("changes")
	}); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"flow", "demo", "resume", "--runtime", "codex"}); code != core.ExitNeedsHuman {
		t.Fatalf("expected ExitNeedsHuman (2) on repeated_rejection, got %d", code)
	}

	// 3. ExitBlockedOrLimit (3): limit stage on resume.
	if err := store.WithLock(ctx, dir, "demo", func(s *core.FlowState, save func(string) error) error {
		return save("limit")
	}); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"flow", "demo", "resume", "--runtime", "codex"}); code != core.ExitBlockedOrLimit {
		t.Fatalf("expected ExitBlockedOrLimit (3) on limit stage, got %d", code)
	}

	// 4. ExitSessionOccupied (4): run.lock held by another process.
	lockPath, err := store.RunLockPath(ctx, dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte("# Анализ\n\n- Базовый SHA всей фичи — "+headSHA+"\n"), 0o644)
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte("# Анализ\n\n- Базовый SHA всей фичи — "+headSHA+"\n"), 0o644)
	if err := core.FlockTryExclusive(lf); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"flow", "demo", "resume", "--runtime", "codex"}); code != core.ExitSessionOccupied {
		_ = core.FlockUnlock(lf)
		_ = lf.Close()
		t.Fatalf("expected ExitSessionOccupied (4) when run.lock busy, got %d", code)
	}
	_ = core.FlockUnlock(lf)
	_ = lf.Close()

	// 5. ExitBudgetExceeded (5): headless CLI hits step_timeout on DispatchRole.
	if runtime.GOOS != "windows" {
		implPath := filepath.Join(specDir, "implementation.md")
		revPath := filepath.Join(specDir, "review.md")
		_ = os.WriteFile(implPath, []byte("# Реализация\n\n- Состояние — готова к ревью\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — "+headSHA+"\n- Итоговый SHA кода — "+headSHA+"\n"), 0o644)
		_ = os.WriteFile(revPath, []byte("# Ревью\n\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — "+headSHA+"\n- Итоговый SHA кода — "+headSHA+"\n- Вердикт — нужны правки\n\n## Spec\n\n- spec.md:9 — fix\n- Итог Spec — нужны правки\n\n## Standards\n\n- Итог Standards — ok\n"), 0o644)
		implDig, _, _ := core.FileDigest(implPath)
		revDig, _, _ := core.FileDigest(revPath)
		if err := store.WithLock(ctx, dir, "demo", func(s *core.FlowState, save func(string) error) error {
			s.RepeatedRejection = false
			s.Implementation = implDig
			s.Report = revDig
			return save("changes")
		}); err != nil {
			t.Fatal(err)
		}
		binDir := t.TempDir()
		codexStub := filepath.Join(binDir, "codex")
		if err := os.WriteFile(codexStub, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if code := run([]string{"flow", "demo", "resume", "--runtime", "codex", "--step-timeout", "1s"}); code != core.ExitBudgetExceeded {
			t.Fatalf("expected ExitBudgetExceeded (5) on step_timeout, got %d", code)
		}
	}
}

func TestRunFlowReorient(t *testing.T) {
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
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// 1. --reorient with non-status action returns ExitError.
	if code := run([]string{"flow", "demo", "build", "--reorient"}); code != core.ExitError {
		t.Fatalf("expected ExitError for build --reorient, got %d", code)
	}

	// 2. status --reorient with no active feature silently exits 0.
	if code := run([]string{"flow", "status", "--reorient"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK for status --reorient with no active feature, got %d", code)
	}

	// 3. explicit slug status --reorient exits 0 even in stage new.
	if code := run([]string{"flow", "demo", "status", "--reorient"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK for explicit demo status --reorient, got %d", code)
	}

	// 4. regular status without --reorient still works.
	if code := run([]string{"flow", "demo", "status"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK for regular status, got %d", code)
	}
}
