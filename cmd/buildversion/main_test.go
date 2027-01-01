package main

import (
	"os"
	"path/filepath"
	"testing"
	"yah/internal/core"
	"yah/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithIsolatedHome(m))
}

func TestSourceVersions(t *testing.T) {
	dir := t.TempDir()
	git := core.NewExecGitRunner()
	run := func(args ...string) string {
		out, err := git.Run(t.Context(), dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-b", "master")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-m", "init")
	run("tag", "v0.2.0")
	run("tag", "nightly-2026")
	if got := version(dir); got != "v0.2.0" {
		t.Fatal(got)
	}
	tagDirty := filepath.Join(dir, "dirty-on-tag")
	if err := os.WriteFile(tagDirty, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := version(dir); got != "v0.2.0-dirty" {
		t.Fatalf("expected v0.2.0-dirty on dirty tagged worktree, got %q", got)
	}
	_ = os.Remove(tagDirty)
	run("checkout", "-b", "release/v0.3.0")
	run("commit", "--allow-empty", "-m", "next")
	sha := run("rev-parse", "--short", "HEAD")
	for branch, want := range map[string]string{"release/v0.3.0": "v0.3.0-rc.1+g", "release/0.3.0": "v0.3.0-rc.1+g", "feature/foo": "v0.2.0+dev.1.g"} {
		run("branch", "-m", branch)
		if got := version(dir); got != want+sha {
			t.Fatal(got)
		}
		path := filepath.Join(dir, "dirty")
		os.WriteFile(path, []byte("x"), 0644)
		if got := version(dir); got != want+sha+"-dirty" {
			t.Fatal(got)
		}
		os.Remove(path)
	}
	if got := sanitizeVersion("v0.3.0 -X main.x=y"); got != "dev" {
		t.Fatalf("expected dev for unsafe version, got %q", got)
	}
}
