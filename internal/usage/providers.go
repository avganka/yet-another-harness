package usage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"yah/internal/core"
)

func defaultAgySessionsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "orca", "agy-sessions")
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "orca", "agy-sessions")
		}
		return filepath.Join(home, "AppData", "Roaming", "orca", "agy-sessions")
	default:
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			return filepath.Join(xdg, "orca", "agy-sessions")
		}
		return filepath.Join(home, ".config", "orca", "agy-sessions")
	}
}

func defaultCodexSessionsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions")
}

func defaultClaudeProjectsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

func defaultOpenCodeDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode", "opencode.db")
	}
	return filepath.Join(home, ".local", "share", "opencode", "opencode.db")
}

// detectRoleFromText inspects prompt/title text for yah role markers such as
// "Builder · <slug>", "<!-- yah:worker role=builder -->", "<!-- yah:role=builder -->",
// "ты builder ·", or "роли builder ".
func detectRoleFromText(text, slug string) (role string, matchedSlug bool) {
	if text == "" {
		return "", false
	}
	lower := strings.ToLower(text)
	slugLower := strings.ToLower(strings.TrimSpace(slug))
	roles := []string{"planner", "builder", "reviewer", "researcher"}

	if slugLower != "" {
		for _, r := range roles {
			for _, sep := range []string{" · ", " - ", " : ", ": "} {
				if containsSlugMarker(lower, r+sep+slugLower) {
					return r, true
				}
			}
		}
	}
	for _, r := range roles {
		if strings.Contains(lower, "<!-- yah:worker role="+r+" -->") ||
			strings.Contains(lower, "<!-- yah:role="+r+" -->") ||
			strings.Contains(lower, "ты "+r+" ·") ||
			strings.Contains(lower, "роли "+r+" ") {
			return r, false
		}
	}
	return "", false
}

// detectOtherWorkerSlug reports whether text contains an explicit yah worker header
// ("<role> · <other-slug>") for a valid slug different from targetSlug.
func detectOtherWorkerSlug(text, targetSlug string) bool {
	targetLower := strings.ToLower(strings.TrimSpace(targetSlug))
	if text == "" || targetLower == "" {
		return false
	}
	lower := strings.ToLower(text)
	roles := []string{"planner", "builder", "reviewer", "researcher"}
	for _, r := range roles {
		prefix := r + " · "
		start := 0
		for {
			idx := strings.Index(lower[start:], prefix)
			if idx < 0 {
				break
			}
			pos := start + idx + len(prefix)
			end := pos
			for end < len(lower) && isSlugChar(lower[end]) {
				end++
			}
			if end > pos {
				cand := lower[pos:end]
				if cand != targetLower && core.ValidSlug(cand) {
					return true
				}
			}
			start = pos
		}
	}
	return false
}

// containsSlugMarker checks that needle appears in text and is NOT immediately followed
// by a slug character ([a-z0-9-]), preventing "auth" from matching "auth-v2".
func containsSlugMarker(text, needle string) bool {
	start := 0
	for {
		idx := strings.Index(text[start:], needle)
		if idx < 0 {
			return false
		}
		after := start + idx + len(needle)
		if after >= len(text) || !isSlugChar(text[after]) {
			return true
		}
		start += idx + 1
	}
}

func isSlugChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
}

func textReferencesWorktree(text, wtRoot string) bool {
	if text == "" || wtRoot == "" {
		return false
	}
	clean := filepath.Clean(wtRoot)
	start := 0
	for {
		idx := strings.Index(text[start:], clean)
		if idx < 0 {
			return false
		}
		after := start + idx + len(clean)
		if after >= len(text) {
			return true
		}
		switch text[after] {
		case '/', '\\', ' ', ',', '.', ':', '"', '\'', '\n', '\r', '\t', ')', ']', '}':
			return true
		}
		start += idx + 1
	}
}

func pathMatchesWorktree(candidate, wtRoot string) bool {
	if candidate == "" || wtRoot == "" {
		return false
	}
	c := filepath.Clean(candidate)
	if r, err := filepath.EvalSymlinks(c); err == nil {
		c = filepath.Clean(r)
	}
	w := filepath.Clean(wtRoot)
	if r, err := filepath.EvalSymlinks(w); err == nil {
		w = filepath.Clean(r)
	}
	if c == w {
		return true
	}
	return strings.HasPrefix(c, w+string(os.PathSeparator))
}

