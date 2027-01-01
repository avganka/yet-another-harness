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

func resolveFeatureBaseSHA(hctx *core.Context, slug string, state *core.FlowState) (string, error) {
	if state != nil && state.ReviewBase != "" {
		return state.ReviewBase, nil
	}
	if hctx == nil {
		return "", errors.New("не задан контекст для определения базового SHA")
	}
	analysisPath := filepath.Join(hctx.Root, "docs", "features", slug, "analysis.md")
	baseSHA, err := core.Field(analysisPath, "Базовый SHA всей фичи")
	if err == nil && strings.TrimSpace(baseSHA) != "" {
		return strings.TrimSpace(baseSHA), nil
	}
	implPath := filepath.Join(hctx.Root, "docs", "features", slug, "implementation.md")
	if implBase, implErr := core.Field(implPath, "Базовый SHA всей фичи"); implErr == nil && strings.TrimSpace(implBase) != "" {
		return strings.TrimSpace(implBase), nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("не найден базовый SHA фичи в analysis.md")
}

func nextAutopilotStepAction(stage, endSHA string) (action, arg string, ok bool) {
	switch stage {
	case "ready":
		return "approve", endSHA, true
	case "changes":
		return "fix", "", true
	case "fixed":
		return "recheck", "", true
	default:
		return "", "", false
	}
}

func applyFinishResult(
	ctx context.Context,
	hctx *core.Context,
	slug, fromStage string,
	state *core.FlowState,
	merged map[string]any,
	save func(string) error,
) error {
	state.Merged = merged
	finalStage := "merged"
	if urls, ok := merged["pr_urls"].(map[string]string); ok {
		state.PRURLs = urls
		finalStage = "pr_open"
	} else if merged["finish_mode"] == "manual" {
		finalStage = "prepared"
	}
	if state.Auto != nil && state.Auto.Active {
		state.Auto.Active = false
	}
	if err := save(finalStage); err != nil {
		return err
	}
	_ = hctx.Hooks.EmitAfterFinish(ctx, hctx, &core.FinishEvent{
		Slug: slug, Action: "merge", State: state, Result: merged,
	})
	mergedEv := &core.TransitionEvent{
		Slug: slug, Action: "finish", FromStage: fromStage, NextStage: finalStage, State: state,
	}
	_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, mergedEv)
	flushWarnings(hctx, mergedEv)
	return nil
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

func checkAutopilotCircuitBreakers(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	state *core.FlowState,
	nextStage string,
) (pausedReason, pausedDetail string, exitCode int, err error) {
	if state == nil || state.Auto == nil || !state.Auto.Active {
		return "", "", 0, nil
	}
	nowSec := nowUnix(opts)
	if state.Auto.MaxWallSeconds > 0 && state.Auto.StartedAt > 0 && (nowSec-state.Auto.StartedAt) >= int64(state.Auto.MaxWallSeconds) {
		return "budget_wall_time", fmt.Sprintf("Превышен общий лимит времени автопилота (%ds).", state.Auto.MaxWallSeconds), core.ExitBudgetExceeded, nil
	}
	maxSteps := state.Auto.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultAutoMaxSteps
	}
	if state.Auto.Steps >= maxSteps {
		return "budget_max_steps", fmt.Sprintf("Достигнут лимит шагов автопилота (%d).", maxSteps), core.ExitBudgetExceeded, nil
	}

	switch nextStage {
	case "ready", "fixed":
		if state.YahConfigChanged {
			return "yah_config_changed", "В диффе обнаружено изменение .yah.json / docs/agent-workflow/config.json — требуется проверка человеком.", core.ExitNeedsHuman, nil
		}
		policy, _, pErr := resolveAutoPolicy(ctx, hctx, opts, state)
		if pErr != nil {
			return "", "", 0, pErr
		}
		if policy.MaxDiffFiles > 0 {
			changedCount, countErr := countChangedDiffFiles(ctx, hctx, opts.Slug, state)
			if countErr != nil {
				return "", "", 0, countErr
			}
			if changedCount > policy.MaxDiffFiles {
				return "max_diff_files", fmt.Sprintf("Число изменённых файлов (%d) превышает лимит max_diff_files (%d).", changedCount, policy.MaxDiffFiles), core.ExitNeedsHuman, nil
			}
		}
	case "changes":
		if state.RepeatedRejection {
			return "repeated_rejection", "Reviewer повторно отклонил изменения с теми же замечаниями (repeated_rejection).", core.ExitNeedsHuman, nil
		}
	}
	return "", "", 0, nil
}

