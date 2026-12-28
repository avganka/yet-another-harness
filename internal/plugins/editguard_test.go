package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestEditGuardDetectsManualEditsWithoutTouchingRealIndex(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644)
	_, _ = git.Run(ctx, dir, "add", "app.go")
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	hctx := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), nil, core.GateConfig{})
	if err := NewEditGuardPlugin().Apply(hctx); err != nil {
		t.Fatal(err)
	}

	state := &core.FlowState{Stage: "building"}

	// 1. ValidateDone after agent finishes captures baseline snapshot.
	doneEv := &core.TransitionEvent{Slug: "demo", FromStage: "building", State: state}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, doneEv); err != nil {
		t.Fatal(err)
	}
	if len(state.SnapshotTrees) == 0 || state.SnapshotTrees["root"] == "" {
		t.Fatal("expected SnapshotTrees[root] to be captured after agent ValidateDone")
	}

	// 2. User manually edits app.go and adds a note file between stages (unstaged).
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n// manual fix\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("user note\n"), 0o644)

	// 3. PrepareDispatch detects manual edits and populates state.ManualEdits + warning.
	dispEv := &core.TransitionEvent{Slug: "demo", Action: "fix", Role: "builder", State: state}
	if err := hctx.Hooks.EmitPrepareDispatch(ctx, hctx, dispEv); err != nil {
		t.Fatal(err)
	}
	if len(state.ManualEdits) != 2 {
		t.Fatalf("expected 2 manual edits, got %v", state.ManualEdits)
	}
	joined := strings.Join(state.ManualEdits, "\n")
	if !strings.Contains(joined, "app.go") || !strings.Contains(joined, "notes.txt") {
		t.Fatalf("unexpected manual edits: %v", state.ManualEdits)
	}
	if len(dispEv.Warnings) != 1 || !strings.Contains(dispEv.Warnings[0], "EditGuard") {
		t.Fatalf("expected EditGuard warning, got %v", dispEv.Warnings)
	}

	// Verify real git staging area was NOT modified by private index!
	staged, err := git.Run(ctx, dir, "diff", "--cached", "--name-only")
	if err != nil {
		t.Fatal(err)
	}
	if staged != "" {
		t.Fatalf("private snapshot index must not stage files in real git index, got staged=%q", staged)
	}

	// 4. PromptDynamic injects manual edits notice (never PromptStatic).
	pev := &core.PromptEvent{Role: "builder", Slug: "demo", State: state}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, pev); err != nil {
		t.Fatal(err)
	}
	if len(pev.StaticSections) != 0 {
		t.Fatalf("EditGuard must not pollute PromptStatic, got %+v", pev.StaticSections)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, pev); err != nil {
		t.Fatal(err)
	}
	if len(pev.DynamicSections) != 1 || !strings.Contains(pev.DynamicSections[0].Content, "учитывай их и не откатывай") {
		t.Fatalf("expected EditGuard dynamic prompt, got %+v", pev.DynamicSections)
	}

	// 5. Subsequent dispatch with no new edits clears ManualEdits.
	dispEv2 := &core.TransitionEvent{Slug: "demo", Action: "recheck", Role: "reviewer", State: state}
	if err := hctx.Hooks.EmitPrepareDispatch(ctx, hctx, dispEv2); err != nil {
		t.Fatal(err)
	}
	if len(state.ManualEdits) != 0 {
		t.Fatalf("expected ManualEdits cleared when no new changes, got %v", state.ManualEdits)
	}
}