// scanAntigravity scans Orca's Antigravity transcript.jsonl files.
func scanAntigravity(rootDir, slug, wtRoot, mainRoot string, explicitWorktree bool) []SessionUsage {
	if _, err := os.Stat(rootDir); err != nil {
		return nil
	}
	allowWorktreeMatch := wtRoot != "" && (explicitWorktree || (mainRoot != "" && wtRoot != mainRoot))

	var results []SessionUsage
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	for _, sessEntry := range entries {
		if !sessEntry.IsDir() {
			continue
		}
		brainDir := filepath.Join(rootDir, sessEntry.Name(), "brain")
		convEntries, err := os.ReadDir(brainDir)
		if err != nil {
			continue
		}
		for _, conv := range convEntries {
			if !conv.IsDir() {
				continue
			}
			transcriptPath := filepath.Join(brainDir, conv.Name(), ".system_generated", "logs", "transcript.jsonl")
			if su, ok := parseAntigravityTranscript(transcriptPath, conv.Name(), slug, wtRoot, allowWorktreeMatch); ok {
				results = append(results, su)
			}
		}
	}
	return results
}

var reTruncatedBytes = regexp.MustCompile(`<truncated (\d+) bytes>`)

func parseAntigravityTranscript(path, convID, slug, wtRoot string, allowWorktreeMatch bool) (SessionUsage, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return SessionUsage{}, false
	}
	defer fh.Close()

	var total core.TokenUsage
	modelTokens := map[string]int64{}
	role := ""
	matched := false
	slugMatched := false
	hasUserInput := false
	hasSystemMessage := false
	userInputTruncated := false
	otherSlug := false

	reader := bufio.NewReaderSize(fh, 64*1024)
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var step struct {
				Type             string   `json:"type"`
				Model            string   `json:"model"`
				Content          string   `json:"content"`
				TruncatedFields  []string `json:"truncated_fields"`
				InputTokens      int64    `json:"input_tokens"`
				CacheReadTokens  int64    `json:"cache_read_tokens"`
				CacheWriteTokens int64    `json:"cache_write_tokens"`
				OutputTokens     int64    `json:"output_tokens"`
				ReasoningTokens  int64    `json:"reasoning_tokens"`
				ToolCalls        []struct {
					Name string         `json:"name"`
					Args map[string]any `json:"args"`
				} `json:"tool_calls"`
			}
			if json.Unmarshal(line, &step) == nil {
				switch step.Type {
				case "USER_INPUT":
					hasUserInput = true
					total.UserTurns++
					if slices.Contains(step.TruncatedFields, "content") || strings.Contains(step.Content, "<truncated ") {
						userInputTruncated = true
					}
					r, slugHit := detectRoleFromText(step.Content, slug)
					if r != "" && role == "" {
						role = r
					}
					if slugHit {
						matched = true
						slugMatched = true
						otherSlug = false
					} else if !slugMatched && detectOtherWorkerSlug(step.Content, slug) {
						otherSlug = true
					}
					if allowWorktreeMatch && textReferencesWorktree(step.Content, wtRoot) {
						matched = true
					}
				case "SYSTEM_MESSAGE":
					hasSystemMessage = true
					if allowWorktreeMatch && textReferencesWorktree(step.Content, wtRoot) {
						matched = true
					}
				case "PLANNER_RESPONSE":
					u := core.TokenUsage{
						InputTokens:      step.InputTokens,
						CacheReadTokens:  step.CacheReadTokens,
						CacheWriteTokens: step.CacheWriteTokens,
						OutputTokens:     step.OutputTokens,
						ReasoningTokens:  step.ReasoningTokens,
					}
					if !u.IsZero() {
						u.Turns = 1
						if len(step.ToolCalls) > 0 {
							u.ToolTurns = 1
						}
						total.Add(u)
						if step.Model != "" {
							modelTokens[step.Model] += u.TotalTokens()
						}
					}
					total.VisibleChars += countAntigravityVisibleChars(step.Content, step.TruncatedFields)
					for _, tc := range step.ToolCalls {
						if tc.Name == "ask_question" {
							total.UserTurns++
						}
					}
					if !matched && allowWorktreeMatch && len(step.ToolCalls) > 0 {
						for _, tc := range step.ToolCalls {
							for _, v := range tc.Args {
								if s, ok := v.(string); ok && textReferencesWorktree(s, wtRoot) {
									matched = true
									break
								}
							}
							if matched {
								break
							}
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			break
		}
	}

	if total.IsZero() {
		return SessionUsage{}, false
	}

	if hasUserInput && (userInputTruncated || role == "" || !matched) {
		if fullContent, ok := readFirstAntigravityUserInput(filepath.Join(filepath.Dir(path), "transcript_full.jsonl")); ok {
			r, slugHit := detectRoleFromText(fullContent, slug)
			if r != "" && role == "" {
				role = r
			}
			if slugHit {
				matched = true
				slugMatched = true
				otherSlug = false
			} else if !slugMatched && detectOtherWorkerSlug(fullContent, slug) {
				otherSlug = true
			}
			if allowWorktreeMatch && textReferencesWorktree(fullContent, wtRoot) {
				matched = true
			}
		}
	}

	if otherSlug || !matched {
		return SessionUsage{}, false
	}
	if hasUserInput {
		if role == "" {
			return SessionUsage{}, false
		}
	} else if hasSystemMessage {
		role = "subagent"
	} else {
		return SessionUsage{}, false
	}

	return SessionUsage{
		Provider:  "antigravity",
		SessionID: convID,
		Role:      normalizeRole(role),
		Model:     dominantModel(modelTokens),
		Source:    "local_log",
		Usage:     total,
	}, true
}

func countAntigravityVisibleChars(content string, truncatedFields []string) int64 {
	n := int64(len(content))
	if slices.Contains(truncatedFields, "content") || strings.Contains(content, "<truncated ") {
		for _, m := range reTruncatedBytes.FindAllStringSubmatch(content, -1) {
			if len(m) == 2 {
				if extra, err := strconv.ParseInt(m[1], 10, 64); err == nil && extra > 0 {
					n += extra
				}
			}
		}
	}
	return n
}

func readFirstAntigravityUserInput(path string) (string, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer fh.Close()

	const maxTranscriptReadBytes = 16 * 1024 * 1024
	reader := bufio.NewReaderSize(io.LimitReader(fh, maxTranscriptReadBytes), 64*1024)
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var step struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			}
			if json.Unmarshal(line, &step) == nil && step.Type == "USER_INPUT" {
				return step.Content, true
			}
		}
		if rerr != nil {
			break
		}
	}
	return "", false
}

