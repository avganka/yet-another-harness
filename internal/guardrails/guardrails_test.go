package guardrails

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func initTestRepo(t *testing.T, branch string) (string, core.GitRunner) {
	t.Helper()
	dir := t.TempDir()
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
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	return dir, git
}

func TestGuardrailsBlockMainAndReviewingAndPreserveCustom(t *testing.T) {
	dir, git := initTestRepo(t, "main")
	ctx := context.Background()

	// Pre-create a custom pre-push hook to ensure it is preserved.
	commonDir, err := core.GitCommonDir(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	customPush := filepath.Join(commonDir, "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(customPush), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customPush, []byte("#!/usr/bin/env bash\necho custom\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Install(ctx, git, dir, []string{"develop"})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res["pre-commit"] != "installed" {
		t.Fatalf("expected pre-commit installed, got %v", res)
	}
	if !strings.HasPrefix(res["pre-push"], "skipped") {
		t.Fatalf("expected custom pre-push skipped, got %v", res)
	}

	// Direct commit on main must fail.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "add", "a.txt")
	if _, _, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "blocked"); code == 0 {
		t.Fatalf("expected commit on main to be blocked")
	}
	// Bypass via AGENT_FLOW_ALLOW_MAIN_COMMIT=1 works.
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, []string{"AGENT_FLOW_ALLOW_MAIN_COMMIT=1"}, "", "commit", "-m", "allowed"); code != 0 {
		t.Fatalf("expected commit with AGENT_FLOW_ALLOW_MAIN_COMMIT=1 to pass, stderr=%s", stderr)
	}

	// Feature branch allows commits normally...
	if _, err := git.Run(ctx, dir, "checkout", "-b", "feature/demo"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "add", "b.txt")
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "feature commit"); code != 0 {
		t.Fatalf("expected feature commit to succeed, stderr=%s", stderr)
	}

	// ...until an active orca state is in "reviewing" stage!
	gitDir, err := git.Run(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(gitDir, "agent-flow-demo.json")
	if err := os.WriteFile(stateFile, []byte(`{"stage":"reviewing","fixes":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "add", "c.txt")
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "during review"); code == 0 {
		t.Fatalf("expected commit during reviewing stage to be blocked")
	} else if !strings.Contains(stderr, "reviewing") {
		t.Fatalf("expected reviewing error message, got: %s", stderr)
	}
	// Bypass via AGENT_FLOW_ALLOW_REVIEW_COMMIT=1 works.
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, []string{"AGENT_FLOW_ALLOW_REVIEW_COMMIT=1"}, "", "commit", "-m", "override"); code != 0 {
		t.Fatalf("expected commit with AGENT_FLOW_ALLOW_REVIEW_COMMIT=1 to succeed, stderr=%s", stderr)
	}

	// Uninstall removes only managed pre-commit, keeps custom pre-push.
	unres, err := Uninstall(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	if unres["pre-commit"] != "removed" || !strings.HasPrefix(unres["pre-push"], "skipped") {
		t.Fatalf("unexpected uninstall result: %v", unres)
	}
}
