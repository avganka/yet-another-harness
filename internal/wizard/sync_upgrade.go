package wizard

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/installer"
	"yah/internal/workspace"
)

// SyncUpgradeOptions configures the interactive delta-upgrade wizard for `yah sync`.
type SyncUpgradeOptions struct {
	Target   string
	In       io.Reader
	Out      io.Writer
	Err      io.Writer
	Git      core.GitRunner
	LookPath func(string) (string, error)
}

// SyncUpgradeReport summarizes interactive delta-upgrade choices and resulting file changes.
type SyncUpgradeReport struct {
	RootTouched         []string
	ServiceTouched      []string
	SkippedSteps        []installer.SyncStep
	EmbeddedCleanupCmd  string
	ServiceGitReminders []string
	Hints               []string
	Warnings            []string
	CompletedAll        bool
}

// RunSyncUpgrade runs the interactive versioned delta wizard for unconfigured steps
// whose MinVersion > config_version.
func RunSyncUpgrade(ctx context.Context, opts SyncUpgradeOptions) (SyncUpgradeReport, error) {
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	git := opts.Git
	if git == nil {
		git = core.NewExecGitRunner()
	}

	target := strings.TrimSpace(opts.Target)
	if target == "" {
		wd, err := os.Getwd()
		if err != nil {
			return SyncUpgradeReport{}, err
		}
		target = wd
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return SyncUpgradeReport{}, err
	}
	if resolved, err := filepath.EvalSymlinks(targetAbs); err == nil {
		targetAbs = resolved
	}

	steps, err := installer.PendingSyncSteps(targetAbs, opts.LookPath)
	if err != nil {
		return SyncUpgradeReport{}, err
	}
	if len(steps) == 0 {
		return SyncUpgradeReport{CompletedAll: true}, nil
	}

	u := newUI(in, out)
	fmt.Fprintf(u.out, "\n%s\n", u.bold(fmt.Sprintf("Мастер обновления конфигурации yah (v%d)", core.CurrentConfigVersion)))

	var upgradeIn installer.SyncUpgradeInput
	var skipped []installer.SyncStep
	completedAll := true
	interrupted := false

	for i, step := range steps {
		if interrupted {
			skipped = append(skipped, step)
			continue
		}
		u.step(i+1, len(steps), step.Title)
		switch step.ID {
		case installer.StepIDGitFlow:
			done, skip, err := askGitFlowStep(ctx, git, targetAbs, u, &upgradeIn, &skipped, step, true)
			if err != nil {
				completedAll = false
				interrupted = true
				skipped = append(skipped, step)
				continue
			}
			if skip {
				completedAll = false
			}
			_ = done

		case installer.StepIDCouncil:
			_, skip, err := askCouncilStep(opts.LookPath, u, &upgradeIn, &skipped, step, true)
			if err != nil {
				completedAll = false
				interrupted = true
				skipped = append(skipped, step)
				continue
			}
			if skip {
				completedAll = false
			}

		case installer.StepIDEmbeddedDocs:
			_, skip, err := askEmbeddedDocsStep(u, &upgradeIn, &skipped, step, true)
			if err != nil {
				completedAll = false
				interrupted = true
				skipped = append(skipped, step)
				continue
			}
			if skip {
				completedAll = false
			}

		case installer.StepIDRoutineChecks:
			_, skip, err := askRoutineChecksStep(targetAbs, u, &upgradeIn, &skipped, step, true)
			if err != nil {
				completedAll = false
				interrupted = true
				skipped = append(skipped, step)
				continue
			}
			if skip {
				completedAll = false
			}
		}
	}

	if completedAll {
		upgradeIn.ConfigVersion = core.CurrentConfigVersion
	}

	applyRes, err := installer.ApplySyncUpgrade(targetAbs, upgradeIn)
	if err != nil {
		return SyncUpgradeReport{}, err
	}

	rep := SyncUpgradeReport{
		RootTouched:    applyRes.RootTouched,
		ServiceTouched: applyRes.ServiceTouched,
		SkippedSteps:   skipped,
		CompletedAll:   completedAll,
	}
	if applyRes.AgentsResult.Hint != "" {
		rep.Hints = append(rep.Hints, applyRes.AgentsResult.Hint)
	}
	if applyRes.AgentsResult.Warning != "" {
		rep.Warnings = append(rep.Warnings, applyRes.AgentsResult.Warning)
	}
	if upgradeIn.EmbeddedDocs != nil && *upgradeIn.EmbeddedDocs {
		isGit := workspace.IsGitRepo(ctx, git, targetAbs)
		rep.EmbeddedCleanupCmd = installer.EmbeddedCleanupCommand(targetAbs, isGit)
	}
	if len(applyRes.ServiceTouched) > 0 {
		for _, svcPath := range applyRes.ServiceTouched {
			rep.ServiceGitReminders = append(rep.ServiceGitReminders,
				fmt.Sprintf("Напоминание: изменения в %s не закоммичены автоматически — закоммить их в соответствующем сервисном репозитории.", svcPath))
		}
	}
	return rep, nil
}

