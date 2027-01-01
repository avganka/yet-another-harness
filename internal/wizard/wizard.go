package wizard

import (
	"bufio"
	"context"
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
	WorkspaceMode   bool
	NoCommit        bool
	In              io.Reader
	Out             io.Writer
	Err             io.Writer
	Git             core.GitRunner
	Orca            core.OrcaClient
	LookPath        func(string) (string, error)
	DiscoverModels  func(ctx context.Context, rt string) ([]agentrt.DiscoveredModel, string)
	InspectRuntimes func(ctx context.Context, root string) ([]agentrt.RuntimeInfo, string, error)
}

// Plan holds all choices collected by the interactive wizard.
type Plan struct {
	Target              string
	InitGit             bool
	IsGitRepo           bool
	Installed           bool
	WorkspaceMode       bool
	RegisterServices    []string
	Runtime             string
	InitialRuntime      string
	EffectiveRuntime    string
	RoleModels          map[string][]core.RoleModelConfig
	RuntimeModels       map[string]core.RuntimeModelConfig
	Git                 map[string]any
	GitPresetLabel      string
	ServiceGitOverrides map[string]map[string]any
	WithHooks           bool
	CoreHooksPath       string
	RoutineChecks       []string
	SetRoutineChecks    bool
	RoutineChecksExplicit bool
	TimeoutSeconds      int
	EmbeddedDocs        *bool
	Council               *core.CouncilConfig
	CouncilCLIs           []string
	WorktreeIncludeExists bool
	WorktreeIncludeHints  []string
	CreateWorktreeInclude []string
	ClaudeBridgeStatus    installer.ClaudeBridgeStatus
	EnableClaudeBridge    bool
	ClaudeHookStatus      installer.ClaudeHookStatus
	EnableClaudeHook      bool
	AutoCommit            bool
	SelfHost              bool
	HasSkippedStep        bool
	Cancelled             bool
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

// Run executes the interactive setup wizard: static autodetect card -> 1 Enter or selective options -> one-pass apply.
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

	// 1. Target folder (from argument or git root / cwd — no mandatory path question).
	rawTarget := strings.TrimSpace(opts.Target)
	if rawTarget == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		rawTarget = wd
		if top, gerr := opts.Git.Run(ctx, wd, "rev-parse", "--show-toplevel"); gerr == nil && strings.TrimSpace(top) != "" {
			rawTarget = strings.TrimSpace(top)
		}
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

	wasGit := workspace.IsGitRepo(ctx, opts.Git, targetAbs)
	initGit := false
	if !wasGit {
		var aerr error
		initGit, aerr = u.askYesNo("В папке нет Git-репозитория. Выполнить `git init -b main`?", true)
		if aerr != nil {
			return nil, aerr
		}
	}
	isGitRepo := wasGit || initGit

	// 2. Static autodetect.
	existingCfg, cfgErr := core.LoadGateConfig(targetAbs)
	if cfgErr != nil && !os.IsNotExist(cfgErr) {
		return nil, cfgErr
	}
	wsExisted := workspace.IsWorkspace(targetAbs)
	wsMode := opts.WorkspaceMode || wsExisted
	selfHost := installer.IsSelfHost(targetAbs)
	installed := wsExisted || installer.HasInstalledHarness(targetAbs) || installer.EmbeddedDocsEnabled(targetAbs)

	rtInfos, activeRT, _ := inspectFn(ctx, targetAbs)
	initialRuntime := existingCfg.Runtime
	runtime := initialRuntime
	if runtime == "" {
		runtime = "auto"
	}
	effectiveRT := runtime
	if effectiveRT == "auto" {
		effectiveRT = activeRT
	}

	coreHooksPath := ""
	if wasGit {
		coreHooksPath = guardrails.CoreHooksPath(ctx, opts.Git, targetAbs)
	}
	withHooks := isGitRepo && coreHooksPath == ""

	var routineChecks []string
	timeoutSeconds := 0
	routineExplicit := installer.TargetConfigHasKey(targetAbs, "routine_checks")
	if !wsMode {
		if len(existingCfg.RoutineChecks) > 0 {
			routineChecks = append([]string(nil), existingCfg.RoutineChecks...)
		} else if routineExplicit {
			routineChecks = []string{}
		} else {
			det := installer.DetectRoutineChecks(targetAbs)
			routineChecks = det.Checks
			timeoutSeconds = det.TimeoutSeconds
		}
	}

	var embPtr *bool
	if installer.EmbeddedDocsEnabled(targetAbs) {
		v := true
		embPtr = &v
	}

	gitLabel := describeExistingGit(targetAbs, existingCfg)
	councilCLIs := installer.DetectCouncilCLIs(opts.LookPath)
	var wtExists bool
	var wtHints []string
	var cbStatus installer.ClaudeBridgeStatus
	var chStatus installer.ClaudeHookStatus
	if !selfHost {
		if _, wtErr := os.Lstat(filepath.Join(targetAbs, ".worktreeinclude")); wtErr == nil {
			wtExists = true
		} else {
			wtHints = installer.DetectWorktreeIncludeHints(targetAbs)
		}
		cbStatus, _ = installer.InspectClaudeBridge(targetAbs)
		chStatus, _ = installer.InspectClaudeSessionStartHook(targetAbs)
	}

	plan := &Plan{
		Target:                targetAbs,
		InitGit:               initGit,
		IsGitRepo:             isGitRepo,
		Installed:             installed,
		WorkspaceMode:         wsMode,
		Runtime:               runtime,
		InitialRuntime:        initialRuntime,
		EffectiveRuntime:      effectiveRT,
		RoleModels:            cloneRoleModels(existingCfg.RoleModels),
		RuntimeModels:         cloneRuntimeModels(existingCfg.RuntimeModels),
		GitPresetLabel:        gitLabel,
		WithHooks:             withHooks,
		CoreHooksPath:         coreHooksPath,
		RoutineChecks:         routineChecks,
		RoutineChecksExplicit: routineExplicit,
		TimeoutSeconds:        timeoutSeconds,
		EmbeddedDocs:          embPtr,
		Council:               existingCfg.Council,
		CouncilCLIs:           councilCLIs,
		WorktreeIncludeExists: wtExists,
		WorktreeIncludeHints:  wtHints,
		ClaudeBridgeStatus:    cbStatus,
		ClaudeHookStatus:      chStatus,
		AutoCommit:            isGitRepo && !opts.NoCommit,
		SelfHost:              selfHost,
	}

	// 3. Summary card + action loop.
	for {
		printAutodetectCard(u, plan)
		primaryLabel := "Установить с этими настройками (Enter)"
		if plan.Installed {
			primaryLabel = "Обновить с текущими настройками (Enter)"
		}
		action, err := u.askChoice("", []choiceOption{
			{Value: "apply", Label: primaryLabel},
			{Value: "options", Label: "Настроить опции"},
			{Value: "cancel", Label: "Отмена"},
		}, 0)
		if err != nil {
			return nil, err
		}
		if action == "cancel" {
			plan.Cancelled = true
			fmt.Fprintln(u.out, u.yellow("Установка отменена — файлы не изменены."))
			return plan, nil
		}
		if action == "apply" {
			if plan.EffectiveRuntime == "orca" && len(plan.RoleModels) == 0 {
				fmt.Fprintln(u.out, u.dim("\nДля Orca встроенных дефолтов моделей нет — выбери модели ролей перед установкой:"))
				if err := pickModelsForRuntime(ctx, u, plan, discoverFn); err != nil {
					return nil, err
				}
			}
			break
		}
		if err := configureOptionalMenu(ctx, opts, u, plan, rtInfos, activeRT, discoverFn); err != nil {
			return nil, err
		}
	}

	// 4. One-pass apply.
	applyRes, err := applyPlan(ctx, opts.Git, plan, u.out, opts.Err)
	if err != nil {
		return nil, err
	}

	// 5. Final summary strictly after commit.
	fmt.Fprintf(u.out, "\n%s\n", u.green("Готово! Харнесс настроен и готов к работе."))
	for _, w := range applyRes.Warnings {
		fmt.Fprintln(u.out, w)
	}
	for _, h := range applyRes.Hints {
		fmt.Fprintln(u.out, "Подсказка:", h)
	}
	if applyRes.EmbeddedCleanupCmd != "" {
		fmt.Fprintf(u.out, "\nВключён embedded_docs: true. Чтобы удалить немодифицированные копии инструкций, выполни:\n  %s\n", applyRes.EmbeddedCleanupCmd)
	}
	for _, r := range applyRes.ServiceGitReminders {
		fmt.Fprintln(u.out, r)
	}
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

func cloneRoleModels(src map[string][]core.RoleModelConfig) map[string][]core.RoleModelConfig {
	out := map[string][]core.RoleModelConfig{}
	for k, v := range src {
		out[k] = append([]core.RoleModelConfig(nil), v...)
	}
	return out
}

func cloneRuntimeModels(src map[string]core.RuntimeModelConfig) map[string]core.RuntimeModelConfig {
	out := map[string]core.RuntimeModelConfig{}
	for k, v := range src {
		out[k] = v
	}
	return out
}

func describeExistingGit(targetAbs string, cfg core.GateConfig) string {
	primary := installer.PrimaryBranch(targetAbs)
	if cfg.Git != nil && cfg.Git.DefaultBranch != "" {
		primary = cfg.Git.DefaultBranch
	}
	if cfg.Git != nil && len(cfg.Git.Branches) > 0 {
		keys := cfg.Git.BranchKeys()
		syncStrat := cfg.EffectiveGit().SyncStrategy
		finishMode := cfg.EffectiveGit().FinishMode
		pushPol := cfg.EffectiveGit().PushPolicy
		return fmt.Sprintf("%s, ветки: %s (sync: %s, finish: %s, push: %s)", primary, strings.Join(keys, "/"), syncStrat, finishMode, pushPol)
	}
	rec := installer.DetectRecommendedGitPreset(targetAbs)
	return fmt.Sprintf("%s, схема %s (рекомендуемая; sync: merge, finish: local-merge, push: deny)", primary, rec)
}

func describeRuntime(plan *Plan) string {
	rtLabel := plan.Runtime
	if plan.Runtime == "auto" {
		rtLabel = fmt.Sprintf("auto (обнаружен: %s)", plan.EffectiveRuntime)
	}
	if plan.EffectiveRuntime == "orca" {
		if len(plan.RoleModels) == 0 {
			return rtLabel + ", модели ролей не заданы (будут выбраны перед установкой)"
		}
		return fmt.Sprintf("%s, модели настроены (%d ролей)", rtLabel, len(plan.RoleModels))
	}
	if len(plan.RuntimeModels) > 0 {
		return fmt.Sprintf("%s, переопределены модели (%d ролей)", rtLabel, len(plan.RuntimeModels))
	}
	return rtLabel + ", модели по умолчанию"
}

func describeHooks(plan *Plan) string {
	if !plan.IsGitRepo {
		return "недоступны (нет Git-репозитория)"
	}
	if plan.CoreHooksPath != "" {
		return fmt.Sprintf("пропущены (настроен core.hooksPath=%s)", plan.CoreHooksPath)
	}
	if plan.WithHooks {
		return "включены (pre-commit, pre-push)"
	}
	return "отключены"
}

func describeRoutineChecks(plan *Plan) string {
	if plan.WorkspaceMode {
		return "настраиваются в каждом сервисе"
	}
	if len(plan.RoutineChecks) > 0 {
		return strings.Join(plan.RoutineChecks, "; ")
	}
	if plan.SetRoutineChecks || plan.RoutineChecksExplicit {
		return "отключены"
	}
	return "не найдены"
}

func describeEmbedded(plan *Plan) string {
	if plan.SelfHost {
		return "репозиторий YAH (шаблоны не копируются)"
	}
	if plan.EmbeddedDocs != nil && *plan.EmbeddedDocs {
		return "встроенные в бинарник (yah doc)"
	}
	return "копии в проекте (docs/agent-workflow/, .agents/skills/)"
}

func describeCouncil(plan *Plan) string {
	if plan.Council != nil {
		if len(plan.Council.Members) == 0 {
			return "отключён в конфигурации"
		}
		return fmt.Sprintf("настроен (%d участника)", len(plan.Council.Members))
	}
	if len(plan.CouncilCLIs) >= 2 {
		return fmt.Sprintf("автодетект из коробки (CLI: %s)", strings.Join(plan.CouncilCLIs, ", "))
	}
	return "недоступен (нужно ≥2 CLI)"
}

func describeWorktreeInclude(plan *Plan) string {
	if plan.WorktreeIncludeExists {
		return "уже существует (сохраняется без перезаписи)"
	}
	if len(plan.CreateWorktreeInclude) > 0 {
		return fmt.Sprintf("будет создан (%s)", strings.Join(plan.CreateWorktreeInclude, ", "))
	}
	if len(plan.WorktreeIncludeHints) > 0 {
		return fmt.Sprintf("не создан (найдены: %s)", strings.Join(plan.WorktreeIncludeHints, ", "))
	}
	return "отсутствует"
}

func describeClaudeBridge(plan *Plan, u *ui) string {
	if plan.EnableClaudeBridge {
		if plan.ClaudeBridgeStatus == installer.ClaudeBridgeShadowing {
			return "будет добавлен @AGENTS.md в начало CLAUDE.md"
		}
		return "будет создан CLAUDE.md с @AGENTS.md"
	}
	switch plan.ClaudeBridgeStatus {
	case installer.ClaudeBridgeConnected:
		return "мост @AGENTS.md подключён"
	case installer.ClaudeBridgeShadowing:
		return u.yellow("затеняет AGENTS.md (нет @AGENTS.md)")
	case installer.ClaudeBridgeNonRegular:
		return u.yellow("необычный файл (пропущено)")
	default:
		return "отсутствует"
	}
}

func describeClaudeHook(plan *Plan, u *ui) string {
	if plan.EnableClaudeHook {
		return u.green("будет добавлен в .claude/settings.json")
	}
	switch plan.ClaudeHookStatus {
	case installer.ClaudeHookConnected:
		return u.green("подключён")
	case installer.ClaudeHookNonRegular:
		return u.yellow("не обычный файл (пропущен)")
	case installer.ClaudeHookInvalidJSON:
		return u.yellow("невалидный JSON (пропущен)")
	default:
		return "отключён"
	}
}

func printAutodetectCard(u *ui, plan *Plan) {
	status := "новая установка"
	if plan.Installed {
		status = "обновление установленного харнесса"
	}
	modeLabel := "Single-repo"
	if plan.WorkspaceMode {
		modeLabel = "Multi-repo workspace"
		if len(plan.RegisterServices) > 0 {
			modeLabel += fmt.Sprintf(" (+%d сервис.)", len(plan.RegisterServices))
		}
	}
	commitLabel := "включён (1 коммит управляемых файлов)"
	if !plan.IsGitRepo {
		commitLabel = "недоступен (нет Git-репозитория)"
	} else if !plan.AutoCommit {
		commitLabel = "отключён (--no-commit)"
	}

	fmt.Fprintf(u.out, "\n%s\n", u.bold("Сводка настройки YAH"))
	fmt.Fprintf(u.out, "  • Папка:          %s (%s)\n", plan.Target, status)
	fmt.Fprintf(u.out, "  • Режим проекта:  %s\n", modeLabel)
	fmt.Fprintf(u.out, "  • Схема веток:    %s\n", plan.GitPresetLabel)
	fmt.Fprintf(u.out, "  • Рантайм:        %s\n", describeRuntime(plan))
	fmt.Fprintf(u.out, "  • Git-хуки:       %s\n", describeHooks(plan))
	fmt.Fprintf(u.out, "  • Проверки:       %s\n", describeRoutineChecks(plan))
	if !plan.SelfHost {
		fmt.Fprintf(u.out, "  • Инструкции:     %s\n", describeEmbedded(plan))
	}
	fmt.Fprintf(u.out, "  • Совет моделей:  %s\n", describeCouncil(plan))
	if !plan.SelfHost && (plan.WorktreeIncludeExists || len(plan.WorktreeIncludeHints) > 0 || len(plan.CreateWorktreeInclude) > 0) {
		fmt.Fprintf(u.out, "  • .worktreeinclude: %s\n", describeWorktreeInclude(plan))
	}
	if !plan.SelfHost && (plan.EnableClaudeBridge || (plan.ClaudeBridgeStatus != "" && plan.ClaudeBridgeStatus != installer.ClaudeBridgeAbsent)) {
		fmt.Fprintf(u.out, "  • CLAUDE.md:        %s\n", describeClaudeBridge(plan, u))
	}
	fmt.Fprintf(u.out, "  • Автокоммит:     %s\n", commitLabel)
	fmt.Fprintln(u.out, "")
}

type optionalMenuItem struct {
	id    string
	label string
	state string
}

func configureOptionalMenu(
	ctx context.Context,
	opts Options,
	u *ui,
	plan *Plan,
	rtInfos []agentrt.RuntimeInfo,
	activeRT string,
	discoverFn func(ctx context.Context, rt string) ([]agentrt.DiscoveredModel, string),
) error {
	modeState := "Single-repo"
	if plan.WorkspaceMode {
		modeState = "Multi-repo"
	}
	items := []optionalMenuItem{
		{id: "mode", label: "Режим проекта", state: modeState},
		{id: "runtime", label: "Рантайм и модели ролей", state: describeRuntime(plan)},
	}
	if !plan.SelfHost {
		items = append(items, optionalMenuItem{id: "embedded", label: "Встроенные инструкции (embedded_docs)", state: describeEmbedded(plan)})
	}
	items = append(items, optionalMenuItem{id: "gitflow", label: "Схема веток (GitFlow)", state: plan.GitPresetLabel})
	if !plan.WorkspaceMode {
		items = append(items, optionalMenuItem{id: "checks", label: "Быстрые проверки (routine_checks)", state: describeRoutineChecks(plan)})
	}
	if len(plan.CouncilCLIs) >= 2 || plan.Council != nil {
		items = append(items, optionalMenuItem{id: "council", label: "Совет моделей (yah council)", state: describeCouncil(plan)})
	}
	items = append(items, optionalMenuItem{id: "hooks", label: "Git-хуки (pre-commit / pre-push)", state: describeHooks(plan)})
	if !plan.SelfHost {
		items = append(items,
			optionalMenuItem{id: "worktreeinclude", label: ".worktreeinclude", state: describeWorktreeInclude(plan)},
			optionalMenuItem{id: "claudebridge", label: "Мост CLAUDE.md → @AGENTS.md", state: describeClaudeBridge(plan, u)},
			optionalMenuItem{id: "claudehook", label: "Хук Claude Code SessionStart (--reorient)", state: describeClaudeHook(plan, u)},
		)
	}

	fmt.Fprintf(u.out, "\n%s\n", u.bold("Доступные опции настройки:"))
	for i, it := range items {
		fmt.Fprintf(u.out, "  %d. %s — %s\n", i+1, u.bold(it.label), u.dim(it.state))
	}
	raw, err := u.readLine("Выбери пункты (например 3, 1,4 или all; Enter — назад): ")
	if err != nil {
		return err
	}
	if raw == "" {
		return nil
	}

	selected := map[string]bool{}
	if strings.EqualFold(raw, "all") {
		for _, it := range items {
			selected[it.id] = true
		}
	} else {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			idx, convErr := strconv.Atoi(part)
			if convErr != nil || idx < 1 || idx > len(items) {
				fmt.Fprintln(u.out, u.yellow(fmt.Sprintf("Пропущен неверный пункт: %s", part)))
				continue
			}
			selected[items[idx-1].id] = true
		}
	}

	for _, it := range items {
		if !selected[it.id] {
			continue
		}
		switch it.id {
		case "mode":
			defaultModeIdx := 0
			if plan.WorkspaceMode {
				defaultModeIdx = 1
			}
			mode, err := u.askChoice("Режим проекта:", []choiceOption{
				{Value: "single", Label: "Single-repo", Desc: "один репозиторий"},
				{Value: "multi", Label: "Multi-repo workspace", Desc: "контейнер workspace.json для нескольких сервисов"},
			}, defaultModeIdx)
			if err != nil {
				return err
			}
			plan.WorkspaceMode = mode == "multi"
			if plan.WorkspaceMode {
				plan.RoutineChecks = nil
				plan.SetRoutineChecks = false
				plan.TimeoutSeconds = 0
				addNow, err := u.askYesNo("Зарегистрировать сервисы (Git-репозитории) прямо сейчас?", false)
				if err != nil {
					return err
				}
				if addNow {
					fmt.Fprintln(u.out, u.dim("Вводи путь к сервису по одному (пустая строка — завершить ввод):"))
					for {
						svcPath, err := u.readLine("  Путь к сервису (Enter — далее): ")
						if err != nil {
							return err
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

		case "runtime":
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
			rtOpts := []choiceOption{
				{Value: "auto", Label: "auto", Desc: fmt.Sprintf("автоопределение (сейчас: %s)", activeRT)},
				{Value: "orca", Label: "orca", Desc: statusTag("orca")},
				{Value: "opencode", Label: "opencode", Desc: statusTag("opencode")},
				{Value: "codex", Label: "codex", Desc: statusTag("codex")},
				{Value: "claude", Label: "claude", Desc: statusTag("claude")},
				{Value: "manual", Label: "manual", Desc: "ручной режим (в вашей IDE/агенте)"},
			}
			defRTIdx := 0
			for idx, o := range rtOpts {
				if o.Value == plan.Runtime {
					defRTIdx = idx
					break
				}
			}
			rtChoice, err := u.askChoice("Рантайм запуска агентов:", rtOpts, defRTIdx)
			if err != nil {
				return err
			}
			plan.Runtime = rtChoice
			plan.EffectiveRuntime = rtChoice
			if plan.EffectiveRuntime == "auto" {
				plan.EffectiveRuntime = activeRT
			}
			if plan.EffectiveRuntime != "manual" {
				askDef := plan.EffectiveRuntime == "orca"
				wantModels, err := u.askYesNo("Выбрать модели для ролей?", askDef)
				if err != nil {
					return err
				}
				if wantModels {
					if err := pickModelsForRuntime(ctx, u, plan, discoverFn); err != nil {
						return err
					}
				}
			}

		case "embedded":
			var tmp installer.SyncUpgradeInput
			var dummy []installer.SyncStep
			if _, _, err := askEmbeddedDocsStep(u, &tmp, &dummy, installer.SyncStep{ID: installer.StepIDEmbeddedDocs}, false); err != nil {
				return err
			}
			if tmp.EmbeddedDocs != nil {
				plan.EmbeddedDocs = tmp.EmbeddedDocs
			}

		case "gitflow":
			var tmp installer.SyncUpgradeInput
			var dummy []installer.SyncStep
			done, wasSkipped, err := askGitFlowStep(ctx, opts.Git, plan.Target, u, &tmp, &dummy, installer.SyncStep{ID: installer.StepIDGitFlow}, true)
			if err != nil {
				return err
			}
			if wasSkipped {
				plan.HasSkippedStep = true
			}
			if done && tmp.RootGitPreset != nil {
				if err := configureGitPolicies(u, tmp.RootGitPreset); err != nil {
					return err
				}
				plan.Git = tmp.RootGitPreset
				plan.ServiceGitOverrides = tmp.ServiceGitOverrides
				plan.GitPresetLabel = "настроена пользователем"
			}

		case "checks":
			var tmp installer.SyncUpgradeInput
			var dummy []installer.SyncStep
			if _, _, err := askRoutineChecksStep(plan.Target, u, &tmp, &dummy, installer.SyncStep{ID: installer.StepIDRoutineChecks}, false); err != nil {
				return err
			}
			plan.RoutineChecks = tmp.RoutineChecks
			plan.TimeoutSeconds = tmp.TimeoutSeconds
			plan.SetRoutineChecks = tmp.SetRoutineChecks
			plan.RoutineChecksExplicit = true

		case "council":
			var tmp installer.SyncUpgradeInput
			var dummy []installer.SyncStep
			if _, _, err := askCouncilStep(opts.LookPath, u, &tmp, &dummy, installer.SyncStep{ID: installer.StepIDCouncil}, false); err != nil {
				return err
			}
			if tmp.Council != nil {
				plan.Council = tmp.Council
			}

		case "hooks":
			if !plan.IsGitRepo {
				fmt.Fprintln(u.out, u.yellow("  Git-хуки недоступны: папка не является Git-репозиторием."))
				plan.WithHooks = false
			} else if plan.CoreHooksPath != "" {
				fmt.Fprintf(u.out, "  %s\n", u.yellow(fmt.Sprintf("Git-хуки пропущены: настроен core.hooksPath=%s (.git/hooks и %s не изменяются).", plan.CoreHooksPath, plan.CoreHooksPath)))
				plan.WithHooks = false
			} else {
				withHooks, err := u.askYesNo("Установить git-хуки pre-commit / pre-push?", plan.WithHooks)
				if err != nil {
					return err
				}
				plan.WithHooks = withHooks
			}

		case "worktreeinclude":
			if plan.WorktreeIncludeExists {
				fmt.Fprintln(u.out, u.dim("  .worktreeinclude уже существует — сохранён без перезаписи."))
				continue
			}
			if len(plan.WorktreeIncludeHints) > 0 {
				fmt.Fprintf(u.out, "  Найдены локальные файлы: %s\n", strings.Join(plan.WorktreeIncludeHints, ", "))
			}
			create, err := u.askYesNo("Создать .worktreeinclude для копирования локальных файлов в worktree?", len(plan.WorktreeIncludeHints) > 0)
			if err != nil {
				return err
			}
			if !create {
				plan.CreateWorktreeInclude = nil
				continue
			}
			prompt := "Список файлов через запятую (например .env, .env.local): "
			if len(plan.WorktreeIncludeHints) > 0 {
				prompt = fmt.Sprintf("Список файлов через запятую [Enter = %s]: ", strings.Join(plan.WorktreeIncludeHints, ", "))
			}
			raw, err := u.readLine(prompt)
			if err != nil {
				return err
			}
			if raw == "" {
				plan.CreateWorktreeInclude = append([]string(nil), plan.WorktreeIncludeHints...)
			} else {
				var entries []string
				for _, part := range strings.Split(raw, ",") {
					if p := strings.TrimSpace(part); p != "" {
						entries = append(entries, p)
					}
				}
				plan.CreateWorktreeInclude = entries
			}

		case "claudebridge":
			switch plan.ClaudeBridgeStatus {
			case installer.ClaudeBridgeConnected:
				fmt.Fprintln(u.out, u.green("  Мост CLAUDE.md → @AGENTS.md уже подключён."))
			case installer.ClaudeBridgeNonRegular:
				fmt.Fprintln(u.out, u.yellow("  CLAUDE.md не является обычным файлом — пропущено без перезаписи."))
			case installer.ClaudeBridgeShadowing:
				ok, err := u.askYesNo("CLAUDE.md сейчас затеняет AGENTS.md. Добавить @AGENTS.md в начало CLAUDE.md без перезаписи текста?", true)
				if err != nil {
					return err
				}
				plan.EnableClaudeBridge = ok
			default:
				ok, err := u.askYesNo("Создать минимальный CLAUDE.md с @AGENTS.md?", false)
				if err != nil {
					return err
				}
				plan.EnableClaudeBridge = ok
			}

		case "claudehook":
			switch plan.ClaudeHookStatus {
			case installer.ClaudeHookConnected:
				fmt.Fprintln(u.out, u.green("  Хук Claude Code SessionStart (--reorient) уже подключён."))
			case installer.ClaudeHookNonRegular:
				fmt.Fprintln(u.out, u.yellow("  .claude или .claude/settings.json не является обычным файлом/директорией — пропущено без перезаписи."))
			case installer.ClaudeHookInvalidJSON:
				fmt.Fprintln(u.out, u.yellow("  .claude/settings.json содержит невалидный JSON — пропущено без перезаписи."))
			default:
				ok, err := u.askYesNo("Добавить SessionStart хук (yah flow status --reorient) в .claude/settings.json?", false)
				if err != nil {
					return err
				}
				plan.EnableClaudeHook = ok
			}
		}
	}
	return nil
}

func configureGitPolicies(u *ui, preset map[string]any) error {
	wantPolicies, err := u.askYesNo("Настроить политики sync_strategy / finish_mode / push_policy?", false)
	if err != nil || !wantPolicies {
		return err
	}
	syncStrat, err := u.askChoice("FLOW sync", []choiceOption{{Value: "merge", Label: "merge"}, {Value: "rebase", Label: "rebase", Desc: "повторное ревью"}}, 0)
	if err != nil {
		return err
	}
	preset["sync_strategy"] = syncStrat
	mode, err := u.askChoice("FLOW finish", []choiceOption{{Value: "local-merge", Label: "Локальное слияние"}, {Value: "pr", Label: "Создать PR/MR"}, {Value: "manual", Label: "Вручную"}}, 0)
	if err != nil {
		return err
	}
	preset["finish_mode"] = mode
	if mode == "pr" {
		connector, err := u.readLine("Имя коннектора публикации [github]: ")
		if err != nil {
			return err
		}
		if connector == "" {
			connector = "github"
		}
		preset["pr"] = map[string]string{"connector": connector}
	}
	policies := []choiceOption{{Value: "feature-only", Label: "Только незащищённые ветки"}, {Value: "allow", Label: "Разрешить push"}}
	if mode != "pr" {
		policies = append([]choiceOption{{Value: "deny", Label: "Запретить push"}}, policies...)
	}
	policy, err := u.askChoice("git push", policies, 0)
	if err != nil {
		return err
	}
	preset["push_policy"] = policy
	return nil
}

func pickModelsForRuntime(
	ctx context.Context,
	u *ui,
	plan *Plan,
	discoverFn func(ctx context.Context, rt string) ([]agentrt.DiscoveredModel, string),
) error {
	fmt.Fprintln(u.out, u.dim("Загружаю доступные модели..."))
	discovered, source := discoverFn(ctx, plan.EffectiveRuntime)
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
	isOrca := plan.EffectiveRuntime == "orca"
	if isOrca {
		plan.RoleModels = map[string][]core.RoleModelConfig{}
	} else {
		plan.RuntimeModels = map[string]core.RuntimeModelConfig{}
	}
	for _, r := range rolesOrder {
		defLabel := defaultModelLabel(r.id, plan.EffectiveRuntime)
		if isOrca {
			for {
				picked, err := u.pickModelForRole(r.id, r.desc, defLabel, discovered, true)
				if err != nil {
					return err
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
					return err
				}
				if !more {
					break
				}
			}
		} else {
			picked, err := u.pickModelForRole(r.id, r.desc, defLabel, discovered, false)
			if err != nil {
				return err
			}
			if picked == nil {
				continue
			}
			plan.RuntimeModels[r.id] = core.RuntimeModelConfig{
				Model:  picked.ID,
				Effort: picked.DefaultEffort,
			}
		}
	}
	return nil
}

type applyPlanResult struct {
	EmbeddedCleanupCmd  string
	ServiceGitReminders []string
	Hints               []string
	Warnings            []string
}

func applyPlan(ctx context.Context, git core.GitRunner, plan *Plan, out, errOut io.Writer) (applyPlanResult, error) {
	var res applyPlanResult
	if plan.InitGit {
		if _, err := git.Run(ctx, plan.Target, "init", "-b", "main"); err != nil {
			return res, fmt.Errorf("git init failed: %w", err)
		}
	}

	upgradeIn := installer.SyncUpgradeInput{
		RootGitPreset:         plan.Git,
		ServiceGitOverrides:   plan.ServiceGitOverrides,
		Council:               plan.Council,
		EmbeddedDocs:          plan.EmbeddedDocs,
		RoutineChecks:         plan.RoutineChecks,
		SetRoutineChecks:      plan.SetRoutineChecks,
		TimeoutSeconds:        plan.TimeoutSeconds,
		CreateWorktreeInclude: plan.CreateWorktreeInclude,
		EnableClaudeBridge:    plan.EnableClaudeBridge,
		EnableClaudeHook:      plan.EnableClaudeHook,
	}
	if !plan.SelfHost && !plan.HasSkippedStep {
		upgradeIn.ConfigVersion = core.CurrentConfigVersion
	}
	if plan.Runtime != "" && (plan.Runtime != "auto" || plan.InitialRuntime != "") {
		upgradeIn.Runtime = plan.Runtime
	}
	if len(plan.RoleModels) > 0 {
		upgradeIn.RoleModels = plan.RoleModels
	}
	if len(plan.RuntimeModels) > 0 {
		upgradeIn.RuntimeModels = plan.RuntimeModels
	}
	if len(plan.RoutineChecks) > 0 && !plan.SetRoutineChecks {
		upgradeIn.SetRoutineChecks = true
	}

	upRes, err := installer.ApplySyncUpgrade(plan.Target, upgradeIn)
	if err != nil {
		return res, err
	}

	baseRes, err := installer.ApplyBaseLayer(ctx, git, installer.BaseLayerOptions{
		Target:        plan.Target,
		WorkspaceMode: plan.WorkspaceMode,
		InitWorkspace: plan.WorkspaceMode,
		SyncWorkspace: plan.WorkspaceMode,
		WithHooks:     plan.WithHooks,
		Stdout:        out,
		Stderr:        errOut,
	})
	if err != nil {
		return res, err
	}

	var rootTouched []string
	rootTouched = append(rootTouched, upRes.RootTouched...)
	rootTouched = append(rootTouched, baseRes.RootTouched...)

	for _, svc := range plan.RegisterServices {
		addRes, err := workspace.AddRepo(ctx, git, plan.Target, svc, workspace.AddRepoOptions{
			WithHooks: plan.WithHooks,
		})
		if err != nil {
			return res, fmt.Errorf("не удалось зарегистрировать сервис %s: %w", svc, err)
		}
		fmt.Fprintf(out, "Зарегистрирован сервис — %v (%v)\n", addRes["name"], addRes["path"])
	}
	if len(plan.RegisterServices) > 0 {
		rootTouched = append(rootTouched, workspace.ConfigName, workspace.ServicesDoc)
		if !installer.EmbeddedDocsEnabled(plan.Target) {
			rootTouched = append(rootTouched, ".agents/skills")
		}
	}

	if plan.AutoCommit && len(rootTouched) > 0 {
		installer.CommitSyncFiles(ctx, git, plan.Target, false, "chore(harness): install and configure yah", out, errOut, rootTouched)
	}

	if upRes.AgentsResult.Hint != "" {
		res.Hints = append(res.Hints, upRes.AgentsResult.Hint)
	}
	if upRes.AgentsResult.Warning != "" {
		res.Warnings = append(res.Warnings, upRes.AgentsResult.Warning)
	}
	if baseRes.AgentsResult.Hint != "" && baseRes.AgentsResult.Hint != upRes.AgentsResult.Hint {
		res.Hints = append(res.Hints, baseRes.AgentsResult.Hint)
	}
	if baseRes.AgentsResult.Warning != "" && baseRes.AgentsResult.Warning != upRes.AgentsResult.Warning {
		res.Warnings = append(res.Warnings, baseRes.AgentsResult.Warning)
	}
	if plan.EmbeddedDocs != nil && *plan.EmbeddedDocs {
		res.EmbeddedCleanupCmd = installer.EmbeddedCleanupCommand(plan.Target, workspace.IsGitRepo(ctx, git, plan.Target))
	}
	for _, svcPath := range upRes.ServiceTouched {
		res.ServiceGitReminders = append(res.ServiceGitReminders,
			fmt.Sprintf("Напоминание: изменения в %s не закоммичены автоматически — закоммить их в соответствующем сервисном репозитории.", svcPath))
	}

	return res, nil
}
