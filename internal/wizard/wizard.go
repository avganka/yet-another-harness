package wizard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"yah/internal/agentrt"
	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/installer"
	"yah/internal/workspace"
)

// Options configures the interactive setup wizard (injectable IO/discovery for tests).
type Options struct {
	Target          string
	In              io.Reader
	Out             io.Writer
	Err             io.Writer
	Git             core.GitRunner
	Orca            core.OrcaClient
	DiscoverModels  func(ctx context.Context, rt string) ([]agentrt.DiscoveredModel, string)
	InspectRuntimes func(ctx context.Context, root string) ([]agentrt.RuntimeInfo, string, error)
}

// Plan holds all choices collected by the interactive wizard.
type Plan struct {
	Target            string
	InitGit           bool
	WorkspaceMode     bool
	RegisterServices  []string
	Runtime           string
	RoleModels        map[string][]core.RoleModelConfig
	RuntimeModels     map[string]string
	Git               map[string]any
	WithHooks         bool
	FreshBuilderOnFix string
	FSObservation     string
	RoutineChecks     []string
	TimeoutSeconds    int
	AutoCommit        bool
}

type ui struct {
	r     *bufio.Reader
	out   io.Writer
	color bool
}

func newUI(in io.Reader, out io.Writer) *ui {
	color := false
	if os.Getenv("NO_COLOR") == "" {
		if f, ok := out.(*os.File); ok {
			if info, err := f.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
				color = true
			}
		}
	}
	return &ui{r: bufio.NewReader(in), out: out, color: color}
}

func (u *ui) bold(s string) string {
	if !u.color {
		return s
	}
	return "\033[1m" + s + "\033[0m"
}

func (u *ui) cyan(s string) string {
	if !u.color {
		return s
	}
	return "\033[36m" + s + "\033[0m"
}

func (u *ui) green(s string) string {
	if !u.color {
		return s
	}
	return "\033[32m" + s + "\033[0m"
}

func (u *ui) dim(s string) string {
	if !u.color {
		return s
	}
	return "\033[2m" + s + "\033[0m"
}

func (u *ui) yellow(s string) string {
	if !u.color {
		return s
	}
	return "\033[33m" + s + "\033[0m"
}

func (u *ui) step(num, total int, title string) {
	fmt.Fprintf(u.out, "\n%s %s\n", u.cyan(fmt.Sprintf("[%d/%d]", num, total)), u.bold(title))
}

