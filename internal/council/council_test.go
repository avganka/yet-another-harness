package council

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"yah/internal/core"
)

func TestParseMemberSpecs(t *testing.T) {
	members, err := ParseMemberSpecs("claude:sonnet@critic,codex,opencode:openai/gpt-5@architect")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(members) != 3 {
		t.Fatalf("expected 3 members, got %d", len(members))
	}
	if members[0].Agent != "claude" || members[0].Model != "sonnet" || members[0].Lens != LensCritic {
		t.Fatalf("unexpected member[0]: %+v", members[0])
	}
	if members[1].Agent != "codex" || members[1].Model != "" || members[1].Lens != LensMinimalist {
		t.Fatalf("unexpected member[1]: %+v", members[1])
	}
	if members[2].Agent != "opencode" || members[2].Model != "openai/gpt-5" || members[2].Lens != LensArchitect {
		t.Fatalf("unexpected member[2]: %+v", members[2])
	}

	// Alias "agy" + legacy suffix, explicit "#effort", and colons inside model IDs.
	ext, err := ParseMemberSpecs("agy:gemini-4-neon-high@minimalist,opencode:openrouter/model:free#high@critic,codex:gpt-6.3-astra#high")
	if err != nil {
		t.Fatalf("unexpected error for extended specs: %v", err)
	}
	if len(ext) != 3 {
		t.Fatalf("expected 3 extended members, got %d", len(ext))
	}
	if ext[0].Agent != "antigravity" || ext[0].Model != "gemini-4-neon" || ext[0].Effort != "high" || ext[0].Lens != LensMinimalist {
		t.Fatalf("unexpected ext[0]: %+v", ext[0])
	}
	if ext[1].Agent != "opencode" || ext[1].Model != "openrouter/model:free" || ext[1].Effort != "high" || ext[1].Lens != LensCritic {
		t.Fatalf("unexpected ext[1]: %+v", ext[1])
	}
	if ext[2].Agent != "codex" || ext[2].Model != "gpt-6.3-astra" || ext[2].Effort != "high" || ext[2].Lens != LensArchitect {
		t.Fatalf("unexpected ext[2]: %+v", ext[2])
	}

	if _, err := ParseMemberSpecs("unknowncli"); err == nil {
		t.Fatal("expected error for unknown CLI")
	}
	if _, err := ParseMemberSpecs("claude@invalidlens"); err == nil {
		t.Fatal("expected error for unknown lens")
	}
	if _, err := ParseMemberSpecs("claude:--dangerously-skip-permissions"); err == nil {
		t.Fatal("expected error for leading-dash model flag injection")
	}
	// Empty leading/trailing commas must not shift lens order.
	sparse, err := ParseMemberSpecs(",claude,,codex,")
	if err != nil {
		t.Fatalf("unexpected error for sparse specs: %v", err)
	}
	if len(sparse) != 2 || sparse[0].Lens != LensCritic || sparse[1].Lens != LensMinimalist {
		t.Fatalf("expected critic then minimalist for sparse specs, got: %+v", sparse)
	}
}

