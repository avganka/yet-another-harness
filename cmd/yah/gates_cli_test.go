package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestCmdGatesCheck_VerdictPassAndFail(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":["true"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	var checkErr error
	out := captureStdout(t, func() {
		checkErr = cmdGates(ctx, []string{"check"})
	})
	if checkErr != nil {
		t.Fatalf("expected gates check to pass, got %v", checkErr)
	}
	if strings.TrimSpace(out) != "RESULT: PASS" {
		t.Fatalf("expected stdout 'RESULT: PASS', got %q", out)
	}

	// Failing routine_checks should return RESULT: FAIL (...)
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":["echo 'error: boom' >&2; exit 1"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := cmdGates(ctx, []string{"check"})
	if err == nil || !strings.Contains(err.Error(), "RESULT: FAIL (") {
		t.Fatalf("expected RESULT: FAIL on routine_checks failure, got %v", err)
	}
}
