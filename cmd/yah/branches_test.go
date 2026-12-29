package main

import (
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestReleaseWorktreeCLI(t *testing.T) {
	ctx := t.Context()
	git := core.NewExecGitRunner()
	root := t.TempDir()
	run := func(args ...string) string {
		out, err := git.Run(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-b", "master")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-m", "init")
	if err := cmdInstall(ctx, []string{root, "--git-flow", "release", "--no-commit"}); err != nil {
		t.Fatal(err)
	}
	run("add", ".yah.json")
	run("commit", "-m", "policy")
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.EffectiveGit()
	if g.DefaultBranch != "master" || g.Branches["release"].From != "master" {
		t.Fatal(g)
	}
	if _, _, err := g.ResolveTask(ctx, git, root, "", ""); err == nil || !strings.Contains(err.Error(), "от master") {
		t.Fatal(err)
	}
	remote := t.TempDir()
	run("init", "--bare", remote)
	run("remote", "add", "origin", remote)
	run("branch", "release/v1")
	run("update-ref", "refs/remotes/origin/release/v1", "HEAD")
	if _, target, err := g.ResolveTask(ctx, git, root, "", ""); err != nil || target != "release/v1" {
		t.Fatal(target, err)
	}
	run("update-ref", "refs/remotes/origin/release/v2", "HEAD")
	if _, _, err := g.ResolveTask(ctx, git, root, "", ""); err == nil || !strings.Contains(err.Error(), "release/v1, release/v2") {
		t.Fatal(err)
	}
	run("branch", "release/v3")
	run("commit", "--allow-empty", "-m", "advance master")
	base := t.TempDir()
	t.Setenv("YAH_WORKTREE_DIR", base)
	if err := cmdWorktree(ctx, []string{root, "demo", "--runtime", "manual", "--type", "feature", "--target", "release/v3"}); err != nil {
		t.Fatal(err)
	}
	if run("rev-parse", "feature/demo") != run("rev-parse", "release/v3") {
		t.Fatal("wrong base")
	}
	store := core.NewFileStateStore(git)
	file, err := store.StatePath(ctx, filepath.Join(base, "demo"), "demo")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Load(file)
	if err != nil || s.TargetBranch != "release/v3" || s.WorkType != "feature" {
		t.Fatal(s, err)
	}
	if err := cmdWorktree(ctx, []string{root, "urgent", "--runtime", "manual", "--type", "hotfix"}); err != nil {
		t.Fatal(err)
	}
	if run("rev-parse", "hotfix/urgent") != run("rev-parse", "master") {
		t.Fatal("wrong hotfix base")
	}
}
