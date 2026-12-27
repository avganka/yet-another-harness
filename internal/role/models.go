package role

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const (
	QuotaLimitPercent   = 98.0
	ChatSelectionFailed = 42
)

// ChatSelectionError indicates a failure before any prompt send or chat launch.
// Flow restores the previous stage and fix budget when this error occurs.
type ChatSelectionError struct {
	Msg string
}

func (e *ChatSelectionError) Error() string { return e.Msg }

// IsChatSelectionError reports whether err wraps a ChatSelectionError.
func IsChatSelectionError(err error) bool {
	var target *ChatSelectionError
	return errors.As(err, &target)
}

// ModelCandidate represents one (agent, model, effort) candidate for a role.
type ModelCandidate struct {
	Agent  string
	Model  string
	Effort string
}

// ModelPair identifies a (agent, model) tuple for exclusion/tried sets.
type ModelPair struct {
	Agent string
	Model string
}

// DefaultModels matches the model preference order per role.
var DefaultModels = map[string][]ModelCandidate{
	"researcher": {
		{Agent: "codex", Model: "gpt-6.2-sol", Effort: "high"},
		{Agent: "antigravity", Model: "gemini-4-carbon", Effort: "high"},
		{Agent: "antigravity", Model: "claude-opus-5-5", Effort: "high"},
	},
	"planner": {
		{Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium"},
		{Agent: "antigravity", Model: "claude-sonnet-5-5", Effort: "medium"},
		{Agent: "codex", Model: "gpt-6.2-sol", Effort: "medium"},
		{Agent: "opencode", Model: "opencode-go/glm-5.4", Effort: ""},
	},
	"builder": {
		{Agent: "codex", Model: "gpt-6.2-sol", Effort: "medium"},
		{Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium"},
		{Agent: "antigravity", Model: "claude-sonnet-5-5", Effort: "medium"},
		{Agent: "opencode", Model: "opencode-go/glm-5.4", Effort: ""},
	},
	"reviewer": {
		{Agent: "opencode", Model: "opencode-go/glm-5.4", Effort: ""},
		{Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium"},
		{Agent: "antigravity", Model: "claude-sonnet-5-5", Effort: "low"},
		{Agent: "codex", Model: "gpt-6.2-sol", Effort: "low"},
	},
}

// ValidRole reports whether role is one of the 4 supported workflow roles.
func ValidRole(role string) bool {
	_, ok := DefaultModels[role]
	return ok
}

// RoleTitle returns "Builder · <slug>", "Planner · <slug>", etc.
func RoleTitle(role, slug string) string {
	if role == "" {
		return slug
	}
	titled := strings.ToUpper(role[:1]) + role[1:]
	return fmt.Sprintf("%s · %s", titled, slug)
}

func sessionsFile(ctx context.Context, git core.GitRunner, root string) string {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil || gitDir == "" {
		return ""
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	info, err := os.Stat(gitDir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Join(gitDir, "agent-flow-sessions.json")
}

// LoadSessions reads saved session -> [agent, model, effort] metadata from .git/agent-flow-sessions.json.
func LoadSessions(ctx context.Context, git core.GitRunner, root string) map[string][]string {
	path := sessionsFile(ctx, git, root)
	if path == "" {
		return map[string][]string{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string][]string{}
	}
	var raw map[string][]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return map[string][]string{}
	}
	out := make(map[string][]string, len(raw))
	for k, arr := range raw {
		strs := make([]string, len(arr))
		for i, v := range arr {
			if s, ok := v.(string); ok {
				strs[i] = s
			}
		}
		out[k] = strs
	}
	return out
}

// SaveSession atomically records a session's agent/model/effort in .git/agent-flow-sessions.json.
func SaveSession(ctx context.Context, git core.GitRunner, root, sid, agent, model, effort string) {
	path := sessionsFile(ctx, git, root)
	if path == "" || sid == "" {
		return
	}
	existing := map[string][]any{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &existing)
	}
	var eff any
	if effort != "" {
		eff = effort
	}
	existing[sid] = []any{agent, model, eff}
	encoded, err := json.Marshal(existing)
	if err != nil {
		return
	}
	_ = core.WriteFileAtomic(path, encoded, 0o600)
}

// HostLimits queries installed agents and account rateLimits from Orca CLI.
func HostLimits(ctx context.Context, orca core.OrcaClient, root, selector string) (installed map[string]bool, limits map[string]any) {
	if data, err := orca.JSON(ctx, root, "agent", "installed", "--worktree", selector); err == nil {
		if rows, ok := data["agents"].([]any); ok && len(rows) > 0 {
			allValid := true
			set := map[string]bool{}
			for _, item := range rows {
				row, ok := item.(map[string]any)
				if !ok {
					allValid = false
					break
				}
				id, hasID := row["id"].(string)
				if !hasID {
					allValid = false
					break
				}
				if id != "" {
					set[id] = true
				}
			}
			if allValid && len(set) > 0 {
				installed = set
			}
		}
	}
	limits = map[string]any{}
	if accounts, err := orca.JSON(ctx, root, "account", "list"); err == nil {
		if rl, ok := accounts["rateLimits"].(map[string]any); ok {
			limits = rl
		}
	}
	return installed, limits
}

// QuotaUsage returns (hardUnavailable, peakUsedPercent, detail) for an (agent, model) pair.
func QuotaUsage(agent, model string, limits map[string]any, nowMs int64) (bool, float64, string) {
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	var entry map[string]any
	if agent == "opencode" {
		prefix, _, _ := strings.Cut(model, "/")
		keyMap := map[string]string{
			"opencode-go": "opencodeGo",
			"kimi":        "kimi",
			"minimax":     "minimax",
			"deepseek":    "deepseek",
			"zcode":       "zcode",
		}
		if key, ok := keyMap[prefix]; ok {
			entry, _ = limits[key].(map[string]any)
		}
	} else {
		key := agent
		if agent == "mistral-vibe" {
			key = "mistralVibe"
		}
		entry, _ = limits[key].(map[string]any)
	}
	if entry == nil {
		return false, 0, ""
	}
	meta, _ := entry["usageMetadata"].(map[string]any)
	failKind, _ := meta["failureKind"].(string)
	errVal, _ := entry["error"].(string)
	if status, _ := entry["status"].(string); status == "unavailable" && (errVal != "" || failKind == "missing-credentials" || failKind == "cli-unavailable") {
		if errVal == "" {
			errVal = "провайдер недоступен"
		}
		return true, 100.0, errVal
	}

	if agent == "opencode" && strings.HasPrefix(model, "opencode-go/") {
		if extra, ok := entry["extraUsage"].(map[string]any); ok {
			if enabled, _ := extra["enabled"].(bool); enabled {
				spent, hasSpent := toFloat(extra["spentPercent"])
				if !hasSpent || spent < QuotaLimitPercent {
					return false, spent, ""
				}
			}
		}
	}

	var windows []map[string]any
	if agent == "antigravity" && model != "" {
		if buckets, ok := entry["buckets"].([]any); ok && len(buckets) > 0 {
			want := "3p-"
			if strings.HasPrefix(model, "gemini") {
				want = "gemini-"
			}
			for _, b := range buckets {
				if bm, ok := b.(map[string]any); ok {
					if id, _ := bm["id"].(string); strings.HasPrefix(id, want) {
						windows = append(windows, bm)
					}
				}
			}
		}
	}
	if len(windows) == 0 {
		for _, k := range []string{"session", "weekly", "monthly"} {
			if w, ok := entry[k].(map[string]any); ok {
				windows = append(windows, w)
			}
		}
	}

	peak := 0.0
	detail := ""
	for _, w := range windows {
		used, ok := toFloat(w["usedPercent"])
		if !ok {
			continue
		}
		if resetsAt, ok := toFloat(w["resetsAt"]); ok && resetsAt > 0 {
			resetMs := resetsAt
			if resetMs < 10_000_000_000 {
				resetMs *= 1000
			}
			if int64(resetMs) <= nowMs {
				continue
			}
		}
		if used >= peak {
			peak = used
			resetNote, _ := w["resetDescription"].(string)
			detail = fmt.Sprintf("%d%%", int(used))
			if resetNote != "" {
				detail += fmt.Sprintf(" (сброс %s)", resetNote)
			}
		}
	}
	return peak >= 100.0, peak, detail
}

// ResolveChatModel determines the model used by an existing Orca chat.
func ResolveChatModel(chat map[string]any, sessions map[string][]string, role string) string {
	if m, _ := chat["model"].(string); m != "" {
		return m
	}
	sid, _ := chat["orcaSessionId"].(string)
	chatAgent, _ := chat["agent"].(string)
	if saved, ok := sessions[sid]; ok && len(saved) >= 2 && saved[0] == chatAgent && saved[1] != "" {
		return saved[1]
	}
	for _, c := range DefaultModels[role] {
		if c.Agent == chatAgent {
			return c.Model
		}
	}
	return ""
}

// CandidatesForRole merges any user-configured RoleModels from GateConfig ahead of DefaultModels
// so project preferences always take priority while preserving automatic quota fallback.
func CandidatesForRole(role string, cfg core.GateConfig) []ModelCandidate {
	var out []ModelCandidate
	seen := map[ModelPair]bool{}
	if cfg.RoleModels != nil {
		for _, custom := range cfg.RoleModels[role] {
			if custom.Agent == "" || custom.Model == "" {
				continue
			}
			pair := ModelPair{Agent: custom.Agent, Model: custom.Model}
			if !seen[pair] {
				seen[pair] = true
				out = append(out, ModelCandidate{
					Agent:  custom.Agent,
					Model:  custom.Model,
					Effort: custom.Effort,
				})
			}
		}
	}
	for _, def := range DefaultModels[role] {
		pair := ModelPair{Agent: def.Agent, Model: def.Model}
		if !seen[pair] {
			seen[pair] = true
			out = append(out, def)
		}
	}
	return out
}

// SelectCandidates orders available (agent, model, effort) candidates respecting installed agents,
// quota limits, excluded models, and previously tried models.
func SelectCandidates(
	role string,
	installed map[string]bool,
	limits map[string]any,
	exclude map[ModelPair]bool,
	tried map[ModelPair]bool,
	nowMs int64,
	cfgOverride ...core.GateConfig,
) ([]ModelCandidate, error) {
	var cfg core.GateConfig
	if len(cfgOverride) > 0 {
		cfg = cfgOverride[0]
	}
	return selectCandidatesFromList(role, CandidatesForRole(role, cfg), installed, limits, exclude, tried, nowMs)
}

func selectCandidatesFromList(
	role string,
	list []ModelCandidate,
	installed map[string]bool,
	limits map[string]any,
	exclude map[ModelPair]bool,
	tried map[ModelPair]bool,
	nowMs int64,
) ([]ModelCandidate, error) {
	var fresh, reused, nearLimit []ModelCandidate
	var reasons []string

	for _, cand := range list {
		pair := ModelPair{Agent: cand.Agent, Model: cand.Model}
		if exclude[pair] {
			reasons = append(reasons, fmt.Sprintf("%s/%s — исключена для переключения", cand.Agent, cand.Model))
			continue
		}
		if installed != nil && !installed[cand.Agent] {
			reasons = append(reasons, fmt.Sprintf("%s/%s — агент не установлен", cand.Agent, cand.Model))
			continue
		}
		unavailable, peak, detail := QuotaUsage(cand.Agent, cand.Model, limits, nowMs)
		if unavailable || peak >= 100.0 {
			if detail == "" {
				detail = "недоступно"
			}
			reasons = append(reasons, fmt.Sprintf("%s/%s — лимит исчерпан (%s)", cand.Agent, cand.Model, detail))
		} else if peak >= QuotaLimitPercent {
			nearLimit = append(nearLimit, cand)
			reasons = append(reasons, fmt.Sprintf("%s/%s — почти исчерпан (%s)", cand.Agent, cand.Model, detail))
		} else if tried[pair] {
			reused = append(reused, cand)
		} else {
			fresh = append(fresh, cand)
		}
	}

	ordered := make([]ModelCandidate, 0, len(fresh)+len(reused)+len(nearLimit))
	ordered = append(ordered, fresh...)
	ordered = append(ordered, reused...)
	ordered = append(ordered, nearLimit...)
	if len(ordered) == 0 {
		summary := strings.Join(reasons, "; ")
		if summary == "" {
			summary = "нет настроенных моделей"
		}
		return nil, &ChatSelectionError{Msg: fmt.Sprintf("Нет доступной модели для %s: %s.", role, summary)}
	}
	return ordered, nil
}

// NextArchiveTitle returns "<title> (<tag>-N)" not colliding with any existing chat title.
func NextArchiveTitle(listing map[string]any, title, tag string) string {
	if tag == "" {
		tag = "fallback"
	}
	existing := map[string]bool{}
	if agents, ok := listing["agents"].([]any); ok {
		for _, item := range agents {
			if row, ok := item.(map[string]any); ok {
				if t, _ := row["title"].(string); t != "" {
					existing[t] = true
				}
			}
		}
	}
	for index := 1; ; index++ {
		cand := fmt.Sprintf("%s (%s-%d)", title, tag, index)
		if !existing[cand] {
			return cand
		}
	}
}

// RoleChat finds the single active chat for (role, slug) in an Orca agent listing.
func RoleChat(listing map[string]any, role, slug, worktreeID string) (map[string]any, error) {
	title := RoleTitle(role, slug)
	agents, _ := listing["agents"].([]any)
	var matches []map[string]any
	for _, item := range agents {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := row["title"].(string); t == title {
			matches = append(matches, row)
		}
	}
	if truncated, _ := listing["truncated"].(bool); truncated || len(matches) > 1 {
		return nil, &ChatSelectionError{Msg: fmt.Sprintf("Нельзя однозначно выбрать чат %s.", title)}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	chat := matches[0]
	kind, _ := chat["kind"].(string)
	agent, _ := chat["agent"].(string)
	sid, _ := chat["orcaSessionId"].(string)
	wtID, hasWT := chat["worktreeId"].(string)
	if kind != "chat" || agent == "" || sid == "" || (worktreeID != "" && hasWT && wtID != worktreeID) {
		return nil, &ChatSelectionError{Msg: fmt.Sprintf("Проверь агента, сессию и worktree чата %s.", title)}
	}
	return chat, nil
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
