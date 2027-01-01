package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yah/internal/core"
)

func TestTelemetryPluginRecordsDiffLinesOnAcceptedAndMerged(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := t.TempDir()

	runGit := func(args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}

	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n\nfunc hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	featDir := filepath.Join(dir, "docs", "features", "demo")
	if err := os.MkdirAll(featDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(featDir, "spec.md"), []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "feat")
	endSHA := runGit("rev-parse", "HEAD")

	hctx := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	hctx.Now = func() time.Time { return time.Unix(1700000100, 0) }
	if err := hctx.Register(NewTelemetryPlugin()); err != nil {
		t.Fatal(err)
	}

	state := &core.FlowState{
		ReviewBase: baseSHA,
		End:        endSHA,
	}
	if err := hctx.Hooks.EmitAfterTransition(ctx, hctx, &core.TransitionEvent{
		Slug:      "demo",
		NextStage: "accepted",
		State:     state,
		BaseSHA:   baseSHA,
		EndSHA:    endSHA,
	}); err != nil {
		t.Fatalf("EmitAfterTransition: %v", err)
	}
	if err := hctx.Hooks.EmitAfterFinish(ctx, hctx, &core.FinishEvent{
		Slug:   "demo",
		Action: "merge",
		State:  state,
	}); err != nil {
		t.Fatalf("EmitAfterFinish: %v", err)
	}
	// Missing base SHA must not fail telemetry write.
	if err := hctx.Hooks.EmitAfterTransition(ctx, hctx, &core.TransitionEvent{
		Slug:      "no-base",
		NextStage: "accepted",
		State:     &core.FlowState{ReviewBase: "deadbeefdeadbeef"},
	}); err != nil {
		t.Fatalf("EmitAfterTransition (missing base): %v", err)
	}

	commonDir, err := core.GitCommonDir(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(commonDir, "yah-metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 metric lines, got %d:\n%s", len(lines), string(data))
	}
	for i, wantEvent := range []string{"accepted", "merged"} {
		var row map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &row); err != nil {
			t.Fatal(err)
		}
		if row["event"] != wantEvent {
			t.Errorf("line %d event = %v, want %s", i, row["event"], wantEvent)
		}
		if int(row["diff_lines"].(float64)) != 2 {
			t.Errorf("line %d diff_lines = %v, want 2", i, row["diff_lines"])
		}
	}
	var third map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &third); err != nil {
		t.Fatal(err)
	}
	if _, exists := third["diff_lines"]; exists {
		t.Errorf("expected no diff_lines when base SHA is invalid, got %v", third["diff_lines"])
	}
}