func (u *ui) readLine(prompt string) (string, error) {
	fmt.Fprint(u.out, prompt)
	line, err := u.r.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func (u *ui) askYesNo(question string, defaultYes bool) (bool, error) {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	for {
		ans, err := u.readLine(fmt.Sprintf("%s %s: ", question, u.dim(hint)))
		if err != nil {
			return defaultYes, err
		}
		low := strings.ToLower(ans)
		if low == "" {
			return defaultYes, nil
		}
		if low == "y" || low == "yes" || low == "д" || low == "да" {
			return true, nil
		}
		if low == "n" || low == "no" || low == "н" || low == "нет" {
			return false, nil
		}
		fmt.Fprintln(u.out, u.yellow("Введи y или n (или нажми Enter для значения по умолчанию)."))
	}
}

type choiceOption struct {
	Value string
	Label string
	Desc  string
}

func (u *ui) askChoice(question string, options []choiceOption, defaultIdx int) (string, error) {
	if question != "" {
		fmt.Fprintln(u.out, question)
	}
	for i, opt := range options {
		marker := " "
		suffix := ""
		if i == defaultIdx {
			marker = u.cyan("›")
			suffix = " " + u.dim("(по умолчанию)")
		}
		if opt.Desc != "" {
			fmt.Fprintf(u.out, "  %s %d. %s — %s%s\n", marker, i+1, u.bold(opt.Label), u.dim(opt.Desc), suffix)
		} else {
			fmt.Fprintf(u.out, "  %s %d. %s%s\n", marker, i+1, u.bold(opt.Label), suffix)
		}
	}
	for {
		ans, err := u.readLine(fmt.Sprintf("Выбор [1-%d, Enter=%d]: ", len(options), defaultIdx+1))
		if err != nil {
			return options[defaultIdx].Value, err
		}
		if ans == "" {
			return options[defaultIdx].Value, nil
		}
		if idx, convErr := strconv.Atoi(ans); convErr == nil && idx >= 1 && idx <= len(options) {
			return options[idx-1].Value, nil
		}
		for _, opt := range options {
			if strings.EqualFold(ans, opt.Value) {
				return opt.Value, nil
			}
		}
		fmt.Fprintln(u.out, u.yellow(fmt.Sprintf("Введи число от 1 до %d или Enter.", len(options))))
	}
}

// Run executes the interactive setup wizard and applies the chosen configuration.
func Run(ctx context.Context, opts Options) (*Plan, error) {
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.Err == nil {
		opts.Err = os.Stderr
	}
	if opts.Git == nil {
		opts.Git = core.NewExecGitRunner()
	}
	if opts.Orca == nil {
		opts.Orca = core.NewExecOrcaClient()
	}
	discoverFn := opts.DiscoverModels
	if discoverFn == nil {
		discoverFn = func(c context.Context, rt string) ([]agentrt.DiscoveredModel, string) {
			return agentrt.DiscoverModels(c, opts.Orca, rt)
		}
	}
	inspectFn := opts.InspectRuntimes
	if inspectFn == nil {
		inspectFn = func(c context.Context, root string) ([]agentrt.RuntimeInfo, string, error) {
			return agentrt.InspectRuntimes(c, opts.Git, opts.Orca, root, "", "auto")
		}
	}

	u := newUI(opts.In, opts.Out)
	fmt.Fprintf(u.out, "\n%s\n%s\n",
		u.bold("Интерактивная настройка Yet Another Harness (YAH)"),
		u.dim("Нажми Enter в любом шаге, чтобы принять рекомендуемое значение."),
	)

	plan := &Plan{
		RoleModels:    map[string][]core.RoleModelConfig{},
		RuntimeModels: map[string]string{},
	}

	// --- Step 1: Target directory ---
	u.step(1, 6, "Целевая папка проекта")
	defaultTarget := opts.Target
	if defaultTarget == "" {
		if wd, err := os.Getwd(); err == nil {
			defaultTarget = wd
		}
	}
	rawTarget, err := u.readLine(fmt.Sprintf("Путь к папке [%s]: ", defaultTarget))
	if err != nil {
		return nil, err
	}
	if rawTarget == "" {
		rawTarget = defaultTarget
	}
	targetAbs := core.ResolveClean(core.ExpandUser(rawTarget))
	if info, statErr := os.Stat(targetAbs); statErr != nil || !info.IsDir() {
		createDir, aerr := u.askYesNo(fmt.Sprintf("Папка %s не существует. Создать её?", targetAbs), true)
		if aerr != nil {
			return nil, aerr
		}
		if !createDir {
			return nil, fmt.Errorf("Установка отменена: папка %s не существует.", targetAbs)
		}
		if err := os.MkdirAll(targetAbs, 0o755); err != nil {
			return nil, err
		}
	}
	plan.Target = targetAbs
	if !workspace.IsGitRepo(ctx, opts.Git, targetAbs) {
		initGit, aerr := u.askYesNo("В папке нет Git-репозитория. Выполнить `git init -b main`?", true)
		if aerr != nil {
			return nil, aerr
		}
		plan.InitGit = initGit
	}

	// --- Step 2: Single-repo vs Multi-repo ---
	u.step(2, 6, "Режим проекта")
	defaultModeIdx := 0
	if workspace.IsWorkspace(targetAbs) {
		defaultModeIdx = 1
	}
	mode, err := u.askChoice("", []choiceOption{
		{Value: "single", Label: "Single-repo", Desc: "один репозиторий (код и артефакты фич в одном репо)"},
		{Value: "multi", Label: "Multi-repo workspace", Desc: "контейнер workspace.json для нескольких независимых сервисов"},
	}, defaultModeIdx)
	if err != nil {
		return nil, err
	}
	plan.WorkspaceMode = mode == "multi"

	if plan.WorkspaceMode {
		addNow, err := u.askYesNo("Зарегистрировать сервисы (Git-репозитории) прямо сейчас?", false)
		if err != nil {
			return nil, err
		}
		if addNow {
			fmt.Fprintln(u.out, u.dim("Вводи путь к сервису по одному (пустая строка — завершить ввод):"))
			for {
				svcPath, err := u.readLine("  Путь к сервису (Enter — далее): ")
				if err != nil {
					return nil, err
				}
				if svcPath == "" {
					break
				}
				resolvedSvc := core.ResolveClean(core.ExpandUser(svcPath))
				if !workspace.IsGitRepo(ctx, opts.Git, resolvedSvc) {
					fmt.Fprintln(u.out, u.yellow(fmt.Sprintf("  Не похоже на Git-репозиторий: %s (пропущено)", resolvedSvc)))
					continue
				}
				plan.RegisterServices = append(plan.RegisterServices, resolvedSvc)
				fmt.Fprintf(u.out, "  %s %s\n", u.green("+"), resolvedSvc)
			}
		}
	}

	// --- Step 3: Runtime ---
	u.step(3, 6, "Рантайм запуска агентов")
	rtInfos, activeRT, _ := inspectFn(ctx, targetAbs)
	rtAvail := map[string]bool{}
	for _, info := range rtInfos {
		rtAvail[info.Name] = info.Available
	}
	statusTag := func(name string) string {
		if rtAvail[name] {
			return "установлен"
		}
		return "не найден в PATH"
	}
	rtChoice, err := u.askChoice("", []choiceOption{
		{Value: "auto", Label: "auto", Desc: fmt.Sprintf("автоопределение среды (сейчас: %s)", activeRT)},
		{Value: "orca", Label: "orca", Desc: fmt.Sprintf("%s — чаты, квоты/фолбэк, встроенный браузер, управляемые worktree", statusTag("orca"))},
		{Value: "opencode", Label: "opencode", Desc: fmt.Sprintf("%s — opencode run (--session, --auto), чистый git worktree", statusTag("opencode"))},
		{Value: "codex", Label: "codex", Desc: fmt.Sprintf("%s — codex exec (--full-auto / -s read-only), чистый git worktree", statusTag("codex"))},
		{Value: "claude", Label: "claude", Desc: fmt.Sprintf("%s — claude -p (--resume, --permission-mode), чистый git worktree", statusTag("claude"))},
		{Value: "manual", Label: "manual", Desc: "универсальный — сохраняет промпт в файл, работает в любой IDE/субагенте"},
	}, 0)
	if err != nil {
		return nil, err
	}
	plan.Runtime = rtChoice

	effectiveRT := rtChoice
	if effectiveRT == "auto" {
		effectiveRT = activeRT
	}

	// --- Step 4: Role models (with live discovery & search filter) ---
	u.step(4, 6, "Модели для ролей (Planner, Builder, Reviewer, Researcher)")
	if effectiveRT == "manual" {
		fmt.Fprintln(u.out, u.dim("Для рантайма manual модели задаются непосредственно в вашей IDE/агенте — шаг пропущен."))
	} else {
		askDefaultYes := effectiveRT == "orca"
		promptText := "Выбрать модели для каждой роли из живого списка установленных провайдеров?"
		if effectiveRT == "orca" {
			fmt.Fprintln(u.out, u.dim("Встроенных дефолтов моделей нет — для Orca нужно указать агентов и модели в role_models (можно несколько на роль для фолбэка)."))
		}
		configureModels, err := u.askYesNo(promptText, askDefaultYes)
		if err != nil {
			return nil, err
		}
		if configureModels {
			fmt.Fprintln(u.out, u.dim("Загружаю доступные модели..."))
			discovered, source := discoverFn(ctx, effectiveRT)
			fmt.Fprintf(u.out, "Подтянуто %s моделей (источник: %s).\n", u.green(strconv.Itoa(len(discovered))), u.cyan(source))

			rolesOrder := []struct {
				id   string
				desc string
			}{
				{"planner", "анализ, интервью, спецификация"},
				{"builder", "написание кода и тестов"},
				{"reviewer", "независимое ревью Spec + Standards"},
				{"researcher", "исследования и первоисточники"},
			}
			for _, r := range rolesOrder {
				defLabel := defaultModelLabel(r.id, effectiveRT)
				if effectiveRT == "orca" {
					for {
						picked, err := u.pickModelForRole(r.id, r.desc, defLabel, discovered, true)
						if err != nil {
							return nil, err
						}
						if picked == nil {
							break
						}
						dup := false
						for _, existing := range plan.RoleModels[r.id] {
							if strings.EqualFold(existing.Agent, picked.Agent) && existing.Model == picked.ID {
								dup = true
								break
							}
						}
						if dup {
							fmt.Fprintln(u.out, u.yellow("  Эта пара агент/модель уже добавлена для роли "+r.id+"."))
						} else {
							plan.RoleModels[r.id] = append(plan.RoleModels[r.id], core.RoleModelConfig{
								Agent:  picked.Agent,
								Model:  picked.ID,
								Effort: picked.DefaultEffort,
							})
						}
						more, err := u.askYesNo(fmt.Sprintf("  Добавить резервную модель (фолбэк) для %s?", r.id), false)
						if err != nil {
							return nil, err
						}
						if !more {
							break
						}
					}
				} else {
					picked, err := u.pickModelForRole(r.id, r.desc, defLabel, discovered, false)
					if err != nil {
						return nil, err
					}
					if picked == nil {
						continue
					}
					plan.RuntimeModels[r.id] = picked.ID
				}
			}
		}
	}

	// --- Step 5: Harness features & policies ---
	u.step(5, 6, "Фишки и политики харнесса")
	coreHooksPath := ""
	if !plan.InitGit && workspace.IsGitRepo(ctx, opts.Git, targetAbs) {
		coreHooksPath = guardrails.CoreHooksPath(ctx, opts.Git, targetAbs)
	}
	defaultHooks := true
	hooksPrompt := "Установить git-хуки pre-commit / pre-push (pre-commit защищает main и reviewing, pre-push — push_policy)?"
	if coreHooksPath != "" {
		fmt.Fprintf(u.out, "  %s\n", u.yellow(fmt.Sprintf("Обнаружен git core.hooksPath=%s — yah не будет перезаписывать .git/hooks или %s.", coreHooksPath, coreHooksPath)))
		defaultHooks = false
		hooksPrompt = "Попробовать установить git-хуки pre-commit / pre-push (pre-commit защищает main и reviewing, pre-push — push_policy)?"
	}
	withHooks, err := u.askYesNo(hooksPrompt, defaultHooks)
	if err != nil {
		return nil, err
	}
	plan.WithHooks = withHooks

	freshPolicy, err := u.askChoice("Режим fresh-context для Builder на раундах FLOW fix:", []choiceOption{
		{Value: "auto", Label: "auto", Desc: "чистая сессия автоматически со 2-го раунда (рекомендуется)"},
		{Value: "always", Label: "always", Desc: "всегда чистая сессия на каждом FLOW fix"},
		{Value: "never", Label: "never", Desc: "всегда продолжать исходный чат"},
	}, 0)
	if err != nil {
		return nil, err
	}
	plan.FreshBuilderOnFix = freshPolicy

	fsObs, err := u.askChoice("Контроль fs-observation (раздел «Проверенные файлы и контракты» в implementation.md):", []choiceOption{
		{Value: "workspace", Label: "workspace", Desc: "обязательно в multi-repo, опционально в single-repo"},
		{Value: "always", Label: "always", Desc: "обязательно всегда (и в single-repo, и в multi-repo)"},
		{Value: "off", Label: "off", Desc: "отключить проверку"},
	}, 0)
	if err != nil {
		return nil, err
	}
	plan.FSObservation = fsObs

	if !plan.WorkspaceMode {
		var suggested []string
		if existingCfg, cfgErr := core.LoadGateConfig(targetAbs); cfgErr == nil && len(existingCfg.RoutineChecks) > 0 {
			suggested = existingCfg.RoutineChecks
		} else {
			det := installer.DetectRoutineChecks(targetAbs)
			suggested = det.Checks
			if len(suggested) > 0 {
				plan.TimeoutSeconds = det.TimeoutSeconds
			}
		}
		promptHint := "пусто — пропустить"
		if len(suggested) > 0 {
			promptHint = fmt.Sprintf("Enter = %s; '-' = пропустить", strings.Join(suggested, "; "))
		}
		rawChecks, err := u.readLine(fmt.Sprintf("Быстрые проверки routine_checks (через `;`) [%s]: ", promptHint))
		if err != nil {
			return nil, err
		}
		switch rawChecks {
		case "":
			plan.RoutineChecks = suggested
		case "-":
			plan.RoutineChecks = nil
		default:
			for _, part := range strings.Split(rawChecks, ";") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					plan.RoutineChecks = append(plan.RoutineChecks, trimmed)
				}
			}
		}
	}

	customGit, err := u.askYesNo("Настроить GitFlow, тикеты, push и PR/MR?", false)
	if err != nil {
		return nil, err
	}
	if customGit {
		primary := installer.PrimaryBranch(targetAbs)
		branchInput, err := u.readLine("Основная ветка [" + primary + "]: ")
		if err != nil {
			return nil, err
		}
		branch := branchInput
		if branch == "" {
			branch = primary
		}
		preset, err := u.askChoice("Схема веток", []choiceOption{
			{Value: "trunk", Label: "trunk", Desc: "задачи → " + branch},
			{Value: "release", Label: "release", Desc: "задачи → release/v* → " + branch},
			{Value: "gitflow", Label: "gitflow", Desc: "задачи → develop → release/v*"},
			{Value: "env", Label: "env", Desc: "задачи → dev → stage → " + branch},
		}, 0)
		if err != nil {
			return nil, err
		}
		if branchInput == "" {
			branch = installer.PrimaryBranchForPreset(targetAbs, preset)
		}
		ticket, err := u.askYesNo("Требовать ID вида PROJ-123 в ветке и коммитах?", false)
		if err != nil {
			return nil, err
		}
		plan.Git, err = installer.GitFlowPreset(preset, branch, ticket)
		if err != nil {
			return nil, err
		}
		if ticket {
			plan.Git["ticket_pattern"] = "[A-Z]+-[0-9]+"

			plan.Git["require_ticket_in_branch"] = true
			plan.Git["require_ticket_in_commit"] = true
			plan.Git["artifacts_commit_message"] = "docs: [{ticket}] record {slug} artifacts"
			plan.Git["merge_message_template"] = "chore: [{ticket}] merge {branch}"
		}
		sync, err := u.askChoice("FLOW sync", []choiceOption{{Value: "merge", Label: "merge"}, {Value: "rebase", Label: "rebase", Desc: "повторное ревью"}}, 0)
		if err != nil {
			return nil, err
		}
		plan.Git["sync_strategy"] = sync
		mode, err := u.askChoice("FLOW finish", []choiceOption{{Value: "local-merge", Label: "Локальное слияние"}, {Value: "pr", Label: "Создать PR/MR"}, {Value: "manual", Label: "Вручную"}}, 0)
		if err != nil {
			return nil, err
		}
		plan.Git["finish_mode"] = mode
		if mode == "pr" {
			connector, err := u.readLine("Имя коннектора публикации [github]: ")
			if err != nil {
				return nil, err
			}
			if connector == "" {
				connector = "github"
			}
			plan.Git["pr"] = map[string]string{"connector": connector}
			fmt.Fprintln(u.out, "Настройте коннектор и его токен перед FLOW finish (см. docs/connectors.md в Yet Another Harness).")
		}
		policies := []choiceOption{{Value: "feature-only", Label: "Только незащищённые ветки"}, {Value: "allow", Label: "Разрешить push"}}
		if mode != "pr" {
			policies = append([]choiceOption{{Value: "deny", Label: "Запретить push"}}, policies...)
		}
		policy, err := u.askChoice("git push", policies, 0)
		if err != nil {
			return nil, err
		}
		plan.Git["push_policy"] = policy
	}
	autoCommit, err := u.askYesNo("Автоматически закоммитить установленные файлы харнесса в Git?", true)
	if err != nil {
		return nil, err
	}
	plan.AutoCommit = autoCommit

	// --- Step 6: Summary & confirm ---
	u.step(6, 6, "Сводка настроек")
	printSummary(u, plan)
	if plan.Git != nil {
		fmt.Fprintf(u.out, "Git %v\n", plan.Git)
	}
	confirm, err := u.askYesNo("Применить установку?", true)
	if err != nil {
		return nil, err
	}
	if !confirm {
		fmt.Fprintln(u.out, u.yellow("Установка отменена — файлы не изменены."))
		return plan, nil
	}

	wsExisted := workspace.IsWorkspace(targetAbs)
	if err := applyPlan(ctx, opts.Git, plan, u.out, opts.Err); err != nil {
		return nil, err
	}
	fmt.Fprintf(u.out, "\n%s\n", u.green("Готово! Харнесс настроен и готов к работе."))
	installer.PrintOptionalHints(ctx, opts.Git, plan.Target, plan.WorkspaceMode, wsExisted, u.out)
	return plan, nil
}