// scanCodex scans ~/.codex/sessions/**/*.jsonl matching wtRoot via session_meta.payload.cwd.
func scanCodex(rootDir, slug, wtRoot string) []SessionUsage {
	if _, err := os.Stat(rootDir); err != nil {
		return nil
	}
	var results []SessionUsage
	_ = filepath.WalkDir(rootDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		if su, ok := parseCodexSession(path, slug, wtRoot); ok {
			results = append(results, su)
		}
		return nil
	})
	return results
}

func parseCodexSession(path, slug, wtRoot string) (SessionUsage, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return SessionUsage{}, false
	}
	defer fh.Close()

	var sessionID, model, role string
	var matched bool
	var lastTotal *core.TokenUsage
	var prevTotalTokens int64
	var visibleChars int64
	turns := 0
	taskStartedTurns := 0
	fallbackUserTurns := 0
	sawToolInStep := false
	toolSteps := 0
	toolCallEvents := 0
	finalAnswerCount := 0

	reader := bufio.NewReaderSize(fh, 64*1024)
	lineNum := 0
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			lineNum++
			var env struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &env) == nil {
				switch env.Type {
				case "session_meta":
					var meta struct {
						SessionID string `json:"session_id"`
						ID        string `json:"id"`
						CWD       string `json:"cwd"`
					}
					if json.Unmarshal(env.Payload, &meta) == nil {
						if meta.SessionID != "" {
							sessionID = meta.SessionID
						} else if meta.ID != "" {
							sessionID = meta.ID
						}
						if pathMatchesWorktree(meta.CWD, wtRoot) {
							matched = true
						} else if meta.CWD != "" {
							// Fast exit: this Codex session belongs to a different directory.
							return SessionUsage{}, false
						}
					}
				case "turn_context":
					var tc struct {
						CWD    string `json:"cwd"`
						Model  string `json:"model"`
						TurnID string `json:"turn_id"`
						ID     string `json:"id"`
					}
					if json.Unmarshal(env.Payload, &tc) == nil {
						if tc.Model != "" {
							model = tc.Model
						}
						if !matched && pathMatchesWorktree(tc.CWD, wtRoot) {
							matched = true
						}
					}
				case "response_item":
					var item struct {
						Type    string `json:"type"`
						Role    string `json:"role"`
						Phase   string `json:"phase"`
						TurnID  string `json:"turn_id"`
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
					}
					if json.Unmarshal(env.Payload, &item) == nil {
						switch item.Type {
						case "function_call", "custom_tool_call":
							toolCallEvents++
							sawToolInStep = true
						case "message":
							if item.Role == "assistant" {
								if item.Phase == "final_answer" {
									finalAnswerCount++
								}
								for _, c := range item.Content {
									visibleChars += int64(len(c.Text))
								}
							}
						}
						if item.Role == "user" {
							hasEnvCtx := false
							for _, c := range item.Content {
								if strings.Contains(c.Text, "<environment_context>") {
									hasEnvCtx = true
								}
								if role == "" {
									if r, _ := detectRoleFromText(c.Text, slug); r != "" {
										role = r
									}
								}
							}
							if !hasEnvCtx {
								fallbackUserTurns++
							}
						}
					}
				case "event_msg":
					var ev struct {
						Type           string `json:"type"`
						Message        string `json:"message"`
						ThreadSettings *struct {
							Model string `json:"model"`
						} `json:"thread_settings"`
						Info *struct {
							TotalTokenUsage *struct {
								InputTokens           int64 `json:"input_tokens"`
								CachedInputTokens     int64 `json:"cached_input_tokens"`
								CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
								OutputTokens          int64 `json:"output_tokens"`
								ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
								TotalTokens           int64 `json:"total_tokens"`
							} `json:"total_token_usage"`
						} `json:"info"`
					}
					if json.Unmarshal(env.Payload, &ev) == nil {
						if ev.Type == "task_started" {
							taskStartedTurns++
						}
						if ev.Type == "thread_settings_applied" && ev.ThreadSettings != nil && ev.ThreadSettings.Model != "" {
							model = ev.ThreadSettings.Model
						}
						if ev.Type == "user_message" && role == "" {
							if r, _ := detectRoleFromText(ev.Message, slug); r != "" {
								role = r
							}
						}
						if ev.Type == "token_count" && ev.Info != nil && ev.Info.TotalTokenUsage != nil {
							tu := ev.Info.TotalTokenUsage
							if tu.TotalTokens > prevTotalTokens {
								turns++
								prevTotalTokens = tu.TotalTokens
								if sawToolInStep {
									toolSteps++
									sawToolInStep = false
								}
							}
							norm := core.NormalizeCodexUsage(
								tu.InputTokens,
								tu.CachedInputTokens,
								tu.CacheWriteInputTokens,
								tu.OutputTokens,
								tu.ReasoningOutputTokens,
								0,
							)
							lastTotal = &norm
						}
					}
				}
			}
		}
		if rerr != nil {
			break
		}
		// If we haven't seen session_meta after 10 lines and nothing matched, bail out early.
		if lineNum == 10 && !matched {
			return SessionUsage{}, false
		}
	}

	if !matched || lastTotal == nil || lastTotal.IsZero() {
		return SessionUsage{}, false
	}
	lastTotal.Turns = turns
	if taskStartedTurns > 0 {
		lastTotal.UserTurns = taskStartedTurns
	} else {
		lastTotal.UserTurns = fallbackUserTurns
	}
	toolTurns := 0
	if toolSteps > 0 {
		toolTurns = toolSteps
	} else if sawToolInStep {
		toolTurns = 1
	} else if toolCallEvents > 0 {
		toolTurns = toolCallEvents
	} else if finalAnswerCount > 0 {
		toolTurns = turns - finalAnswerCount
	}
	if toolTurns < 0 {
		toolTurns = 0
	}
	if turns > 0 && toolTurns > turns {
		toolTurns = turns
	}
	lastTotal.ToolTurns = toolTurns
	lastTotal.VisibleChars = visibleChars
	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	return SessionUsage{
		Provider:  "codex",
		SessionID: sessionID,
		Role:      normalizeRole(role),
		Model:     model,
		Source:    "local_log",
		Usage:     *lastTotal,
	}, true
}