type changedDiffEntry struct {
	relPath       string
	qualifiedPath string
}

func collectChangedDiffFiles(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) ([]changedDiffEntry, error) {
	if hctx == nil || hctx.Git == nil || hctx.Scope == nil || state == nil {
		return nil, nil
	}
	singleBase := ""
	if !hctx.Scope.IsWorkspace() {
		var err error
		singleBase, err = resolveFeatureBaseSHA(hctx, slug, state)
		if err != nil {
			return nil, err
		}
	}
	var entries []changedDiffEntry
	for _, t := range hctx.Scope.Targets(state, nil, singleBase, state.End) {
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
			qual := norm
			if hctx.Scope.IsWorkspace() && t.Name != "" {
				qual = t.Name + "/" + norm
			}
			entries = append(entries, changedDiffEntry{relPath: norm, qualifiedPath: qual})
		}
	}
	return entries, nil
}

func countChangedDiffFiles(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) (int, error) {
	entries, err := collectChangedDiffFiles(ctx, hctx, slug, state)
	if err != nil {
		return 0, err
	}
	featurePrefix := "docs/features/" + slug + "/"
	seen := map[string]bool{}
	for _, e := range entries {
		if strings.HasPrefix(e.relPath, featurePrefix) {
			continue
		}
		seen[e.qualifiedPath] = true
	}
	return len(seen), nil
}