func (u *ui) pickModelForRole(roleID, roleDesc, defLabel string, all []agentrt.DiscoveredModel, isOrca bool) (*agentrt.DiscoveredModel, error) {
	if isOrca {
		fmt.Fprintf(u.out, "\n  %s (%s) — %s\n", u.bold(roleID), u.dim(roleDesc), u.cyan(defLabel))
	} else {
		fmt.Fprintf(u.out, "\n  %s (%s) — по умолчанию: %s\n", u.bold(roleID), u.dim(roleDesc), u.cyan(defLabel))
	}
	if len(all) == 0 {
		for {
			prompt := "  Введи ID модели (или Enter для дефолта): "
			if isOrca {
				prompt = "  Введи agent:model (например codex:gpt-5.4) или Enter для пропуска: "
			}
			raw, err := u.readLine(prompt)
			if err != nil || raw == "" {
				return nil, err
			}
			parsed := parseCustomModelInput(raw)
			if isOrca && (parsed == nil || parsed.Agent == "" || parsed.ID == "") {
				fmt.Fprintln(u.out, u.yellow("  Для Orca нужен формат agent:model (например codex:gpt-5.4)."))
				continue
			}
			return parsed, nil
		}
	}

	filtered := all
	filterQuery := ""
	for {
		const maxShow = 15
		showCount := len(filtered)
		if showCount > maxShow {
			showCount = maxShow
		}
		if filterQuery != "" {
			fmt.Fprintf(u.out, "  %s\n", u.dim(fmt.Sprintf("Фильтр «%s»: найдено %d из %d (введи / для сброса)", filterQuery, len(filtered), len(all))))
		}
		for i := 0; i < showCount; i++ {
			m := filtered[i]
			effHint := ""
			if len(m.Efforts) > 0 {
				effHint = " " + u.dim("["+strings.Join(m.Efforts, "/")+"]")
			}
			fmt.Fprintf(u.out, "    %2d. %s%s\n", i+1, m.DisplayName(), effHint)
		}
		if len(filtered) > maxShow {
			fmt.Fprintf(u.out, "    %s\n", u.dim(fmt.Sprintf("... ещё %d моделей — введи /поиск (например /glm, /claude, /gpt) чтобы отфильтровать", len(filtered)-maxShow)))
		}

		prompt := "  Номер, /поиск, custom:id или Enter (дефолт): "
		if isOrca {
			prompt = "  Номер, /поиск, custom:agent:model или Enter (пропустить): "
		}
		ans, err := u.readLine(prompt)
		if err != nil {
			return nil, err
		}
		if ans == "" {
			return nil, nil
		}
		if ans == "/" {
			filtered = all
			filterQuery = ""
			continue
		}
		if strings.HasPrefix(ans, "/") {
			filterQuery = strings.ToLower(strings.TrimSpace(ans[1:]))
			filtered = filterModels(all, filterQuery)
			if len(filtered) == 0 {
				fmt.Fprintln(u.out, u.yellow("  Совпадений не найдено — сбрасываю фильтр."))
				filtered = all
				filterQuery = ""
			}
			continue
		}
		if strings.HasPrefix(ans, "custom:") {
			parsed := parseCustomModelInput(strings.TrimPrefix(ans, "custom:"))
			if isOrca && (parsed == nil || parsed.Agent == "" || parsed.ID == "") {
				fmt.Fprintln(u.out, u.yellow("  Для Orca нужен формат custom:agent:model (например custom:codex:gpt-5.4)."))
				continue
			}
			return parsed, nil
		}
		if idx, convErr := strconv.Atoi(ans); convErr == nil && idx >= 1 && idx <= len(filtered) {
			chosen := filtered[idx-1]
			if len(chosen.Efforts) > 0 {
				defEffIdx := 0
				effOpts := make([]choiceOption, len(chosen.Efforts))
				for i, e := range chosen.Efforts {
					effOpts[i] = choiceOption{Value: e, Label: e}
					if e == chosen.DefaultEffort {
						defEffIdx = i
					}
				}
				eff, err := u.askChoice(fmt.Sprintf("  Уровень усилий (effort) для %s:", chosen.DisplayName()), effOpts, defEffIdx)
				if err != nil {
					return nil, err
				}
				chosen.DefaultEffort = eff
			}
			return &chosen, nil
		}
		// Treat arbitrary non-numeric text as instant search query!
		q := strings.ToLower(ans)
		matched := filterModels(all, q)
		if len(matched) == 1 {
			chosen := matched[0]
			fmt.Fprintf(u.out, "  Выбрана: %s\n", u.green(chosen.DisplayName()))
			return &chosen, nil
		}
		if len(matched) > 1 {
			filterQuery = q
			filtered = matched
			continue
		}
		fmt.Fprintln(u.out, u.yellow("  Не найдено. Введи номер из списка, /поиск, custom:<id> или Enter."))
	}
}

