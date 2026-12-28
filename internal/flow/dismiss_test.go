package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestFlowDismissAddDedupeClearAndBlockedOnMerged(t *testing.T) {
	ctx := context.Background()
	var stdout bytes.Buffer
	hctx := core.NewContext(t.TempDir(), nil, nil, nil, nil, core.GateConfig{})
	hctx.Stdout = &stdout

	state := &core.FlowState{
		Stage: "changes",
		Fixes: 1,
		LastReviewIssues: []string{
			core.NormalizeReviewIssue("internal/foo.go:42 — вынести helper в отдельный пакет (abcdef1)"),
			core.NormalizeReviewIssue("нет теста на ошибку сети"),
		},
		RepeatedRejection: true,
	}
	savedStage := ""
	save := func(next string) error {
		savedStage = next
		state.Stage = next
		return nil
	}

	// Add dismissed issue with different line number and SHA — canonical normalization must still match!
	err := Transition(ctx, hctx, Options{
		Slug:   "demo",
		Action: "dismiss",
		Arg:    "internal/foo.go:99 — Вынести helper в отдельный пакет (1234567)",
		Reason: "оставляем ради простоты",
	}, state, save)
	if err != nil {
		t.Fatalf("dismiss add: %v", err)
	}
	if savedStage != "changes" {
		t.Fatalf("stage must stay changes, got %q", savedStage)
	}
	if len(state.DismissedReviewIssues) != 1 || state.DismissedReviewIssues[0].Reason != "оставляем ради простоты" {
		t.Fatalf("unexpected dismissed list: %+v", state.DismissedReviewIssues)
	}
	if state.RepeatedRejection {
		t.Fatalf("expected RepeatedRejection cleared after explicit dismiss")
	}
	if len(state.LastReviewIssues) != 1 || state.LastReviewIssues[0] != "нет теста на ошибку сети" {
		t.Fatalf("matching issue should be removed from LastReviewIssues, got %v", state.LastReviewIssues)
	}

	// Dedupe & update reason on same issue.
	stdout.Reset()
	err = Transition(ctx, hctx, Options{
		Slug:   "demo",
		Action: "dismiss",
		Arg:    "internal/foo.go:10 — вынести helper в отдельный пакет (9999999)!",
		Reason: "уточнённая причина",
	}, state, save)
	if err != nil {
		t.Fatalf("dismiss dedupe: %v", err)
	}
	if len(state.DismissedReviewIssues) != 1 || state.DismissedReviewIssues[0].Reason != "уточнённая причина" {
		t.Fatalf("expected deduped issue with updated reason, got %+v", state.DismissedReviewIssues)
	}

	// List without arg prints JSON without mutating.
	stdout.Reset()
	err = Transition(ctx, hctx, Options{
		Slug:   "demo",
		Action: "dismiss",
	}, state, save)
	if err != nil {
		t.Fatalf("dismiss list: %v", err)
	}
	var payload map[string][]core.DismissedIssue
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &payload); err != nil {
		t.Fatalf("invalid json output %q: %v", stdout.String(), err)
	}
	if len(payload["dismissed_review_issues"]) != 1 {
		t.Fatalf("expected 1 dismissed issue in json, got %+v", payload)
	}

	// Clear resets the list.
	stdout.Reset()
	err = Transition(ctx, hctx, Options{
		Slug:   "demo",
		Action: "dismiss",
		Clear:  true,
	}, state, save)
	if err != nil {
		t.Fatalf("dismiss clear: %v", err)
	}
	if len(state.DismissedReviewIssues) != 0 {
		t.Fatalf("expected empty dismissed list after clear, got %+v", state.DismissedReviewIssues)
	}

	// Dismiss is rejected once merged.
	state.Stage = "merged"
	err = Transition(ctx, hctx, Options{
		Slug:   "demo",
		Action: "dismiss",
		Arg:    "anything",
	}, state, save)
	if err == nil || !strings.Contains(err.Error(), "уже в основной ветке") {
		t.Fatalf("expected merged error, got %v", err)
	}
}