// scanClaude scans ~/.claude/projects/<encoded-wtRoot>/*.jsonl.
func scanClaude(rootDir, slug, wtRoot string) []SessionUsage {
	if _, err := os.Stat(rootDir); err != nil {
		return nil
	}
	cleanWT := filepath.Clean(wtRoot)
	if r, err := filepath.EvalSymlinks(cleanWT); err == nil {
		cleanWT = filepath.Clean(r)
	}
	encoded := encodeClaudeProjectDir(cleanWT)

	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	var results []SessionUsage
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		// Match exact encoded path or verify cwd for potential multi-repo subdirectory under wtRoot.
		exactMatch := name == encoded
		if !exactMatch && !strings.HasPrefix(name, encoded+"-") {
			continue
		}
		projDir := filepath.Join(rootDir, name)
		files, ferr := os.ReadDir(projDir)
		if ferr != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			if su, ok := parseClaudeSession(filepath.Join(projDir, f.Name()), slug, wtRoot, !exactMatch); ok {
				results = append(results, su)
			}
		}
	}
	return results
}

func encodeClaudeProjectDir(absPath string) string {
	var b strings.Builder
	for _, ch := range absPath {
		switch ch {
		case '/', '\\', '.', '_', ' ':
			b.WriteByte('-')
		default:
			b.WriteRune(ch)
		}
	}
	return b.String()
}