func filterModels(all []agentrt.DiscoveredModel, query string) []agentrt.DiscoveredModel {
	if query == "" {
		return all
	}
	var out []agentrt.DiscoveredModel
	for _, m := range all {
		hay := strings.ToLower(m.Agent + "/" + m.ID + " " + m.Label + " " + m.Description)
		if strings.Contains(hay, query) {
			out = append(out, m)
		}
	}
	return out
}

func parseCustomModelInput(raw string) *agentrt.DiscoveredModel {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	agent, id, found := strings.Cut(s, ":")
	if found && agent != "" && id != "" {
		return &agentrt.DiscoveredModel{Agent: agent, ID: id, Source: "custom"}
	}
	return &agentrt.DiscoveredModel{ID: s, Source: "custom"}
}

func defaultModelLabel(_, rt string) string {
	if rt == "orca" {
		return "не задана — выбери из списка"
	}
	return "по умолчанию CLI " + rt
}

func printSummary(u *ui, plan *Plan) {
	modeLabel := "Single-repo"
	if plan.WorkspaceMode {
		modeLabel = "Multi-repo workspace"
	}
	fmt.Fprintf(u.out, "  • Папка:         %s\n", plan.Target)
	fmt.Fprintf(u.out, "  • Режим:         %s\n", modeLabel)
	if len(plan.RegisterServices) > 0 {
		fmt.Fprintf(u.out, "  • Сервисы:       %s\n", strings.Join(plan.RegisterServices, ", "))
	}
	fmt.Fprintf(u.out, "  • Рантайм:       %s\n", plan.Runtime)
	if len(plan.RoleModels) > 0 {
		for _, r := range []string{"planner", "builder", "reviewer", "researcher"} {
			if ms := plan.RoleModels[r]; len(ms) > 0 {
				m := ms[0]
				fmt.Fprintf(u.out, "  • Модель %-10s %s/%s %s\n", r+":", m.Agent, m.Model, m.Effort)
			}
		}
	}
	if len(plan.RuntimeModels) > 0 {
		for _, r := range []string{"planner", "builder", "reviewer", "researcher"} {
			if m := plan.RuntimeModels[r]; m != "" {
				fmt.Fprintf(u.out, "  • Модель %-10s %s\n", r+":", m)
			}
		}
	}
	fmt.Fprintf(u.out, "  • Git-гардрейлы: %v\n", plan.WithHooks)
	fmt.Fprintf(u.out, "  • Fresh-context: %s\n", plan.FreshBuilderOnFix)
	fmt.Fprintf(u.out, "  • FS-observation:%s\n", " "+plan.FSObservation)
	if len(plan.RoutineChecks) > 0 {
		fmt.Fprintf(u.out, "  • Routine checks:%s\n", " "+strings.Join(plan.RoutineChecks, "; "))
	}
	fmt.Fprintf(u.out, "  • Автокоммит:    %v\n", plan.AutoCommit)
}

