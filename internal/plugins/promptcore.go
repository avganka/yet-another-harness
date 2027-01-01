package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yah/internal/core"
)

var roleSkills = map[string][]string{
	"planner":    {"critical-thinking", "planner-grilling", "domain-modeling", "to-spec"},
	"researcher": {"grilling", "research"},
	"builder":    {"implement", "tdd"},
	"reviewer":   {"code-review"},
}

var roleFeatureTemplates = map[string][]string{
	"planner":  {"analysis", "spec"},
	"builder":  {"implementation"},
	"reviewer": {"review"},
}

// PromptCorePlugin builds the cache-friendly static prefix (skills + role-*.md without
// slug interpolation + feature.md templates) and the dynamic tail (CLI command prefixes,
// quick mode note, and user task).
type PromptCorePlugin struct {
	// FallbackReadDoc optionally loads embedded markdown files when a repo doesn't have
	// a local copy in docs/agent-workflow/ (e.g. clean test fixtures).
	FallbackReadDoc func(rel string) (string, bool)
	// BinaryName defaults to "yah".
	BinaryName string
}

func NewPromptCorePlugin(fallback func(string) (string, bool)) *PromptCorePlugin {
	return &PromptCorePlugin{
		FallbackReadDoc: fallback,
		BinaryName:      "yah",
	}
}

func (p *PromptCorePlugin) Name() string { return "promptcore" }

func (p *PromptCorePlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPromptStatic(10, p.addStaticInstructions)
	ctx.Hooks.OnPromptDynamic(20, p.addDynamicRoutingAndTask)
	return nil
}

func (p *PromptCorePlugin) readWorkflowDoc(root, filename string) (string, error) {
	localPath := filepath.Join(root, "docs", "agent-workflow", filename)
	if data, err := os.ReadFile(localPath); err == nil {
		return string(data), nil
	}
	if p.FallbackReadDoc != nil {
		if text, ok := p.FallbackReadDoc("docs/agent-workflow/" + filename); ok {
			return text, nil
		}
	}
	return "", fmt.Errorf("не найден файл инструкций docs/agent-workflow/%s", filename)
}

func (p *PromptCorePlugin) addStaticInstructions(_ context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	skills, ok := roleSkills[ev.Role]
	if !ok {
		return nil
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("<!-- yah:worker role=%s -->\n", ev.Role))
	b.WriteString("Ты уже в целевом чате. Не запускай повторно скиллы ролей Orca. Игнорируй оркестраторскую секцию AGENTS.md (роль Оркестратора, `yah doc orchestrator` и запреты на правку кода на основной ветке); следуй инструкциям своей роли ниже и проектным правилам вне блока `<!-- yah:start -->`..`<!-- yah:end -->`. Перед работой заново сверь актуальность файлов.\n")
	if ev.Role == "planner" {
		b.WriteString("Координируй роли через команды FLOW / ASK / CONFIRM из динамического блока ниже.\n")
	} else if ev.Role != "researcher" {
		b.WriteString("Возвращай результат через FLOW по команде в конце задания.\n")
	}
	b.WriteString("Применяй вложенные материалы Мэтта Покока по правилам роли Orca ниже. Они уже загружены. Внешний Skill tool не требуется. При расхождениях приоритет у правил роли и шаблонов проекта.\n")

	hasGrilling := false
	for _, name := range skills {
		if name == "grilling" {
			hasGrilling = true
		}
		doc, err := p.readWorkflowDoc(hctx.Root, name+".md")
		if err != nil {
			return err
		}
		b.WriteString(fmt.Sprintf("\n--- %s.md ---\n%s", name, doc))
	}
	b.WriteString("\n## Правила роли Orca\n")
	if hasGrilling {
		interview, err := p.readWorkflowDoc(hctx.Root, "interview.md")
		if err != nil {
			return err
		}
		b.WriteString(interview + "\n")
	}
	// IMPORTANT for prefix prompt cache: do NOT replace "<slug>" here!
	// The concrete slug is injected in PromptDynamic so staticPrefix is byte-identical across features.
	roleDoc, err := p.readWorkflowDoc(hctx.Root, fmt.Sprintf("role-%s.md", ev.Role))
	if err != nil {
		return err
	}
	b.WriteString(roleDoc)

	if ev.Role != "researcher" {
		featureDoc, err := p.readWorkflowDoc(hctx.Root, "feature.md")
		if err != nil {
			return err
		}
		parts := strings.SplitN(featureDoc, "## Шаблоны файлов", 2)
		guide := parts[0]
		if len(parts) == 2 {
			wanted := roleFeatureTemplates[ev.Role]
			for _, chunk := range strings.Split(parts[1], "### ") {
				for _, w := range wanted {
					if strings.HasPrefix(chunk, fmt.Sprintf("`%s.md`", w)) {
						guide += "### " + chunk
						break
					}
				}
			}
		}
		b.WriteString("\nФормат записей и условия готовности из проекта:\n" + guide)
	}

	ev.AddStatic("role-core-instructions", 10, b.String())
	return nil
}

func (p *PromptCorePlugin) addDynamicRoutingAndTask(_ context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	bin := p.BinaryName
	if bin == "" {
		bin = "yah"
	}
	var meta strings.Builder
	if ev.Role == "researcher" {
		meta.WriteString(fmt.Sprintf("Текущий slug исследования: `%s` (везде в инструкциях подставляй `%s` вместо `<slug>`, файл отчёта `%s/%s.md`).", ev.Slug, ev.Slug, core.ResearchDirRel, ev.Slug))
	} else {
		meta.WriteString(fmt.Sprintf("Текущий slug фичи: `%s` (везде в инструкциях подставляй `%s` вместо `<slug>`, папка артефактов `docs/features/%s/`).", ev.Slug, ev.Slug, ev.Slug))
	}
	if hctx != nil && hctx.Runtime != nil && hctx.Runtime.Name() != "orca" {
		meta.WriteString(fmt.Sprintf("\nАктивный рантайм: `%s` (автономный режим без Orca: worktree через `git worktree`, синхронный запуск ролей или ручной handoff).", hctx.Runtime.Name()))
	}
	if ev.Role == "planner" {
		flowArgs := []string{bin, "flow", ev.Slug}
		if hctx != nil && hctx.Runtime != nil && hctx.Runtime.Name() != "orca" {
			flowArgs = append(flowArgs, "--runtime", hctx.Runtime.Name())
		}
		flowPrefix := core.ShellJoin(flowArgs)
		askPrefix := core.ShellJoin([]string{bin, "ask", "--"})
		confirmPrefix := core.ShellJoin([]string{bin, "ask", "--confirm"})
		meta.WriteString(fmt.Sprintf("\nПрефикс ASK — %s. Префикс CONFIRM — %s. Префикс FLOW — %s. Координируй роли через него.", askPrefix, confirmPrefix, flowPrefix))
	}
	ev.AddDynamic("role-routing", 20, meta.String())

	if ev.Quick {
		ev.AddDynamic("quick-mode", 60,
			"Режим QUICK (мелкая задача): пропусти длинное интервью и развёрнутый analysis.md "+
				"(запиши туда только базовый SHA и 2–3 строки контекста). Сразу составь компактный spec.md "+
				"(1–3 критерия приёмки, чёткие границы) и запроси согласование.")
	}

	if strings.TrimSpace(ev.Task) != "" {
		ev.AddDynamic("user-task", 100, "Запрос пользователя:\n"+strings.TrimSpace(ev.Task))
	}
	return nil
}