func askGitFlowStep(
	ctx context.Context,
	git core.GitRunner,
	targetAbs string,
	u *ui,
	upgradeIn *installer.SyncUpgradeInput,
	skipped *[]installer.SyncStep,
	step installer.SyncStep,
	allowSkip bool,
) (done bool, wasSkipped bool, err error) {
	primary := installer.PrimaryBranch(targetAbs)
	if cfg, cfgErr := core.LoadGateConfig(targetAbs); cfgErr == nil && cfg.Git != nil && cfg.Git.DefaultBranch != "" {
		primary = cfg.Git.DefaultBranch
	}
	recommended := installer.DetectRecommendedGitPreset(targetAbs)
	presetOpts := []choiceOption{
		{Value: "trunk", Label: "trunk", Desc: "задачи → " + primary},
		{Value: "release", Label: "release", Desc: "задачи → release/v* → " + primary},
		{Value: "gitflow", Label: "gitflow", Desc: "задачи → develop → release/v*"},
		{Value: "env", Label: "env", Desc: "задачи → dev → stage → " + primary},
	}
	if allowSkip {
		presetOpts = append(presetOpts, choiceOption{Value: "skip", Label: "Пропустить позже", Desc: "вернуться при следующем yah sync"})
	}
	defIdx := 0
	for idx, o := range presetOpts {
		if o.Value == recommended {
			defIdx = idx
			break
		}
	}
	choice, err := u.askChoice("Схема веток (GitFlow):", presetOpts, defIdx)
	if err != nil {
		return false, false, err
	}
	if choice == "skip" {
		*skipped = append(*skipped, step)
		return false, true, nil
	}

	ticket, err := u.askYesNo("Требовать ID вида PROJ-123 в ветке и коммитах?", false)
	if err != nil {
		return false, false, err
	}
	branch := primary
	if choice == "gitflow" || choice == "env" {
		if cfg, cfgErr := core.LoadGateConfig(targetAbs); cfgErr != nil || cfg.Git == nil || cfg.Git.DefaultBranch == "" {
			branch = installer.PrimaryBranchForPreset(targetAbs, choice)
		}
	}
	preset, err := installer.GitFlowPreset(choice, branch, ticket)
	if err != nil {
		return false, false, err
	}
	if ticket {
		installer.ApplyTicketFields(preset)
	}
	upgradeIn.RootGitPreset = preset

	if workspace.IsWorkspace(targetAbs) {
		wsCfg, wsErr := workspace.LoadConfig(ctx, git, targetAbs)
		if wsErr == nil && len(wsCfg.Repos) > 0 {
			wantOverrides, err := u.askYesNo("Настроить исключения схемы веток для отдельных сервисов?", false)
			if err != nil {
				return false, false, err
			}
			if wantOverrides {
				names := make([]string, 0, len(wsCfg.Repos))
				for name := range wsCfg.Repos {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					repoCfg := wsCfg.Repos[name]
					svcBranch := branch
					if repoCfg.DefaultBranch != "" {
						svcBranch = repoCfg.DefaultBranch
					}
					svcChoice, err := u.askChoice(fmt.Sprintf("Схема веток для сервиса %s:", name), []choiceOption{
						{Value: "inherit", Label: "Наследовать из корня (" + choice + ")"},
						{Value: "trunk", Label: "trunk"},
						{Value: "release", Label: "release"},
						{Value: "gitflow", Label: "gitflow"},
						{Value: "env", Label: "env"},
					}, 0)
					if err != nil {
						return false, false, err
					}
					if svcChoice == "inherit" {
						continue
					}
					svcPreset, err := installer.GitFlowPreset(svcChoice, svcBranch, ticket)
					if err != nil {
						return false, false, err
					}
					if ticket {
						installer.ApplyTicketFields(svcPreset)
					}
					if upgradeIn.ServiceGitOverrides == nil {
						upgradeIn.ServiceGitOverrides = map[string]map[string]any{}
					}
					upgradeIn.ServiceGitOverrides[repoCfg.Path] = svcPreset
				}
			}
		}
	}
	return true, false, nil
}

