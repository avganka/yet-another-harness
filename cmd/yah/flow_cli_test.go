package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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

func TestRunFlowCleanupFlag(t *testing.T) {
	base := t.TempDir()
	mainDir := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, mainDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(mainDir, "a.txt"), []byte("x\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, ".yah.json"), []byte(`{"git":{"finish_mode":"local-merge","commit_artifacts":"never"}}`), 0o644)
	_, _ = git.Run(ctx, mainDir, "add", ".")
	_, _ = git.Run(ctx, mainDir, "commit", "-m", "init")
	baseSHA, _ := git.Run(ctx, mainDir, "rev-parse", "HEAD")

	if _, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/demo", wtDir, baseSHA); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(wtDir, "b.txt"), []byte("y\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "b.txt")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "feat")
	endSHA, _ := git.Run(ctx, wtDir, "rev-parse", "HEAD")

	specDir := filepath.Join(wtDir, "docs", "features", "demo")
	_ = os.MkdirAll(specDir, 0o755)
	spec := "# Spec\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n"
	analysis := "# Analysis\n- Базовый SHA всей фичи — " + baseSHA + "\n"
	impl := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n"
	review := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n- Вердикт — принято\n"
	_ = os.WriteFile(filepath.Join(specDir, "spec.md"), []byte(spec), 0o644)
	_ = os.WriteFile(filepath.Join(specDir, "analysis.md"), []byte(analysis), 0o644)
	_ = os.WriteFile(filepath.Join(specDir, "implementation.md"), []byte(impl), 0o644)
	_ = os.WriteFile(filepath.Join(specDir, "review.md"), []byte(review), 0o644)

	store := core.NewFileStateStore(git)
	if err := store.WithLock(ctx, wtDir, "demo", func(s *core.FlowState, save func(string) error) error {
		s.Spec = core.BytesDigest([]byte(spec))
		s.Implementation = core.BytesDigest([]byte(impl))
		s.Report = core.BytesDigest([]byte(review))
		s.Rev = "1"
		s.End = endSHA
		s.Approved = endSHA
		return save("accepted")
	}); err != nil {
		t.Fatal(err)
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(wtDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// 1. --cleanup with action != finish returns ExitError (1).
	if code := run([]string{"flow", "demo", "status", "--cleanup"}); code != core.ExitError {
		t.Fatalf("expected ExitError for status --cleanup, got %d", code)
	}

	// 2. --cleanup with finish_mode != local-merge returns ExitError (1).
	_ = os.WriteFile(filepath.Join(wtDir, ".yah.json"), []byte(`{"git":{"finish_mode":"manual","commit_artifacts":"never"}}`), 0o644)
	if code := run([]string{"flow", "demo", "finish", "deadbeef", "--cleanup", "--runtime", "manual"}); code != core.ExitError {
		t.Fatalf("expected ExitError for finish --cleanup in manual mode, got %d", code)
	}

	// 3. Restore local-merge + commit_artifacts=never, add ignored file to test exit 1 on partial cleanup failure.
	_, _ = git.Run(ctx, wtDir, "checkout", "--", ".yah.json")
	commonDir, _ := core.GitCommonDir(ctx, git, wtDir)
	_ = os.MkdirAll(filepath.Join(commonDir, "info"), 0o755)
	_ = os.WriteFile(filepath.Join(commonDir, "info", "exclude"), []byte("keep.local\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wtDir, "keep.local"), []byte("x\n"), 0o644)

	// Get fingerprint using yah flow demo finish-plan --runtime manual.
	captureRun := func(args []string) (int, string) {
		origOut := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		code := run(args)
		_ = w.Close()
		os.Stdout = origOut
		var buf [64 * 1024]byte
		n, _ := r.Read(buf[:])
		_ = r.Close()
		return code, string(buf[:n])
	}
	code, fpOut := captureRun([]string{"flow", "demo", "finish-plan", "--runtime", "manual"})
	if code != core.ExitOK {
		t.Fatalf("expected ExitOK for finish-plan, got %d (%s)", code, fpOut)
	}
	var planMap map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(fpOut)), &planMap); err != nil {
		t.Fatalf("unmarshal finish-plan: %v (%s)", err, fpOut)
	}
	fp, _ := planMap["fingerprint"].(string)
	if fp == "" {
		t.Fatalf("empty fingerprint in %s", fpOut)
	}

	// 4. finish --cleanup with ignored file -> ExitError (1), stage=merged, cleanup_error in stdout.
	code, finishOut := captureRun([]string{"flow", "demo", "finish", fp, "--cleanup", "--runtime", "manual"})
	if code != core.ExitError {
		t.Fatalf("expected ExitError (1) on partial cleanup failure, got %d (%s)", code, finishOut)
	}
	lines := strings.Split(strings.TrimSpace(finishOut), "\n")
	var mergedMap map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &mergedMap); err != nil {
		t.Fatalf("unmarshal finish --cleanup: %v (%s)", err, finishOut)
	}
	if mergedMap["cleanup_error"] == nil || mergedMap["commit"] == nil {
		t.Fatalf("expected commit and cleanup_error in %#v", mergedMap)
	}
	commitSHA, _ := mergedMap["commit"].(string)

	// Remove ignored file and recover with cleanup -> ExitOK (0).
	_ = os.Remove(filepath.Join(wtDir, "keep.local"))
	if code := run([]string{"flow", "demo", "cleanup", commitSHA, "--runtime", "manual"}); code != core.ExitOK {
		t.Fatalf("expected ExitOK (0) on recovery cleanup, got %d", code)
	}
	if err := os.Chdir(mainDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wtDir); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, stat err=%v", err)
	}
}
