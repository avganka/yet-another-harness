package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yah/internal/core"
	"yah/internal/finish"
	"yah/internal/role"
)

const (
	defaultAutoMaxSteps    = 8
	defaultAutoIdleTimeout = 5 * time.Minute
)

func nowUnix(opts Options) int64 {
	if opts.NowFn != nil {
		return opts.NowFn()
	}
	return time.Now().Unix()
}

func isHeadlessRuntime(hctx *core.Context) bool {
	return hctx != nil && hctx.Runtime != nil && hctx.Runtime.Capabilities().HeadlessDispatch
}

func resolveAutoPolicy(ctx context.Context, hctx *core.Context, opts Options, state *core.FlowState) (core.AutoConfig, string, error) {
	var rootAuto core.AutoConfig
	rootExplicitOff := false
	if hctx.Config.Auto != nil {
		rootAuto = *hctx.Config.Auto
		if strings.EqualFold(strings.TrimSpace(rootAuto.StopAt), "off") {
			rootExplicitOff = true
		}
	}

	var svcAutos []core.AutoConfig
	var explicitSvcStopAts []string
	if hctx.Scope != nil && hctx.Scope.IsWorkspace() && state != nil {
		for _, t := range hctx.Scope.Targets(state, nil, "", "") {
			if t.IsWorkspaceRoot || t.MainPath == "" {
				continue
			}
			cfg, err := core.LoadGateConfig(t.MainPath)
			if err != nil {
				return core.AutoConfig{}, "", err
			}
			if cfg.Auto != nil {
				svcAutos = append(svcAutos, *cfg.Auto)
				if s := strings.ToLower(strings.TrimSpace(cfg.Auto.StopAt)); s != "" {
					explicitSvcStopAts = append(explicitSvcStopAts, s)
				}
			}
		}
	}

	merged := core.MergeAutoConfig(rootAuto, svcAutos...)
	if rootExplicitOff || merged.StopAt == "off" {
		return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, errors.New("Автопилот отключён в конфигурации (auto.stop_at = off)."))
	}

	effectiveStopAt := merged.StopAt
	if until := strings.ToLower(strings.TrimSpace(opts.Until)); until != "" {
		switch until {
		case "accepted", "draft-pr", "finish":
		default:
			return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, fmt.Errorf("Неизвестное значение --until: %q (допустимо: accepted, draft-pr, finish).", opts.Until))
		}
		effectiveStopAt = until
		for _, svcStop := range explicitSvcStopAts {
			if core.StopAtRank(svcStop) >= 0 && core.StopAtRank(svcStop) < core.StopAtRank(effectiveStopAt) {
				effectiveStopAt = svcStop
			}
		}
		if effectiveStopAt == "off" {
			return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, errors.New("Автопилот отключён в конфигурации сервиса (auto.stop_at = off)."))
		}
	}

	if wt := strings.TrimSpace(opts.MaxWallTime); wt != "" {
		d, err := time.ParseDuration(wt)
		if err != nil || d <= 0 {
			return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, fmt.Errorf("Некорректный --max-wall-time: %q (ожидается положительная длительность, например 30m).", opts.MaxWallTime))
		}
		merged.MaxWallTime = wt
	}
	if st := strings.TrimSpace(opts.StepTimeout); st != "" {
		d, err := time.ParseDuration(st)
		if err != nil || d <= 0 {
			return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, fmt.Errorf("Некорректный --step-timeout: %q (ожидается положительная длительность, например 15m).", opts.StepTimeout))
		}
		merged.StepTimeout = st
	}

	if effectiveStopAt == "draft-pr" && hctx.Config.EffectiveGit().FinishMode != "pr" {
		return core.AutoConfig{}, "", core.WithExitCode(core.ExitError, fmt.Errorf("auto.stop_at = draft-pr требует git.finish_mode = \"pr\" (сейчас %q).", hctx.Config.EffectiveGit().FinishMode))
	}

	_ = ctx
	return merged, effectiveStopAt, nil
}

