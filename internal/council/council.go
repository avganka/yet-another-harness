package council

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"yah/internal/core"
)

const (
	// DefaultTimeoutSeconds is the default per-run timeout for council panelists.
	DefaultTimeoutSeconds = 180
	// DefaultMaxBriefBytes caps the brief size (~48 KB UTF-8) to keep prompts within
	// model context and OS single-argument limits (Linux MAX_ARG_STRLEN = 128 KB).
	DefaultMaxBriefBytes = 48 * 1024

	LensCritic     = "critic"
	LensMinimalist = "minimalist"
	LensArchitect  = "architect"

	StatusOK     = "ok"
	StatusError  = "error"
	StatusManual = "manual"
)

var (
	// AutoDetectOrder defines the priority order when auto-discovering installed agents.
	AutoDetectOrder = []string{"claude", "codex", "antigravity", "opencode"}
	// DefaultLensOrder assigns distinct adversarial lenses across up to 3 panelists.
	DefaultLensOrder = []string{LensCritic, LensMinimalist, LensArchitect}
)

// ExecFunc executes a headless CLI subprocess (injectable in tests).
type ExecFunc func(ctx context.Context, dir, bin string, args []string, stdin string) (stdout, stderr string, err error)

// LookPathFunc resolves a CLI executable in PATH (injectable in tests).
type LookPathFunc func(file string) (string, error)