func checkEscalatePaths(ctx context.Context, hctx *core.Context, opts Options, state *core.FlowState) ([]string, error) {
	policy, _, err := resolveAutoPolicy(ctx, hctx, opts, state)
	if err != nil {
		return nil, err
	}
	if len(policy.EscalatePaths) == 0 {
		return nil, nil
	}
	entries, err := collectChangedDiffFiles(ctx, hctx, opts.Slug, state)
	if err != nil {
		return nil, err
	}
	matchSet := map[string]bool{}
	for _, e := range entries {
		candidates := []string{e.relPath}
		if e.qualifiedPath != e.relPath {
			candidates = append(candidates, e.qualifiedPath)
		}
		for _, pat := range policy.EscalatePaths {
			for _, cand := range candidates {
				if core.MatchPathGlob(pat, cand) {
					matchSet[cand] = true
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

func autopilotAcceptedGuidance(slug, stopAt, finishMode string, commitArtifacts bool) string {
	draftFlag := ""
	if stopAt == "draft-pr" {
		draftFlag = " --draft"
	}
	summaryStep := "сохрани summary.md рядом со спекой (что, где и почему изменено, SHA, проверки и вердикт) "
	if finishMode == "local-merge" && !commitArtifacts {
		summaryStep = "summary.md не требуется (не пиши его); выведи краткий итог прямо в чат "
	}
	return fmt.Sprintf(
		"Автопилот завершил цикл ревью (accepted, stop_at=%s). "+
			"Без повторного подтверждения пользователя: прочитай review.md и implementation.md, %s"+
			"и сразу выполни FLOW finish-plan%s -> FLOW finish <FINGERPRINT>%s. "+
			"При конфликте или ошибке finish-plan остановись и эскалируй пользователю. Не запускай FLOW cleanup автоматически.",
		stopAt, summaryStep, draftFlag, draftFlag,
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
	var lockPath string
	var err error
	if fss, ok := hctx.Store.(*core.FileStateStore); ok && fss != nil {
		lockPath, err = fss.RunLockPath(ctx, hctx.Root, slug)
	} else {
		var gitDir string
		gitDir, err = hctx.Git.Run(ctx, hctx.Root, "rev-parse", "--absolute-git-dir")
		if err == nil {
			lockPath = filepath.Join(gitDir, fmt.Sprintf("yah-%s.run.lock", slug))
		}
	}
	if err != nil {
		return nil, err
	}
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
		singleBase := ""
		if !hctx.Scope.IsWorkspace() {
			singleBase, _ = resolveFeatureBaseSHA(hctx, slug, state)
		}
		for _, t := range hctx.Scope.Targets(state, nil, singleBase, state.End) {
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
	finishMode, commitArtifacts := finishGuidanceContext(hctx)
	switch nextEvent {
	case "limit", "blocked":
		pauseAutopilot(state, nextEvent, fmt.Sprintf("Автопилот остановлен на этапе %s.", nextEvent))
		if err := save(nextEvent); err != nil {
			return nil, err
		}
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
		msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s\n%s", slug, nextEvent, count, autopilotPausedGuidance(slug, state.Auto), guidance)
		return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)

	case "ready", "changes", "fixed":
		reason, detail, _, cbErr := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, nextEvent)
		if cbErr != nil {
			return nil, cbErr
		}
		if reason != "" {
			pauseAutopilot(state, reason, detail)
			if err := save(nextEvent); err != nil {
				return nil, err
			}
			guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
			msg := fmt.Sprintf("[yah] %s — %s, исправлений %d/3.\n%s\n%s", slug, nextEvent, count, autopilotPausedGuidance(slug, state.Auto), guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		stepAction, stepArg, _ := nextAutopilotStepAction(nextEvent, state.End)
		stepOpts := opts
		stepOpts.Action = stepAction
		stepOpts.Arg = stepArg
		pending, err := handleDispatch(ctx, hctx, stepOpts, nextEvent, count, specPath, implPath, reportPath, state, save)
		if err != nil {
			if state.Auto != nil && !state.Auto.Active && state.Auto.PausedReason == "manual_edit" {
				guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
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
			guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
			msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s\n%s", slug, count, autopilotPausedGuidance(slug, state.Auto), guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		if state.Auto.StopAt == "draft-pr" || state.Auto.StopAt == "finish" {
			guidance := autopilotAcceptedGuidance(slug, state.Auto.StopAt, finishMode, commitArtifacts)
			msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s", slug, count, guidance)
			return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)
		}
		state.Auto.Active = false
		if err := save(nextEvent); err != nil {
			return nil, err
		}
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
		msg := fmt.Sprintf("[yah] %s — accepted, исправлений %d/3.\n%s", slug, count, guidance)
		return nil, notifyPlannerMsg(ctx, hctx, slug, state.Planner, msg)

	default:
		guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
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
			dispatchFn := opts.DispatchFn
			if dispatchFn == nil {
				dispatchFn = role.Launch
			}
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
				dispatchFn: dispatchFn,
			}, nil
		default:
			return nil, save(stage)
		}
	}

	// Orca mode:
	if stepAction, stepArg, ok := nextAutopilotStepAction(stage, state.End); ok {
		reason, detail, code, cbErr := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, stage)
		if cbErr != nil {
			return nil, cbErr
		}
		if reason != "" {
			pauseAutopilot(state, reason, detail)
			if err := save(stage); err != nil {
				return nil, err
			}
			return nil, core.WithExitCode(code, errors.New(detail))
		}
		stepOpts := opts
		stepOpts.Action = stepAction
		stepOpts.Arg = stepArg
		return handleDispatch(ctx, hctx, stepOpts, stage, count, specPath, implPath, reportPath, state, save)
	}
	if stage == "accepted" {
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
		finishMode, commitArtifacts := finishGuidanceContext(hctx)
		return nil, notifyPlannerMsg(ctx, hctx, opts.Slug, state.Planner, autopilotAcceptedGuidance(opts.Slug, state.Auto.StopAt, finishMode, commitArtifacts))
	}
	// Active stage in Orca: just re-enable auto.active without duplicate dispatch.
	return nil, save(stage)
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
					lockErr := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(st *core.FlowState, save func(string) error) error {
						pauseAutopilot(st, reason, err.Error())
						return save(st.EffectiveStage())
					})
					if lockErr != nil {
						return lockErr
					}
					return core.WithExitCode(core.ExitBudgetExceeded, err)
				}
				return err
			}
		}

		// Reload state after headless role execution.
		var cur core.FlowState
		var nextPending *pendingDispatch
		var loopErr error
		var doneLoop bool

		err := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
			cur = *state
			stage := state.EffectiveStage()

			if pending != nil && state.Token != "" && state.Token == pending.launchOpts.DispatchToken &&
				(stage == "building" || stage == "fixing" || stage == "reviewing") {
				pauseAutopilot(state, "missing_done", fmt.Sprintf("Агент на этапе %s завершился без вызова FLOW done/blocked.", stage))
				if err := saveRaw(stage); err != nil {
					return err
				}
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
				if err := saveRaw(stage); err != nil {
					return err
				}
				loopErr = core.WithExitCode(core.ExitBlockedOrLimit, errors.New(state.Auto.PausedDetail))
				doneLoop = true
				return nil

			case "ready", "changes", "fixed":
				reason, detail, code, cbErr := checkAutopilotCircuitBreakers(ctx, hctx, opts, state, stage)
				if cbErr != nil {
					return cbErr
				}
				if reason != "" {
					pauseAutopilot(state, reason, detail)
					if err := saveRaw(stage); err != nil {
						return err
					}
					loopErr = core.WithExitCode(code, errors.New(detail))
					doneLoop = true
					return nil
				}
				stepAction, stepArg, _ := nextAutopilotStepAction(stage, state.End)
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
				nextPending, _, terr = transitionLocked(ctx, hctx, stepOpts, state, save)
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
					if err := saveRaw(stage); err != nil {
						return err
					}
					loopErr = core.WithExitCode(core.ExitNeedsHuman, errors.New(state.Auto.PausedDetail))
					doneLoop = true
					return nil
				}
				if state.Auto.StopAt == "accepted" || state.Auto.StopAt == "" {
					state.Auto.Active = false
					if err := saveRaw(stage); err != nil {
						return err
					}
					doneLoop = true
					return nil
				}
				doneLoop = false
				return nil

			case "merged", "pr_open", "prepared":
				state.Auto.Active = false
				if err := saveRaw(stage); err != nil {
					return err
				}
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
			if !finish.SummaryOptional(hctx) {
				if err := ensureSummaryMD(ctx, hctx, opts.Slug, &cur); err != nil {
					if lockErr := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(st *core.FlowState, saveRaw func(string) error) error {
						pauseAutopilot(st, "finish_error", err.Error())
						return saveRaw(st.EffectiveStage())
					}); lockErr != nil {
						return lockErr
					}
					return core.WithExitCode(core.ExitNeedsHuman, err)
				}
			}
			planOpts := finish.PlanOptions{
				DraftOnly:        cur.Auto.StopAt == "draft-pr",
				DisableAutoMerge: shouldDisableAutoMerge(hctx, &cur),
			}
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
				return applyFinishResult(ctx, hctx, opts.Slug, "accepted", state, merged, saveRaw)
			})
			if err != nil {
				return err
			}
			if finishErr != nil {
				return core.WithExitCode(core.ExitNeedsHuman, finishErr)
			}
			return nil
		}
		return nil
	}
}
