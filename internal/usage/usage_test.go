package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestAntigravityRoleDetectionFallbackSubagentAndIsolation(t *testing.T) {
	// 1. Static markers in detectRoleFromText
	for _, r := range []string{"planner", "builder", "reviewer", "researcher"} {
		if got, _ := detectRoleFromText("<!-- yah:worker role="+r+" -->\nПривет", "demo"); got != r {
			t.Errorf("detectRoleFromText(worker %s) = %q, want %s", r, got, r)
		}
		if got, _ := detectRoleFromText("<!-- yah:role="+r+" -->\nПривет", "demo"); got != r {
			t.Errorf("detectRoleFromText(role %s) = %q, want %s", r, got, r)
		}
	}

	repo := initTestRepo(t)
	git := core.NewExecGitRunner()
	wt := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(wt); err == nil {
		wt = resolved
	}
	// Set StartedAt and TargetBranch in FlowState for live duration_sec/target_branch test.
	if err := core.NewFileStateStore(git).WithLock(context.Background(), repo, "my-feat", func(s *core.FlowState, save func(string) error) error {
		s.StartedAt = 1700000000
		s.TargetBranch = "release/v0.4.0"
		return save("building")
	}); err != nil {
		t.Fatal(err)
	}

	agyDir := t.TempDir()
	makeConv := func(convID, transcript, full string) {
		dir := filepath.Join(agyDir, "sess1", "brain", convID, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
			t.Fatal(err)
		}
		if full != "" {
			if err := os.WriteFile(filepath.Join(dir, "transcript_full.jsonl"), []byte(full), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Conv 1: Truncated USER_INPUT in transcript.jsonl -> fallback to >64KB transcript_full.jsonl (planner, old format without <!-- yah:worker -->)
	// Also includes a follow-up USER_INPUT quoting another slug to verify it does not falsely discard the matched session.
	bigPad := strings.Repeat("x", 70*1024)
	fullConv1, _ := json.Marshal(map[string]any{
		"type":    "USER_INPUT",
		"content": bigPad + "\nТы Planner · my-feat. Работай только в " + wt,
	})
	makeConv("c-planner",
		`{"type":"USER_INPUT","content":"<truncated 70000 chars>","truncated_fields":["content"]}`+"\n"+
			`{"type":"USER_INPUT","content":"Сравни с Planner · other-feat"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon","input_tokens":100,"cache_read_tokens":900,"output_tokens":50}`+"\n",
		string(fullConv1)+"\n",
	)

	// Conv 2: Subagent (no USER_INPUT, has SYSTEM_MESSAGE + tool_calls referencing wt)
	makeConv("c-subagent",
		`{"type":"SYSTEM_MESSAGE","content":"Subagent context"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon","input_tokens":200,"cache_read_tokens":800,"output_tokens":40,"tool_calls":[{"args":{"path":"`+wt+`/file.go"}}]}`+"\n",
		"",
	)

	// Conv 3: Orchestrator/regular chat (has USER_INPUT without YAH role marker, even in transcript_full.jsonl, with tool_calls referencing wt) -> MUST be excluded
	makeConv("c-orch",
		`{"type":"USER_INPUT","content":"Посмотри файл в `+wt+`"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon","input_tokens":500,"cache_read_tokens":500,"output_tokens":100,"tool_calls":[{"args":{"path":"`+wt+`/a.go"}}]}`+"\n",
		`{"type":"USER_INPUT","content":"Посмотри файл в `+wt+`"}`+"\n",
	)

	// Conv 4: Cross-feature contamination (explicit marker for other-feat, even with tool_calls referencing wt) -> MUST be excluded
	makeConv("c-other",
		`{"type":"USER_INPUT","content":"Ты Builder · other-feat. Работай только в /other/wt"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","model":"gemini-4-neon","input_tokens":700,"cache_read_tokens":300,"output_tokens":100,"tool_calls":[{"args":{"path":"`+wt+`/b.go"}}]}`+"\n",
		"",
	)

	rep, err := Collect(context.Background(), git, repo, Options{
		Slug:              "my-feat",
		Worktree:          wt,
		AgySessionsDir:    agyDir,
		CodexSessionsDir:  filepath.Join(t.TempDir(), "none"),
		ClaudeProjectsDir: filepath.Join(t.TempDir(), "none"),
		OpenCodeDBPath:    filepath.Join(t.TempDir(), "none.db"),
		Now:               func() time.Time { return time.Unix(1700000754, 0) }, // 754s = 12m34s
		YahVersion:        "v0.4.0",
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(rep.Sessions) != 2 {
		t.Fatalf("expected 2 sessions (planner + subagent), got %d: %+v", len(rep.Sessions), rep.Sessions)
	}
	if rep.ByRole["planner"].TotalTokens() != 1050 {
		t.Errorf("unexpected planner tokens: %+v", rep.ByRole["planner"])
	}
	if rep.ByRole["subagent"].TotalTokens() != 1040 {
		t.Errorf("unexpected subagent tokens: %+v", rep.ByRole["subagent"])
	}
	if _, hasUnknown := rep.ByRole["unknown"]; hasUnknown {
		t.Errorf("expected no unknown role, got %+v", rep.ByRole["unknown"])
	}
	if rep.DurationSec != 754 {
		t.Errorf("expected DurationSec=754, got %d", rep.DurationSec)
	}
	if rep.TargetBranch != "release/v0.4.0" || rep.YahVersion != "v0.4.0" {
		t.Errorf("expected TargetBranch=release/v0.4.0 YahVersion=v0.4.0, got %q / %q", rep.TargetBranch, rep.YahVersion)
	}
	formatted := FormatReport(rep)
	if !strings.Contains(formatted, "subagent") || !strings.Contains(formatted, "12m34s") || !strings.Contains(formatted, "release/v0.4.0") || !strings.Contains(formatted, "v0.4.0") {
		t.Errorf("FormatReport missing subagent, 12m34s, target_branch, or yah_version:\n%s", formatted)
	}
}

func TestOpenCodeTurnsAndDurationFormatting(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 not installed")
	}
	wt := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(wt); err == nil {
		wt = resolved
	}

	// 1. DB with session_message table -> turns counted
	dbWithMsgs := filepath.Join(t.TempDir(), "opencode1.db")
	sql1 := fmt.Sprintf(`
CREATE TABLE session_v2 (id TEXT, directory TEXT, title TEXT, model TEXT, tokens_input INTEGER, tokens_output INTEGER, tokens_reasoning INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER);
CREATE TABLE session_message (id TEXT, session_id TEXT, type TEXT, seq INTEGER);
INSERT INTO session_v2 VALUES ('oc-1', '%s', 'Builder · demo', 'opencode-go/glm-5.4', 100, 50, 0, 900, 0);
INSERT INTO session_message VALUES ('m1', 'oc-1', 'user', 1), ('m2', 'oc-1', 'assistant', 2), ('m3', 'oc-1', 'assistant', 3);
`, strings.ReplaceAll(wt, "'", "''"))
	if out, err := exec.Command("sqlite3", dbWithMsgs, sql1).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 init 1: %v (%s)", err, out)
	}
	got1 := scanOpenCode(context.Background(), dbWithMsgs, "demo", wt)
	if len(got1) != 1 || got1[0].Usage.Turns != 2 || got1[0].Role != "builder" {
		t.Fatalf("expected 1 session with Turns=2 and role=builder, got %+v", got1)
	}

	// 2. DB without session_message table -> graceful fallback turns=0
	dbNoMsgs := filepath.Join(t.TempDir(), "opencode2.db")
	sql2 := fmt.Sprintf(`
CREATE TABLE session_v2 (id TEXT, directory TEXT, title TEXT, model TEXT, tokens_input INTEGER, tokens_output INTEGER, tokens_reasoning INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER);
INSERT INTO session_v2 VALUES ('oc-2', '%s', 'Planner · demo', 'opencode-go/glm-5.4', 100, 50, 0, 900, 0);
`, strings.ReplaceAll(wt, "'", "''"))
	if out, err := exec.Command("sqlite3", dbNoMsgs, sql2).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 init 2: %v (%s)", err, out)
	}
	got2 := scanOpenCode(context.Background(), dbNoMsgs, "demo", wt)
	if len(got2) != 1 || got2[0].Usage.Turns != 0 || got2[0].Role != "planner" {
		t.Fatalf("expected 1 session with Turns=0 and role=planner, got %+v", got2)
	}
}

func TestDurationAndMetaFormatting(t *testing.T) {
	// Duration, target_branch, yah_version formatting in FormatAllSummaries & FormatReport
	summaries := []TaskSummary{
		{Slug: "with-dur", Event: "accepted", Timestamp: 1700000000, DurationSec: 3900, TargetBranch: "main", YahVersion: "v0.4.0", Usage: MetricsSnapshot{TokenUsage: core.TokenUsage{InputTokens: 100}, TotalTokens: 100}},
		{Slug: "old-task", Event: "merged", Timestamp: 1699990000, DurationSec: 0, Usage: MetricsSnapshot{TokenUsage: core.TokenUsage{InputTokens: 100}, TotalTokens: 100}},
	}
	allOut := FormatAllSummaries(summaries)
	if !strings.Contains(allOut, "1h05m") || !strings.Contains(allOut, "main") || !strings.Contains(allOut, "v0.4.0") || !strings.Contains(allOut, " - ") {
		t.Errorf("unexpected FormatAllSummaries output:\n%s", allOut)
	}
	noDurReport := FormatReport(TaskReport{Slug: "old-task", Source: "metrics_history", Total: core.TokenUsage{InputTokens: 100}})
	if strings.Contains(noDurReport, "длительность") || strings.Contains(noDurReport, "Целевая ветка") || strings.Contains(noDurReport, "Версия yah") {
		t.Errorf("expected no empty metadata lines when DurationSec/TargetBranch/YahVersion are empty:\n%s", noDurReport)
	}
}

func TestExtendedProviderTelemetryAndDiffLines(t *testing.T) {
	repo := initTestRepo(t)
	git := core.NewExecGitRunner()
	wtDir := filepath.Join(t.TempDir(), "ext-feat")
	runGit(t, repo, "worktree", "add", "-b", "feat/ext-feat", wtDir)
	if resolved, err := filepath.EvalSymlinks(wtDir); err == nil {
		wtDir = resolved
	}

	// Commit a code change (+2 lines) and a docs/features/ext-feat/ file (excluded) in wtDir.
	baseSHA, err := git.Run(context.Background(), wtDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "code.go"), []byte("package main\nvar x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wtDir, "docs", "features", "ext-feat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "docs", "features", "ext-feat", "spec.md"), []byte("a\nb\nc\nd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wtDir, "add", ".")
	runGit(t, wtDir, "commit", "-m", "add code")
	if err := core.NewFileStateStore(git).WithLock(context.Background(), wtDir, "ext-feat", func(s *core.FlowState, save func(string) error) error {
		s.ReviewBase = baseSHA
		return save("building")
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Antigravity: USER_INPUT + ask_question + tool_calls + <truncated N bytes>
	agyDir := t.TempDir()
	agyLogDir := filepath.Join(agyDir, "s1", "brain", "c1", ".system_generated", "logs")
	if err := os.MkdirAll(agyLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyLines := strings.Join([]string{
		`{"type":"USER_INPUT","content":"Ты Planner · ext-feat. Работай только в ` + wtDir + `"}`,
		`{"type":"PLANNER_RESPONSE","model":"gemini-4","input_tokens":100,"output_tokens":50,"content":"hello","tool_calls":[{"name":"ask_question","args":{}}]}`,
		`{"type":"PLANNER_RESPONSE","model":"gemini-4","input_tokens":100,"output_tokens":60,"content":"abc<truncated 100 bytes>","truncated_fields":["content"]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(agyLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Codex: task_started, function_call with turn_id, assistant message visible_chars
	codexDir := t.TempDir()
	codexDayDir := filepath.Join(codexDir, "2027", "01", "01")
	if err := os.MkdirAll(codexDayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexLines := strings.Join([]string{
		`{"type":"session_meta","payload":{"session_id":"codex-ext","cwd":"` + wtDir + `"}}`,
		`{"type":"turn_context","payload":{"cwd":"` + wtDir + `","model":"gpt-6","turn_id":"t1"}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"<environment_context>env</environment_context>"},{"text":"Ты Builder · ext-feat"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","turn_id":"t1"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"text":"done!"}]}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":50,"total_tokens":150}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":200,"cached_input_tokens":0,"output_tokens":100,"total_tokens":300}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDayDir, "rollout.jsonl"), []byte(codexLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Claude: user (!isMeta, non-tool_result vs tool_result), tool_use, text dedup, thinking_tokens
	claudeDir := t.TempDir()
	claudeProjDir := filepath.Join(claudeDir, encodeClaudeProjectDir(wtDir))
	if err := os.MkdirAll(claudeProjDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeLines := strings.Join([]string{
		`{"sessionId":"claude-ext","type":"user","message":{"role":"user","content":"Ты Reviewer · ext-feat"}}`,
		`{"sessionId":"claude-ext","type":"user","isMeta":true,"message":{"role":"user","content":"meta"}}`,
		`{"sessionId":"claude-ext","type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`{"sessionId":"claude-ext","type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-sonnet","content":[{"type":"tool_use","name":"bash"}],"usage":{"input_tokens":50,"output_tokens":100,"output_tokens_details":{"thinking_tokens":40}}}}`,
		`{"sessionId":"claude-ext","type":"assistant","message":{"id":"m2","role":"assistant","model":"claude-sonnet","content":[{"type":"text","text":"12345"}],"usage":{"input_tokens":50,"output_tokens":60}}}`,
		`{"sessionId":"claude-ext","type":"assistant","message":{"id":"m2","role":"assistant","model":"claude-sonnet","content":[{"type":"text","text":"67890"}],"usage":{"input_tokens":50,"output_tokens":80}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProjDir, "claude-ext.jsonl"), []byte(claudeLines), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. OpenCode (if sqlite3 available)
	openCodeDB := filepath.Join(t.TempDir(), "none.db")
	if _, err := exec.LookPath("sqlite3"); err == nil {
		openCodeDB = filepath.Join(t.TempDir(), "oc.db")
		sql := fmt.Sprintf(`
CREATE TABLE session_v2 (id TEXT, directory TEXT, title TEXT, model TEXT, tokens_input INTEGER, tokens_output INTEGER, tokens_reasoning INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER);
CREATE TABLE session_message (id TEXT, session_id TEXT, type TEXT, seq INTEGER);
CREATE TABLE session_part (id TEXT, session_id TEXT, message_id TEXT, type TEXT, data TEXT);
INSERT INTO session_v2 VALUES ('oc-ext', '%s', 'Researcher · ext-feat', 'oc/model', 100, 50, 10, 0, 0);
INSERT INTO session_message VALUES ('u1','oc-ext','user',1), ('a1','oc-ext','assistant',2), ('a2','oc-ext','assistant',3);
INSERT INTO session_part VALUES ('p1','oc-ext','a1','tool','{}'), ('p2','oc-ext','a2','text','{"text":"abcdef"}');
`, strings.ReplaceAll(wtDir, "'", "''"))
		if out, err := exec.Command("sqlite3", openCodeDB, sql).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3 init: %v (%s)", err, out)
		}
	}

	rep, err := Collect(context.Background(), git, repo, Options{
		Slug:              "ext-feat",
		Worktree:          wtDir,
		AgySessionsDir:    agyDir,
		CodexSessionsDir:  codexDir,
		ClaudeProjectsDir: claudeDir,
		OpenCodeDBPath:    openCodeDB,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	if rep.DiffLines != 2 {
		t.Errorf("DiffLines = %d, want 2", rep.DiffLines)
	}
	if agy := rep.ByRole["planner"]; agy.UserTurns != 2 || agy.ToolTurns != 1 || agy.VisibleChars != 129 {
		t.Errorf("unexpected planner (agy) usage: %+v", agy)
	}
	if codex := rep.ByRole["builder"]; codex.UserTurns != 1 || codex.ToolTurns != 1 || codex.VisibleChars != 5 {
		t.Errorf("unexpected builder (codex) usage: %+v", codex)
	}
	if claude := rep.ByRole["reviewer"]; claude.UserTurns != 1 || claude.ToolTurns != 1 || claude.VisibleChars != 10 || claude.OutputTokens != 140 || claude.ReasoningTokens != 40 {
		t.Errorf("unexpected reviewer (claude) usage: %+v", claude)
	}
	if _, err := exec.LookPath("sqlite3"); err == nil {
		if oc := rep.ByRole["researcher"]; oc.Turns != 2 || oc.UserTurns != 1 || oc.ToolTurns != 1 || oc.VisibleChars != 6 {
			t.Errorf("unexpected researcher (opencode) usage: %+v", oc)
		}
	}

	out := FormatReport(rep)
	for _, want := range []string{"Out/t:", "Out/Diff:", "tool:", "user:", "visible:", "diff (строк):     2", "Turns", "Vis"} {
		if !strings.Contains(out, want) {
			t.Errorf("FormatReport missing %q:\n%s", want, out)
		}
	}

	allOut := FormatAllSummaries([]TaskSummary{{
		Slug:      "ext-feat",
		Event:     "merged",
		Timestamp: 1700000000,
		DiffLines: 2,
		Usage:     rep.ToMetricsSnapshot(),
	}})
	for _, want := range []string{"Turns", "Out/t", "Vis", "Out/L"} {
		if !strings.Contains(allOut, want) {
			t.Errorf("FormatAllSummaries missing %q:\n%s", want, allOut)
		}
	}
}

func TestUsageSecurityAndDedupFixes(t *testing.T) {
	if got := FormatTokens(math.MinInt64); !strings.HasPrefix(got, "-") {
		t.Fatalf("FormatTokens(MinInt64) = %q", got)
	}

	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := initTestRepo(t)
	if err := RecordDispatchUsage(ctx, git, dir, DispatchUsageRecord{
		Slug:  "../evil",
		Usage: core.TokenUsage{InputTokens: 1},
	}); err == nil {
		t.Fatal("expected RecordDispatchUsage to reject invalid slug")
	}
	if _, err := Collect(ctx, git, dir, Options{Slug: "../evil"}); err == nil {
		t.Fatal("expected Collect to reject invalid slug")
	}

	deduped := deduplicateSessions([]SessionUsage{
		{
			Provider:  "codex",
			SessionID: "s1",
			Source:    "cli_dispatch",
			Role:      "builder",
			Usage:     core.TokenUsage{InputTokens: 100, Turns: 1, UserTurns: 1, ToolTurns: 2, VisibleChars: 50},
		},
		{
			Provider:  "codex",
			SessionID: "s1",
			Source:    "local_log",
			Role:      "unknown",
			Usage:     core.TokenUsage{InputTokens: 100},
		},
	})
	if len(deduped) != 1 || deduped[0].Source != "local_log" || deduped[0].Role != "builder" {
		t.Fatalf("expected local_log winner with preserved role, got %+v", deduped)
	}
	if deduped[0].Usage.UserTurns != 1 || deduped[0].Usage.ToolTurns != 2 || deduped[0].Usage.VisibleChars != 50 {
		t.Fatalf("expected zero fields backfilled from loser, got %+v", deduped[0].Usage)
	}

	if !textReferencesWorktree("prefix /tmp/wt-1234 and later /tmp/wt", "/tmp/wt") {
		t.Fatal("expected textReferencesWorktree to match second occurrence")
	}
	if textReferencesWorktree("only /tmp/wt-1234", "/tmp/wt") {
		t.Fatal("did not expect textReferencesWorktree to match partial prefix")
	}
}