func warnIfNoRoutineChecks(hctx *core.Context, state *core.FlowState) {
	if hctx == nil || hctx.Stderr == nil {
		return
	}
	if len(hctx.Config.RoutineChecks) > 0 {
		return
	}
	if hctx.Scope != nil && hctx.Scope.IsWorkspace() && state != nil {
		for _, t := range hctx.Scope.Targets(state, nil, "", "") {
			if len(t.FallbackChecks) > 0 {
				return
			}
			if !t.IsWorkspaceRoot && t.MainPath != "" {
				if cfg, err := core.LoadGateConfig(t.MainPath); err == nil && len(cfg.RoutineChecks) > 0 {
					return
				}
			}
		}
	}
	fmt.Fprintln(hctx.Stderr, "[yah warn] routine_checks не настроены — автопилот работает без детерминированных проверок проекта.")
}

func pauseAutopilot(state *core.FlowState, reason, detail string) {
	if state == nil || state.Auto == nil {
		return
	}
	state.Auto.Active = false
	state.Auto.PausedReason = reason
	state.Auto.PausedDetail = detail
}

func pauseExitCode(reason string) int {
	switch reason {
	case "budget_wall_time", "budget_max_steps", "step_timeout", "idle_timeout":
		return core.ExitBudgetExceeded
	case "limit", "blocked":
		return core.ExitBlockedOrLimit
	default:
		return core.ExitNeedsHuman
	}
}

func checkAutopilotCircuitBreakers(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	state *core.FlowState,
	nextStage string,
) (pausedReason, pausedDetail string, exitCode int) {
	if state == nil || state.Auto == nil || !state.Auto.Active {
		return "", "", 0
	}
	nowSec := nowUnix(opts)
	if state.Auto.MaxWallSeconds > 0 && state.Auto.StartedAt > 0 && (nowSec-state.Auto.StartedAt) >= int64(state.Auto.MaxWallSeconds) {
		return "budget_wall_time", fmt.Sprintf("Превышен общий лимит времени автопилота (%ds).", state.Auto.MaxWallSeconds), core.ExitBudgetExceeded
	}
	maxSteps := state.Auto.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultAutoMaxSteps
	}
	if state.Auto.Steps >= maxSteps {
		return "budget_max_steps", fmt.Sprintf("Достигнут лимит шагов автопилота (%d).", maxSteps), core.ExitBudgetExceeded
	}

	switch nextStage {
	case "ready", "fixed":
		if state.YahConfigChanged {
			return "yah_config_changed", "В диффе обнаружено изменение .yah.json / docs/agent-workflow/config.json — требуется проверка человеком.", core.ExitNeedsHuman
		}
		policy, _, err := resolveAutoPolicy(ctx, hctx, opts, state)
		if err == nil && policy.MaxDiffFiles > 0 {
			changedCount, countErr := countChangedDiffFiles(ctx, hctx, opts.Slug, state)
			if countErr == nil && changedCount > policy.MaxDiffFiles {
				return "max_diff_files", fmt.Sprintf("Число изменённых файлов (%d) превышает лимит max_diff_files (%d).", changedCount, policy.MaxDiffFiles), core.ExitNeedsHuman
			}
		}
	case "changes":
		if state.RepeatedRejection {
			return "repeated_rejection", "Reviewer повторно отклонил изменения с теми же замечаниями (repeated_rejection).", core.ExitNeedsHuman
		}
	}
	return "", "", 0
}

func countChangedDiffFiles(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) (int, error) {
	if hctx == nil || hctx.Git == nil || hctx.Scope == nil || state == nil {
		return 0, nil
	}
	featurePrefix := "docs/features/" + slug + "/"
	seen := map[string]bool{}
	for _, t := range hctx.Scope.Targets(state, nil, state.Rev, state.End) {
		if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
			continue
		}
		lines, err := hctx.Git.Lines(ctx, t.Path, "diff", "--name-only", t.BaseSHA+".."+t.EndSHA)
		if err != nil {
			return 0, err
		}
		for _, line := range lines {
			norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(line), "./"))
			if norm == "" || strings.HasPrefix(norm, featurePrefix) {
				continue
			}
			key := norm
			if hctx.Scope.IsWorkspace() && t.Name != "" {
				key = t.Name + "/" + norm
			}
			seen[key] = true
		}
	}
	return len(seen), nil
}

