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

// WorkspaceContextPlugin injects multi-repo workspace context into PromptDynamic
// whenever the current root has workspace.json.
type WorkspaceContextPlugin struct{}

func NewWorkspaceContextPlugin() *WorkspaceContextPlugin { return &WorkspaceContextPlugin{} }
func (p *WorkspaceContextPlugin) Name() string           { return "workspacectx" }

func (p *WorkspaceContextPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPromptDynamic(30, p.addWorkspaceContext)
	return nil
}

func (p *WorkspaceContextPlugin) addWorkspaceContext(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	if !workspace.IsWorkspace(hctx.Root) {
		return nil
	}
	cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
	if err != nil {
		return err
	}
	reposDir := cfg.ReposDir
	lines := []string{"## Multi-repo режим (workspace.json)"}

	if len(cfg.Repos) == 0 {
		lines = append(lines, "В workspace.json пока нет зарегистрированных репозиториев. Зарегистрируй сервисы через `agent-flow workspace register <путь>`.")
		ev.AddDynamic("workspace-context", 30, strings.Join(lines, "\n"))
		return nil
	}

	servicesDocNote := ""
	if _, err := os.Stat(filepath.Join(hctx.Root, workspace.ServicesDoc)); err == nil {
		servicesDocNote = " Сводный индекс сервисов доступен в `docs/workspace-services.md`."
	}

	repoNames := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		repoNames = append(repoNames, name)
	}
	sort.Strings(repoNames)

	switch ev.Role {
	case "researcher":
		lines = append(lines, "Зарегистрированные репозитории (только чтение):"+servicesDocNote)
		for _, name := range repoNames {
			info := cfg.Repos[name]
			loc := fmt.Sprintf("%s/%s", reposDir, name)
			probe := filepath.Join(hctx.Root, reposDir, name)
			if ev.NoWorktree {
				loc = info.MainPath
				probe = info.MainPath
			} else if _, err := os.Stat(probe); err != nil {
				probe = info.MainPath
			}
			tag := frontendTag(probe, info.Kind)
			lines = append(lines, fmt.Sprintf("- `%s` — `%s` (основная ветка `%s`)%s", name, loc, info.DefaultBranch, tag))
		}

	case "planner":
		lines = append(lines, fmt.Sprintf("Все зарегистрированные репозитории доступны для чтения в `%s/`:%s", reposDir, servicesDocNote))
		for _, name := range repoNames {
			info := cfg.Repos[name]
			probe := filepath.Join(hctx.Root, reposDir, name)
			if _, err := os.Stat(probe); err != nil {
				probe = info.MainPath
			}
			tag := frontendTag(probe, info.Kind)
			lines = append(lines, fmt.Sprintf("- `%s` → `%s/%s` (основная ветка `%s`)%s", name, reposDir, name, info.DefaultBranch, tag))
		}
		lines = append(lines,
			fmt.Sprintf(
				"Прочитай системный `ARCHITECTURE.md` в корне и локальные `ARCHITECTURE.md` / `AGENTS.md` / `DESIGN.md` нужных сервисов. "+
					"На этапе планирования не меняй файлы в `%s/`. "+
					"В `spec.md` обязательно заполни поле `- Затронутые репозитории — repo1, repo2` (имена из списка выше; "+
					"если фича также меняет системные файлы в корне workspace вроде `ARCHITECTURE.md`, `GLOSSARY.md` или ADR — добавь `%s`). "+
					"На `FLOW build` скрипт сам создаст ветки фичи только в указанных репозиториях. "+
					"В `analysis.md` запиши базовый SHA корня workspace.",
				reposDir, workspace.WorkspaceRepoName,
			),
		)

	case "builder":
		affected, readonly := splitAffectedReadonly(ev.State, repoNames)
		lines = append(lines, "Затронутые репозитории (работай и коммить код ТОЛЬКО в них):")
		for _, name := range affected {
			rs := ev.State.Repos[name]
			loc := fmt.Sprintf("`%s/%s`", reposDir, name)
			if name == workspace.WorkspaceRepoName {
				loc = "корень `.` (НЕ трогай spec.md/analysis.md/review.md/summary.md)"
			}
			lines = append(lines, fmt.Sprintf("- `%s` → %s, ветка `%s` (основная `%s`, базовый SHA `%s`)",
				name, loc, rs.Branch, rs.DefaultBranch, rs.Base))
		}
		if len(readonly) > 0 {
			roWrapped := make([]string, len(readonly))
			for i, n := range readonly {
				roWrapped[i] = fmt.Sprintf("`%s/%s`", reposDir, n)
			}
			lines = append(lines, "Репозитории только для чтения (НЕ правь и не коммить): "+strings.Join(roWrapped, ", ")+".")
		}
		exParts := make([]string, len(affected))
		for i, n := range affected {
			exParts[i] = n + ":<полный_SHA>"
		}
		lines = append(lines, fmt.Sprintf(
			"Учитывай локальные правила, профиль и дизайн каждого затронутого сервиса (`ARCHITECTURE.md`, `AGENTS.md`, `DESIGN.md` внутри `repos/<name>/`, если есть). "+
				"Коммить изменения внутри каждого затронутого репозитория в его ветке фичи (не в основную ветку, без push). "+
				"В `docs/features/%s/implementation.md` оставь `- Базовый SHA всей фичи — ` из `analysis.md`, а в `- Итоговый SHA кода — ` укажи `%s`.",
			ev.Slug, strings.Join(exParts, ", "),
		))

	case "reviewer":
		affected, _ := splitAffectedReadonly(ev.State, repoNames)
		lines = append(lines, "Проверяемые репозитории и диапазоны:")
		for _, name := range affected {
			rs := ev.State.Repos[name]
			endSHA := "HEAD"
			if ev.State != nil && ev.State.ReposEnd[name] != "" {
				endSHA = ev.State.ReposEnd[name]
			}
			delta := ""
			if ev.State != nil && ev.State.PrevReposEnd[name] != "" && ev.State.PrevReposEnd[name] != endSHA {
				delta = fmt.Sprintf(", дельта исправлений `%s..%s`", ev.State.PrevReposEnd[name], endSHA)
			}
			if name == workspace.WorkspaceRepoName {
				lines = append(lines, fmt.Sprintf("- `%s` → корень `.`: `git diff %s..%s`%s", name, rs.Base, endSHA, delta))
			} else {
				lines = append(lines, fmt.Sprintf("- `%s` → `%s/%s`: `git -C %s/%s diff %s..%s`%s", name, reposDir, name, reposDir, name, rs.Base, endSHA, delta))
			}
		}
		lines = append(lines,
			"Оценивай суммарный размер диффа по всем затронутым репозиториям. "+
				"Ось `Spec` проверяй сквозным образом по всем затронутым репозиториям (включая стыки контрактов между ними). "+
				"Ось `Standards` проверяй по-сервисно, сопоставляя каждый затронутый репозиторий с корневым `AGENTS.md` и его локальными правилами "+
				"(`repos/<name>/AGENTS.md`, `CODING_STANDARDS.md`, `CONTRIBUTING.md`, `ARCHITECTURE.md`, `DESIGN.md`, `GLOSSARY.md`, при наличии) "+
				"и помечая замечания префиксом `[<name>]`. "+
				"На крупных диффах (≥250 строк суммарно) при 2+ затронутых репозиториях запускай 1 общий субагент `Spec` и по 1 субагенту `Standards` на каждый затронутый сервис. "+
				"Не изменяй файлы ни в корне workspace, ни в `repos/`. "+
				"В `review.md` перенеси точные поля `- Базовый SHA всей фичи — ` и `- Итоговый SHA кода — ` из `implementation.md`.",
		)
	}

	ev.AddDynamic("workspace-context", 30, strings.Join(lines, "\n"))
	return nil
}

func frontendTag(probe, kind string) string {
	info, err := os.Stat(probe)
	if err != nil || !info.IsDir() {
		return ""
	}
	det, err := workspace.DetectRepoKind(probe, kind)
	if err != nil || !det.IsFrontend {
		return ""
	}
	stack := strings.Join(det.UIStack, ", ")
	if stack == "" {
		stack = "UI"
	}
	design := "без DESIGN.md"
	if det.HasDesignDoc {
		design = "DESIGN.md"
	}
	return fmt.Sprintf(" [frontend: %s; %s]", stack, design)
}

func splitAffectedReadonly(state *core.FlowState, allRepos []string) (affected, readonly []string) {
	if state == nil {
		return nil, allRepos
	}
	for name := range state.Repos {
		affected = append(affected, name)
	}
	sort.Strings(affected)
	for _, name := range allRepos {
		if _, ok := state.Repos[name]; !ok {
			readonly = append(readonly, name)
		}
	}
	return affected, readonly
}