func applyPlan(ctx context.Context, git core.GitRunner, plan *Plan, out, errOut io.Writer) error {
	if plan.InitGit {
		if _, err := git.Run(ctx, plan.Target, "init", "-b", "main"); err != nil {
			return fmt.Errorf("git init failed: %w", err)
		}
	}

	// Write/merge .yah.json when non-default settings or models were chosen.
	wroteGates, err := writeMergedGateConfig(plan)
	if err != nil {
		return err
	}

	if err := installer.Run(ctx, git, installer.Options{
		Target:        plan.Target,
		WorkspaceMode: plan.WorkspaceMode,
		WithHooks:     plan.WithHooks,
		NoCommit:      !plan.AutoCommit,
		SkipHints:     true,
		Stdout:        out,
		Stderr:        errOut,
	}); err != nil {
		return err
	}

	// Register any services requested during multi-repo setup.
	for _, svc := range plan.RegisterServices {
		res, err := workspace.AddRepo(ctx, git, plan.Target, svc, workspace.AddRepoOptions{
			WithHooks: plan.WithHooks,
		})
		if err != nil {
			return fmt.Errorf("не удалось зарегистрировать сервис %s: %w", svc, err)
		}
		fmt.Fprintf(out, "Зарегистрирован сервис — %v (%v)\n", res["name"], res["path"])
	}

	// Commit .yah.json (and workspace registry updates) if autoCommit is enabled.
	if plan.AutoCommit && workspace.IsGitRepo(ctx, git, plan.Target) {
		var extras []string
		if wroteGates {
			extras = append(extras, ".yah.json")
		}
		if len(plan.RegisterServices) > 0 {
			extras = append(extras, workspace.ConfigName, workspace.ServicesDoc, ".agents/skills")
		}
		if len(extras) > 0 {
			var dirty []string
			for _, p := range extras {
				if st, _ := git.Run(ctx, plan.Target, "status", "--porcelain", "--untracked-files=all", "--", p); st != "" {
					dirty = append(dirty, p)
				}
			}
			if len(dirty) > 0 {
				_, _ = git.Run(ctx, plan.Target, append([]string{"add", "-A", "--"}, dirty...)...)
				_, _, code, _ := git.RunWithEnv(ctx, plan.Target, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "",
					append([]string{"commit", "--only", "-m", "chore(harness): configure .yah.json and services", "--"}, dirty...)...)
				if code == 0 {
					sha, _ := git.Run(ctx, plan.Target, "rev-parse", "--short", "HEAD")
					fmt.Fprintf(out, "Автокоммит — %s (chore(harness): configure .yah.json and services)\n", sha)
				}
			}
		}
	}
	return nil
}