func checkEscalatePaths(ctx context.Context, hctx *core.Context, opts Options, state *core.FlowState) ([]string, error) {
	if hctx == nil || hctx.Git == nil || hctx.Scope == nil || state == nil {
		return nil, nil
	}
	policy, _, err := resolveAutoPolicy(ctx, hctx, opts, state)
	if err != nil {
		return nil, err
	}
	if len(policy.EscalatePaths) == 0 {
		return nil, nil
	}
	matchSet := map[string]bool{}
	for _, t := range hctx.Scope.Targets(state, nil, state.Rev, state.End) {
		if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
			continue
		}
		lines, err := hctx.Git.Lines(ctx, t.Path, "diff", "--name-only", t.BaseSHA+".."+t.EndSHA)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(line), "./"))
			if norm == "" {
				continue
			}
			candidates := []string{norm}
			if hctx.Scope.IsWorkspace() && t.Name != "" {
				candidates = append(candidates, t.Name+"/"+norm)
			}
			for _, pat := range policy.EscalatePaths {
				for _, cand := range candidates {
					if core.MatchPathGlob(pat, cand) {
						matchSet[cand] = true
					}
				}
			}
		}
	}
	if len(matchSet) == 0 {
		return nil, nil
	}
	matches := make([]string, 0, len(matchSet))
	for m := range matchSet {
		matches = append(matches, m)
	}
	sort.Strings(matches)
	return matches, nil
}

func shouldDisableAutoMerge(hctx *core.Context, state *core.FlowState) bool {
	if hctx == nil {
		return false
	}
	if hctx.Scope != nil && hctx.Scope.IsWorkspace() && state != nil {
		for _, t := range hctx.Scope.Targets(state, nil, "", "") {
			if strings.EqualFold(t.Kind, "frontend") && strings.TrimSpace(t.PreviewCommand) != "" {
				return true
			}
		}
		return false
	}
	var packs []string
	if state != nil && len(state.Packs) > 0 {
		packs = state.Packs
	} else {
		packs = hctx.Config.Packs
	}
	return core.HasPack(packs, "frontend") && strings.TrimSpace(hctx.Config.PreviewCommand) != ""
}

func autopilotAcceptedGuidance(slug, stopAt string) string {
	draftFlag := ""
	if stopAt == "draft-pr" {
		draftFlag = " --draft"
	}
	return fmt.Sprintf(
		"Автопилот завершил цикл ревью (accepted, stop_at=%s). "+
			"Без повторного подтверждения пользователя: прочитай review.md и implementation.md, "+
			"сохрани summary.md рядом со спекой (что, где и почему изменено, SHA, проверки и вердикт) "+
			"и сразу выполни FLOW finish-plan%s -> FLOW finish <FINGERPRINT>%s. "+
			"При конфликте или ошибке finish-plan остановись и эскалируй пользователю. Не запускай FLOW cleanup автоматически.",
		stopAt, draftFlag, draftFlag,
	)
}

func autopilotPausedGuidance(slug string, auto *core.AutoState) string {
	if auto == nil {
		return ""
	}
	detail := auto.PausedDetail
	if len(auto.EscalateMatches) > 0 {
		detail += " Совпадения escalate_paths: " + strings.Join(auto.EscalateMatches, ", ")
	}
	return fmt.Sprintf(
		"Автопилот %s поставлен на паузу (%s): %s. "+
			"После решения проблемы можно продолжить через `yah flow %s resume`.",
		slug, auto.PausedReason, detail, slug,
	)
}

