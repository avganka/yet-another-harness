package plugins

import (
	"context"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestReviewPolicyInjectsDismissedForReviewerAndFixingBuilder(t *testing.T) {
	ctx := context.Background()
	hctx := core.NewContext(t.TempDir(), nil, nil, nil, nil, core.GateConfig{})
	if err := NewReviewPolicyPlugin().Apply(hctx); err != nil {
		t.Fatal(err)
	}

	state := &core.FlowState{
		Stage: "reviewing",
		DismissedReviewIssues: []core.DismissedIssue{
			{Issue: "Вынести helper в отдельный пакет", Reason: "оставляем ради простоты"},
		},
	}

	// Reviewer gets dismissed list in PromptDynamic (never PromptStatic, preserving prompt cache).
	revEv := &core.PromptEvent{Role: "reviewer", Slug: "demo", State: state}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, revEv); err != nil {
		t.Fatal(err)
	}
	if len(revEv.StaticSections) != 0 {
		t.Fatalf("dismissed issues must not pollute PromptStatic, got %v", revEv.StaticSections)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, revEv); err != nil {
		t.Fatal(err)
	}
	if len(revEv.DynamicSections) != 1 {
		t.Fatalf("expected 1 dynamic part for reviewer, got %d", len(revEv.DynamicSections))
	}
	body := revEv.DynamicSections[0].Content
	if !strings.Contains(body, "Вынести helper в отдельный пакет") || !strings.Contains(body, "оставляем ради простоты") {
		t.Fatalf("unexpected reviewer dismissed prompt: %q", body)
	}

	// Builder in fixing stage also gets dismissed list so it skips those items.
	fixState := state.Clone()
	fixState.Stage = "fixing"
	fixEv := &core.PromptEvent{Role: "builder", Slug: "demo", State: &fixState}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, fixEv); err != nil {
		t.Fatal(err)
	}
	if len(fixEv.DynamicSections) != 1 || !strings.Contains(fixEv.DynamicSections[0].Content, "исправлять НЕ нужно") {
		t.Fatalf("expected fixing builder dismissed note, got %+v", fixEv.DynamicSections)
	}

	// Builder in building stage does not get dismissed list.
	buildState := state.Clone()
	buildState.Stage = "building"
	buildEv := &core.PromptEvent{Role: "builder", Slug: "demo", State: &buildState}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, buildEv); err != nil {
		t.Fatal(err)
	}
	if len(buildEv.DynamicSections) != 0 {
		t.Fatalf("building builder should not receive dismissed list, got %+v", buildEv.DynamicSections)
	}
}