func writeMergedGateConfig(plan *Plan) (bool, error) {
	needWrite := plan.Git != nil || plan.Runtime != "" && plan.Runtime != "auto" ||
		plan.FreshBuilderOnFix != "" && plan.FreshBuilderOnFix != "auto" ||
		plan.FSObservation != "" && plan.FSObservation != "workspace" ||
		len(plan.RoleModels) > 0 ||
		len(plan.RuntimeModels) > 0 ||
		len(plan.RoutineChecks) > 0
	if !needWrite {
		return false, nil
	}

	cfgPath := filepath.Join(plan.Target, ".yah.json")
	raw := map[string]any{}
	if data, err := os.ReadFile(cfgPath); err == nil {
		if err := json.Unmarshal(data, &raw); err != nil {
			return false, err
		}
	}
	if plan.Git != nil {
		installer.MergePreset(raw, plan.Git)
	}
	if plan.Runtime != "" && plan.Runtime != "auto" {
		raw["runtime"] = plan.Runtime
	}
	if plan.FreshBuilderOnFix != "" && plan.FreshBuilderOnFix != "auto" {
		raw["fresh_builder_on_fix"] = plan.FreshBuilderOnFix
	}
	if plan.FSObservation != "" && plan.FSObservation != "workspace" {
		raw["fs_observation"] = plan.FSObservation
	}
	if len(plan.RoutineChecks) > 0 {
		raw["routine_checks"] = plan.RoutineChecks
		if _, exists := raw["timeout_seconds"]; !exists {
			timeout := plan.TimeoutSeconds
			if timeout <= 0 {
				timeout = 120
			}
			raw["timeout_seconds"] = timeout
		}
	}
	if len(plan.RoleModels) > 0 {
		raw["role_models"] = plan.RoleModels
	}
	if len(plan.RuntimeModels) > 0 {
		raw["runtime_models"] = plan.RuntimeModels
	}
	raw["config_version"] = core.CurrentConfigVersion

	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return false, err
	}
	if err := core.WriteFileAtomic(cfgPath, append(encoded, '\n'), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