func acquireRunLock(ctx context.Context, hctx *core.Context, slug string) (*os.File, error) {
	if hctx == nil || hctx.Git == nil {
		return nil, nil
	}
	gitDir, err := hctx.Git.Run(ctx, hctx.Root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(gitDir, fmt.Sprintf("yah-%s.run.lock", slug))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := core.FlockTryExclusive(f); err != nil {
		_ = f.Close()
		if errors.Is(err, core.ErrLockBusy) {
			return nil, core.WithExitCode(core.ExitSessionOccupied, errors.New("Сессия автопилота для этой фичи уже запущена (run.lock занят)."))
		}
		return nil, err
	}
	return f, nil
}

func releaseRunLock(f *os.File) {
	if f == nil {
		return
	}
	_ = core.FlockUnlock(f)
	_ = f.Close()
}

func ensureSummaryMD(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) error {
	folder := filepath.Join(hctx.Root, "docs", "features", slug)
	summaryPath := filepath.Join(folder, "summary.md")
	if data, err := os.ReadFile(summaryPath); err == nil && strings.TrimSpace(string(data)) != "" {
		return nil
	}

	specPath := filepath.Join(folder, "spec.md")
	implPath := filepath.Join(folder, "implementation.md")
	reviewPath := filepath.Join(folder, "review.md")

	goal, _ := core.Field(specPath, "Цель фичи")
	ticket, _ := core.Field(specPath, "Тикет или источник требований (при наличии)")
	endSHA, _ := core.Field(implPath, "Итоговый SHA кода")
	checks, _ := core.Field(implPath, "Команды проверок и их результаты")
	specVerdict, _ := core.Field(reviewPath, "Итог Spec")
	stdVerdict, _ := core.Field(reviewPath, "Итог Standards")
	verdict, _ := core.Field(reviewPath, "Вердикт")

	var diffStats []string
	if hctx.Git != nil && hctx.Scope != nil {
		for _, t := range hctx.Scope.Targets(state, nil, state.Rev, state.End) {
			if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
				continue
			}
			if stat, err := hctx.Git.Run(ctx, t.Path, "diff", "--stat", t.BaseSHA+".."+t.EndSHA); err == nil && stat != "" {
				if hctx.Scope.IsWorkspace() && t.Name != "" {
					diffStats = append(diffStats, fmt.Sprintf("### %s\n```\n%s\n```", t.Name, stat))
				} else {
					diffStats = append(diffStats, fmt.Sprintf("```\n%s\n```", stat))
				}
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", slug)
	if goal != "" {
		fmt.Fprintf(&b, "- **Цель:** %s\n", goal)
	}
	if ticket != "" && ticket != "—" {
		fmt.Fprintf(&b, "- **Тикет:** %s\n", ticket)
	}
	if endSHA != "" {
		fmt.Fprintf(&b, "- **Итоговый SHA:** %s\n", endSHA)
	}
	if checks != "" {
		fmt.Fprintf(&b, "- **Проверки:** %s\n", checks)
	}
	if specVerdict != "" {
		fmt.Fprintf(&b, "- **Итог Spec:** %s\n", specVerdict)
	}
	if stdVerdict != "" {
		fmt.Fprintf(&b, "- **Итог Standards:** %s\n", stdVerdict)
	}
	if verdict != "" {
		fmt.Fprintf(&b, "- **Вердикт:** %s\n", verdict)
	}
	if len(diffStats) > 0 {
		b.WriteString("\n## Изменения (`git diff --stat`)\n\n")
		b.WriteString(strings.Join(diffStats, "\n\n"))
		b.WriteString("\n")
	}

	return core.WriteFileAtomic(summaryPath, []byte(b.String()), 0o644)
}

func notifyPlannerMsg(ctx context.Context, hctx *core.Context, slug, plannerSID, msg string) error {
	if hctx.Runtime != nil {
		return hctx.Runtime.NotifyPlanner(ctx, hctx.Root, slug, plannerSID, msg)
	}
	_, err := hctx.Orca.JSON(ctx, hctx.Root, "agent", "send", "orca_session_id:"+plannerSID, "--text", msg)
	return err
}

func handleOrcaAutopilotCompletion(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	slug, nextEvent string,
	count int,
	syncDone bool,
	specPath, implPath, reportPath string,
	state *core.FlowState,
	save func(string) error,
) (*pendingDispatch, error) {
	switch nextEvent {
	case "limit", "blocked":
		pauseAutopilot(state, nextEvent, fmt.Sprintf("Автопилот остановлен на этапе %s.", nextEvent))
		if err := save(nextEvent); err != nil {
			return nil, err
		}
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
		msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s\n%s", slug, nextEvent, count, autopilotPausedGuidance(slug, state.Auto), guidance)
		return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)

	case "ready", "changes", "fixed":
		if reason, detail, _ := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, nextEvent); reason != "" {
			pauseAutopilot(state, reason, detail)
			if err := save(nextEvent); err != nil {
				return nil, err
			}
			guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
			msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s\n%s", slug, nextEvent, count, autopilotPausedGuidance(slug, state.Auto), guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		stepOpts := opts
		switch nextEvent {
		case "ready":
			stepOpts.Action = "approve"
			stepOpts.Arg = state.End
		case "changes":
			stepOpts.Action = "fix"
			stepOpts.Arg = ""
		case "fixed":
			stepOpts.Action = "recheck"
			stepOpts.Arg = ""
		}
		pending, err := handleDispatch(ctx, hctx, stepOpts, nextEvent, count, specPath, implPath, reportPath, state, save)
		if err != nil {
			if state.Auto != nil && !state.Auto.Active && state.Auto.PausedReason == "manual_edit" {
				guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
				msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s\n%s", slug, nextEvent, count, autopilotPausedGuidance(slug, state.Auto), guidance)
				return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
			}
			return nil, err
		}
		return pending, nil

	case "accepted":
		matches, escErr := checkEscalatePaths(ctx, hctx, opts, state)
		if escErr != nil {
			return nil, escErr
		}
		if len(matches) > 0 {
			state.Auto.EscalateMatches = matches
			pauseAutopilot(state, "escalate_paths", "Изменены пути из escalate_paths: "+strings.Join(matches, ", "))
			if err := save(nextEvent); err != nil {
				return nil, err
			}
			guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
			msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s\n%s", slug, count, autopilotPausedGuidance(slug, state.Auto), guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		if state.Auto.StopAt == "draft-pr" || state.Auto.StopAt == "finish" {
			guidance := autopilotAcceptedGuidance(slug, state.Auto.StopAt)
			msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s", slug, count, guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		state.Auto.Active = false
		if err := save(nextEvent); err != nil {
			return nil, err
		}
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
		msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s", slug, count, guidance)
		return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)

	default:
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection)
		msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s", slug, nextEvent, count, guidance)
		return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
	}
}

func handleResume(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	stage string,
	count int,
	specPath, implPath, reportPath string,
	state *core.FlowState,
	save func(string) error,
) (*pendingDispatch, error) {
	if state.Auto == nil {
		return nil, core.WithExitCode(core.ExitError, errors.New("Автопилот не был запущен для этой фичи."))
	}
	switch stage {
	case "merged", "pr_open", "prepared", "cancelled":
		return nil, core.WithExitCode(core.ExitError, fmt.Errorf("Нельзя продолжить автопилот на завершённом этапе %s.", stage))
	}

	policy, effectiveStopAt, err := resolveAutoPolicy(ctx, hctx, opts, state)
	if err != nil {
		return nil, err
	}
	if opts.Until != "" {
		state.Auto.StopAt = effectiveStopAt
	} else if state.Auto.StopAt == "" {
		state.Auto.StopAt = effectiveStopAt
	}
	if opts.MaxWallTime != "" || state.Auto.MaxWallSeconds <= 0 {
		state.Auto.MaxWallSeconds = int(policy.MaxWallDuration().Seconds())
	}
	if opts.StepTimeout != "" || state.Auto.StepTimeoutSeconds <= 0 {
		state.Auto.StepTimeoutSeconds = int(policy.StepTimeoutDuration().Seconds())
	}
	if opts.MaxSteps > 0 {
		state.Auto.MaxSteps = opts.MaxSteps
	} else if state.Auto.MaxSteps <= 0 {
		state.Auto.MaxSteps = defaultAutoMaxSteps
	}

	nowSec := nowUnix(opts)
	state.Auto.StartedAt = nowSec
	state.Auto.Steps = 0
	state.Auto.PausedReason = ""
	state.Auto.PausedDetail = ""
	state.Auto.EscalateMatches = nil
	state.Auto.Active = true

	if isHeadlessRuntime(hctx) {
		switch stage {
		case "building", "fixing", "reviewing":
			// run.lock is held, so previous CLI session is dead; restart active stage in a fresh session without incrementing Fixes.
			branch, err := hctx.Git.Run(ctx, hctx.Root, "branch", "--show-current")
			if err != nil {
				return nil, err
			}
			token, err := randomHex(12)
			if err != nil {
				return nil, err
			}
			state.Token = token
			state.Auto.StepStartedAt = nowSec
			targetRole := "builder"
			if stage == "reviewing" {
				targetRole = "reviewer"
			}
			resumeOpts := opts
			resumeOpts.FreshMode = "fresh"
			task := buildDispatchTask(hctx, resumeOpts, stage, targetRole, branch, state)
			if err := save(stage); err != nil {
				return nil, err
			}
			stateCopy := state.Clone()
			return &pendingDispatch{
				launchOpts: role.LaunchOptions{
					Role:          targetRole,
					Slug:          opts.Slug,
					DispatchToken: state.Token,
					Branch:        branch,
					Fresh:         true,
					Task:          task,
					StateOverride: &stateCopy,
					StepTimeout:   time.Duration(state.Auto.StepTimeoutSeconds) * time.Second,
					IdleTimeout:   defaultAutoIdleTimeout,
				},
				previous:   state.Clone(),
				prevStage:  stage,
				afterEv:    &core.TransitionEvent{Slug: opts.Slug, Action: "resume", FromStage: stage, NextStage: stage, Role: targetRole, Branch: branch, State: state},
				dispatchFn: func() func(context.Context, *core.Context, role.LaunchOptions) (map[string]any, error) { if opts.DispatchFn != nil { return opts.DispatchFn }; return role.Launch }(),
			}, nil
		default:
			return nil, save(stage)
		}
	}

	// Orca mode:
	switch stage {
	case "ready", "changes", "fixed":
		if reason, detail, code := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, stage); reason != "" {
			pauseAutopilot(state, reason, detail)
			if err := save(stage); err != nil {
				return nil, err
			}
			return nil, core.WithExitCode(code, errors.New(detail))
		}
		stepOpts := opts
		switch stage {
		case "ready":
			stepOpts.Action = "approve"
			stepOpts.Arg = state.End
		case "changes":
			stepOpts.Action = "fix"
			stepOpts.Arg = ""
		case "fixed":
			stepOpts.Action = "recheck"
			stepOpts.Arg = ""
		}
		return handleDispatch(ctx, hctx, stepOpts, stage, count, specPath, implPath, reportPath, state, save)
	case "accepted":
		matches, escErr := checkEscalatePaths(ctx, hctx, opts, state)
		if escErr != nil {
			return nil, escErr
		}
		if len(matches) > 0 {
			state.Auto.EscalateMatches = matches
			pauseAutopilot(state, "escalate_paths", "Изменены пути из escalate_paths: "+strings.Join(matches, ", "))
			if err := save(stage); err != nil {
				return nil, err
			}
			return nil, core.WithExitCode(core.ExitNeedsHuman, errors.New(state.Auto.PausedDetail))
		}
		if state.Auto.StopAt == "accepted" {
			state.Auto.Active = false
			return nil, save(stage)
		}
		if err := save(stage); err != nil {
			return nil, err
		}
		return nil, notifyPlannerMsg(ctx, hctx, opts.Slug, state.Planner, autopilotAcceptedGuidance(opts.Slug, state.Auto.StopAt))
	default:
		// Active stage in Orca: just re-enable auto.active without duplicate dispatch.
		return nil, save(stage)
	}
}

