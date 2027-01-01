package council

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"yah/internal/core"
)

func resolveCLIBinary(agent string) string {
	switch core.NormalizeAgentID(agent) {
	case "claude":
		if v := strings.TrimSpace(os.Getenv("YAH_CLAUDE_BIN")); v != "" {
			return v
		}
		return "claude"
	case "codex":
		if v := strings.TrimSpace(os.Getenv("YAH_CODEX_BIN")); v != "" {
			return v
		}
		return "codex"
	case "antigravity":
		if v := strings.TrimSpace(os.Getenv("YAH_AGY_BIN")); v != "" {
			return v
		}
		return "agy"
	case "opencode":
		if v := strings.TrimSpace(os.Getenv("YAH_OPENCODE_BIN")); v != "" {
			return v
		}
		return "opencode"
	default:
		return agent
	}
}

// sanitizedChildEnv strips nesting guard variables (e.g. CLAUDECODE) so child CLIs
// can be spawned cleanly when `yah council` is invoked from inside an agent session.
func sanitizedChildEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		k, _, ok := strings.Cut(entry, "=")
		if ok && (k == "CLAUDECODE" || k == "CLAUDE_CODE_ENTRYPOINT") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func defaultExec(ctx context.Context, dir, bin string, args []string, stdin string) (string, string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = sanitizedChildEnv(os.Environ())
	configureExecProcGroup(cmd)
	cmd.WaitDelay = time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// truncateBriefUTF8 caps brief at <= maxBytes along UTF-8 rune boundaries using ~75% head + ~25% tail.
func truncateBriefUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	// Reserve room for the elision marker so the final result strictly respects maxBytes.
	sampleMarker := fmt.Sprintf("\n\n[... сокращено %d байт ради лимита брифа %d байт ...]\n\n", len(s), maxBytes)
	contentBudget := maxBytes - len(sampleMarker)
	if contentBudget < 32 {
		return cutUTF8Prefix(s, maxBytes)
	}
	headBudget := (contentBudget * 3) / 4
	tailBudget := contentBudget - headBudget
	head := strings.TrimRight(cutUTF8Prefix(s, headBudget), "\n")
	tail := strings.TrimLeft(cutUTF8Suffix(s, tailBudget), "\n")
	elided := len(s) - len(head) - len(tail)
	if elided <= 0 {
		return cutUTF8Prefix(s, maxBytes)
	}
	marker := fmt.Sprintf("\n\n[... сокращено %d байт ради лимита брифа %d байт ...]\n\n", elided, maxBytes)
	res := head + marker + tail
	if len(res) > maxBytes {
		return cutUTF8Prefix(res, maxBytes)
	}
	return res
}

func cutUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func cutUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func normalizeAndValidateMember(m *Member) error {
	m.Agent = core.NormalizeAgentID(m.Agent)
	m.Model, m.Effort = core.NormalizeModelEffort(m.Agent, m.Model, m.Effort)
	if m.Model != "" && !core.ValidFlagValue(m.Model) {
		return fmt.Errorf("некорректная модель %q", m.Model)
	}
	if m.Effort != "" && !core.ValidFlagValue(m.Effort) {
		return fmt.Errorf("некорректный effort %q", m.Effort)
	}
	return nil
}