// Member defines one resolved council participant.
type Member struct {
	Name   string `json:"name"`
	Agent  string `json:"agent"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Lens   string `json:"lens"`
}

// Options configures a single `yah council` run.
type Options struct {
	Dir            string
	Brief          string
	SourceLabels   []string
	Members        []Member
	TimeoutSeconds int
	MaxBriefBytes  int
	DryRun         bool

	Exec     ExecFunc
	LookPath LookPathFunc
}

// MemberResult captures one panelist's independent output or failure.
type MemberResult struct {
	Member     Member `json:"member"`
	Status     string `json:"status"` // "ok" | "error" | "manual"
	Verdict    string `json:"verdict,omitempty"`
	Response   string `json:"response,omitempty"`
	Prompt     string `json:"prompt,omitempty"` // populated in DryRun / manual mode
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// Report aggregates all panelist results for a council run.
type Report struct {
	Dir              string         `json:"dir"`
	SourceLabels     []string       `json:"source_labels,omitempty"`
	DurationMs       int64          `json:"duration_ms"`
	DryRun           bool           `json:"dry_run,omitempty"`
	DiversityWarning string         `json:"diversity_warning,omitempty"`
	Results          []MemberResult `json:"results"`
}

// ValidAgent reports whether agent is a supported council runner (including legacy alias "agy").
func ValidAgent(agent string) bool { return core.ValidCouncilAgent(agent) }

// ValidCLI reports whether cli is a supported council runner.
func ValidCLI(cli string) bool { return core.ValidCouncilAgent(cli) }

// ValidLens reports whether lens is a supported council lens.
func ValidLens(lens string) bool { return core.ValidCouncilLens(lens) }

// ParseMemberSpecs parses a comma-separated list of "<agent>[:<model>[#<effort>]][@<lens>]" specs.
// Example: "claude:sonnet@critic,codex@minimalist,antigravity:gemini-4-neon#high@architect".
func ParseMemberSpecs(raw string) ([]Member, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]Member, 0, len(parts))
	for _, p := range parts {
		token := strings.TrimSpace(p)
		if token == "" {
			continue
		}
		var lens string
		if at := strings.LastIndex(token, "@"); at >= 0 {
			lens = strings.ToLower(strings.TrimSpace(token[at+1:]))
			token = strings.TrimSpace(token[:at])
			if !ValidLens(lens) {
				return nil, fmt.Errorf("неизвестная линза %q в %q (допустимо: critic, minimalist, architect)", lens, p)
			}
		}
		agentPart, modelPart, _ := strings.Cut(token, ":")
		agent := core.NormalizeAgentID(agentPart)
		if !ValidAgent(agent) {
			return nil, fmt.Errorf("неизвестный агент %q в %q (допустимо: claude, codex, antigravity, opencode, manual)", agentPart, p)
		}
		model := strings.TrimSpace(modelPart)
		var effort string
		if idx := strings.LastIndex(model, "#"); idx > 0 {
			base := strings.TrimSpace(model[:idx])
			eff := strings.TrimSpace(model[idx+1:])
			if base != "" && eff != "" {
				model = base
				effort = eff
			}
		}
		model, effort = core.NormalizeModelEffort(agent, model, effort)
		if !core.ValidFlagValue(model) {
			return nil, fmt.Errorf("некорректное имя модели %q в %q", model, p)
		}
		if !core.ValidFlagValue(effort) {
			return nil, fmt.Errorf("некорректное значение effort %q в %q", effort, p)
		}
		memberIdx := len(out)
		if lens == "" {
			lens = DefaultLensOrder[memberIdx%len(DefaultLensOrder)]
		}
		out = append(out, normalizeMember(Member{
			Agent:  agent,
			Model:  model,
			Effort: effort,
			Lens:   lens,
		}, memberIdx))
	}
	if len(out) == 0 {
		return nil, errors.New("список участников --members пуст")
	}
	return out, nil
}

// ResolveMembers selects council members by precedence:
// 1) explicit CLI overrides (--members),
// 2) .yah.json -> council.members,
// 3) auto-detect installed CLIs in PATH (up to 3 distinct CLIs; if only 1 CLI is
//    installed, spawns 2 isolated sessions with opposing lenses; if 0, falls back to manual).
func ResolveMembers(explicit []Member, cfg *core.CouncilConfig, lookPath LookPathFunc) ([]Member, error) {
	if len(explicit) > 0 {
		out := make([]Member, len(explicit))
		for i, m := range explicit {
			out[i] = normalizeMember(m, i)
		}
		return out, nil
	}
	if cfg != nil && len(cfg.Members) > 0 {
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		out := make([]Member, 0, len(cfg.Members))
		for i, cm := range cfg.Members {
			out = append(out, normalizeMember(Member{
				Name:   cm.Name,
				Agent:  cm.Agent,
				Model:  cm.Model,
				Effort: cm.Effort,
				Lens:   cm.Lens,
			}, i))
		}
		return out, nil
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	var found []string
	for _, agent := range AutoDetectOrder {
		bin := resolveCLIBinary(agent)
		if _, err := lookPath(bin); err == nil {
			found = append(found, agent)
			if len(found) == 3 {
				break
			}
		}
	}
	switch len(found) {
	case 0:
		return []Member{
			normalizeMember(Member{Agent: "manual", Lens: LensCritic}, 0),
			normalizeMember(Member{Agent: "manual", Lens: LensMinimalist}, 1),
		}, nil
	case 1:
		// Single CLI available: still break sycophancy via 2 isolated sessions with opposing lenses.
		return []Member{
			normalizeMember(Member{Agent: found[0], Lens: LensCritic}, 0),
			normalizeMember(Member{Agent: found[0], Lens: LensMinimalist}, 1),
		}, nil
	default:
		out := make([]Member, 0, len(found))
		for i, agent := range found {
			out = append(out, normalizeMember(Member{
				Agent: agent,
				Lens:  DefaultLensOrder[i%len(DefaultLensOrder)],
			}, i))
		}
		return out, nil
	}
}

func normalizeMember(m Member, idx int) Member {
	m.Agent = core.NormalizeAgentID(m.Agent)
	m.Model, m.Effort = core.NormalizeModelEffort(m.Agent, m.Model, m.Effort)
	m.Lens = strings.ToLower(strings.TrimSpace(m.Lens))
	if !ValidLens(m.Lens) {
		m.Lens = DefaultLensOrder[idx%len(DefaultLensOrder)]
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		if m.Model != "" {
			if m.Effort != "" {
				m.Name = fmt.Sprintf("%s/%s#%s (%s)", m.Agent, m.Model, m.Effort, m.Lens)
			} else {
				m.Name = fmt.Sprintf("%s/%s (%s)", m.Agent, m.Model, m.Lens)
			}
		} else {
			m.Name = fmt.Sprintf("%s (%s)", m.Agent, m.Lens)
		}
	}
	return m
}

// BuildBlindPrompt builds an anonymized, read-only, adversarial prompt for a panelist.
// It deliberately avoids attributing the candidate proposal to "the user" to prevent RLHF sycophancy.
func BuildBlindPrompt(dir, lens, brief string) string {
	var roleInstruction string
	switch strings.ToLower(strings.TrimSpace(lens)) {
	case LensMinimalist:
		roleInstruction = strings.Join([]string{
			"Твоя линза — МИНИМАЛИСТ (YAGNI / Baseline).",
			"- Проверь, можно ли решить задачу кратно проще, меньшим объёмом кода или вообще без новой абстракции/фичи.",
			"- Найди лишние слои, преждевременную обобщённость, дублирование существующих механизмов репозитория и скрытую цену поддержки.",
			"- Предложи минимальный рабочий baseline и честно сравни его с кандидатом.",
		}, "\n")
	case LensArchitect:
		roleInstruction = strings.Join([]string{
			"Твоя линза — АЛЬТЕРНАТИВНЫЙ АРХИТЕКТОР.",
			"- Не дорабатывай кандидата косметически — спроектируй минимум 1 принципиально иной подход с нуля, опираясь на архитектуру репозитория.",
			"- Сравни кандидата и свою альтернативу по границам модулей, рискам, тестируемости и цене изменений.",
		}, "\n")
	default: // LensCritic
		roleInstruction = strings.Join([]string{
			"Твоя линза — КРИТИК (Red-team / Фальсификация).",
			"- Попробуй доказать, что кандидат-решение сломается, не решает корневую проблему или нарушает инварианты проекта.",
			"- Ищи скрытые баги, граничные случаи, дыры в безопасности/правах, конфликты с существующим кодом и неверные предпосылки.",
		}, "\n")
	}

	var b strings.Builder
	b.WriteString("Ты независимый участник технического консилиума. Рабочая директория репозитория: ")
	b.WriteString(dir)
	b.WriteString(".\n\n")
	b.WriteString("Жёсткие правила:\n")
	b.WriteString("1. Режим СТРОГО READ-ONLY: не изменяй файлы, не создавай коммиты, не запускай мутирующие команды.\n")
	b.WriteString("2. Никакой вежливой воды и комплиментов. Автор кандидата неизвестен; считай черновик непроверенной гипотезой.\n")
	b.WriteString("3. Сначала проверь реальные файлы репозитория (если релевантно). Всё непроверенное явно помечай как «не проверял».\n")
	b.WriteString("4. Отвечай на русском языке, компактно и предметно (до ~350 слов), строго по шаблону ниже.\n\n")
	b.WriteString(roleInstruction)
	b.WriteString("\n\nФормат ответа (сохрани заголовки):\n")
	b.WriteString("Вердикт: <поддержать с оговорками | пересмотреть | отклонить>\n")
	b.WriteString("Проверенные файлы: <список путей или «не проверял»>\n")
	b.WriteString("Главные возражения:\n- ...\n")
	b.WriteString("Альтернатива:\n- ...\n")
	b.WriteString("Что осталось непроверенным:\n- ...\n\n")
	b.WriteString("=== Материал для независимой проверки (обезличенный бриф) ===\n")
	b.WriteString(strings.TrimSpace(brief))
	b.WriteString("\n=== Конец брифа ===\n")
	return b.String()
}

// Run executes all council members concurrently and returns a combined Report.
// Partial failures are recorded per member; Run returns an error only when input is
// invalid or every non-manual member failed.
func Run(ctx context.Context, opts Options) (*Report, error) {
	brief := strings.TrimSpace(opts.Brief)
	if brief == "" {
		return nil, errors.New("Передай материал для консилиума через stdin, --file, --slug или аргумент.")
	}
	maxBytes := opts.MaxBriefBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBriefBytes
	}
	brief = truncateBriefUTF8(brief, maxBytes)
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = "."
	}
	timeoutSec := opts.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = DefaultTimeoutSeconds
	}
	execFn := opts.Exec
	if execFn == nil {
		execFn = defaultExec
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	members := opts.Members
	if len(members) == 0 {
		var err error
		members, err = ResolveMembers(nil, nil, lookPath)
		if err != nil {
			return nil, err
		}
	}

	started := time.Now()
	results := make([]MemberResult, len(members))

	var wg sync.WaitGroup
	for i, member := range members {
		wg.Add(1)
		go func(idx int, m Member) {
			defer wg.Done()
			m.Agent = core.NormalizeAgentID(m.Agent)
			m.Model, m.Effort = core.NormalizeModelEffort(m.Agent, m.Model, m.Effort)
			mStart := time.Now()
			prompt := BuildBlindPrompt(dir, m.Lens, brief)

			if opts.DryRun || m.Agent == "manual" {
				results[idx] = MemberResult{
					Member:     m,
					Status:     StatusManual,
					Prompt:     core.Redact(prompt),
					DurationMs: time.Since(mStart).Milliseconds(),
				}
				return
			}
			if (m.Model != "" && !core.ValidFlagValue(m.Model)) || (m.Effort != "" && !core.ValidFlagValue(m.Effort)) {
				results[idx] = MemberResult{
					Member:     m,
					Status:     StatusError,
					Error:      "некорректная модель или effort",
					DurationMs: time.Since(mStart).Milliseconds(),
				}
				return
			}

			runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()

			resp, err := runMemberCLI(runCtx, dir, m, prompt, execFn, lookPath)
			dur := time.Since(mStart).Milliseconds()
			if err != nil {
				results[idx] = MemberResult{
					Member:     m,
					Status:     StatusError,
					Error:      core.Redact(strings.TrimSpace(err.Error())),
					DurationMs: dur,
				}
				return
			}
			cleanResp := core.Redact(strings.TrimSpace(resp))
			results[idx] = MemberResult{
				Member:     m,
				Status:     StatusOK,
				Verdict:    extractVerdict(cleanResp),
				Response:   cleanResp,
				DurationMs: dur,
			}
		}(i, member)
	}
	wg.Wait()

	report := &Report{
		Dir:              dir,
		SourceLabels:     append([]string(nil), opts.SourceLabels...),
		DurationMs:       time.Since(started).Milliseconds(),
		DryRun:           opts.DryRun,
		DiversityWarning: computeDiversityWarning(results, opts.DryRun),
		Results:          results,
	}

	okOrManual := 0
	for _, r := range results {
		if r.Status == StatusOK || r.Status == StatusManual {
			okOrManual++
		}
	}
	if okOrManual == 0 {
		return report, errors.New("ни один участник консилиума не смог завершить анализ (см. подробности по участникам)")
	}
	return report, nil
}