func runHeadlessAutopilotLoop(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	initialPending *pendingDispatch,
) error {
	pending := initialPending
	for {
		if pending != nil {
			err := dispatchPending(ctx, hctx, opts, pending)
			if err != nil {
				if errors.Is(err, core.ErrStepTimeout) || errors.Is(err, core.ErrIdleTimeout) {
					reason := "step_timeout"
					if errors.Is(err, core.ErrIdleTimeout) {
						reason = "idle_timeout"
					}
					_ = hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(st *core.FlowState, save func(string) error) error {
						pauseAutopilot(st, reason, err.Error())
						return save(st.EffectiveStage())
					})
					return core.WithExitCode(core.ExitBudgetExceeded, err)
				}
				return err
			}
		}

		// Reload state after headless role execution.
		var cur core.FlowState
		var stepAction string
		var stepArg string
		var nextPending *pendingDispatch
		var loopErr error
		var doneLoop bool

		err := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
			cur = *state
			stage := state.EffectiveStage()

			if pending != nil && state.Token != "" && state.Token == pending.launchOpts.DispatchToken &&
				(stage == "building" || stage == "fixing" || stage == "reviewing") {
				pauseAutopilot(state, "missing_done", fmt.Sprintf("Агент на этапе %s завершился без вызова FLOW done/blocked.", stage))
				_ = saveRaw(stage)
				loopErr = core.WithExitCode(core.ExitNeedsHuman, errors.New(state.Auto.PausedDetail))
				doneLoop = true
				return nil
			}

			if state.Auto == nil || !state.Auto.Active {
				doneLoop = true
				return nil
			}

			switch stage {
			case "limit", "blocked":
				pauseAutopilot(state, stage, fmt.Sprintf("Автопилот остановлен на этапе %s.", stage))
				_ = saveRaw(stage)
				loopErr = core.WithExitCode(core.ExitBlockedOrLimit, errors.New(state.Auto.PausedDetail))
				doneLoop = true
				return nil

			case "ready", "changes", "fixed":
				if reason, detail, code := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, stage); reason != "" {
					pauseAutopilot(state, reason, detail)
					_ = saveRaw(stage)
					loopErr = core.WithExitCode(code, errors.New(detail))
					doneLoop = true
					return nil
				}
				switch stage {
				case "ready":
					stepAction = "approve"
					stepArg = state.End
				case "changes":
					stepAction = "fix"
				case "fixed":
					stepAction = "recheck"
				}
				save := func(ns string) error {
					if err := saveRaw(ns); err != nil {
						return err
					}
					if hctx.Stdout != nil {
						fmt.Fprintf(hctx.Stdout, "%s fixes %d\n", ns, state.Fixes)
					}
					return nil
				}
				stepOpts := opts
				stepOpts.Action = stepAction
				stepOpts.Arg = stepArg
				var terr error
				nextPending, terr = transitionLocked(ctx, hctx, stepOpts, state, save)
				if terr != nil {
					if state.Auto != nil && !state.Auto.Active && state.Auto.PausedReason == "manual_edit" {
						loopErr = core.WithExitCode(core.ExitNeedsHuman, errors.New(state.Auto.PausedDetail))
						doneLoop = true
						return nil
					}
					return terr
				}
				return nil

			case "accepted":
				matches, escErr := checkEscalatePaths(ctx, hctx, opts, state)
				if escErr != nil {
					return escErr
				}
				if len(matches) > 0 {
					state.Auto.EscalateMatches = matches
					pauseAutopilot(state, "escalate_paths", "Изменены пути из escalate_paths: "+strings.Join(matches, ", "))
					_ = saveRaw(stage)
					loopErr = core.WithExitCode(core.ExitNeedsHuman, errors.New(state.Auto.PausedDetail))
					doneLoop = true
					return nil
				}
				if state.Auto.StopAt == "accepted" || state.Auto.StopAt == "" {
					state.Auto.Active = false
					_ = saveRaw(stage)
					doneLoop = true
					return nil
				}
				// draft-pr or finish: executed outside lock below.
				doneLoop = false
				return nil

			case "merged", "pr_open", "prepared":
				state.Auto.Active = false
				_ = saveRaw(stage)
				doneLoop = true
				return nil

			default:
				doneLoop = true
				return nil
			}
		})
		if err != nil {
			return err
		}
		if doneLoop {
			return loopErr
		}
		if nextPending != nil {
			pending = nextPending
			continue
		}

		// Reached accepted with stop_at == "draft-pr" or "finish" in headless CLI.
		if cur.EffectiveStage() == "accepted" && cur.Auto != nil && cur.Auto.Active &&
			(cur.Auto.StopAt == "draft-pr" || cur.Auto.StopAt == "finish") {
			if err := ensureSummaryMD(ctx, hctx, opts.Slug, &cur); err != nil {
				_ = hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(st *core.FlowState, saveRaw func(string) error) error {
					pauseAutopilot(st, "finish_error", err.Error())
					return saveRaw(st.EffectiveStage())
				})
				return core.WithExitCode(core.ExitNeedsHuman, err)
			}
			planOpts := finish.PlanOptions{
				DraftOnly:        cur.Auto.StopAt == "draft-pr",
				DisableAutoMerge: shouldDisableAutoMerge(hctx, &cur),
			}
			var mergeResult map[string]any
			var finishErr error
			err := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
				info, err := finish.PlanWithOptions(ctx, hctx, opts.Slug, state, planOpts)
				if err != nil {
					finishErr = err
					reason := "finish_error"
					if strings.Contains(err.Error(), "конфликт") || strings.Contains(err.Error(), "FLOW sync") {
						reason = "finish_conflict"
					}
					pauseAutopilot(state, reason, err.Error())
					return saveRaw(state.EffectiveStage())
				}
				fp, err := finish.Fingerprint(info)
				if err != nil {
					finishErr = err
					pauseAutopilot(state, "finish_error", err.Error())
					return saveRaw(state.EffectiveStage())
				}
				merged, err := finish.MergeWithOptions(ctx, hctx, opts.Slug, state, fp, planOpts)
				if err != nil {
					finishErr = err
					pauseAutopilot(state, "finish_error", err.Error())
					return saveRaw(state.EffectiveStage())
				}
				mergeResult = merged
				state.Merged = merged
				finalStage := "merged"
				if urls, ok := merged["pr_urls"].(map[string]string); ok {
					state.PRURLs = urls
					finalStage = "pr_open"
				} else if merged["finish_mode"] == "manual" {
					finalStage = "prepared"
				}
				state.Auto.Active = false
				if err := saveRaw(finalStage); err != nil {
					return err
				}
				_ = hctx.Hooks.EmitAfterFinish(ctx, hctx, &core.FinishEvent{
					Slug: opts.Slug, Action: "merge", State: state, Result: merged,
				})
				mergedEv := &core.TransitionEvent{
					Slug: opts.Slug, Action: "finish", FromStage: "accepted", NextStage: finalStage, State: state,
				}
				_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, mergedEv)
				flushWarnings(hctx, mergedEv)
				return nil
			})
			if err != nil {
				return err
			}
			if finishErr != nil {
				return core.WithExitCode(core.ExitNeedsHuman, finishErr)
			}
			if hctx.Stdout != nil && mergeResult != nil {
				// Output already handled by normal finish or printJSON if needed.
				_ = mergeResult
			}
			return nil
		}
		return nil
	}
}
