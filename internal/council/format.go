package council

import (
	"fmt"
	"strings"
)

func extractVerdict(response string) string {
	for _, line := range strings.Split(strings.ReplaceAll(response, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimLeft(trimmed, "#*- ")
		trimmed = strings.ReplaceAll(trimmed, "**", "")
		lower := strings.ToLower(trimmed)
		for _, prefix := range []string{"вердикт:", "verdict:"} {
			if strings.HasPrefix(lower, prefix) {
				val := strings.TrimSpace(trimmed[len(prefix):])
				if val != "" {
					return val
				}
			}
		}
	}
	return "не указан"
}

// FormatMarkdown renders a human- and agent-readable summary highlighting disagreements.
func FormatMarkdown(r *Report) string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Отчёт консилиума (`yah council`)\n\n")
	fmt.Fprintf(&b, "- Директория: `%s`\n", r.Dir)
	if len(r.SourceLabels) > 0 {
		fmt.Fprintf(&b, "- Источники брифа: %s\n", strings.Join(r.SourceLabels, ", "))
	}
	if r.DryRun {
		b.WriteString("- Режим: `dry-run` (промпты подготовлены без запуска CLI)\n")
	} else {
		fmt.Fprintf(&b, "- Общее время: %.1fs\n", float64(r.DurationMs)/1000.0)
	}
	warning := strings.TrimSpace(r.DiversityWarning)
	if warning == "" {
		warning = computeDiversityWarning(r.Results, r.DryRun)
	}
	if warning != "" {
		fmt.Fprintf(&b, "\n> **Внимание:** %s\n", warning)
	}
	b.WriteString("\n## Сводка участников\n\n")
	b.WriteString("| Участник | Агент / Модель | Линза | Статус | Вердикт | Время |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, res := range r.Results {
		modelSpec := memberSpec(res.Member)
		verdict := res.Verdict
		if verdict == "" {
			verdict = "—"
		}
		fmt.Fprintf(&b, "| %s | `%s` | `%s` | `%s` | %s | %.1fs |\n",
			escapePipe(res.Member.Name),
			escapePipe(modelSpec),
			escapePipe(res.Member.Lens),
			escapePipe(res.Status),
			escapePipe(verdict),
			float64(res.DurationMs)/1000.0,
		)
	}

	for _, res := range r.Results {
		fmt.Fprintf(&b, "\n---\n\n## %s\n\n", res.Member.Name)
		switch res.Status {
		case StatusOK:
			b.WriteString(strings.TrimSpace(res.Response))
			b.WriteByte('\n')
		case StatusManual:
			trimmedPrompt := strings.TrimSpace(res.Prompt)
			fence := markdownFence(trimmedPrompt)
			fmt.Fprintf(&b, "Режим `manual` / `dry-run` — передай этот обезличенный промпт в независимую модель:\n\n%stext\n%s\n%s\n", fence, trimmedPrompt, fence)
		default:
			fmt.Fprintf(&b, "Участник не смог завершить анализ: %s\n", res.Error)
		}
	}

	if !r.DryRun {
		b.WriteString("\n---\n\n## Как синтезировать итог\n\n")
		b.WriteString("- Не сглаживай противоречия: сначала покажи пользователю, в чём участники разошлись и какие факты кода они привели.\n")
		b.WriteString("- Отдели проверенные возражения от предположений («не проверял»).\n")
		b.WriteString("- Зафиксируй выбор (принять альтернативу, переработать кандидата или осознанно отклонить замечания) до перехода к коду.\n")
	}
	return b.String()
}

func escapePipe(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "|", `\|`)
}

func memberSpec(m Member) string {
	spec := m.Agent
	if m.Model != "" {
		spec += "/" + m.Model
		if m.Effort != "" {
			spec += "#" + m.Effort
		}
	} else if m.Effort != "" {
		spec += "#" + m.Effort
	}
	return spec
}

func normalizeProviderFamily(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "anthropic", "claude":
		return "anthropic"
	case "openai", "codex":
		return "openai"
	case "google", "gemini", "vertex":
		return "google"
	default:
		return strings.ToLower(strings.TrimSpace(provider))
	}
}

func markdownFence(content string) string {
	maxRun := 2
	cur := 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	return strings.Repeat("`", maxRun+1)
}

func inferModelFamily(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ""
	}
	if provider, rest, hasSlash := strings.Cut(m, "/"); hasSlash && provider != "" {
		if norm := normalizeProviderFamily(provider); norm != "" {
			return norm
		}
		m = rest
	}
	switch {
	case strings.HasPrefix(m, "claude") || strings.Contains(m, "sonnet") || strings.Contains(m, "opus") || strings.Contains(m, "haiku"):
		return "anthropic"
	case strings.HasPrefix(m, "gpt") || strings.HasPrefix(m, "codex") ||
		strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		return "openai"
	case strings.HasPrefix(m, "gemini"):
		return "google"
	default:
		return ""
	}
}

func memberFamily(m Member) string {
	agent := strings.ToLower(strings.TrimSpace(m.Agent))
	if agent == "agy" {
		agent = "antigravity"
	}
	model := strings.ToLower(strings.TrimSpace(m.Model))
	if fam := inferModelFamily(model); fam != "" {
		return fam
	}
	switch agent {
	case "claude":
		return "anthropic"
	case "codex":
		return "openai"
	case "antigravity":
		return "google"
	default:
		if model == "" {
			return agent
		}
		return agent + "/" + model
	}
}

func computeDiversityWarning(results []MemberResult, dryRun bool) string {
	if dryRun {
		return ""
	}
	var okResults []MemberResult
	for _, res := range results {
		if res.Status == StatusOK {
			okResults = append(okResults, res)
		}
	}
	if len(okResults) == 0 {
		return ""
	}
	if len(okResults) == 1 {
		return fmt.Sprintf("успешно ответил только 1 участник (`%s`) — перекрёстной проверки несколькими моделями не было.", memberSpec(okResults[0].Member))
	}

	families := map[string]struct{}{}
	seenSpecs := map[string]struct{}{}
	var specs []string
	for _, res := range okResults {
		families[memberFamily(res.Member)] = struct{}{}
		spec := "`" + memberSpec(res.Member) + "`"
		if _, dup := seenSpecs[spec]; !dup {
			seenSpecs[spec] = struct{}{}
			specs = append(specs, spec)
		}
	}
	if len(families) == 1 {
		return fmt.Sprintf("односемейный консилиум (%s) — проверены разные линзы, но не разные семейства моделей; возможны общие слепые зоны.", strings.Join(specs, ", "))
	}
	return ""
}
