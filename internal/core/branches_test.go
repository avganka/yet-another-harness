package core

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestBranchGraph(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"master":{},"release":{"branch":"release/v*","from":"master","merge_to":["master"]},"feature":{"branch":"f/{ticket}-{slug}","into":"release"}}`, true},
		{`{"a":{"from":"b"},"b":{"from":"a"}}`, false},
		{`{"a":{"merge_to":["b"]},"b":{"merge_to":["a"]}}`, false},
		{`{"a":{"push":"none"}}`, false},
		{`{"a":{"branch":"{slug}","into":"missing"}}`, false},
		{`{"a":{},"b":{"into":"a"}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","branch_pattern":"["}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","backport":["missing"]}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","default":true},"c":{"into":"a","branch":"c/{slug}","default":true}}`, false},
	} {
		var g GitConfig
		if err := json.Unmarshal([]byte(tc.raw), &g.Branches); err != nil {
			t.Fatal(err)
		}
		if (g.Validate() == nil) != tc.valid {
			t.Fatal(tc.raw, g.Validate())
		}
		if tc.valid {
			if !g.Protected("release/v3") || g.Protected("f/x") || g.ForTask(g.DefaultType()).RenderBranchName("x", "") != "f/x" {
				t.Fatal(g)
			}
			g.BranchTemplate = "x/{slug}"
			if g.Validate() == nil {
				t.Fatal("duplicate template")
			}
		}
	}
}

func TestMergedBranches(t *testing.T) {
	ctx := t.Context()
	git := NewExecGitRunner()
	dir := t.TempDir()
	run := func(args ...string) string {
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-b", "master")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-m", "init")

	// Create release/v0.3.0, add a commit, merge into master, and tag v0.3.0.
	run("checkout", "-b", "release/v0.3.0")
	run("commit", "--allow-empty", "-m", "release prep")
	run("checkout", "master")
	run("merge", "--no-ff", "release/v0.3.0", "-m", "merge v0.3.0")
	run("tag", "v0.3.0")

	// Create a fast-forward merged release/v0.3.1 at master with matching tag v0.3.1 (brSHA == dstSHA).
	run("branch", "release/v0.3.1", "master")
	run("tag", "v0.3.1", "master")

	// Create a fresh release/v0.4.0 at master (0 commits, no v0.4.0 tag).
	run("branch", "release/v0.4.0", "master")

	g := GitConfig{
		DefaultBranch: "master",
		Branches: map[string]BranchConfig{
			"master":  {Tags: "v*"},
			"release": {Branch: "release/v*", From: "master", MergeTo: []string{"master"}},
		},
	}
	active, err := g.ActiveBranches(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := g.MergedBranches(ctx, git, dir, active)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(merged["release"]["release/v0.3.0"], []string{"master"}) {
		t.Fatalf("expected release/v0.3.0 merged into master, got %+v", merged)
	}
	if !slices.Equal(merged["release"]["release/v0.3.1"], []string{"master"}) {
		t.Fatalf("expected ff-merged release/v0.3.1 with tag v0.3.1 merged into master, got %+v", merged)
	}
	if len(merged["release"]["release/v0.4.0"]) != 0 {
		t.Fatalf("fresh release/v0.4.0 must not be marked merged: %+v", merged)
	}
}