func TestResolveMembersAutoDetectAndFallback(t *testing.T) {
	// 3 CLIs installed -> picks 3 distinct CLIs with 3 distinct lenses.
	haveThree := func(bin string) (string, error) {
		if bin == "claude" || bin == "codex" || bin == "agy" {
			return "/usr/local/bin/" + bin, nil
		}
		return "", errors.New("not found")
	}
	m3, err := ResolveMembers(nil, nil, haveThree)
	if err != nil {
		t.Fatal(err)
	}
	if len(m3) != 3 || m3[0].Agent != "claude" || m3[1].Agent != "codex" || m3[2].Agent != "antigravity" {
		t.Fatalf("unexpected 3-CLI auto-detect: %+v", m3)
	}
	if m3[0].Lens != LensCritic || m3[1].Lens != LensMinimalist || m3[2].Lens != LensArchitect {
		t.Fatalf("expected distinct lenses, got: %+v", m3)
	}

	// Single CLI installed -> 2 isolated sessions with opposing lenses.
	haveOne := func(bin string) (string, error) {
		if bin == "codex" {
			return "/usr/local/bin/codex", nil
		}
		return "", errors.New("not found")
	}
	m1, err := ResolveMembers(nil, nil, haveOne)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1) != 2 || m1[0].Agent != "codex" || m1[1].Agent != "codex" || m1[0].Lens == m1[1].Lens {
		t.Fatalf("expected 2 opposing-lens sessions for single CLI, got: %+v", m1)
	}

	// Zero CLIs installed -> manual fallback with 2 blind prompts.
	haveNone := func(string) (string, error) { return "", errors.New("not found") }
	m0, err := ResolveMembers(nil, nil, haveNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(m0) != 2 || m0[0].Agent != "manual" || m0[1].Agent != "manual" {
		t.Fatalf("expected 2 manual members, got: %+v", m0)
	}

	// Config overrides auto-detect.
	cfg := &core.CouncilConfig{
		Members: []core.CouncilMemberConfig{
			{Agent: "agy", Model: "gemini-2.5-pro", Effort: "high", Lens: "critic"},
			{Agent: "claude", Model: "sonnet", Lens: "architect"},
		},
	}
	mc, err := ResolveMembers(nil, cfg, haveNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(mc) != 2 || mc[0].Agent != "antigravity" || mc[0].Effort != "high" || mc[1].Agent != "claude" {
		t.Fatalf("expected config members, got: %+v", mc)
	}
}

func TestBuildBlindPromptEnforcesReadOnlyAndNoUserAttribution(t *testing.T) {
	p := BuildBlindPrompt("/repo", LensCritic, "Задача: добавить кэш.\nКандидат: Redis кластер.")
	if !strings.Contains(p, "READ-ONLY") {
		t.Fatal("expected READ-ONLY constraint in blind prompt")
	}
	if !strings.Contains(p, "Автор кандидата неизвестен") {
		t.Fatal("expected blind attribution disclaimer in prompt")
	}
	lower := strings.ToLower(p)
	if strings.Contains(lower, "пользователь предложил") || strings.Contains(lower, "user proposed") {
		t.Fatal("blind prompt must not attribute candidate to the user")
	}
}

func TestRunParallelReadOnlyFlagsPartialFailureAndRedaction(t *testing.T) {
	var mu sync.Mutex
	seenArgs := map[string][]string{}

	mockExec := func(_ context.Context, _, bin string, args []string, _ string) (string, string, error) {
		mu.Lock()
		seenArgs[bin] = append([]string(nil), args...)
		mu.Unlock()

		switch bin {
		case "claude":
			return `{"type":"result","result":"Вердикт: пересмотреть\nПроверенные файлы: cmd/yah/main.go\nГлавные возражения:\n- Лишняя сложность. Токен ghp_1234567890abcdefghijklmnop1234567890 не должен утекать."}`, "", nil
		case "codex":
			return `{"type":"thread.started","thread_id":"t1"}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","text":"Вердикт: отклонить\nПроверенные файлы: internal/core/config.go\nГлавные возражения:\n- Есть более простой путь."}}`, "", nil
		case "agy":
			return "", "rate limit exceeded (Authorization: Bearer supersecretpayload123)", errors.New("exit status 1")
		case "opencode":
			return `{"type":"text","part":{"text":"Вердикт: поддержать с оговорками\nАльтернатива:\n- Без нового слоя."}}`, "", nil
		default:
			return "", "unknown", errors.New("unknown")
		}
	}
	alwaysFound := func(bin string) (string, error) { return "/bin/" + bin, nil }

	members := []Member{
		normalizeMember(Member{Agent: "claude", Model: "sonnet", Lens: LensCritic}, 0),
		normalizeMember(Member{Agent: "codex", Effort: "high", Lens: LensMinimalist}, 1),
		normalizeMember(Member{Agent: "antigravity", Model: "gemini-4-neon-high", Lens: LensArchitect}, 2),
		normalizeMember(Member{Agent: "opencode", Model: "openai/gpt-5", Effort: "high", Lens: LensArchitect}, 3),
	}

	report, err := Run(context.Background(), Options{
		Dir:            "/repo",
		Brief:          "Проверить идею выноса в отдельный сервис.",
		SourceLabels:   []string{"stdin"},
		Members:        members,
		TimeoutSeconds: 30,
		Exec:           mockExec,
		LookPath:       alwaysFound,
	})
	if err != nil {
		t.Fatalf("expected partial success to succeed, got error: %v", err)
	}
	if len(report.Results) != 4 {
		t.Fatalf("expected 4 results, got %d", len(report.Results))
	}

	// Verify read-only flags for every CLI.
	claudeArgs := strings.Join(seenArgs["claude"], " ")
	if !strings.Contains(claudeArgs, "--permission-mode plan") || !strings.Contains(claudeArgs, "--restricted") || !strings.Contains(claudeArgs, "--disallowedTools Edit,Write,NotebookEdit") || !strings.Contains(claudeArgs, "--no-session-persistence") {
		t.Fatalf("claude missing read-only/restricted/ephemeral flags: %s", claudeArgs)
	}
	codexArgs := strings.Join(seenArgs["codex"], " ")
	if !strings.Contains(codexArgs, "-s read-only") || !strings.Contains(codexArgs, "--ephemeral") || !strings.Contains(codexArgs, "--effort high") {
		t.Fatalf("codex missing read-only/ephemeral/effort flags: %s", codexArgs)
	}
	agyRawArgs := seenArgs["agy"]
	agyArgs := strings.Join(agyRawArgs, " ")
	if slices.Contains(agyRawArgs, "--mode") ||
		!slices.Contains(agyRawArgs, "--disable-slash-commands") ||
		!slices.Contains(agyRawArgs, "--sandbox") ||
		!strings.Contains(agyArgs, "--model gemini-4-neon") ||
		!strings.Contains(agyArgs, "--effort high") ||
		!strings.Contains(agyArgs, "--output-format json") ||
		!strings.Contains(agyArgs, "-p=") {
		t.Fatalf("agy must use --disable-slash-commands --sandbox --model --effort --output-format json --settings and -p=<prompt> without --mode: %s", agyArgs)
	}
	settingsIdx := slices.Index(agyRawArgs, "--settings")
	if settingsIdx == -1 || settingsIdx+1 >= len(agyRawArgs) {
		t.Fatalf("agy missing --settings <json>: %v", agyRawArgs)
	}
	var agySettings struct {
		EnableTerminalSandbox bool   `json:"enableTerminalSandbox"`
		ToolPermission        string `json:"toolPermission"`
		Permissions           struct {
			Deny  []string `json:"deny"`
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(agyRawArgs[settingsIdx+1]), &agySettings); err != nil {
		t.Fatalf("agy --settings must be valid JSON: %v (raw=%q)", err, agyRawArgs[settingsIdx+1])
	}
	wantDeny := []string{"write_file(*)", "mcp(*)", "read_url(*)", "execute_url(*)"}
	wantAllow := []string{
		"command(rg)", "command(grep)", "command(ls)", "command(find)",
		"command(cat)", "command(head)", "command(tail)", "command(wc)", "command(tree)",
		"command(git status)", "command(git diff)", "command(git log)",
		"command(git show)", "command(git ls-files)", "command(git rev-parse)",
	}
	if !agySettings.EnableTerminalSandbox ||
		agySettings.ToolPermission != "request-review" ||
		!slices.Equal(agySettings.Permissions.Deny, wantDeny) ||
		!slices.Equal(agySettings.Permissions.Allow, wantAllow) {
		t.Fatalf("unexpected agy --settings: %+v", agySettings)
	}
	opencodeArgs := strings.Join(seenArgs["opencode"], " ")
	if !strings.Contains(opencodeArgs, "--agent plan") || !strings.Contains(opencodeArgs, "--archived") || !strings.Contains(opencodeArgs, "--model openai/gpt-5#high") || strings.Contains(opencodeArgs, "--auto") {
		t.Fatalf("opencode must use --agent plan --archived --model openai/gpt-5#high and must NOT pass --auto: %s", opencodeArgs)
	}

	// Verify parsed verdicts & secret redaction.
	if report.Results[0].Status != "ok" || report.Results[0].Verdict != "пересмотреть" {
		t.Fatalf("unexpected claude result: %+v", report.Results[0])
	}
	if strings.Contains(report.Results[0].Response, "ghp_123456") {
		t.Fatalf("expected secret redaction in response: %s", report.Results[0].Response)
	}
	if report.Results[1].Status != "ok" || report.Results[1].Verdict != "отклонить" {
		t.Fatalf("unexpected codex result: %+v", report.Results[1])
	}
	if report.Results[2].Status != "error" || strings.Contains(report.Results[2].Error, "supersecretpayload123") {
		t.Fatalf("expected redacted error for agy, got: %+v", report.Results[2])
	}
	if report.Results[3].Status != "ok" || report.Results[3].Verdict != "поддержать с оговорками" {
		t.Fatalf("unexpected opencode result: %+v", report.Results[3])
	}

	md := FormatMarkdown(report)
	if !strings.Contains(md, "Сводка участников") || !strings.Contains(md, "пересмотреть") || !strings.Contains(md, "отклонить") {
		t.Fatalf("markdown report missing comparison details:\n%s", md)
	}
}

func TestRunAllFailReturnsError(t *testing.T) {
	failExec := func(context.Context, string, string, []string, string) (string, string, error) {
		return "", "boom", errors.New("exit 1")
	}
	alwaysFound := func(bin string) (string, error) { return "/bin/" + bin, nil }
	report, err := Run(context.Background(), Options{
		Dir:      "/repo",
		Brief:    "Check idea",
		Members:  []Member{normalizeMember(Member{Agent: "claude", Lens: LensCritic}, 0)},
		Exec:     failExec,
		LookPath: alwaysFound,
	})
	if err == nil {
		t.Fatal("expected error when all members fail")
	}
	if report == nil || len(report.Results) != 1 || report.Results[0].Status != "error" {
		t.Fatalf("expected report with error details, got: %+v", report)
	}
}

func TestDryRunDoesNotExecuteCLIsAndRedactsSecrets(t *testing.T) {
	called := false
	execFn := func(context.Context, string, string, []string, string) (string, string, error) {
		called = true
		return "", "", nil
	}
	report, err := Run(context.Background(), Options{
		Dir:     "/repo",
		Brief:   "Check idea with code:\n```go\nvar tok = \"ghp_1234567890abcdefghijklmnop1234567890\"\n```",
		Members: []Member{normalizeMember(Member{Agent: "claude", Lens: LensCritic}, 0)},
		DryRun:  true,
		Exec:    execFn,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if called {
		t.Fatal("dry-run must not execute CLIs")
	}
	if len(report.Results) != 1 || report.Results[0].Status != StatusManual || report.Results[0].Prompt == "" {
		t.Fatalf("unexpected dry-run result: %+v", report.Results)
	}
	if strings.Contains(report.Results[0].Prompt, "ghp_123456") {
		t.Fatalf("dry-run prompt must redact secrets: %s", report.Results[0].Prompt)
	}
	md := FormatMarkdown(report)
	if !strings.Contains(md, "````text") {
		t.Fatalf("expected 4-backtick dynamic fence when prompt contains triple backticks:\n%s", md)
	}
}

func TestProviderErrorEnvelopesAndEnvSanitizationAndBriefTruncation(t *testing.T) {
	// Claude returns exit 0 with is_error=true -> must be marked error, not ok.
	if _, err := extractCLIResponse("claude", `{"type":"result","is_error":true,"result":"account on hold"}`); err == nil || !strings.Contains(err.Error(), "account on hold") {
		t.Fatalf("expected error from claude is_error envelope, got: %v", err)
	}
	// Codex JSONL error / turn.failed -> must be marked error, not raw JSONL ok.
	if _, err := extractCLIResponse("codex", "{\"type\":\"thread.started\"}\n{\"type\":\"error\",\"message\":\"rate limit exceeded\"}"); err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected error from codex error event, got: %v", err)
	}
	if _, err := extractCLIResponse("codex", `{"type":"turn.failed","error":{"message":"context window exceeded"}}`); err == nil || !strings.Contains(err.Error(), "context window exceeded") {
		t.Fatalf("expected error from codex turn.failed event, got: %v", err)
	}
	if got, err := extractCLIResponse("codex", `{"type":"thread.started"}`); err != nil || got != "" {
		t.Fatalf("expected empty text (not raw JSONL) for codex without messages: got=%q err=%v", got, err)
	}
	// OpenCode partial text followed by fatal error -> must return error; transient retry + text -> ok.
	if _, err := extractCLIResponse("opencode", "{\"type\":\"text\",\"part\":{\"text\":\"partial\"}}\n{\"type\":\"error\",\"error\":{\"message\":\"upstream 500\"}}"); err == nil || !strings.Contains(err.Error(), "upstream 500") {
		t.Fatalf("expected error from opencode fatal error after partial text, got: %v", err)
	}
	if got, err := extractCLIResponse("opencode", "{\"type\":\"retry\",\"error\":{\"message\":\"ECONNRESET\"}}\n{\"type\":\"text\",\"part\":{\"text\":\"recovered\"}}"); err != nil || got != "recovered" {
		t.Fatalf("expected recovered text after transient retry, got=%q err=%v", got, err)
	}
	// Agy returns exit 0 with status=ERROR -> must be marked error.
	if _, err := extractCLIResponse("agy", `{"status":"ERROR","error":"quota exceeded"}`); err == nil || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("expected error from agy ERROR envelope, got: %v", err)
	}
	// Agy returns exit 0 with status=SUCCESS and response -> clean text.
	if got, err := extractCLIResponse("agy", `{"status":"SUCCESS","response":"Вердикт: пересмотреть"}`); err != nil || got != "Вердикт: пересмотреть" {
		t.Fatalf("unexpected agy SUCCESS parse: got=%q err=%v", got, err)
	}
	// Nested CLAUDECODE env stripped.
	cleaned := sanitizedChildEnv([]string{"PATH=/usr/bin", "CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/tmp"})
	joined := strings.Join(cleaned, ";")
	if strings.Contains(joined, "CLAUDECODE") || strings.Contains(joined, "CLAUDE_CODE_ENTRYPOINT") || !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatalf("unexpected sanitized env: %v", cleaned)
	}
	// Brief truncation strictly respects maxBytes and UTF-8 validity.
	huge := strings.Repeat("Привет мир! ", 500)
	trunc := truncateBriefUTF8(huge, 400)
	if len(trunc) > 400 || !utf8.ValidString(trunc) || !strings.Contains(trunc, "сокращено") || !strings.HasPrefix(trunc, "Привет") {
		t.Fatalf("unexpected brief truncation: len=%d validUTF8=%v sample=%q", len(trunc), utf8.ValidString(trunc), trunc[:min(80, len(trunc))])
	}
	// Timeout error reports clean message.
	timeoutExec := func(ctx context.Context, _, _ string, _ []string, _ string) (string, string, error) {
		return "", "", context.DeadlineExceeded
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := runMemberCLI(ctx, "/repo", normalizeMember(Member{Agent: "codex", Lens: LensCritic}, 0), "prompt", timeoutExec, nil)
	if err == nil || !strings.Contains(err.Error(), "таймаут") {
		t.Fatalf("expected timeout error message, got: %v", err)
	}
}

func TestDiversityWarningSingleFamilySingleSuccessAndMultiFamily(t *testing.T) {
	// Same CLI in two lenses -> single-family warning.
	sameCLI := &Report{
		Dir: "/repo",
		Results: []MemberResult{
			{Member: normalizeMember(Member{Agent: "codex", Lens: LensCritic}, 0), Status: StatusOK, Verdict: "пересмотреть"},
			{Member: normalizeMember(Member{Agent: "codex", Lens: LensMinimalist}, 1), Status: StatusOK, Verdict: "отклонить"},
		},
	}
	mdSame := FormatMarkdown(sameCLI)
	if !strings.Contains(mdSame, "односемейный консилиум") || !strings.Contains(mdSame, "`codex`") {
		t.Fatalf("expected single-family warning for same CLI, got:\n%s", mdSame)
	}

	// Same provider across different CLIs (claude + opencode:anthropic/..., antigravity:gemini + opencode:google/gemini, antigravity:claude + claude).
	for _, tc := range [][]MemberResult{
		{
			{Member: normalizeMember(Member{Agent: "claude", Model: "sonnet", Lens: LensCritic}, 0), Status: StatusOK},
			{Member: normalizeMember(Member{Agent: "opencode", Model: "anthropic/claude-opus", Lens: LensMinimalist}, 1), Status: StatusOK},
		},
		{
			{Member: normalizeMember(Member{Agent: "antigravity", Model: "gemini-2.5-pro", Lens: LensCritic}, 0), Status: StatusOK},
			{Member: normalizeMember(Member{Agent: "antigravity", Model: "gemini-2.5-flash", Lens: LensMinimalist}, 1), Status: StatusOK},
		},
		{
			{Member: normalizeMember(Member{Agent: "antigravity", Model: "claude-sonnet", Lens: LensCritic}, 0), Status: StatusOK},
			{Member: normalizeMember(Member{Agent: "claude", Lens: LensMinimalist}, 1), Status: StatusOK},
		},
		{
			{Member: normalizeMember(Member{Agent: "antigravity", Model: "gemini-2.5-pro", Lens: LensCritic}, 0), Status: StatusOK},
			{Member: normalizeMember(Member{Agent: "opencode", Model: "google/gemini-2.5-pro", Lens: LensMinimalist}, 1), Status: StatusOK},
		},
	} {
		if w := computeDiversityWarning(tc, false); !strings.Contains(w, "односемейный консилиум") {
			t.Fatalf("expected single-family warning for %+v, got %q", tc, w)
		}
	}

	// Single successful participant (others errored) -> single-participant warning.
	singleOK := &Report{
		Dir: "/repo",
		Results: []MemberResult{
			{Member: normalizeMember(Member{Agent: "codex", Lens: LensCritic}, 0), Status: StatusOK},
			{Member: normalizeMember(Member{Agent: "claude", Lens: LensMinimalist}, 1), Status: StatusError, Error: "quota"},
		},
	}
	mdSingle := FormatMarkdown(singleOK)
	if !strings.Contains(mdSingle, "только 1 участник") {
		t.Fatalf("expected single-participant warning, got:\n%s", mdSingle)
	}

	// Multi-family (opencode:openai/... + opencode:anthropic/..., codex + antigravity, and 3-member repo council) -> no warning.
	multiOpencode := []MemberResult{
		{Member: normalizeMember(Member{Agent: "opencode", Model: "openai/gpt-5", Lens: LensCritic}, 0), Status: StatusOK},
		{Member: normalizeMember(Member{Agent: "opencode", Model: "anthropic/claude-sonnet", Lens: LensMinimalist}, 1), Status: StatusOK},
	}
	if w := computeDiversityWarning(multiOpencode, false); w != "" {
		t.Fatalf("expected no warning for distinct opencode providers, got %q", w)
	}
	multiCLI := []MemberResult{
		{Member: normalizeMember(Member{Agent: "codex", Lens: LensMinimalist}, 0), Status: StatusOK},
		{Member: normalizeMember(Member{Agent: "antigravity", Lens: LensArchitect}, 1), Status: StatusOK},
	}
	if w := computeDiversityWarning(multiCLI, false); w != "" {
		t.Fatalf("expected no warning for codex + antigravity, got %q", w)
	}
	threeFamilies := []MemberResult{
		{Member: normalizeMember(Member{Agent: "codex", Model: "gpt-6.3-astra", Effort: "high", Lens: LensCritic}, 0), Status: StatusOK},
		{Member: normalizeMember(Member{Agent: "antigravity", Model: "gemini-4-neon", Effort: "high", Lens: LensMinimalist}, 1), Status: StatusOK},
		{Member: normalizeMember(Member{Agent: "opencode", Model: "opencode-go/glm-5.4", Lens: LensArchitect}, 2), Status: StatusOK},
	}
	if w := computeDiversityWarning(threeFamilies, false); w != "" {
		t.Fatalf("expected no warning for 3 independent families, got %q", w)
	}
	if w := computeDiversityWarning(sameCLI.Results, true); w != "" {
		t.Fatalf("expected no warning in dry-run, got %q", w)
	}
}