func askCouncilStep(
	lookPath func(string) (string, error),
	u *ui,
	upgradeIn *installer.SyncUpgradeInput,
	skipped *[]installer.SyncStep,
	step installer.SyncStep,
	allowSkip bool,
) (done bool, wasSkipped bool, err error) {
	clis := installer.DetectCouncilCLIs(lookPath)
	fmt.Fprintln(u.out, u.dim("Автодетект yah council работает из коробки; здесь можно явно зафиксировать состав или отключить совет."))
	opts := []choiceOption{
		{Value: "yes", Label: "Включить", Desc: fmt.Sprintf("найдены CLI: %s", strings.Join(clis, ", "))},
		{Value: "no", Label: "Не настраивать", Desc: "зафиксировать отказ"},
	}
	if allowSkip {
		opts = append(opts, choiceOption{Value: "skip", Label: "Пропустить позже", Desc: "вернуться при следующем yah sync"})
	}
	choice, err := u.askChoice("Настроить независимый совет моделей (yah council)?", opts, 0)
	if err != nil {
		return false, false, err
	}
	switch choice {
	case "yes":
		lenses := []string{"critic", "minimalist", "architect"}
		limit := len(clis)
		if limit > 3 {
			limit = 3
		}
		members := make([]core.CouncilMemberConfig, 0, limit)
		for idx := 0; idx < limit; idx++ {
			members = append(members, core.CouncilMemberConfig{
				Agent: clis[idx],
				Lens:  lenses[idx],
			})
		}
		upgradeIn.Council = &core.CouncilConfig{Members: members}
		return true, false, nil
	case "no":
		upgradeIn.Council = &core.CouncilConfig{}
		return true, false, nil
	case "skip":
		*skipped = append(*skipped, step)
		return false, true, nil
	}
	return false, false, nil
}

func askEmbeddedDocsStep(
	u *ui,
	upgradeIn *installer.SyncUpgradeInput,
	skipped *[]installer.SyncStep,
	step installer.SyncStep,
	allowSkip bool,
) (done bool, wasSkipped bool, err error) {
	opts := []choiceOption{
		{Value: "false", Label: "Нет — хранить копии в проекте", Desc: "docs/agent-workflow/ и .agents/skills/"},
		{Value: "true", Label: "Да — встроенные инструкции (embedded_docs: true)", Desc: "чтение через yah doc <name>"},
	}
	if allowSkip {
		opts = append(opts, choiceOption{Value: "skip", Label: "Пропустить позже", Desc: "вернуться при следующем yah sync"})
	}
	choice, err := u.askChoice("Хранить инструкции внутри бинарника yah (embedded_docs)?", opts, 0)
	if err != nil {
		return false, false, err
	}
	switch choice {
	case "true":
		v := true
		upgradeIn.EmbeddedDocs = &v
		return true, false, nil
	case "false":
		v := false
		upgradeIn.EmbeddedDocs = &v
		return true, false, nil
	case "skip":
		*skipped = append(*skipped, step)
		return false, true, nil
	}
	return false, false, nil
}

func askRoutineChecksStep(
	targetAbs string,
	u *ui,
	upgradeIn *installer.SyncUpgradeInput,
	skipped *[]installer.SyncStep,
	step installer.SyncStep,
	allowSkip bool,
) (done bool, wasSkipped bool, err error) {
	det := installer.DetectRoutineChecks(targetAbs)
	if allowSkip {
		choice, err := u.askChoice("Подключить автоопределённые быстрые проверки (routine_checks)?", []choiceOption{
			{Value: "yes", Label: "Да — " + strings.Join(det.Checks, "; ")},
			{Value: "no", Label: "Нет — оставить пустым"},
			{Value: "skip", Label: "Пропустить позже", Desc: "вернуться при следующем yah sync"},
		}, 0)
		if err != nil {
			return false, false, err
		}
		switch choice {
		case "yes":
			upgradeIn.RoutineChecks = det.Checks
			upgradeIn.TimeoutSeconds = det.TimeoutSeconds
			upgradeIn.SetRoutineChecks = true
			return true, false, nil
		case "no":
			upgradeIn.RoutineChecks = []string{}
			upgradeIn.SetRoutineChecks = true
			return true, false, nil
		case "skip":
			*skipped = append(*skipped, step)
			return false, true, nil
		}
		return false, false, nil
	}

	var suggested []string
	if existingCfg, cfgErr := core.LoadGateConfig(targetAbs); cfgErr == nil && len(existingCfg.RoutineChecks) > 0 {
		suggested = existingCfg.RoutineChecks
	} else {
		suggested = det.Checks
	}
	hint := "пусто — не менять; '-' — отключить"
	if len(suggested) > 0 {
		hint = fmt.Sprintf("Enter = %s; '-' = отключить", strings.Join(suggested, "; "))
	}
	raw, err := u.readLine(fmt.Sprintf("Быстрые проверки routine_checks (через `;`) [%s]: ", hint))
	if err != nil {
		return false, false, err
	}
	switch raw {
	case "":
		upgradeIn.RoutineChecks = suggested
		upgradeIn.TimeoutSeconds = det.TimeoutSeconds
		upgradeIn.SetRoutineChecks = true
	case "-":
		upgradeIn.RoutineChecks = []string{}
		upgradeIn.SetRoutineChecks = true
	default:
		var custom []string
		for _, part := range strings.Split(raw, ";") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				custom = append(custom, trimmed)
			}
		}
		upgradeIn.RoutineChecks = custom
		upgradeIn.TimeoutSeconds = det.TimeoutSeconds
		upgradeIn.SetRoutineChecks = true
	}
	return true, false, nil
}