func runMemberCLI(ctx context.Context, dir string, m Member, prompt string, execFn ExecFunc, lookPath LookPathFunc) (string, error) {
	if err := normalizeAndValidateMember(&m); err != nil {
		return "", err
	}
	agent := m.Agent
	bin := resolveCLIBinary(agent)
	if lookPath != nil {
		if _, err := lookPath(bin); err != nil {
			return "", fmt.Errorf("CLI %q (%s) не найден в PATH", agent, bin)
		}
	}

	var args []string
	stdin := prompt
	var cleanup func()

	switch agent {
	case "claude":
		args = []string{
			"-p",
			"--output-format", "json",
			"--permission-mode", "plan",
			"--restricted",
			"--disallowedTools", "Edit,Write,NotebookEdit",
			"--no-session-persistence",
		}
		if m.Model != "" {
			args = append(args, "--model", m.Model)
		}
		if m.Effort != "" {
			args = append(args, "--effort", m.Effort)
		}

	case "codex":
		args = []string{
			"exec",
			"--json",
			"-s", "read-only",
			"--ephemeral",
		}
		if m.Model != "" {
			args = append(args, "--model", m.Model)
		}
		if m.Effort != "" {
			args = append(args, "--effort", m.Effort)
		}
		args = append(args, "-")

	case "antigravity":
		// Disable slash commands (avoids /plan injecting implementation_plan.md) and pass
		// explicit read-only sandbox + tool permissions so non-interactive -p runs can inspect
		// the repo without triggering CancelCascadeInvocation on soft-denied confirmations.
		const agyReadOnlySettings = `{"enableTerminalSandbox":true,"toolPermission":"request-review","permissions":{"deny":["write_file(*)","mcp(*)","read_url(*)","execute_url(*)"],"allow":["command(rg)","command(grep)","command(ls)","command(find)","command(cat)","command(head)","command(tail)","command(wc)","command(tree)","command(git status)","command(git diff)","command(git log)","command(git show)","command(git ls-files)","command(git rev-parse)"]}}`
		args = []string{
			"--disable-slash-commands",
			"--sandbox",
			"--output-format", "json",
			"--settings", agyReadOnlySettings,
		}
		if m.Model != "" {
			args = append(args, "--model", m.Model)
		}
		if m.Effort != "" {
			args = append(args, "--effort", m.Effort)
		}
		args = append(args, "-p="+prompt)
		stdin = ""

	case "opencode":
		tmpFile, err := os.CreateTemp("", "yah-council-*.md")
		if err != nil {
			return "", fmt.Errorf("не удалось создать временный файл промпта для opencode: %w", err)
		}
		tmpPath := tmpFile.Name()
		if _, werr := tmpFile.WriteString(prompt); werr != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			return "", werr
		}
		_ = tmpFile.Close()
		cleanup = func() { _ = os.Remove(tmpPath) }
		stdin = ""

		// --agent plan uses OpenCode's built-in read-only planning agent (edit: deny).
		args = []string{
			"run",
			"--agent", "plan",
			"--format", "json",
			"--archived",
			"--file", tmpPath,
		}
		modelArg := m.Model
		if modelArg != "" && m.Effort != "" && !strings.Contains(modelArg, "#") {
			modelArg += "#" + m.Effort
		}
		if modelArg != "" {
			args = append(args, "--model", modelArg)
		}
		args = append(args, "Выполни read-only анализ строго по инструкциям из прикреплённого файла. Не изменяй файлы в репозитории.")

	default:
		return "", fmt.Errorf("неподдерживаемый агент консилиума: %s", agent)
	}

	if cleanup != nil {
		defer cleanup()
	}

	stdout, stderr, err := execFn(ctx, dir, bin, args, stdin)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("%s превысил таймаут", agent)
		}
		if _, perr := extractCLIResponse(agent, stdout); perr != nil {
			return "", fmt.Errorf("%s завершился с ошибкой (%v): %s", agent, err, perr.Error())
		}
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		if len(detail) > 600 {
			detail = cutUTF8Prefix(detail, 600) + "..."
		}
		if detail != "" {
			return "", fmt.Errorf("%s завершился с ошибкой (%v): %s", agent, err, detail)
		}
		return "", fmt.Errorf("%s завершился с ошибкой: %w", agent, err)
	}

	text, perr := extractCLIResponse(agent, stdout)
	if perr != nil {
		return "", fmt.Errorf("%s вернул ошибку: %w", agent, perr)
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%s вернул пустой ответ", agent)
	}
	return text, nil
}

// extractCLIResponse parses structured JSON/JSONL output from claude, codex, agy, and opencode,
// detects provider-level error envelopes even when exit code is 0, and falls back to trimmed raw stdout.
func extractCLIResponse(agent, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}

	switch core.NormalizeAgentID(agent) {
	case "claude":
		return parseClaudeResponse(trimmed)
	case "codex":
		return parseCodexResponse(trimmed)
	case "opencode":
		return parseOpenCodeResponse(trimmed)
	case "antigravity":
		return parseAgyResponse(trimmed)
	}
	return trimmed, nil
}

func parseClaudeResponse(raw string) (string, error) {
	// Single JSON object from `claude -p --output-format json`.
	var single map[string]any
	if json.Unmarshal([]byte(raw), &single) == nil && single != nil {
		if errMsg := claudeEnvelopeError(single); errMsg != "" {
			return "", errors.New(errMsg)
		}
		if s := extractStringField(single, "result", "text", "response"); s != "" {
			return s, nil
		}
		if s := extractMessageContent(single["message"]); s != "" {
			return s, nil
		}
		return "", nil
	}
	// JSONL fallback.
	events := scanJSONLines(raw)
	if len(events) > 0 {
		var lastResult string
		for _, obj := range events {
			if errMsg := claudeEnvelopeError(obj); errMsg != "" {
				return "", errors.New(errMsg)
			}
			if s := extractStringField(obj, "result"); s != "" {
				lastResult = s
			} else if s := extractMessageContent(obj["message"]); s != "" {
				lastResult = s
			}
		}
		return strings.TrimSpace(lastResult), nil
	}
	return raw, nil
}

func claudeEnvelopeError(obj map[string]any) string {
	isErr, _ := obj["is_error"].(bool)
	termReason, _ := obj["terminal_reason"].(string)
	if !isErr && termReason != "api_error" {
		return ""
	}
	if msg := extractStringField(obj, "result", "error", "message"); msg != "" {
		return msg
	}
	if termReason != "" {
		return termReason
	}
	return "is_error=true"
}

