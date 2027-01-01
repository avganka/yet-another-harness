package plugins

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/workspace"
)

func TestExtractFailureSummary_DeduplicatesStripsANSIAndPreservesOrder(t *testing.T) {
	raw := strings.Join([]string{
		"=== RUN   TestAlpha",
		"\x1b[31m--- FAIL: TestAlpha (0.01s)\x1b[0m",
		"    pkg/a.go:12:5: expected 1, got 2",
		"    \x1b[31m--- FAIL: TestAlpha (0.01s)\x1b[0m",
		"=== RUN   TestBeta",
		"    pkg/b.go:99:1: undefined: missingSymbol",
		"    pkg/a.go:12:5: expected 1, got 2",
		"FAIL\texample.com/pkg\t0.123s",
	}, "\n")

	lines, overflow := ExtractFailureSummary(raw)
	if overflow != 0 {
		t.Fatalf("expected overflow=0, got %d", overflow)
	}
	want := []string{
		"--- FAIL: TestAlpha (0.01s)",
		"pkg/a.go:12:5: expected 1, got 2",
		"pkg/b.go:99:1: undefined: missingSymbol",
		"FAIL\texample.com/pkg\t0.123s",
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines %q, want %d lines %q", len(lines), lines, len(want), want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line[%d] = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestExtractFailureSummary_FallbackToTailWhenNoErrorMarkers(t *testing.T) {
	raw := strings.Join([]string{
		"step 1 ok",
		"step 2 ok",
		"custom script aborted",
		"custom script aborted",
		"final diagnostic line",
	}, "\n")

	lines, overflow := ExtractFailureSummary(raw)
	if overflow != 0 {
		t.Fatalf("expected overflow=0, got %d", overflow)
	}
	want := []string{
		"step 1 ok",
		"step 2 ok",
		"custom script aborted",
		"final diagnostic line",
	}
	if len(lines) != len(want) {
		t.Fatalf("got %q, want %q", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line[%d] = %q, want %q", i, lines[i], want[i])
		}
	}
}

func TestExtractFailureSummary_Limit20AndOverflow(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&b, "--- FAIL: TestCase%02d (0.00s)\n", i)
	}
	lines, overflow := ExtractFailureSummary(b.String())
	if len(lines) != 20 {
		t.Fatalf("expected 20 lines, got %d", len(lines))
	}
	if overflow != 5 {
		t.Fatalf("expected overflow=5, got %d", overflow)
	}
	verdict := FormatGateVerdict(false, []string{"go test ./..."}, lines, overflow)
	if !strings.Contains(verdict, "Failures:\n") {
		t.Fatalf("expected Failures: block, got:\n%s", verdict)
	}
	if !strings.Contains(verdict, "…and 5 more") {
		t.Fatalf("expected `…and 5 more`, got:\n%s", verdict)
	}
	if !strings.HasSuffix(strings.TrimSpace(verdict), "RESULT: FAIL (go test ./...)") {
		t.Fatalf("expected RESULT: FAIL suffix, got:\n%s", verdict)
	}
}

func TestExtractFailureSummary_Exactly20NoOverflow(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&b, "error: failure #%02d\n", i)
	}
	lines, overflow := ExtractFailureSummary(b.String())
	if len(lines) != 20 || overflow != 0 {
		t.Fatalf("expected len=20 overflow=0, got len=%d overflow=%d", len(lines), overflow)
	}
	verdict := FormatGateVerdict(false, []string{"lint"}, lines, overflow)
	if strings.Contains(verdict, "…and") {
		t.Fatalf("did not expect overflow suffix for 20 lines, got:\n%s", verdict)
	}
	if !strings.HasSuffix(strings.TrimSpace(verdict), "RESULT: FAIL (lint)") {
		t.Fatalf("expected RESULT: FAIL (lint), got:\n%s", verdict)
	}
}

func TestFormatGateVerdict_Pass(t *testing.T) {
	if got := FormatGateVerdict(true, nil, nil, 0); got != "RESULT: PASS" {
		t.Fatalf("got %q, want %q", got, "RESULT: PASS")
	}
}