func parseClaudeSession(path, slug, wtRoot string, requireCWDMatch bool) (SessionUsage, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return SessionUsage{}, false
	}
	defer fh.Close()

	type msgEntry struct {
		model        string
		usage        core.TokenUsage
		hasToolUse   bool
		visibleChars int64
	}
	byMsgID := map[string]msgEntry{}
	var msgOrder []string
	var sessionID, role string
	userTurns := 0
	cwdMatched := !requireCWDMatch

	reader := bufio.NewReaderSize(fh, 64*1024)
	anonSeq := 0
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var row struct {
				SessionID string `json:"sessionId"`
				CWD       string `json:"cwd"`
				Type      string `json:"type"`
				IsMeta    bool   `json:"isMeta"`
				Message   *struct {
					ID      string          `json:"id"`
					Role    string          `json:"role"`
					Model   string          `json:"model"`
					Content json.RawMessage `json:"content"`
					Usage   *struct {
						InputTokens              int64 `json:"input_tokens"`
						CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
						CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
						OutputTokens             int64 `json:"output_tokens"`
						OutputTokensDetails      *struct {
							ThinkingTokens int64 `json:"thinking_tokens"`
						} `json:"output_tokens_details"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &row) == nil {
				if requireCWDMatch && row.CWD != "" {
					if pathMatchesWorktree(row.CWD, wtRoot) {
						cwdMatched = true
					} else {
						return SessionUsage{}, false
					}
				}
				if sessionID == "" && row.SessionID != "" {
					sessionID = row.SessionID
				}
				if row.Message != nil {
					hasToolResult, hasToolUse, textLen := inspectClaudeContent(row.Message.Content)
					if row.Type == "user" && !row.IsMeta && !hasToolResult {
						userTurns++
					}
					if role == "" && row.Message.Role == "user" && len(row.Message.Content) > 0 {
						if r, _ := detectRoleFromText(string(row.Message.Content), slug); r != "" {
							role = r
						}
					}
					if row.Message.Usage != nil {
						u := core.TokenUsage{
							InputTokens:      row.Message.Usage.InputTokens,
							CacheReadTokens:  row.Message.Usage.CacheReadInputTokens,
							CacheWriteTokens: row.Message.Usage.CacheCreationInputTokens,
							OutputTokens:     row.Message.Usage.OutputTokens,
							Turns:            1,
						}
						if row.Message.Usage.OutputTokensDetails != nil && row.Message.Usage.OutputTokensDetails.ThinkingTokens > 0 {
							thinking := row.Message.Usage.OutputTokensDetails.ThinkingTokens
							u.ReasoningTokens = thinking
							if u.OutputTokens >= thinking {
								u.OutputTokens -= thinking
							}
						}
						if !u.IsZero() {
							mid := row.Message.ID
							if mid == "" {
								anonSeq++
								mid = fmt.Sprintf("anon-%d", anonSeq)
							}
							prev, exists := byMsgID[mid]
							if !exists {
								msgOrder = append(msgOrder, mid)
							}
							model := row.Message.Model
							if model == "" {
								model = prev.model
							}
							byMsgID[mid] = msgEntry{
								model:        model,
								usage:        u,
								hasToolUse:   prev.hasToolUse || hasToolUse,
								visibleChars: prev.visibleChars + textLen,
							}
						}
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}

	if !cwdMatched || len(msgOrder) == 0 {
		return SessionUsage{}, false
	}

	var total core.TokenUsage
	modelTokens := map[string]int64{}
	for _, mid := range msgOrder {
		entry := byMsgID[mid]
		total.Add(entry.usage)
		if entry.hasToolUse {
			total.ToolTurns++
		}
		total.VisibleChars += entry.visibleChars
		if entry.model != "" {
			modelTokens[entry.model] += entry.usage.TotalTokens()
		}
	}
	total.UserTurns = userTurns
	if total.IsZero() {
		return SessionUsage{}, false
	}
	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	return SessionUsage{
		Provider:  "claude",
		SessionID: sessionID,
		Role:      normalizeRole(role),
		Model:     dominantModel(modelTokens),
		Source:    "local_log",
		Usage:     total,
	}, true
}

func inspectClaudeContent(raw json.RawMessage) (hasToolResult bool, hasToolUse bool, textLen int64) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return false, false, 0
	}
	if strings.HasPrefix(trimmed, "[") {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) == nil {
			for _, b := range blocks {
				switch b.Type {
				case "tool_result":
					hasToolResult = true
				case "tool_use":
					hasToolUse = true
				case "text":
					textLen += int64(len(b.Text))
				}
			}
		}
		return hasToolResult, hasToolUse, textLen
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			textLen = int64(len(s))
		}
	}
	return false, false, textLen
}

// scanOpenCode reads pre-aggregated token usage from OpenCode's local SQLite DB via `sqlite3 -readonly -json`.
func scanOpenCode(ctx context.Context, dbPath, slug, wtRoot string) []SessionUsage {
	absDB, err := filepath.Abs(strings.TrimSpace(dbPath))
	if err != nil || strings.HasPrefix(absDB, "-") {
		return nil
	}
	if _, err := os.Stat(absDB); err != nil {
		return nil
	}
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil
	}
	cleanWT := filepath.Clean(wtRoot)
	if r, rerr := filepath.EvalSymlinks(cleanWT); rerr == nil {
		cleanWT = filepath.Clean(r)
	}
	escaped := strings.ReplaceAll(cleanWT, "'", "''")
	likeReplacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	likePrefix := likeReplacer.Replace(escaped)
	queryFull := fmt.Sprintf(
		"SELECT s.id, s.directory, COALESCE(s.title, '') AS title, COALESCE(s.model, '') AS model, "+
			"s.tokens_input, s.tokens_output, s.tokens_reasoning, s.tokens_cache_read, s.tokens_cache_write, "+
			"(SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id AND m.type = 'assistant') AS turns, "+
			"(SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id AND m.type = 'user') AS user_turns, "+
			"(SELECT COUNT(DISTINCT p.message_id) FROM session_part p WHERE p.session_id = s.id AND p.type = 'tool') AS tool_turns, "+
			"(SELECT COALESCE(SUM(CASE WHEN json_valid(p.data) THEN length(json_extract(p.data, '$.text')) ELSE 0 END), 0) FROM session_part p JOIN session_message m ON m.id = p.message_id AND m.type = 'assistant' WHERE p.session_id = s.id AND p.type = 'text') AS visible_chars "+
			"FROM session_v2 s "+
			"WHERE (s.directory = '%s' OR s.directory LIKE '%s/%%' ESCAPE '\\') "+
			"AND (s.tokens_input > 0 OR s.tokens_cache_read > 0 OR s.tokens_output > 0 OR s.tokens_reasoning > 0);",
		escaped, likePrefix,
	)
	queryWithMsgs := fmt.Sprintf(
		"SELECT s.id, s.directory, COALESCE(s.title, '') AS title, COALESCE(s.model, '') AS model, "+
			"s.tokens_input, s.tokens_output, s.tokens_reasoning, s.tokens_cache_read, s.tokens_cache_write, "+
			"(SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id AND m.type = 'assistant') AS turns, "+
			"(SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id AND m.type = 'user') AS user_turns "+
			"FROM session_v2 s "+
			"WHERE (s.directory = '%s' OR s.directory LIKE '%s/%%' ESCAPE '\\') "+
			"AND (s.tokens_input > 0 OR s.tokens_cache_read > 0 OR s.tokens_output > 0 OR s.tokens_reasoning > 0);",
		escaped, likePrefix,
	)
	fallbackQuery := fmt.Sprintf(
		"SELECT id, directory, COALESCE(title, '') AS title, COALESCE(model, '') AS model, "+
			"tokens_input, tokens_output, tokens_reasoning, tokens_cache_read, tokens_cache_write "+
			"FROM session_v2 "+
			"WHERE (directory = '%s' OR directory LIKE '%s/%%' ESCAPE '\\') "+
			"AND (tokens_input > 0 OR tokens_cache_read > 0 OR tokens_output > 0 OR tokens_reasoning > 0);",
		escaped, likePrefix,
	)

	out, err := exec.CommandContext(ctx, sqliteBin, "-readonly", "-json", absDB, queryFull).Output()
	if err != nil {
		out, err = exec.CommandContext(ctx, sqliteBin, "-readonly", "-json", absDB, queryWithMsgs).Output()
	}
	if err != nil {
		out, err = exec.CommandContext(ctx, sqliteBin, "-readonly", "-json", absDB, fallbackQuery).Output()
	}
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return nil
	}

	var rows []struct {
		ID               string `json:"id"`
		Directory        string `json:"directory"`
		Title            string `json:"title"`
		Model            string `json:"model"`
		TokensInput      int64  `json:"tokens_input"`
		TokensOutput     int64  `json:"tokens_output"`
		TokensReasoning  int64  `json:"tokens_reasoning"`
		TokensCacheRead  int64  `json:"tokens_cache_read"`
		TokensCacheWrite int64  `json:"tokens_cache_write"`
		Turns            int    `json:"turns"`
		UserTurns        int    `json:"user_turns"`
		ToolTurns        int    `json:"tool_turns"`
		VisibleChars     int64  `json:"visible_chars"`
	}
	if json.Unmarshal(out, &rows) != nil {
		return nil
	}

	var results []SessionUsage
	for _, r := range rows {
		u := core.TokenUsage{
			InputTokens:      r.TokensInput,
			CacheReadTokens:  r.TokensCacheRead,
			CacheWriteTokens: r.TokensCacheWrite,
			OutputTokens:     r.TokensOutput,
			ReasoningTokens:  r.TokensReasoning,
			Turns:            r.Turns,
			UserTurns:        r.UserTurns,
			ToolTurns:        r.ToolTurns,
			VisibleChars:     r.VisibleChars,
		}
		if u.IsZero() {
			continue
		}
		role, _ := detectRoleFromText(r.Title, slug)
		results = append(results, SessionUsage{
			Provider:  "opencode",
			SessionID: r.ID,
			Role:      normalizeRole(role),
			Model:     parseOpenCodeModel(r.Model),
			Source:    "local_log",
			Usage:     u,
		})
	}
	return results
}

func parseOpenCodeModel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var m struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
		}
		if json.Unmarshal([]byte(trimmed), &m) == nil && m.ID != "" {
			if m.ProviderID != "" {
				return m.ProviderID + "/" + m.ID
			}
			return m.ID
		}
	}
	return trimmed
}

func dominantModel(counts map[string]int64) string {
	var best string
	var bestVal int64
	for m, v := range counts {
		if v > bestVal || (v == bestVal && m < best) {
			best = m
			bestVal = v
		}
	}
	return best
}