func parseCodexResponse(raw string) (string, error) {
	events := scanJSONLines(raw)
	if len(events) == 0 {
		return raw, nil
	}
	var messages []string
	var fatalErr string
	for _, obj := range events {
		evType, _ := obj["type"].(string)
		switch evType {
		case "error", "turn.failed", "response.failed":
			if errObj, ok := obj["error"].(map[string]any); ok {
				if m := extractStringField(errObj, "message", "type", "code"); m != "" {
					fatalErr = m
				}
			} else if m := extractStringField(obj, "message", "error"); m != "" {
				fatalErr = m
			} else if fatalErr == "" {
				fatalErr = evType
			}
		case "item.completed":
			item, _ := obj["item"].(map[string]any)
			if item == nil {
				continue
			}
			itemType, _ := item["type"].(string)
			if itemType == "agent_message" || itemType == "message" {
				if s := extractStringField(item, "text"); s != "" {
					messages = append(messages, s)
				} else if s := extractMessageContent(item["content"]); s != "" {
					messages = append(messages, s)
				}
			}
		case "message", "assistant_message", "response.completed":
			if s := extractStringField(obj, "text", "result", "output_text"); s != "" {
				messages = append(messages, s)
			} else if s := extractMessageContent(obj["content"]); s != "" {
				messages = append(messages, s)
			}
		}
	}
	if fatalErr != "" {
		return "", errors.New(fatalErr)
	}
	return strings.TrimSpace(strings.Join(messages, "\n\n")), nil
}

func parseOpenCodeResponse(raw string) (string, error) {
	events := scanJSONLines(raw)
	if len(events) > 0 {
		var chunks []string
		var fatalErr string
		var lastRetryErr string
		for _, obj := range events {
			evType, _ := obj["type"].(string)
			switch evType {
			case "text":
				if part, ok := obj["part"].(map[string]any); ok {
					if s := extractStringField(part, "text"); s != "" {
						chunks = append(chunks, s)
					}
				} else if s := extractStringField(obj, "text"); s != "" {
					chunks = append(chunks, s)
				}
			case "error":
				if errObj, ok := obj["error"].(map[string]any); ok {
					if m := extractStringField(errObj, "message", "type"); m != "" {
						fatalErr = m
					}
				} else if m := extractStringField(obj, "message", "error"); m != "" {
					fatalErr = m
				} else if fatalErr == "" {
					fatalErr = "error"
				}
			case "retry":
				if errObj, ok := obj["error"].(map[string]any); ok {
					if m := extractStringField(errObj, "message", "type"); m != "" {
						lastRetryErr = m
					}
				} else if m := extractStringField(obj, "message", "error"); m != "" {
					lastRetryErr = m
				}
			}
		}
		if fatalErr != "" {
			return "", errors.New(fatalErr)
		}
		if len(chunks) > 0 {
			return strings.TrimSpace(strings.Join(chunks, "")), nil
		}
		if lastRetryErr != "" {
			return "", errors.New(lastRetryErr)
		}
		return "", nil
	}
	// Fallback: single JSON object.
	var single map[string]any
	if json.Unmarshal([]byte(raw), &single) == nil && single != nil {
		if s := extractStringField(single, "result", "text", "response"); s != "" {
			return s, nil
		}
		return "", nil
	}
	return raw, nil
}

func parseAgyResponse(raw string) (string, error) {
	var single map[string]any
	if json.Unmarshal([]byte(raw), &single) == nil && single != nil {
		if errMsg := agyEnvelopeError(single); errMsg != "" {
			return "", errors.New(errMsg)
		}
		if s := extractStringField(single, "response", "result", "text", "output", "answer"); s != "" {
			return s, nil
		}
		if s := extractMessageContent(single["message"]); s != "" {
			return s, nil
		}
		if s := extractMessageContent(single["content"]); s != "" {
			return s, nil
		}
		return "", nil
	}
	events := scanJSONLines(raw)
	if len(events) > 0 {
		var parts []string
		var lastResult string
		for _, obj := range events {
			if errMsg := agyEnvelopeError(obj); errMsg != "" {
				return "", errors.New(errMsg)
			}
			if s := extractStringField(obj, "response", "result"); s != "" {
				lastResult = s
				continue
			}
			if s := extractStringField(obj, "text", "delta"); s != "" {
				parts = append(parts, s)
				continue
			}
			if s := extractMessageContent(obj["message"]); s != "" {
				lastResult = s
			}
		}
		if lastResult != "" {
			return strings.TrimSpace(lastResult), nil
		}
		return strings.TrimSpace(strings.Join(parts, "")), nil
	}
	return raw, nil
}

func agyEnvelopeError(obj map[string]any) string {
	status, _ := obj["status"].(string)
	upper := strings.ToUpper(strings.TrimSpace(status))
	if upper == "ERROR" || upper == "FAILED" || upper == "FAILURE" {
		if m := extractStringField(obj, "error", "message", "response"); m != "" {
			return m
		}
		return "status=" + status
	}
	return ""
}

func scanJSONLines(raw string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
			out = append(out, obj)
		}
	}
	return out
}

func extractStringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func extractMessageContent(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case map[string]any:
		if s := extractStringField(val, "text", "result"); s != "" {
			return s
		}
		return extractMessageContent(val["content"])
	case []any:
		var parts []string
		for _, item := range val {
			if m, ok := item.(map[string]any); ok {
				if s := extractStringField(m, "text"); s != "" {
					parts = append(parts, s)
				}
			} else if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	default:
		return ""
	}
}