func TestCheckProjectGateWithCount_RunsAllCommandsAndDeduplicatesFailures(t *testing.T) {
	dir := t.TempDir()
	cfg := `{"routine_checks":["echo 'error: shared bug' >&2; exit 1","echo 'error: shared bug' >&2; echo 'error: second failure' >&2; exit 2"]}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	ran, err := CheckProjectGateWithCount(context.Background(), dir, nil, 30)
	if ran != 2 {
		t.Fatalf("expected all 2 commands to run, got ran=%d", ran)
	}
	if err == nil {
		t.Fatal("expected failure error")
	}
	msg := err.Error()
	if strings.Count(msg, "\n  error: shared bug") != 1 {
		t.Fatalf("expected deduplicated 'error: shared bug' (count 1 in Failures), got:\n%s", msg)
	}
	if !strings.Contains(msg, "error: second failure") {
		t.Fatalf("expected 'error: second failure' from second command, got:\n%s", msg)
	}
	if !strings.Contains(msg, "Failures:\n") {
		t.Fatalf("expected Failures: block, got:\n%s", msg)
	}
	lines := strings.Split(strings.TrimSpace(msg), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "RESULT: FAIL (") {
		t.Fatalf("expected last line RESULT: FAIL (...), got %q", last)
	}
}

func TestCheckProjectGateWithCount_EmptyRoutineChecksSkipsLock(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := DefaultMachineLockPath()
	before, errBefore := os.ReadFile(lockPath)

	ran, err := CheckProjectGateWithCount(context.Background(), dir, nil, 30)
	if err != nil || ran != 0 {
		t.Fatalf("expected ran=0 err=nil, got ran=%d err=%v", ran, err)
	}
	after, errAfter := os.ReadFile(lockPath)
	if os.IsNotExist(errBefore) {
		if !os.IsNotExist(errAfter) {
			t.Fatalf("expected no lock file created for empty routine_checks, errAfter=%v", errAfter)
		}
	} else if errBefore == nil && (errAfter != nil || string(before) != string(after)) {
		t.Fatalf("expected empty routine_checks not to touch existing lock file")
	}
}

func TestExtractFailureSummary_PreservesTimeoutAndSilentExitMarkers(t *testing.T) {
	raw := strings.Join([]string{
		"--- FAIL: TestOther (0.01s)",
		"Гейт проекта: таймаут (1s) на команде `sleep 5`.",
		"Гейт проекта не прошёл (`false`, код 1).",
	}, "\n")
	lines, overflow := ExtractFailureSummary(raw)
	if overflow != 0 || len(lines) != 3 {
		t.Fatalf("expected all 3 lines preserved, got len=%d lines=%q", len(lines), lines)
	}
}

func TestProjectGatesPlugin_LoadWarningAndMultiRepoAggregation(t *testing.T) {
	baseDir := t.TempDir()
	wsDir, base := initRepo(t, filepath.Join(baseDir, "ws"), map[string]string{
		"README.md": "root\n",
	})
	svcA, _ := initRepo(t, filepath.Join(baseDir, "svc-a"), map[string]string{
		".yah.json": `{"routine_checks":["echo 'error: shared' >&2; exit 1"]}`,
	})
	svcB, _ := initRepo(t, filepath.Join(baseDir, "svc-b"), map[string]string{
		".yah.json": `{"routine_checks":["echo 'error: shared' >&2; echo 'error: b-only' >&2; exit 1"]}`,
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.AddRepo(ctx, git, wsDir, svcA, workspace.AddRepoOptions{})
	_, _ = workspace.AddRepo(ctx, git, wsDir, svcB, workspace.AddRepoOptions{})
	_, _ = git.Run(ctx, wsDir, "add", ".")
	_, _ = git.Run(ctx, wsDir, "commit", "-m", "ws")

	reposState, roHeads, err := workspace.EnsureFeatureWorktrees(ctx, git, wsDir, "demo", []string{"svc-a", "svc-b"}, "feature/demo", nil)
	if err != nil {
		t.Fatal(err)
	}
	wsCfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	scope := workspace.NewWorkspaceRepoScope(wsDir, wsCfg)
	var stderr bytes.Buffer
	hctx := core.NewContext(wsDir, git, nil, scope, nil, core.DefaultGateConfig())
	hctx.Stderr = &stderr

	pg := &ProjectGatesPlugin{
		LoadCheck: func() (string, bool) {
			return "Высокая нагрузка CPU: loadavg(1m)=9.00 > 4 ядер", true
		},
	}
	if err := hctx.Register(pg); err != nil {
		t.Fatal(err)
	}

	ev := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "reviewing",
		BaseSHA:   base,
		EndSHA:    base,
		State:     &core.FlowState{Repos: reposState, ReadonlyHeads: roHeads, End: base},
	}
	err = hctx.Hooks.EmitValidateDone(ctx, hctx, ev)
	if err == nil {
		t.Fatal("expected aggregated multi-repo failure")
	}
	msg := err.Error()
	if strings.Count(msg, "\n  error: shared\n") != 1 {
		t.Fatalf("expected deduplicated 'error: shared' across repos in Failures, got:\n%s", msg)
	}
	if !strings.Contains(msg, "error: b-only") {
		t.Fatalf("expected 'error: b-only' in aggregated output, got:\n%s", msg)
	}
	if !strings.Contains(msg, "RESULT: FAIL (") {
		t.Fatalf("expected RESULT: FAIL in multi-repo error, got:\n%s", msg)
	}
	if !strings.Contains(stderr.String(), "[yah warn] Высокая нагрузка CPU") {
		t.Fatalf("expected load warning on hctx.Stderr on failure, got %q", stderr.String())
	}

	// Now make both worktrees pass and verify non-blocking warning in ev.Warnings.
	for _, target := range scope.Targets(ev.State, nil, base, base) {
		if target.IsWorkspaceRoot {
			continue
		}
		if err := os.WriteFile(filepath.Join(target.Path, ".yah.json"), []byte(`{"routine_checks":["true"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	evPass := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "reviewing",
		BaseSHA:   base,
		EndSHA:    base,
		State:     &core.FlowState{Repos: reposState, ReadonlyHeads: roHeads, End: base},
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, evPass); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	if len(evPass.Warnings) == 0 || !strings.Contains(evPass.Warnings[0], "Высокая нагрузка CPU") {
		t.Fatalf("expected non-blocking load warning in ev.Warnings, got %v", evPass.Warnings)
	}
}
