package guardrails

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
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
	// Bypass via YAH_ALLOW_MAIN_COMMIT=1 works.
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", "commit", "-m", "allowed"); code != 0 {
		t.Fatalf("expected commit with YAH_ALLOW_MAIN_COMMIT=1 to pass, stderr=%s", stderr)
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
	stateFile := filepath.Join(gitDir, "yah-demo.json")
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
	// Bypass via YAH_ALLOW_REVIEW_COMMIT=1 works.
	if _, stderr, code, _ := git.RunWithEnv(ctx, dir, []string{"YAH_ALLOW_REVIEW_COMMIT=1"}, "", "commit", "-m", "override"); code != 0 {
		t.Fatalf("expected commit with YAH_ALLOW_REVIEW_COMMIT=1 to succeed, stderr=%s", stderr)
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

func TestGuardrailsWorktreeDetachedHeadAndMultiRepoReviewing(t *testing.T) {
	ctx := context.Background()
	wsMain, git := initTestRepo(t, "main")
	if err := os.WriteFile(filepath.Join(wsMain, "workspace.json"), []byte(`{"repos_dir":"repos","repos":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, wsMain, "add", "workspace.json")
	_, _ = git.Run(ctx, wsMain, "commit", "-m", "add workspace.json")

	// Create a workspace feature worktree (where .git is a gitdir file, not a directory).
	wsWT := filepath.Join(t.TempDir(), "ws-wt")
	if _, err := git.Run(ctx, wsMain, "worktree", "add", "-b", "feature/ws", wsWT); err != nil {
		t.Fatal(err)
	}

	// Create a child repo worktree inside <wsWT>/repos/api.
	childMain, _ := initTestRepo(t, "main")
	if _, err := Install(ctx, git, childMain, nil); err != nil {
		t.Fatal(err)
	}
	childWT := filepath.Join(wsWT, "repos", "api")
	if err := os.MkdirAll(filepath.Dir(childWT), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, childMain, "worktree", "add", "-b", "feature/ws", childWT); err != nil {
		t.Fatal(err)
	}

	// Normal commit inside child worktree succeeds.
	_ = os.WriteFile(filepath.Join(childWT, "ok.txt"), []byte("ok\n"), 0o644)
	_, _ = git.Run(ctx, childWT, "add", "ok.txt")
	if _, stderr, code, _ := git.RunWithEnv(ctx, childWT, nil, "", "commit", "-m", "child feature commit"); code != 0 {
		t.Fatalf("expected child feature commit to pass, stderr=%s", stderr)
	}

	// Put workspace worktree into "reviewing" stage -> child commit must be blocked!
	wsWTGitDir, err := git.Run(ctx, wsWT, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsWTGitDir, "yah-ws.json"), []byte("{\n  \"stage\": \"reviewing\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(childWT, "blocked.txt"), []byte("no\n"), 0o644)
	_, _ = git.Run(ctx, childWT, "add", "blocked.txt")
	if _, stderr, code, _ := git.RunWithEnv(ctx, childWT, nil, "", "commit", "-m", "blocked in review"); code == 0 {
		t.Fatalf("expected child commit during workspace reviewing stage to be blocked")
	} else if !strings.Contains(stderr, "reviewing") {
		t.Fatalf("expected reviewing error message, got: %s", stderr)
	}

	// Detached HEAD in a standalone repo should NOT be falsely blocked as main.
	detRepo, _ := initTestRepo(t, "main")
	if _, err := Install(ctx, git, detRepo, nil); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, detRepo, "checkout", "--detach", "HEAD")
	_ = os.WriteFile(filepath.Join(detRepo, "det.txt"), []byte("detached\n"), 0o644)
	_, _ = git.Run(ctx, detRepo, "add", "det.txt")
	if _, stderr, code, _ := git.RunWithEnv(ctx, detRepo, nil, "", "commit", "-m", "detached commit"); code != 0 {
		t.Fatalf("expected detached HEAD commit to succeed, stderr=%s", stderr)
	}
}

func TestProtectedPushRefs(t *testing.T) {
	t.Setenv("YAH_ALLOW_PUSH", "0")
	for _, ref := range []string{"refs/heads/feature/APP-1", "refs/heads/develop", "refs/heads/release/v1", "refs/tags/demo", "refs/heads/main"} {
		cmd := exec.Command("bash", "-c", PrePushHookForPolicy("feature-only", []string{"develop", "release/*"}))
		cmd.Stdin = strings.NewReader("HEAD 111 " + ref + " 222\n")
		if err := cmd.Run(); (err == nil) != (ref == "refs/heads/feature/APP-1") {
			t.Fatalf("%s: %v", ref, err)
		}
	}
}

func TestConfiguredProtectedBranches(t *testing.T) {
	dir, g := initTestRepo(t, "develop")
	ctx := context.Background()
	t.Setenv("YAH_ALLOW_MAIN_COMMIT", "0")
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"git":{"default_branch":"develop","protected_branches":["release/*"]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, g, dir, nil); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"develop", "release/1", "fix/1"} {
		if branch != "develop" {
			if _, err := g.Run(ctx, dir, "checkout", "-b", branch); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := g.Run(ctx, dir, "commit", "--allow-empty", "-m", "example"); (err == nil) != (branch == "fix/1") {
			t.Fatalf("%s: %v", branch, err)
		}
	}
}

func TestGuardrailsUpgradesLegacyOrcaHooksAndPreservesCustom(t *testing.T) {
	dir, git := initTestRepo(t, "main")
	ctx := context.Background()

	commonDir, err := core.GitCommonDir(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	hooksDir := filepath.Join(commonDir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-commit"), []byte("#!/usr/bin/env bash\n# orca-git-guardrail\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-push"), []byte("#!/usr/bin/env bash\n# agent-flow-git-guardrail\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	isGit, installed, hasLegacy := InspectHooksNoGit(dir)
	if !isGit || installed || !hasLegacy {
		t.Fatalf("expected legacy hooks detected, got isGit=%v installed=%v hasLegacy=%v", isGit, installed, hasLegacy)
	}

	res, err := Install(ctx, git, dir, nil)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res["pre-commit"] != "installed" || res["pre-push"] != "installed" {
		t.Fatalf("expected legacy hooks upgraded to installed, got %v", res)
	}
	isGit, installed, hasLegacy = InspectHooksNoGit(dir)
	if !isGit || !installed || hasLegacy {
		t.Fatalf("expected current hooks after upgrade, got isGit=%v installed=%v hasLegacy=%v", isGit, installed, hasLegacy)
	}
	data, err := os.ReadFile(filepath.Join(hooksDir, "pre-commit"))
	if err != nil || !strings.Contains(string(data), ManagedHookMarker) {
		t.Fatalf("expected yah marker in upgraded pre-commit: %v", err)
	}

	// Uninstall also removes legacy hooks while skipping custom ones.
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-commit"), []byte("#!/usr/bin/env bash\n# orca-git-guardrail\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooksDir, "pre-push"), []byte("#!/usr/bin/env bash\necho user-custom\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unres, err := Uninstall(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	if unres["pre-commit"] != "removed" || !strings.HasPrefix(unres["pre-push"], "skipped") {
		t.Fatalf("unexpected uninstall result: %v", unres)
	}
}

func TestPerRoleHooks(t *testing.T) {
	dir, git := initTestRepo(t, "release/v3")
	g := core.GitConfig{PushPolicy: "deny", Branches: map[string]core.BranchConfig{"release": {Branch: "release/v*", Push: "deny"}, "feature": {Branch: "feature/{slug}", Into: "release", Push: "allow"}}}
	if _, err := InstallConfig(t.Context(), git, dir, g); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(t.Context(), dir, "commit", "--allow-empty", "-m", "blocked"); err == nil {
		t.Fatal("commit allowed")
	}
	for _, branch := range []string{"release/v3", "feature/x", "other"} {
		cmd := exec.Command("bash", filepath.Join(dir, ".git", "hooks", "pre-push"))
		cmd.Stdin = strings.NewReader("HEAD a refs/heads/" + branch + " b\n")
		if (cmd.Run() == nil) != (branch == "feature/x") {
			t.Fatal(branch)
		}
	}

	// Empty stdin lines must be skipped cleanly; wide task branch with push:"allow" cannot bypass GuardedBranches().
	gWide := core.GitConfig{
		DefaultBranch: "main",
		PushPolicy:    "feature-only",
		Branches: map[string]core.BranchConfig{
			"main":    {Tags: "v*"},
			"release": {Branch: "release/v*", Tags: "rc-*", Push: "allow"},
			"feature": {Branch: "{slug}", Into: "main", Push: "allow"},
		},
	}
	if _, err := InstallConfig(t.Context(), git, dir, gWide); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(dir, ".git", "hooks", "pre-push")
	for _, tc := range []struct {
		stdin string
		want  bool
	}{
		{"\n\n", true},
		{"HEAD a refs/heads/main b\n", false},
		{"HEAD a refs/heads/release/v1 b\n", true},
		{"HEAD a refs/heads/my-feat b\n", true},
		{"HEAD a refs/tags/v1.0.0 b\n", false},
		{"HEAD a refs/tags/rc-1 b\n", true},
		{"HEAD a refs/tags/other b\n", false},
	} {
		cmd := exec.Command("bash", hookPath)
		cmd.Stdin = strings.NewReader(tc.stdin)
		if got := cmd.Run() == nil; got != tc.want {
			t.Fatalf("stdin %q: got allowed=%v, want %v", tc.stdin, got, tc.want)
		}
	}
}

func TestGuardrailsRespectsCoreHooksPath(t *testing.T) {
	dir, git := initTestRepo(t, "main")
	ctx := context.Background()

	huskyDir := filepath.Join(dir, ".husky")
	if err := os.MkdirAll(huskyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "config", "core.hooksPath", ".husky"); err != nil {
		t.Fatal(err)
	}
	if got := CoreHooksPath(ctx, git, dir); got != ".husky" {
		t.Fatalf("CoreHooksPath(git) = %q, want .husky", got)
	}
	if got := CoreHooksPath(ctx, nil, dir); got != ".husky" {
		t.Fatalf("CoreHooksPath(nil) = %q, want .husky", got)
	}

	// Even if .git/hooks has a stale managed hook, HasManagedHooks must follow core.hooksPath.
	staleHook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(staleHook, []byte("#!/usr/bin/env bash\n"+ManagedHookMarker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if HasManagedHooks(ctx, git, dir) {
		t.Fatalf("HasManagedHooks must be false when core.hooksPath points to .husky without managed hooks")
	}

	res, err := Install(ctx, git, dir, nil)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	wantSkip := "skipped (core.hooksPath=.husky)"
	if res["pre-commit"] != wantSkip || res["pre-push"] != wantSkip {
		t.Fatalf("unexpected Install result with core.hooksPath: %v", res)
	}
	for _, p := range []string{
		filepath.Join(huskyDir, "pre-commit"),
		filepath.Join(huskyDir, "pre-push"),
		filepath.Join(dir, ".git", "hooks", "pre-push"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s not to be created", p)
		}
	}

	// Explicit default .git/hooks is ignored by CoreHooksPath and allows Install.
	if _, err := git.Run(ctx, dir, "config", "core.hooksPath", ".git/hooks"); err != nil {
		t.Fatal(err)
	}
	if got := CoreHooksPath(ctx, git, dir); got != "" {
		t.Fatalf("CoreHooksPath(.git/hooks) = %q, want empty", got)
	}
	res, err = Install(ctx, git, dir, nil)
	if err != nil {
		t.Fatalf("Install with default .git/hooks failed: %v", err)
	}
	if res["pre-commit"] != "installed" || res["pre-push"] != "installed" {
		t.Fatalf("expected installed, got %v", res)
	}
	if !HasManagedHooks(ctx, git, dir) {
		t.Fatalf("expected HasManagedHooks=true after install")
	}
}

func TestGuardrailsSkipsNonRegularHooksAndPropagatesReadError(t *testing.T) {
	dir, git := initTestRepo(t, "main")
	ctx := context.Background()
	hooksDir := filepath.Join(dir, ".git", "hooks")

	// Symlink pre-commit pointing outside hooksDir must be skipped without touching target.
	outsideTarget := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outsideTarget, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkHook := filepath.Join(hooksDir, "pre-commit")
	if err := os.Symlink(outsideTarget, symlinkHook); err != nil {
		t.Fatal(err)
	}

	res, err := Install(ctx, git, dir, nil)
	if err != nil {
		t.Fatalf("Install failed on symlink hook: %v", err)
	}
	if res["pre-commit"] != "skipped (non-regular hook)" {
		t.Fatalf("pre-commit = %q, want skipped (non-regular hook)", res["pre-commit"])
	}
	if res["pre-push"] != "installed" {
		t.Fatalf("pre-push = %q, want installed", res["pre-push"])
	}
	gotOutside, err := os.ReadFile(outsideTarget)
	if err != nil || string(gotOutside) != "keep-me" {
		t.Fatalf("symlink target was modified: %q, err=%v", string(gotOutside), err)
	}

	// Non-IsNotExist ReadFile error must be returned rather than overwriting the hook.
	if os.Geteuid() == 0 {
		t.Skip("skipping chmod 0000 test when running as root")
	}
	unreadable := filepath.Join(hooksDir, "pre-push")
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o755) })
	if _, err := Install(ctx, git, dir, nil); err == nil {
		t.Fatal("expected Install to return ReadFile error for unreadable hook")
	}
}

func TestPreCommitBlocksPartialStageAndAllowsCommitAllAndOptOut(t *testing.T) {
	ctx := context.Background()
	dir, git := initTestRepo(t, "main")
	if _, err := Install(ctx, git, dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "checkout", "-b", "feature/partial"); err != nil {
		t.Fatal(err)
	}

	// File with spaces in path: stage one edit, then modify again in working tree.
	spaced := filepath.Join(dir, "my file.txt")
	if err := os.WriteFile(spaced, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "my file.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "add my file"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(spaced, []byte("v2-staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "my file.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spaced, []byte("v3-unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Regular commit must fail with partial-stage error.
	_, stderr, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "partial")
	if code == 0 {
		t.Fatal("expected pre-commit to reject partially staged file")
	}
	if !strings.Contains(stderr, "my file.txt") || !strings.Contains(stderr, "YAH_ALLOW_PARTIAL_STAGE=1") {
		t.Fatalf("expected stderr to list file and YAH_ALLOW_PARTIAL_STAGE=1, got: %q", stderr)
	}

	// git commit -a stages all tracked changes and must succeed.
	if _, _, code, err := git.RunWithEnv(ctx, dir, nil, "", "commit", "-a", "-m", "commit all"); err != nil || code != 0 {
		t.Fatalf("expected git commit -a to succeed, code=%d err=%v", code, err)
	}

	// YAH_ALLOW_PARTIAL_STAGE=1 bypasses the check.
	if err := os.WriteFile(spaced, []byte("v4-staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "my file.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spaced, []byte("v5-unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code, err := git.RunWithEnv(ctx, dir, []string{"YAH_ALLOW_PARTIAL_STAGE=1"}, "", "commit", "-m", "allow partial"); err != nil || code != 0 {
		t.Fatalf("expected YAH_ALLOW_PARTIAL_STAGE=1 to succeed, code=%d err=%v stderr=%q", code, err, stderr)
	}

	// Unborn HEAD with partially staged file must also be blocked.
	unbornDir := t.TempDir()
	if _, err := git.Run(ctx, unbornDir, "init", "-b", "feature/unborn"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, unbornDir, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, unbornDir, "config", "user.name", "Test"); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, git, unbornDir, nil); err != nil {
		t.Fatal(err)
	}
	uf := filepath.Join(unbornDir, "hello.txt")
	if err := os.WriteFile(uf, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, unbornDir, "add", "hello.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uf, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, code, _ := git.RunWithEnv(ctx, unbornDir, nil, "", "commit", "-m", "unborn partial"); code == 0 {
		t.Fatal("expected pre-commit to reject partially staged file on unborn HEAD")
	}
}

func TestPreCommitBlocksAccidentalGitlinkAndAllowsSubmoduleAndDeletion(t *testing.T) {
	ctx := context.Background()
	dir, git := initTestRepo(t, "main")
	if _, err := Install(ctx, git, dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "checkout", "-b", "feature/gitlink"); err != nil {
		t.Fatal(err)
	}

	// Create a nested git repo and stage it as an accidental gitlink (160000).
	nested := filepath.Join(dir, "accidental-sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested, "config", "user.name", "Test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested, "commit", "-m", "nested"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "accidental-sub"); err != nil {
		t.Fatal(err)
	}

	_, stderr, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "add accidental gitlink")
	if code == 0 {
		t.Fatal("expected pre-commit to reject accidental gitlink 160000")
	}
	if !strings.Contains(stderr, "accidental-sub") || !strings.Contains(stderr, "YAH_ALLOW_GITLINK=1") {
		t.Fatalf("expected stderr to mention accidental-sub and YAH_ALLOW_GITLINK=1, got: %q", stderr)
	}

	// Declared in .gitmodules (including submodule name/path with spaces) -> allowed.
	gitmodules := "[submodule \"accidental-sub\"]\n\tpath = accidental-sub\n\turl = https://example.com/sub.git\n" +
		"[submodule \"my spaced sub\"]\n\tpath = nested sub\n\turl = https://example.com/spaced.git\n"
	if err := os.WriteFile(filepath.Join(dir, ".gitmodules"), []byte(gitmodules), 0o644); err != nil {
		t.Fatal(err)
	}
	spacedSub := filepath.Join(dir, "nested sub")
	if err := os.MkdirAll(spacedSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, spacedSub, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, spacedSub, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, spacedSub, "config", "user.name", "Test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spacedSub, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, spacedSub, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, spacedSub, "commit", "-m", "spaced"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", ".gitmodules", "nested sub"); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code, err := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "add declared submodules"); err != nil || code != 0 {
		t.Fatalf("expected declared submodules (including spaces) in .gitmodules to be allowed, code=%d err=%v stderr=%q", code, err, stderr)
	}

	// Remove .gitmodules and add another accidental gitlink via YAH_ALLOW_GITLINK=1, then verify deletion is allowed.
	nested2 := filepath.Join(dir, "tmp-sub")
	if err := os.MkdirAll(nested2, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested2, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested2, "config", "user.email", "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested2, "config", "user.name", "Test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested2, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested2, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, nested2, "commit", "-m", "nested2"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "tmp-sub"); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code, err := git.RunWithEnv(ctx, dir, []string{"YAH_ALLOW_GITLINK=1"}, "", "commit", "-m", "force gitlink"); err != nil || code != 0 {
		t.Fatalf("expected YAH_ALLOW_GITLINK=1 to succeed, code=%d err=%v stderr=%q", code, err, stderr)
	}
	if _, err := git.Run(ctx, dir, "rm", "--cached", "tmp-sub"); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code, err := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "remove gitlink"); err != nil || code != 0 {
		t.Fatalf("expected gitlink deletion to be allowed without env, code=%d err=%v stderr=%q", code, err, stderr)
	}
}

func TestGuardrailsCanaries(t *testing.T) {
	ctx := context.Background()

	// 1. Direct commit on protected branch (exact and glob release/*).
	for _, tc := range []struct {
		name      string
		branch    string
		protected []string
	}{
		{"exact_main", "main", nil},
		{"glob_release", "release/v0.4.0", []string{"release/*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, git := initTestRepo(t, tc.branch)
			if _, err := Install(ctx, git, dir, tc.protected); err != nil {
				t.Fatalf("Install: %v", err)
			}
			_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("1\n"), 0o644)
			_, _ = git.Run(ctx, dir, "add", "f.txt")
			if _, _, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "blocked"); code == 0 {
				t.Fatalf("canary failed: commit on protected branch %s was not blocked", tc.branch)
			}
		})
	}

	// 2. Commit during reviewing stage.
	t.Run("reviewing_stage", func(t *testing.T) {
		dir, git := initTestRepo(t, "main")
		if _, err := Install(ctx, git, dir, nil); err != nil {
			t.Fatalf("Install: %v", err)
		}
		_, _ = git.Run(ctx, dir, "checkout", "-b", "feature/canary")
		gitDir, _ := git.Run(ctx, dir, "rev-parse", "--absolute-git-dir")
		_ = os.WriteFile(filepath.Join(gitDir, "yah-canary.json"), []byte(`{"stage":"reviewing"}`), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("1\n"), 0o644)
		_, _ = git.Run(ctx, dir, "add", "f.txt")
		if _, _, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "blocked"); code == 0 {
			t.Fatal("canary failed: commit during reviewing stage was not blocked")
		}
	})

	// 3. Partially staged file (#13).
	t.Run("partially_staged", func(t *testing.T) {
		dir, git := initTestRepo(t, "main")
		if _, err := Install(ctx, git, dir, nil); err != nil {
			t.Fatalf("Install: %v", err)
		}
		_, _ = git.Run(ctx, dir, "checkout", "-b", "feature/partial")
		p := filepath.Join(dir, "p.txt")
		_ = os.WriteFile(p, []byte("staged\n"), 0o644)
		_, _ = git.Run(ctx, dir, "add", "p.txt")
		_ = os.WriteFile(p, []byte("staged\nunstaged\n"), 0o644)
		if _, _, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "partial"); code == 0 {
			t.Fatal("canary failed: partially staged file commit was not blocked")
		}
	})

	// 4. Accidental gitlink 160000 outside .gitmodules (#13).
	t.Run("accidental_gitlink", func(t *testing.T) {
		dir, git := initTestRepo(t, "main")
		if _, err := Install(ctx, git, dir, nil); err != nil {
			t.Fatalf("Install: %v", err)
		}
		_, _ = git.Run(ctx, dir, "checkout", "-b", "feature/gitlink")
		sub := filepath.Join(dir, "accidental-sub")
		_ = os.MkdirAll(sub, 0o755)
		_, _ = git.Run(ctx, sub, "init")
		_, _ = git.Run(ctx, sub, "config", "user.name", "Test")
		_, _ = git.Run(ctx, sub, "config", "user.email", "test@example.com")
		_ = os.WriteFile(filepath.Join(sub, "x.txt"), []byte("x\n"), 0o644)
		_, _ = git.Run(ctx, sub, "add", ".")
		_, _ = git.Run(ctx, sub, "commit", "-m", "sub")
		_, _ = git.Run(ctx, dir, "add", "accidental-sub")
		if _, _, code, _ := git.RunWithEnv(ctx, dir, nil, "", "commit", "-m", "gitlink"); code == 0 {
			t.Fatal("canary failed: accidental gitlink 160000 was not blocked")
		}
	})

	// 5. Forbidden pre-push policies: deny, feature-only (on main), per-role push: deny.
	for _, tc := range []struct {
		name   string
		branch string
		cfg    string
		env    []string
	}{
		{"push_deny", "feature/p1", `{"git":{"push":"deny"}}`, nil},
		{"push_feature_only_on_main", "main", `{"git":{"push":"feature-only"}}`, nil},
		{"per_role_push_deny", "feature/p2", `{"git":{"push":"feature-only","branches":{"feature":{"push":"deny"}}}}`, []string{"YAH_ROLE=feature"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := t.TempDir()
			dir, git := initTestRepo(t, "main")
			_, _ = git.Run(ctx, remote, "init", "--bare")
			_, _ = git.Run(ctx, dir, "remote", "add", "origin", remote)
			if tc.branch != "main" {
				_, _ = git.Run(ctx, dir, "checkout", "-b", tc.branch)
			}
			_ = os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(tc.cfg), 0o644)
			_, _ = git.Run(ctx, dir, "add", ".yah.json")
			_, _, _, _ = git.RunWithEnv(ctx, dir, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", "commit", "-m", "cfg")
			if _, err := Install(ctx, git, dir, nil); err != nil {
				t.Fatalf("Install: %v", err)
			}
			if _, _, code, _ := git.RunWithEnv(ctx, dir, tc.env, "", "push", "origin", tc.branch); code == 0 {
				t.Fatalf("canary failed: pre-push policy %s did not block push", tc.name)
			}
		})
	}
}
