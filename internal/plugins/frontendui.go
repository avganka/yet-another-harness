package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

// FrontendUIPlugin auto-detects frontend/UI repositories and splits its contribution
// across the two cache-aware prompt slots:
//   - PromptStatic: the heavy ui-design/SKILL.md content (and compact workspace frontend summary)
//   - PromptDynamic: repo-specific detected stack, DESIGN.md presence, local skills
type FrontendUIPlugin struct {
	FallbackReadDoc func(rel string) (string, bool)
}

func NewFrontendUIPlugin(fallback func(string) (string, bool)) *FrontendUIPlugin {
	return &FrontendUIPlugin{FallbackReadDoc: fallback}
}

func (p *FrontendUIPlugin) Name() string { return "frontendui" }

func (p *FrontendUIPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPromptStatic(30, p.addStaticUISkill)
	ctx.Hooks.OnPromptDynamic(40, p.addDynamicUIContext)
	return nil
}

type frontendTarget struct {
	name       string
	location   string
	info       workspace.RepoKindInfo
	skills     []string
	localPaths []string
}

func detectFrontendTargets(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) (targets []frontendTarget, isWS bool, compactWS bool, totalFrontend int, err error) {
	isWS = workspace.IsWorkspace(hctx.Root)
	if isWS {
		cfg, loadErr := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
		if loadErr != nil {
			return nil, true, false, 0, loadErr
		}
		compactWS = cfg.EffectivePromptMode() == "compact"
		idx, idxErr := workspace.LoadOrBuildIndex(ctx, hctx.Git, hctx.Root, cfg)
		if idxErr != nil {
			return nil, true, compactWS, 0, idxErr
		}
		totalFrontend, _ = workspace.FrontendBackendCounts(idx)

		var names []string
		if ev.Role == "builder" || ev.Role == "reviewer" {
			if ev.State != nil {
				for n := range ev.State.Repos {
					if n != workspace.WorkspaceRepoName {
						if _, ok := cfg.Repos[n]; ok {
							names = append(names, n)
						}
					}
				}
			}
		} else {
			if compactWS {
				// Compact planner/researcher mode does not enumerate all frontend repos up front.
				return nil, true, true, totalFrontend, nil
			}
			for n := range cfg.Repos {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			r, ok := idx.Repos[name]
			if !ok || !r.IsFrontend {
				continue
			}
			loc := fmt.Sprintf("%s/%s", cfg.ReposDir, name)
			if (ev.Role == "researcher" || ev.Role == "planner") && (ev.NoWorktree || cfg.EffectiveMountMode() == "lazy") {
				if _, statErr := os.Stat(filepath.Join(hctx.Root, cfg.ReposDir, name, ".git")); statErr != nil {
					loc = r.MainPath
				}
			}
			var localSkillPaths []string
			if len(r.SyncedSkills) == 0 && len(r.LocalSkills) > 0 {
				for _, sk := range r.LocalSkills {
					localSkillPaths = append(localSkillPaths, fmt.Sprintf("%s/.agents/skills/%s/SKILL.md", loc, sk))
				}
			}
			targets = append(targets, frontendTarget{
				name:     name,
				location: loc,
				info: workspace.RepoKindInfo{
					Kind:         r.Kind,
					IsFrontend:   r.IsFrontend,
					UIStack:      r.UIStack,
					BrowserTools: r.BrowserTools,
					HasDesignDoc: r.HasDesignDoc,
				},
				skills:     r.SyncedSkills,
				localPaths: localSkillPaths,
			})
		}
		return targets, true, compactWS, totalFrontend, nil
	}

	det, detErr := workspace.DetectRepoKind(hctx.Root, "")
	if detErr == nil && det.IsFrontend {
		targets = append(targets, frontendTarget{
			location: ".",
			info:     det,
			skills:   workspace.ListCustomSkills(hctx.Root),
		})
		totalFrontend = 1
	}
	return targets, false, false, totalFrontend, nil
}

func (p *FrontendUIPlugin) readUISkill(root string) string {
	localPath := filepath.Join(root, ".agents", "skills", "ui-design", "SKILL.md")
	if data, err := os.ReadFile(localPath); err == nil {
		return strings.TrimSpace(string(data))
	}
	if p.FallbackReadDoc != nil {
		if text, ok := p.FallbackReadDoc(".agents/skills/ui-design/SKILL.md"); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func (p *FrontendUIPlugin) addStaticUISkill(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	targets, isWS, compactWS, totalFrontend, err := detectFrontendTargets(ctx, hctx, ev)
	if err != nil {
		return err
	}
	// In compact large-workspace mode, emit a single cached static note for Planner/Researcher
	// instead of enumerating every frontend service in PromptDynamic.
	if isWS && compactWS && (ev.Role == "planner" || ev.Role == "researcher") {
		if totalFrontend > 0 {
			if ev.Role == "planner" {
				ev.AddStatic("frontend-ui-compact", 25, fmt.Sprintf(
					"## Фронтенд и UI-контекст\nВ workspace зарегистрировано %d frontend-сервисов. Если задача затрагивает frontend — уточни его стек и наличие `DESIGN.md` через `agent-flow workspace info <name>` и прочитай `.agents/skills/ui-design/SKILL.md`; визуальные варианты/прототип до кода готовь только по явному согласию пользователя, а на `ready`/`accepted` предлагай превью через `FLOW preview`.",
					totalFrontend,
				))
			} else {
				ev.AddStatic("frontend-ui-compact", 25, fmt.Sprintf(
					"## Фронтенд и UI-контекст\nВ workspace зарегистрировано %d frontend-сервисов. Если исследование затрагивает frontend — уточни его стек и `DESIGN.md` через `agent-flow workspace info <name>`.",
					totalFrontend,
				))
			}
		}
		return nil
	}

	if ev.Role != "planner" && ev.Role != "builder" && ev.Role != "reviewer" {
		return nil
	}
	if len(targets) == 0 {
		return nil
	}
	// In multi-repo Planner, keep it lightweight until affected repos are known.
	if isWS && ev.Role == "planner" {
		return nil
	}
	skillText := p.readUISkill(hctx.Root)
	if skillText != "" {
		ev.AddStatic("ui-design-skill", 30, "--- ui-design/SKILL.md ---\n"+skillText)
	}
	return nil
}

func (p *FrontendUIPlugin) addDynamicUIContext(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	targets, isWS, compactWS, _, err := detectFrontendTargets(ctx, hctx, ev)
	if err != nil {
		return err
	}
	if isWS && compactWS && (ev.Role == "planner" || ev.Role == "researcher") {
		return nil
	}
	if len(targets) == 0 {
		return nil
	}
	lines := []string{"## Фронтенд и UI-контекст (автоопределение)"}
	seenSkill := map[string]bool{}
	var allLocalSkills []string
	var allLocalPaths []string
	for _, item := range targets {
		det := item.info
		stack := strings.Join(det.UIStack, ", ")
		if stack == "" {
			stack = "UI"
		}
		designNote := "DESIGN.md отсутствует"
		if det.HasDesignDoc {
			designNote = "DESIGN.md найден"
		}
		browserNote := ""
		if len(det.BrowserTools) > 0 {
			browserNote = ", браузерные инструменты: " + strings.Join(det.BrowserTools, ", ")
		}
		if item.name != "" {
			lines = append(lines, fmt.Sprintf("- Фронтовый сервис `%s` (`%s`): стек %s; %s%s.", item.name, item.location, stack, designNote, browserNote))
		} else {
			lines = append(lines, fmt.Sprintf("- Репозиторий распознан как фронтенд: стек %s; %s%s.", stack, designNote, browserNote))
		}
		for _, sk := range item.skills {
			if !seenSkill[sk] {
				seenSkill[sk] = true
				allLocalSkills = append(allLocalSkills, sk)
			}
		}
		for _, lp := range item.localPaths {
			if !seenSkill[lp] {
				seenSkill[lp] = true
				allLocalPaths = append(allLocalPaths, lp)
			}
		}
	}
	if len(allLocalSkills) > 0 {
		wrapped := make([]string, len(allLocalSkills))
		for i, s := range allLocalSkills {
			wrapped[i] = fmt.Sprintf("`.agents/skills/%s/SKILL.md` (`$%s`)", s, s)
		}
		lines = append(lines, "- Локальные скиллы веб-сервиса (прочитай релевантные): "+strings.Join(wrapped, ", ")+".")
	}
	if len(allLocalPaths) > 0 {
		wrapped := make([]string, len(allLocalPaths))
		for i, p := range allLocalPaths {
			wrapped[i] = "`" + p + "`"
		}
		lines = append(lines, "- Локальные скиллы в репозиториях сервиса (прочитай релевантные): "+strings.Join(wrapped, ", ")+".")
	}

	if isWS && (ev.Role == "planner" || ev.Role == "researcher") {
		if ev.Role == "planner" {
			lines = append(lines, "Если задача затрагивает фронтовый сервис — прочитай `.agents/skills/ui-design/SKILL.md` и его `DESIGN.md`; визуальные варианты/прототип до кода готовь только по явному согласию пользователя, а на `ready`/`accepted` предлагай превью через `FLOW preview`.")
		} else {
			lines = append(lines, "Если исследование касается фронтового сервиса — учитывай его `DESIGN.md` и локальные скиллы.")
		}
	} else {
		switch ev.Role {
		case "planner":
			lines = append(lines, "Опирайся на `DESIGN.md` и вшитый выше `ui-design`. Визуальные варианты/прототип до кода готовь только по явному согласию пользователя. На `ready` и `accepted` добавляй вариант превью (`FLOW preview`).")
		case "builder":
			lines = append(lines, "Соблюдай `DESIGN.md` (при наличии), вшитый выше `ui-design` и локальные скиллы; итог проверки живого рендера (или причину пропуска) зафиксируй в `implementation.md`.")
		case "reviewer":
			lines = append(lines, "В оси `Standards` проверь `DESIGN.md`, локальные скиллы и вшитый выше `ui-design` (критические проблемы UI/a11y/состояний `P0`/`P1` — основание для `нужны правки`).")
		case "researcher":
			lines = append(lines, "Учитывай фронтовый стек, `DESIGN.md` (при наличии) и локальные скиллы.")
		}
	}
	ev.AddDynamic("frontend-ui-context", 40, strings.Join(lines, "\n"))
	return nil
}
