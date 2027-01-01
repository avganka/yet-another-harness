package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func commitFiles(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	ctx := context.Background()
	git := core.NewExecGitRunner()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "update"); err != nil {
		t.Fatal(err)
	}
	sha, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestDiffIntegrityPluginAndRoutineChecks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, base := initRepo(t, dir, map[string]string{
		"main.go":      "package main\nfunc add(a, b int) int { return a + b }\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) {}\n",
		".yah.json":    `{"routine_checks":["true"]}`,
	})

	// 1. Clean diff (code + test): 0 diff-integrity flags, routine_checks marked as passed.
	cleanEnd := commitFiles(t, dir, map[string]string{
		"main.go":      "package main\nfunc add(a, b int) int { return a + b + 0 }\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) { _ = add(1, 2) }\n",
	})

	hctx := &core.Context{
		Root:   dir,
		Git:    core.NewExecGitRunner(),
		Scope:  core.NewSingleRepoScope(dir, "main"),
		Hooks:  core.NewHookBus(),
		Config: core.DefaultGateConfig(),
	}
	if err := RegisterAll(hctx, func(string) (string, bool) { return "stub", true }); err != nil {
		t.Fatal(err)
	}

	state := &core.FlowState{Stage: "building", Rev: base, End: cleanEnd}
	ev := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   base,
		EndSHA:    cleanEnd,
		State:     state,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
		t.Fatalf("clean ValidateDone failed: %v", err)
	}
	if len(state.DiffIntegrityFlags) != 0 || state.YahConfigChanged {
		t.Fatalf("expected clean diff, got flags=%v yahConfigChanged=%v", state.DiffIntegrityFlags, state.YahConfigChanged)
	}
	if !state.RoutineChecksConfigured || state.RoutineChecksPassedEnd != cleanEnd {
		t.Fatalf("expected routine_checks passed on %s, got configured=%v end=%q", cleanEnd, state.RoutineChecksConfigured, state.RoutineChecksPassedEnd)
	}

	pe := &core.PromptEvent{Role: "reviewer", Slug: "demo", Root: dir, State: state}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, pe); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, pe); err != nil {
		t.Fatal(err)
	}
	for _, s := range pe.DynamicSections {
		if s.ID == "diff-integrity" {
			t.Fatalf("expected no diff-integrity section on clean diff, got %q", s.Content)
		}
	}
	foundRoutine := false
	for _, s := range pe.DynamicSections {
		if s.ID == "routine-checks-passed" && strings.Contains(s.Content, cleanEnd) {
			foundRoutine = true
		}
	}
	if !foundRoutine {
		t.Fatal("expected routine-checks-passed section in reviewer PromptDynamic")
	}

	// 2. Dirty diff with test skip (incl. #[ignore = "reason"]), suppressor, check-config (.eslintrc.json + .yah.json).
	dirtyEnd := commitFiles(t, dir, map[string]string{
		"main_test.go":   "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"requires full integration environment\")\n\t}\n}\n",
		"lib_test.rs":    "#[test]\n#[ignore = \"slow\"]\nfn it_works() {}\n",
		"main.go":        "package main\n//nolint:all\nfunc add(a, b int) int { return a + b }\n",
		".eslintrc.json": "{}",
		".yah.json":      `{"routine_checks":["true"],"auto":{"stop_at":"accepted"}}`,
	})
	state2 := &core.FlowState{Stage: "building", Rev: cleanEnd, End: dirtyEnd}
	ev2 := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   cleanEnd,
		EndSHA:    dirtyEnd,
		State:     state2,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev2); err != nil {
		t.Fatalf("dirty ValidateDone failed: %v", err)
	}
	if !state2.YahConfigChanged {
		t.Fatal("expected YahConfigChanged=true when .yah.json is modified")
	}
	joined := strings.Join(state2.DiffIntegrityFlags, "\n")
	for _, want := range []string{"test-skip:", "suppressor:", "check-config:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in DiffIntegrityFlags, got:\n%s", want, joined)
		}
	}

	peDirty := &core.PromptEvent{Role: "reviewer", Slug: "demo", Root: dir, State: state2}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, peDirty); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, peDirty); err != nil {
		t.Fatal(err)
	}
	if len(peDirty.StaticSections) != len(pe.StaticSections) {
		t.Fatalf("PromptStatic section count changed: clean=%d dirty=%d", len(pe.StaticSections), len(peDirty.StaticSections))
	}
	for i := range pe.StaticSections {
		if pe.StaticSections[i].Content != peDirty.StaticSections[i].Content {
			t.Fatalf("PromptStatic section %s changed between clean and dirty diff", pe.StaticSections[i].ID)
		}
	}
	foundDiffIntegrity := false
	for _, s := range peDirty.DynamicSections {
		if s.ID == "diff-integrity" {
			foundDiffIntegrity = true
		}
	}
	if !foundDiffIntegrity {
		t.Fatal("expected diff-integrity section in PromptDynamic for dirty diff")
	}

	// 3. Code without tests.
	noTestBase := dirtyEnd
	noTestEnd := commitFiles(t, dir, map[string]string{
		"helper.go": "package main\nfunc sub(a, b int) int { return a - b }\n",
	})
	state3 := &core.FlowState{Stage: "building", Rev: noTestBase, End: noTestEnd}
	ev3 := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   noTestBase,
		EndSHA:    noTestEnd,
		State:     state3,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev3); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(state3.DiffIntegrityFlags, "\n"), "no-tests:") {
		t.Fatalf("expected no-tests flag, got %v", state3.DiffIntegrityFlags)
	}
}
