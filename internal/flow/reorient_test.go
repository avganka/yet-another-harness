package flow_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/flow"
	"yah/internal/role"
)

func TestStatusReorientExplicitAndNoTokenLeak(t *testing.T) {
	_, wtDir, _, git := setupMainAndWorktree(t)
	ctx := context.Background()

	// Create feature artifact files and a dirty file.
	featureDir := filepath.Join(wtDir, "docs", "features", "demo")
	if err := os.MkdirAll(featureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(featureDir, "spec.md"), []byte("# Spec\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wtDir, "dirty.txt"), []byte("dirty\n"), 0o644)

	var stdout bytes.Buffer
	hctx := &core.Context{
		Root:   wtDir,
		Git:    git,
		Store:  core.NewFileStateStore(git),
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
	}

	// Save a state with a secret token and auto active.
	statePath, err := hctx.Store.StatePath(ctx, wtDir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := hctx.Store.SaveAtomic(statePath, core.FlowState{
		Stage:        "building",
		Fixes:        1,
		Rev:          "2",
		WorkType:     "feature",
		TargetBranch: "release/v0.4.0",
		Token:        "super-secret-token-xyz",
		Auto: &core.AutoState{
			Active:   true,
			StopAt:   "accepted",
			Steps:    2,
			MaxSteps: 8,
		},
	}); err != nil {
		t.Fatal(err)
	}

	err = flow.Run(ctx, hctx, flow.Options{
		Slug:     "demo",
		Action:   "status",
		Reorient: true,
		DispatchFn: func(context.Context, *core.Context, role.LaunchOptions) (map[string]any, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("flow.Run(--reorient) failed: %v", err)
	}

	out := stdout.String()
	if strings.Contains(out, "super-secret-token-xyz") {
		t.Fatalf("reorient output leaked secret token:\n%s", out)
	}
	for _, want := range []string{
		"Файлы на диске и вывод команд главнее summary компакшна",
		"feature: demo",
		"stage: building",
		"fixes: 1",
		"rev: 2",
		"work_type: feature",
		"target: release/v0.4.0",
		"auto: accepted (2/8)",
		"feature/demo @",
		"docs/features/demo/spec.md",
		"dirty.txt",
		"recent commits:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("reorient output missing %q:\n%s", want, out)
		}
	}

	nonEmpty := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmpty++
		}
	}
	if nonEmpty > 20 {
		t.Fatalf("reorient output has %d non-empty lines, want <= 20:\n%s", nonEmpty, out)
	}
}

func TestResolveActiveSlug(t *testing.T) {
	mainDir, _, _, git := setupMainAndWorktree(t)
	ctx := context.Background()
	store := core.NewFileStateStore(git)

	gitDir, err := git.Run(ctx, mainDir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}

	// Write service files that must be ignored.
	for _, svc := range []string{
		"yah-sessions.json",
		"yah-cli-sessions.json",
		"yah-workspace-index.json",
		"yah-worktreeinclude.json",
		"yah-preview-demo.json",
	} {
		_ = os.WriteFile(filepath.Join(gitDir, svc), []byte(`{"stage":"building"}`), 0o644)
	}

	// 0 active features -> empty slug.
	slug, err := flow.ResolveActiveSlug(ctx, git, mainDir)
	if err != nil || slug != "" {
		t.Fatalf("expected empty slug with only service files, got %q, err=%v", slug, err)
	}

	// Merged/cancelled features are ignored.
	_ = store.SaveAtomic(filepath.Join(gitDir, "yah-old.json"), core.FlowState{Stage: "merged"})
	_ = store.SaveAtomic(filepath.Join(gitDir, "yah-drop.json"), core.FlowState{Stage: "cancelled"})
	slug, err = flow.ResolveActiveSlug(ctx, git, mainDir)
	if err != nil || slug != "" {
		t.Fatalf("expected empty slug for merged/cancelled only, got %q, err=%v", slug, err)
	}

	// 1 active feature -> selected.
	_ = store.SaveAtomic(filepath.Join(gitDir, "yah-alpha.json"), core.FlowState{Stage: "building"})
	slug, err = flow.ResolveActiveSlug(ctx, git, mainDir)
	if err != nil || slug != "alpha" {
		t.Fatalf("expected alpha, got %q, err=%v", slug, err)
	}

	// >1 active features -> matched by current branch; on main returns "".
	_ = store.SaveAtomic(filepath.Join(gitDir, "yah-beta.json"), core.FlowState{Stage: "spec"})
	slug, err = flow.ResolveActiveSlug(ctx, git, mainDir)
	if err != nil || slug != "" {
		t.Fatalf("expected empty slug on main with >1 active features, got %q, err=%v", slug, err)
	}

	// Switch to feature/beta -> matches beta.
	if _, err := git.Run(ctx, mainDir, "checkout", "-b", "feature/beta"); err != nil {
		t.Fatal(err)
	}
	slug, err = flow.ResolveActiveSlug(ctx, git, mainDir)
	if err != nil || slug != "beta" {
		t.Fatalf("expected beta on branch feature/beta, got %q, err=%v", slug, err)
	}
}
