package usage

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestCollectAllProvidersAndDeduplication(t *testing.T) {
	repo := initTestRepo(t)
	wtDir := filepath.Join(t.TempDir(), "my-feature")
	runGit(t, repo, "worktree", "add", "-b", "feat/my-feature", wtDir)
	if resolved, err := filepath.EvalSymlinks(wtDir); err == nil {
		wtDir = resolved
	}

	// 1. Fake Antigravity transcript (Planner · my-feature)
	agyDir := t.TempDir()
	agyLogDir := filepath.Join(agyDir, "sesshash1", "brain", "conv-agy-1", ".system_generated", "logs")
	if err := os.MkdirAll(agyLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyLines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"Ты Planner · my-feature. Работай только в ` + wtDir + `, ветка feat/my-feature."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","model":"gemini-4-neon-medium","input_tokens":10000,"cache_read_tokens":0,"output_tokens":200}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","model":"gemini-4-neon-medium","input_tokens":2000,"cache_read_tokens":10000,"output_tokens":300}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(agyLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// Unrelated Antigravity session (must not match!)
	otherAgyDir := filepath.Join(agyDir, "sesshash2", "brain", "conv-other", ".system_generated", "logs")
	if err := os.MkdirAll(otherAgyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	otherAgy := `{"step_index":0,"type":"USER_INPUT","content":"Ты Planner · other-task. Работай только в /tmp/unrelated."}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","model":"gemini-4-neon-medium","input_tokens":99999,"cache_read_tokens":0,"output_tokens":999}` + "\n"
	if err := os.WriteFile(filepath.Join(otherAgyDir, "transcript.jsonl"), []byte(otherAgy), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Fake Codex session (Builder · my-feature)
	// Codex input_tokens (20000) INCLUDES cached_input_tokens (15000); output_tokens (800) INCLUDES reasoning_output_tokens (300).
	codexDir := t.TempDir()
	codexDayDir := filepath.Join(codexDir, "2026", "12", "28")
	if err := os.MkdirAll(codexDayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexLines := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"codex-sess-1","cwd":"` + wtDir + `"}}`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"gpt-6.2-sol"}}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"Ты Builder · my-feature. Выполни этап."}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":5000,"cached_input_tokens":0,"output_tokens":200,"reasoning_output_tokens":50,"total_tokens":5200}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":20000,"cached_input_tokens":15000,"output_tokens":800,"reasoning_output_tokens":300,"total_tokens":20800}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDayDir, "rollout-1.jsonl"), []byte(codexLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Fake Claude Code session (Reviewer · my-feature) with duplicate streaming message.id!
	claudeDir := t.TempDir()
	claudeProjDir := filepath.Join(claudeDir, encodeClaudeProjectDir(wtDir))
	if err := os.MkdirAll(claudeProjDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeLines := strings.Join([]string{
		`{"sessionId":"claude-sess-1","message":{"role":"user","content":"Ты Reviewer · my-feature. Проверь дифф."}}`,
		// Duplicate msg_1 lines (streaming chunks) — must only count once (the latest)!
		`{"sessionId":"claude-sess-1","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-5-5","usage":{"input_tokens":100,"cache_read_input_tokens":8000,"cache_creation_input_tokens":1000,"output_tokens":50}}}`,
		`{"sessionId":"claude-sess-1","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-5-5","usage":{"input_tokens":100,"cache_read_input_tokens":8000,"cache_creation_input_tokens":1000,"output_tokens":400}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProjDir, "claude-sess-1.jsonl"), []byte(claudeLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Also record a headless dispatch entry for the SAME claude-sess-1 with smaller numbers -> must deduplicate!
	git := core.NewExecGitRunner()
	if err := RecordDispatchUsage(context.Background(), git, wtDir, DispatchUsageRecord{
		Slug:      "my-feature",
		Role:      "reviewer",
		Provider:  "claude",
		SessionID: "claude-sess-1",
		Model:     "claude-sonnet-5-5",
		Usage: core.TokenUsage{
			InputTokens:     50,
			CacheReadTokens: 4000,
			OutputTokens:    100,
			Turns:           1,
		},
	}); err != nil {
		t.Fatalf("RecordDispatchUsage: %v", err)
	}
	// Also record a synthetic empty-session-id dispatch for the same (claude, reviewer) -> must not double-count!
	if err := RecordDispatchUsage(context.Background(), git, wtDir, DispatchUsageRecord{
		Slug:     "my-feature",
		Role:     "reviewer",
		Provider: "claude",
		Usage: core.TokenUsage{
			InputTokens: 9999,
		},
	}); err != nil {
		t.Fatalf("RecordDispatchUsage (empty sid): %v", err)
	}

	rep, err := Collect(context.Background(), git, repo, Options{
		Slug:              "my-feature",
		AgySessionsDir:    agyDir,
		CodexSessionsDir:  codexDir,
		ClaudeProjectsDir: claudeDir,
		OpenCodeDBPath:    filepath.Join(t.TempDir(), "nonexistent.db"),
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	if rep.Source != "live" {
		t.Fatalf("expected source=live, got %q", rep.Source)
	}
	if len(rep.Sessions) != 3 {
		t.Fatalf("expected 3 deduplicated sessions, got %d: %+v", len(rep.Sessions), rep.Sessions)
	}

	// Expected totals:
	// Antigravity: input=12000, cache_read=10000, cache_write=0, output=500, reasoning=0
	// Codex:       input=5000 (20000-15000), cache_read=15000, cache_write=0, output=500 (800-300), reasoning=300
	// Claude:      input=100, cache_read=8000, cache_write=1000, output=400, reasoning=0
	// Sum:         input=17100, cache_read=33000, cache_write=1000, output=1400, reasoning=300
	if rep.Total.InputTokens != 17100 {
		t.Errorf("InputTokens = %d, want 17100", rep.Total.InputTokens)
	}
	if rep.Total.CacheReadTokens != 33000 {
		t.Errorf("CacheReadTokens = %d, want 33000", rep.Total.CacheReadTokens)
	}
	if rep.Total.CacheWriteTokens != 1000 {
		t.Errorf("CacheWriteTokens = %d, want 1000", rep.Total.CacheWriteTokens)
	}
	if rep.Total.OutputTokens != 1400 {
		t.Errorf("OutputTokens = %d, want 1400", rep.Total.OutputTokens)
	}
	if rep.Total.ReasoningTokens != 300 {
		t.Errorf("ReasoningTokens = %d, want 300", rep.Total.ReasoningTokens)
	}
	// TotalInput = 17100 + 33000 + 1000 = 51100; CacheHit = 33000 / 51100 * 100 = 64.6%
	if rep.CacheHit != 64.6 {
		t.Errorf("CacheHit = %.1f, want 64.6", rep.CacheHit)
	}

	if rep.ByRole["planner"].CacheReadTokens != 10000 {
		t.Errorf("planner cache_read = %d, want 10000", rep.ByRole["planner"].CacheReadTokens)
	}
	if rep.ByRole["builder"].CacheReadTokens != 15000 {
		t.Errorf("builder cache_read = %d, want 15000", rep.ByRole["builder"].CacheReadTokens)
	}
	if rep.ByRole["reviewer"].CacheReadTokens != 8000 {
		t.Errorf("reviewer cache_read = %d, want 8000", rep.ByRole["reviewer"].CacheReadTokens)
	}

	formatted := FormatReport(rep)
	for _, want := range []string{"Задача: my-feature", "cache hit: 64.6%", "CacheWrite", "planner", "builder", "reviewer", "gemini-4-neon-medium"} {
		if !strings.Contains(formatted, want) {
			t.Errorf("FormatReport missing %q:\n%s", want, formatted)
		}
	}
}

func TestCollectFallsBackToMetricsHistoryEvenWithLiveAntigravity(t *testing.T) {
	repo := initTestRepo(t)
	git := core.NewExecGitRunner()
	commonDir, err := core.GitCommonDir(context.Background(), git, repo)
	if err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{
		"ts":        1700000000,
		"slug":      "archived-task",
		"event":     "merged",
		"fixes":     1,
		"fallbacks": 0,
		"usage": MetricsSnapshot{
			TokenUsage: core.TokenUsage{
				InputTokens:     4000,
				CacheReadTokens: 16000,
				OutputTokens:    1200,
			},
			TotalTokens: 21200,
			CacheHitPct: 80.0,
		},
	}
	raw, _ := json.Marshal(entry)
	if err := os.WriteFile(filepath.Join(commonDir, "yah-metrics.jsonl"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	// Even if Antigravity still has a local transcript for archived-task after worktree cleanup,
	// Collect must prefer the complete metrics_history snapshot (which includes CLI providers).
	agyDir := t.TempDir()
	agyLogDir := filepath.Join(agyDir, "s1", "brain", "c1", ".system_generated", "logs")
	if err := os.MkdirAll(agyLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyLines := `{"type":"USER_INPUT","content":"Ты Planner · archived-task. Работай только в /deleted/wt."}` + "\n" +
		`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon-medium","input_tokens":500,"cache_read_tokens":500,"output_tokens":100}` + "\n"
	if err := os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(agyLines), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Collect(context.Background(), git, repo, Options{
		Slug:              "archived-task",
		AgySessionsDir:    agyDir,
		CodexSessionsDir:  filepath.Join(t.TempDir(), "none"),
		ClaudeProjectsDir: filepath.Join(t.TempDir(), "none"),
		OpenCodeDBPath:    filepath.Join(t.TempDir(), "none.db"),
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if rep.Source != "metrics_history" {
		t.Fatalf("expected source=metrics_history after cleanup, got %q", rep.Source)
	}
	if rep.Total.TotalTokens() != 21200 || rep.CacheHit != 80.0 {
		t.Fatalf("unexpected history report: %+v", rep)
	}

	summaries, err := LoadMetricsSummaries(context.Background(), git, repo)
	if err != nil {
		t.Fatalf("LoadMetricsSummaries: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Slug != "archived-task" {
		t.Fatalf("unexpected summaries: %+v", summaries)
	}
	if out := FormatAllSummaries(summaries); !strings.Contains(out, "archived-task") || !strings.Contains(out, "80.0%") {
		t.Errorf("unexpected FormatAllSummaries:\n%s", out)
	}
}

func TestMatchingBoundariesNoFalsePositives(t *testing.T) {
	// 1. detectRoleFromText must not match slug prefix "auth" against "auth-v2".
	if _, matched := detectRoleFromText("Ты Builder · auth-v2. Работай в /tmp/auth-v2.", "auth"); matched {
		t.Error("detectRoleFromText falsely matched 'auth' against 'auth-v2'")
	}
	if role, matched := detectRoleFromText("Ты Builder · auth. Работай в /tmp/auth.", "auth"); !matched || role != "builder" {
		t.Errorf("detectRoleFromText failed exact match: role=%q matched=%v", role, matched)
	}

	// 2. branchMatchesSlug must not match feat/login-fix for slug "fix", but must match ticket prefix.
	if branchMatchesSlug("feat/login-fix", "fix") {
		t.Error("branchMatchesSlug falsely matched feat/login-fix for slug 'fix'")
	}
	if !branchMatchesSlug("feat/PROJ-123-fix", "fix") {
		t.Error("branchMatchesSlug should match ticket-prefixed feat/PROJ-123-fix")
	}
	if !branchMatchesSlug("feat/fix", "fix") {
		t.Error("branchMatchesSlug should match feat/fix")
	}

	// 3. scanClaude must not match sibling worktree /wt/auth-v2 when scanning /wt/auth.
	wtBase := t.TempDir()
	wtAuth := filepath.Join(wtBase, "auth")
	wtAuthV2 := filepath.Join(wtBase, "auth-v2")
	_ = os.MkdirAll(wtAuth, 0o755)
	_ = os.MkdirAll(wtAuthV2, 0o755)

	claudeDir := t.TempDir()
	siblingDir := filepath.Join(claudeDir, encodeClaudeProjectDir(wtAuthV2))
	_ = os.MkdirAll(siblingDir, 0o755)
	siblingJSONL := `{"sessionId":"s-v2","cwd":"` + wtAuthV2 + `","message":{"id":"m1","role":"assistant","model":"claude-opus-5","usage":{"input_tokens":5000,"output_tokens":500}}}` + "\n"
	_ = os.WriteFile(filepath.Join(siblingDir, "s-v2.jsonl"), []byte(siblingJSONL), 0o644)

	got := scanClaude(claudeDir, "auth", wtAuth)
	if len(got) != 0 {
		t.Errorf("scanClaude falsely matched sibling worktree auth-v2: %+v", got)
	}
}
