package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"yah/internal/core"
	"yah/internal/finish"
	"yah/internal/preview"
	"yah/internal/role"
	"yah/internal/workspace"
)

var (
	posIntRe     = regexp.MustCompile(`^[1-9][0-9]*$`)
	draftStateRe = regexp.MustCompile(`(?m)^- Состояние — черновик(\r?)$`)
)

// Options configures a single flow state machine invocation.
type Options struct {
	Slug        string
	Action      string
	Arg         string
	Reason      string // optional reason for `dismiss`
	Clear       bool   // clear dismissed list for `dismiss --clear`
	FreshMode   string // "", "fresh", "reuse"
	BinaryName  string // defaults to "yah"
	Auto        bool   // --auto on `build`
	Until       string // --until accepted|draft-pr|finish
	MaxWallTime string // --max-wall-time 30m
	StepTimeout string // --step-timeout 15m
	MaxSteps    int    // --max-steps 8
	Draft       bool   // --draft on `finish-plan` / `finish`
	Cleanup     bool   // --cleanup on `finish`
	Reorient    bool   // --reorient on `status`
	NowFn       func() int64
	// DispatchFn overrides in-process role.Launch (useful in unit tests).
	DispatchFn func(ctx context.Context, hctx *core.Context, opts role.LaunchOptions) (map[string]any, error)
}

type pendingDispatch struct {
	launchOpts role.LaunchOptions
	previous   core.FlowState
	prevStage  string
	afterEv    *core.TransitionEvent
	dispatchFn func(ctx context.Context, hctx *core.Context, opts role.LaunchOptions) (map[string]any, error)
}

type pendingCleanup struct {
	state          core.FlowState
	expectedCommit string
	fromFinish     bool
}

// Run acquires the per-feature flock, performs the state transition, and releases the lock
// BEFORE invoking synchronous/headless role dispatch so child agents can call `FLOW done`
// without deadlocking on the same flock.
func Run(ctx context.Context, hctx *core.Context, opts Options) error {
	if !core.ValidSlug(opts.Slug) {
		return errors.New("Проверь slug.")
	}
	headlessAutopilot := isHeadlessRuntime(hctx) && ((opts.Action == "build" && opts.Auto) || opts.Action == "resume")
	if headlessAutopilot {
		runLock, err := acquireRunLock(ctx, hctx, opts.Slug)
		if err != nil {
			return err
		}
		defer releaseRunLock(runLock)
	}

	var (
		pending    *pendingDispatch
		cleanupReq *pendingCleanup
	)
	err := hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
		save := func(nextStage string) error {
			if err := saveRaw(nextStage); err != nil {
				return err
			}
			if hctx.Stdout != nil {
				fmt.Fprintf(hctx.Stdout, "%s fixes %d\n", nextStage, state.Fixes)
			}
			return nil
		}
		var terr error
		pending, cleanupReq, terr = transitionLocked(ctx, hctx, opts, state, save)
		return terr
	})
	if err != nil {
		return err
	}
	if cleanupReq != nil {
		return runPendingCleanup(ctx, hctx, opts.Slug, cleanupReq)
	}
	if headlessAutopilot {
		return runHeadlessAutopilotLoop(ctx, hctx, opts, pending)
	}
	if pending == nil {
		return nil
	}
	return dispatchPending(ctx, hctx, opts, pending)
}

func acquireCleanupLock(ctx context.Context, hctx *core.Context, slug string) (*os.File, error) {
	if hctx == nil || hctx.Git == nil || !core.ValidSlug(slug) {
		return nil, nil
	}
	gitDir, err := hctx.Git.Run(ctx, hctx.Root, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(hctx.Root, gitDir)
	}
	lockPath := filepath.Join(filepath.Clean(gitDir), fmt.Sprintf("yah-%s.cleanup.lock", slug))
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := core.FlockExclusive(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func runPendingCleanup(ctx context.Context, hctx *core.Context, slug string, req *pendingCleanup) error {
	if lockFile, err := acquireCleanupLock(ctx, hctx, slug); err != nil {
		return err
	} else if lockFile != nil {
		defer releaseRunLock(lockFile)
	}
	printJSON := func(v any) {
		if hctx.Stdout != nil {
			if encoded, err := json.Marshal(v); err == nil {
				fmt.Fprintln(hctx.Stdout, string(encoded))
			}
		}
	}
	res, err := finish.Cleanup(ctx, hctx, slug, &req.state, req.expectedCommit)
	if err != nil {
		if req.fromFinish {
			out := make(map[string]any, len(req.state.Merged)+1)
			for k, v := range req.state.Merged {
				out[k] = v
			}
			out["cleanup_error"] = err.Error()
			printJSON(out)
			return fmt.Errorf("Слияние выполнено (stage=merged), но очистка не завершилась: %w. После устранения причины выполни: yah flow %s cleanup %s", err, slug, req.expectedCommit)
		}
		return err
	}
	if req.fromFinish {
		out := make(map[string]any, len(req.state.Merged)+1)
		for k, v := range req.state.Merged {
			out[k] = v
		}
		out["cleanup"] = res
		printJSON(out)
		return nil
	}
	printJSON(res)
	return nil
}

func dispatchPending(ctx context.Context, hctx *core.Context, opts Options, pending *pendingDispatch) error {
	// Lock is now released! Safe for headless CLI runtimes (opencode/codex/claude)
	// to invoke `yah flow <slug> done <token>` from inside the child process.
	if _, derr := pending.dispatchFn(ctx, hctx, pending.launchOpts); derr != nil {
		if role.IsChatSelectionError(derr) {
			_ = hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
				if state.Token == pending.launchOpts.DispatchToken {
					*state = pending.previous
					if err := saveRaw(pending.prevStage); err != nil {
						return err
					}
					if hctx.Stdout != nil {
						fmt.Fprintf(hctx.Stdout, "%s fixes %d\n", pending.prevStage, state.Fixes)
					}
				}
				return nil
			})
			return errors.New("Чат не выбран. Отправки не было, предыдущий этап восстановлен.")
		}
		return derr
	}
	_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, pending.afterEv)
	flushWarnings(hctx, pending.afterEv)
	return nil
}

// Transition executes one state transition in-lock (exposed for direct unit tests).
func Transition(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	state *core.FlowState,
	save func(nextStage string) error,
) error {
	pending, cleanupReq, err := transitionLocked(ctx, hctx, opts, state, save)
	if err != nil {
		return err
	}
	if cleanupReq != nil {
		return runPendingCleanup(ctx, hctx, opts.Slug, cleanupReq)
	}
	if pending == nil {
		return nil
	}
	if _, derr := pending.dispatchFn(ctx, hctx, pending.launchOpts); derr != nil {
		if role.IsChatSelectionError(derr) {
			*state = pending.previous
			_ = save(pending.prevStage)
			return errors.New("Чат не выбран. Отправки не было, предыдущий этап восстановлен.")
		}
		return derr
	}
	_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, pending.afterEv)
	flushWarnings(hctx, pending.afterEv)
	return nil
}

func transitionLocked(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	state *core.FlowState,
	save func(nextStage string) error,
) (*pendingDispatch, *pendingCleanup, error) {
	slug, action, arg := opts.Slug, opts.Action, opts.Arg
	folder := filepath.Join(hctx.Root, "docs", "features", slug)
	specPath := filepath.Join(folder, "spec.md")
	implPath := filepath.Join(folder, "implementation.md")
	reportPath := filepath.Join(folder, "review.md")
	stage := state.EffectiveStage()
	count := state.Fixes

	printJSON := func(v any) {
		if hctx.Stdout != nil {
			if encoded, err := json.Marshal(v); err == nil {
				fmt.Fprintln(hctx.Stdout, string(encoded))
			}
		}
	}

	switch action {
	case "status":
		finishMode, commitArtifacts := finishGuidanceContext(hctx)
		if opts.Reorient {
			guidance := ""
			if stage == "accepted" && state.Auto != nil && state.Auto.Active &&
				(state.Auto.StopAt == "draft-pr" || state.Auto.StopAt == "finish") {
				guidance = autopilotAcceptedGuidance(slug, state.Auto.StopAt, finishMode, commitArtifacts)
			} else {
				guidance = plannerStageGuidance(slug, stage, false, state.RepeatedRejection, finishMode, commitArtifacts)
			}
			if hctx.Stdout != nil {
				fmt.Fprintln(hctx.Stdout, formatReorientAnchor(ctx, hctx, slug, state, stage, guidance))
			}
			return nil, nil, nil
		}
		payload := state.PublicMap()
		if active := preview.Status(hctx.Root, slug); len(active) > 0 {
			payload["preview"] = active
		}
		if state.Auto != nil && state.Auto.Active &&
			(stage == "building" || stage == "fixing" || stage == "reviewing") &&
			state.Auto.StepStartedAt > 0 && state.Auto.StepTimeoutSeconds > 0 &&
			(nowUnix(opts)-state.Auto.StepStartedAt) >= int64(state.Auto.StepTimeoutSeconds) {
			payload["stalled"] = true
		}
		if stage == "accepted" && state.Auto != nil && state.Auto.Active &&
			(state.Auto.StopAt == "draft-pr" || state.Auto.StopAt == "finish") {
			payload["next_guidance"] = autopilotAcceptedGuidance(slug, state.Auto.StopAt, finishMode, commitArtifacts)
		} else if guidance := plannerStageGuidance(slug, stage, false, state.RepeatedRejection, finishMode, commitArtifacts); guidance != "" {
			payload["next_guidance"] = guidance
		}
		printJSON(payload)
		return nil, nil, nil

	case "preview-stop":
		printJSON(preview.Stop(hctx.Root, slug, arg))
		return nil, nil, nil

	case "preview":
		switch stage {
		case "ready", "reviewing", "accepted", "changes", "fixed", "limit":
		default:
			return nil, nil, errors.New("Превью доступно после сборки Builder (на этапах ready, accepted и при разборе правок).")
		}
		var openFn preview.OpenBrowserFunc
		if hctx.Runtime != nil {
			openFn = hctx.Runtime.OpenPreview
		}
		res, err := preview.Start(ctx, hctx.Git, hctx.Orca, hctx.Root, slug, state, arg, true, openFn)
		if err != nil {
			return nil, nil, err
		}
		printJSON(res)
		return nil, nil, nil

	case "finish-plan":
		planOpts := finish.PlanOptions{
			DraftOnly:        opts.Draft,
			DisableAutoMerge: state.Auto != nil && state.Auto.Active && shouldDisableAutoMerge(hctx, state),
		}
		info, err := finish.PlanWithOptions(ctx, hctx, slug, state, planOpts)
		if err != nil {
			return nil, nil, err
		}
		fp, err := finish.Fingerprint(info)
		if err != nil {
			return nil, nil, err
		}
		out := make(map[string]any, len(info)+1)
		for k, v := range info {
			out[k] = v
		}
		out["fingerprint"] = fp
		printJSON(out)
		return nil, nil, nil

	case "finish":
		if opts.Cleanup && hctx.Config.EffectiveGit().FinishMode != "local-merge" {
			return nil, nil, fmt.Errorf("--cleanup допустим только при git.finish_mode = \"local-merge\" (сейчас %q)", hctx.Config.EffectiveGit().FinishMode)
		}
		planOpts := finish.PlanOptions{
			DraftOnly:        opts.Draft,
			DisableAutoMerge: state.Auto != nil && state.Auto.Active && shouldDisableAutoMerge(hctx, state),
		}
		merged, err := finish.MergeWithOptions(ctx, hctx, slug, state, arg, planOpts)
		if err != nil {
			return nil, nil, err
		}
		if err := applyFinishResult(ctx, hctx, slug, stage, state, merged, save); err != nil {
			return nil, nil, err
		}
		if opts.Cleanup {
			commitSHA, _ := state.Merged["commit"].(string)
			return nil, &pendingCleanup{
				state:          state.Clone(),
				expectedCommit: commitSHA,
				fromFinish:     true,
			}, nil
		}
		printJSON(state.Merged)
		return nil, nil, nil

	case "cleanup":
		return nil, &pendingCleanup{
			state:          state.Clone(),
			expectedCommit: arg,
			fromFinish:     false,
		}, nil

	case "auto":
		if strings.ToLower(strings.TrimSpace(arg)) != "off" {
			return nil, nil, core.WithExitCode(core.ExitError, fmt.Errorf("Неизвестная подкоманда auto: %q (доступно: off).", arg))
		}
		if state.Auto == nil {
			state.Auto = &core.AutoState{}
		}
		state.Auto.Active = false
		state.Auto.PausedReason = "manual_off"
		state.Auto.PausedDetail = "Остановлено пользователем через FLOW auto off"
		if err := save(stage); err != nil {
			return nil, nil, err
		}
		printJSON(map[string]any{"auto": state.Auto})
		return nil, nil, nil
	}

	if stage == "merged" {
		return nil, nil, errors.New("Фича уже в основной ветке. Доступны status и cleanup.")
	}

	if action == "resume" {
		p, err := handleResume(ctx, hctx, opts, stage, count, specPath, implPath, reportPath, state, save)
		return p, nil, err
	}

	if action == "proposal" {
		st, err := core.Field(specPath, "Состояние")
		if err != nil || st != "черновик" {
			return nil, nil, errors.New("Нужен черновик спецификации.")
		}
		rev, err := core.Field(specPath, "Ревизия")
		if err != nil {
			return nil, nil, err
		}
		specDigest, _, err := core.FileDigest(specPath)
		if err != nil {
			return nil, nil, err
		}
		out := map[string]any{"rev": rev, "draft": specDigest}
		if hctx.Scope.IsWorkspace() {
			cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
			if err != nil {
				return nil, nil, err
			}
			rawAff, err := core.Field(specPath, "Затронутые репозитории")
			if err != nil {
				return nil, nil, err
			}
			repos, err := workspace.ParseAffectedRepos(rawAff, &cfg)
			if err != nil {
				return nil, nil, err
			}
			out["repos"] = repos
		}
		printJSON(out)
		return nil, nil, nil
	}

	if action == "cancel" {
		state.Token = ""
		state.SnapshotTrees = nil
		state.ManualEdits = nil
		if err := save("cancelled"); err != nil {
			return nil, nil, err
		}
		ev := &core.TransitionEvent{
			Slug: slug, Action: action, FromStage: stage, NextStage: "cancelled", State: state,
		}
		_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, ev)
		flushWarnings(hctx, ev)
		return nil, nil, nil
	}

	if action == "dismiss" {
		return nil, nil, handleDismiss(opts, stage, state, save, printJSON)
	}

	if action != "build" {
		specDig, ok, err := core.FileDigest(specPath)
		if err != nil || !ok || state.Spec != specDig {
			return nil, nil, errors.New("Спека изменилась. Согласуйте новую ревизию.")
		}
	}

	if action == "done" || action == "blocked" {
		p, err := handleCompletion(ctx, hctx, opts, slug, action, arg, stage, count, specPath, implPath, reportPath, state, save)
		return p, nil, err
	}

	// Outbound dispatch transitions: build | approve | fix | recheck | sync | fallback
	p, err := handleDispatch(ctx, hctx, opts, stage, count, specPath, implPath, reportPath, state, save)
	return p, nil, err
}

func handleCompletion(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	slug, action, arg, stage string,
	count int,
	specPath, implPath, reportPath string,
	state *core.FlowState,
	save func(string) error,
) (*pendingDispatch, error) {
	validStage := stage == "building" || stage == "fixing" || stage == "reviewing" || stage == "syncing"
	if !validStage || arg == "" || arg != state.Token {
		return nil, errors.New("Устаревший или повторный ответ.")
	}

	nextEvent := "blocked"
	syncDone := false
	ev := &core.TransitionEvent{
		Slug:      slug,
		Action:    action,
		Arg:       arg,
		FromStage: stage,
		Role:      "builder",
		State:     state,
	}
	if stage == "reviewing" {
		ev.Role = "reviewer"
	}

	if action == "done" {
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "reviewer", state); err != nil {
			return nil, err
		}
		baseSHA, err := core.Field(implPath, "Базовый SHA всей фичи")
		if err != nil {
			return nil, err
		}
		rawEnd, err := core.Field(implPath, "Итоговый SHA кода")
		if err != nil {
			return nil, err
		}
		endMap, end, err := hctx.Scope.ResolveEnds(ctx, hctx.Git, rawEnd, state)
		if err != nil {
			return nil, err
		}
		implDigest, ok, err := core.FileDigest(implPath)
		if err != nil || !ok {
			return nil, errors.New("Не найден implementation.md.")
		}

		if state.ReviewBase != "" {
			baseSHA = state.ReviewBase
		}
		ev.BaseSHA = baseSHA
		ev.EndSHA = end
		ev.EndMap = endMap

		switch stage {
		case "reviewing":
			if end != state.End || implDigest != state.Implementation {
				return nil, errors.New("Снимок изменился во время ревью.")
			}
			if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
				return nil, err
			}
			switch ev.Verdict {
			case "принято":
				nextEvent = "accepted"
			case "нужны правки":
				if count < 3 {
					nextEvent = "changes"
				} else {
					nextEvent = "limit"
				}
			case "проверка заблокирована":
				nextEvent = "blocked"
			default:
				return nil, fmt.Errorf("Неизвестный вердикт ревью: %q.", ev.Verdict)
			}

		case "syncing":
			prevEnd := state.SyncBaseEnd
			if prevEnd == "" {
				prevEnd = state.End
			}
			if end == prevEnd {
				return nil, errors.New("Нет нового коммита синхронизации с основной веткой.")
			}
			// Verify every target continues its pre-sync commit (no history rewrite).
			targets := hctx.Scope.Targets(state, endMap, baseSHA, end)
			prevRepos := state.SyncBaseRepos
			if len(prevRepos) == 0 {
				prevRepos = state.ReposEnd
			}
			for _, t := range targets {
				prevTarget := prevEnd
				if hctx.Scope.IsWorkspace() {
					prevTarget = prevRepos[t.Name]
				}
				if tip := state.SyncTargets[t.Name]; tip != "" {
					if _, err := hctx.Git.Run(ctx, t.Path, "merge-base", "--is-ancestor", tip, t.EndSHA); err != nil {
						return nil, fmt.Errorf("%s: результат не содержит %s", t.Name, tip)
					}
					if hctx.Scope.IsWorkspace() {
						r := state.Repos[t.Name]
						r.Base = tip
						state.Repos[t.Name] = r
					} else {
						state.ReviewBase = tip
						ev.BaseSHA = tip
					}
					if state.SyncStrategy == "rebase" {
						merges, err := hctx.Git.Run(ctx, t.Path, "rev-list", "--merges", tip+".."+t.EndSHA)
						if err != nil {
							return nil, err
						}
						if merges != "" {
							return nil, fmt.Errorf("%s: после rebase остались merge-коммиты", t.Name)
						}
						continue
					}
				}
				if _, err := hctx.Git.Run(ctx, t.Path, "merge-base", "--is-ancestor", prevTarget, t.EndSHA); err != nil {
					return nil, err
				}
			}
			if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
				return nil, err
			}
			state.End = end
			state.Implementation = implDigest
			if hctx.Scope.IsWorkspace() {
				state.ReposEnd = endMap
				state.SyncBaseRepos = nil
			}
			state.SyncBaseEnd = ""
			nextEvent = "accepted"
			syncDone = true
			if state.SyncStrategy == "rebase" {
				nextEvent = "ready"
				state.Approved = ""
				state.Report = ""
				state.PrevEnd = ""
				state.PrevReposEnd = nil
				syncDone = false
			}
			state.SyncTargets = nil
			state.SyncStrategy = ""

		default: // building | fixing
			if stage == "fixing" {
				if end == state.End {
					return nil, errors.New("Нет нового результата исправлений.")
				}
				state.PrevEnd = state.End
				if hctx.Scope.IsWorkspace() {
					state.PrevReposEnd = copyStringMap(state.ReposEnd)
				}
			} else {
				state.PrevEnd = ""
				state.PrevReposEnd = nil
			}
			if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
				return nil, err
			}
			state.End = end
			state.Implementation = implDigest
			if hctx.Scope.IsWorkspace() {
				state.ReposEnd = endMap
			}
			if stage == "building" {
				nextEvent = "ready"
			} else {
				nextEvent = "fixed"
			}
		}
	}

	state.Token = ""
	state.ZoneDigests = nil
	if action == "blocked" {
		state.SnapshotTrees = nil
		state.ManualEdits = nil
	}
	if err := save(nextEvent); err != nil {
		return nil, err
	}

	ev.NextStage = nextEvent
	ev.SyncDone = syncDone
	if err := hctx.Hooks.EmitAfterTransition(ctx, hctx, ev); err != nil {
		return nil, err
	}
	flushWarnings(hctx, ev)

	// Autopilot handling after completion:
	if state.Auto != nil && state.Auto.Active {
		if isHeadlessRuntime(hctx) {
			// In headless CLI, outer flow.Run drives the flat loop.
			return nil, nil
		}
		// Orca async chain: handle next step directly without waking Planner unless accepted/paused.
		return handleOrcaAutopilotCompletion(ctx, hctx, opts, slug, nextEvent, count, syncDone, specPath, implPath, reportPath, state, save)
	}

	note := ""
	if syncDone {
		note = " (после синхронизации с основной веткой)"
	}
	finishMode, commitArtifacts := finishGuidanceContext(hctx)
	guidance := plannerStageGuidance(slug, nextEvent, syncDone, state.RepeatedRejection, finishMode, commitArtifacts)
	msg := fmt.Sprintf(
		"[yah] %s — %s%s, исправлений %d/3. Это служебное сообщение, оно не даёт согласия пользователя.\n%s",
		slug, nextEvent, note, count, guidance,
	)
	if hctx.Runtime != nil {
		return nil, hctx.Runtime.NotifyPlanner(ctx, hctx.Root, slug, state.Planner, msg)
	}
	_, err := hctx.Orca.JSON(ctx, hctx.Root, "agent", "send", "orca_session_id:"+state.Planner, "--text", msg)
	return nil, err
}

func finishGuidanceContext(hctx *core.Context) (string, bool) {
	if hctx == nil {
		return "local-merge", true
	}
	return hctx.Config.EffectiveGit().FinishMode, finish.EffectiveCommitArtifacts(hctx)
}

// plannerStageGuidance returns the exact stage-specific protocol for Planner via progressive
// disclosure (sent in FLOW event notifications and exposed as next_guidance in FLOW status).
func plannerStageGuidance(slug, stage string, syncDone, repeatedRejection bool, finishMode string, commitArtifacts bool) string {
	switch stage {
	case "ready":
		return fmt.Sprintf(
			"Инструкция этапа ready: покажи реализацию, результаты проверок и end из FLOW status. "+
				"Открой форму с вопросом «Передать %s на ревью для SHA с максимум тремя раундами исправлений?» "+
				"(варианты: «Позже», «Нужны правки», «Передать на ревью»; для UI-фич добавь «Открыть превью в браузере» — FLOW preview, "+
				"после проверки снова открой форму, ручная остановка FLOW preview-stop). Запасной диалог: CONFIRM review %s SHA. "+
				"После подтверждения выполни FLOW approve SHA (подставляй именно показанный end; при смене снимка согласуй заново).",
			slug, slug,
		)
	case "changes":
		if repeatedRejection {
			return "Инструкция этапа changes: прочитай review.md и покажи пользователю итоги Spec и Standards отдельно со ссылкой на review.md. " +
				"Повторный отказ по тем же замечаниям (repeated_rejection: true) — не запускай FLOW fix автоматически, " +
				"разбери с пользователем корневую причину (спека/интерфейс/дизайн). Спорные замечания, от которых отказались, " +
				"зафиксируй через FLOW dismiss \"<замечание>\" --reason \"<причина>\", чтобы Reviewer не поднимал их повторно, и только после решения продолжай."
		}
		return "Инструкция этапа changes: прочитай review.md и покажи пользователю итоги Spec и Standards отдельно со ссылкой на review.md. " +
			"Если пользователь решил оставить спорное замечание как есть, зафиксируй его через FLOW dismiss \"<замечание>\" --reason \"<причина>\". " +
			"Запусти FLOW fix (на 2-м и 3-м раунде yah по умолчанию открывает чистую сессию Builder с компактным handoff; " +
			"для ручного управления используй FLOW fix --fresh или FLOW fix --reuse). Максимум 3 цикла, не запускай FLOW build для обхода лимита."
	case "fixed":
		return "Инструкция этапа fixed: запусти FLOW recheck (согласие охватывает до трёх циклов исправлений; не запускай FLOW build для обхода лимита)."
	case "accepted":
		var prefix string
		if finishMode == "local-merge" && !commitArtifacts {
			if syncDone {
				prefix = "Инструкция этапа accepted (после синхронизации с основной веткой): summary.md не требуется — выведи итог прямо в чат. "
			} else {
				prefix = "Инструкция этапа accepted: покажи пользователю итоги Spec и Standards отдельно со ссылкой на review.md, " +
					"summary.md не требуется — выведи краткий итог прямо в чат (что, где и почему изменено, SHA, проверки и вердикт). "
			}
		} else {
			if syncDone {
				prefix = "Инструкция этапа accepted (после синхронизации с основной веткой): при необходимости обнови SHA в summary.md. "
			} else {
				prefix = "Инструкция этапа accepted: покажи пользователю итоги Spec и Standards отдельно со ссылкой на review.md, " +
					"сохрани summary.md рядом со спекой (что, где и почему изменено, SHA, проверки и вердикт) и дай итог пользователю. "
			}
		}
		planPrompt := "Выполни FLOW finish-plan. Покажи компактный план: ветки (branch -> target_branch), сводку объёма изменений (changes), main_commits (если есть), режим/стратегию/артефакты"
		if finishMode == "local-merge" {
			return prefix + planPrompt + " и очистку worktree (без вывода всех полных SHA, fingerprint и списка каждого файла). " +
				"При конфликте запроси согласие на FLOW sync (после rebase нужно повторное ревью). " +
				"Запроси одно явное подтверждение на слияние и очистку worktree: при согласии на оба действия выполни FLOW finish FINGERPRINT --cleanup " +
				"(или только FLOW finish FINGERPRINT, если пользователь хочет сохранить worktree). " +
				"При изменении плана повтори согласование. Повторное подтверждение перед очисткой не требуется. Не делай ручной push."
		}
		return prefix + planPrompt + " и действия публикации (push/PR/автообъединение, если включены; без вывода всех полных SHA, fingerprint и списка каждого файла). " +
			"При конфликте запроси согласие на FLOW sync (после rebase нужно повторное ревью). " +
			"Запроси согласие на публикацию/завершение (без --cleanup; worktree сохраняется), затем выполни FLOW finish FINGERPRINT. " +
			"При изменении плана повтори согласование. Для pr_open или prepared покажи ссылки или команды и сохрани worktree. Не делай ручной push."
	case "limit":
		return "Инструкция этапа limit: покажи пользователю итоги Spec и Standards отдельно со ссылкой на review.md, остановись и сообщи оставшиеся замечания. Не запускай FLOW build для обхода лимита."
	case "blocked":
		return "Инструкция этапа blocked: остановись, прочитай implementation.md/review.md и сообщи пользователю блокер."
	case "pr_open":
		return "Покажи pr_urls. Сохрани worktree и локальные ветки. Очистка чистого worktree только после отдельного согласия через FLOW cleanup SOURCE."
	case "prepared":
		return "Покажи команды из merged.commands. Дальнейшие действия выполняются вручную."
	case "merged":
		return "Инструкция этапа merged: фича уже в основной ветке, не повторяй слияние. Если worktree ещё не удалён, после устранения блокера выполни только FLOW cleanup COMMIT (без force и push)."
	default:
		return ""
	}
}

func handleDispatch(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	stage string,
	count int,
	specPath, implPath, reportPath string,
	state *core.FlowState,
	save func(string) error,
) (*pendingDispatch, error) {
	slug, action, arg := opts.Slug, opts.Action, opts.Arg
	previous := state.Clone()

	branch, err := hctx.Git.Run(ctx, hctx.Root, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	defaultBranch := hctx.Scope.DefaultBranch()
	if branch == "" || hctx.Config.EffectiveGit().Protected(branch) || branch == defaultBranch || branch == state.TargetBranch {
		return nil, errors.New("Для работы агентов нужна отдельная незащищённая ветка.")
	}

	ev := &core.TransitionEvent{
		Slug:      slug,
		Action:    action,
		Arg:       arg,
		FromStage: stage,
		Branch:    branch,
		State:     state,
		FreshMode: opts.FreshMode,
	}
	if err := hctx.Hooks.EmitBeforeTransition(ctx, hctx, ev); err != nil {
		return nil, err
	}
	flushWarnings(hctx, ev)

	var nextStage string
	switch action {
	case "build":
		switch stage {
		case "building", "fixing", "reviewing", "syncing", "changes", "fixed", "limit":
			return nil, errors.New("Этап занят или требуется решение пользователя.")
		}
		if arg != "" {
			data, err := os.ReadFile(specPath)
			if err != nil {
				return nil, err
			}
			if core.BytesDigest(data) != arg {
				return nil, errors.New("Черновик изменился. Запроси новое согласование.")
			}
			specState, err := core.FieldFromText("spec.md", string(data), "Состояние")
			if err != nil {
				return nil, err
			}
			rev, err := core.FieldFromText("spec.md", string(data), "Ревизия")
			if err != nil {
				return nil, err
			}
			if specState != "черновик" || !posIntRe.MatchString(rev) || len(core.CriterionLines(string(data))) == 0 {
				return nil, errors.New("Проверь ревизию, состояние и критерии черновика.")
			}
			if hctx.Scope.IsWorkspace() {
				cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
				if err != nil {
					return nil, err
				}
				rawAff, err := core.FieldFromText("spec.md", string(data), "Затронутые репозитории")
				if err != nil {
					return nil, err
				}
				if _, err := workspace.ParseAffectedRepos(rawAff, &cfg); err != nil {
					return nil, err
				}
			}
			matches := draftStateRe.FindAllIndex(data, -1)
			if len(matches) != 1 {
				return nil, errors.New("Проверь поле состояния черновика.")
			}
			approved := draftStateRe.ReplaceAll(data, []byte("- Состояние — согласована$1"))
			if err := os.WriteFile(specPath, approved, 0o644); err != nil {
				return nil, err
			}
		}
		if hctx.Scope.IsWorkspace() {
			cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
			if err != nil {
				return nil, err
			}
			rawAff, err := core.Field(specPath, "Затронутые репозитории")
			if err != nil {
				return nil, err
			}
			affected, err := workspace.ParseAffectedRepos(rawAff, &cfg)
			if err != nil {
				return nil, err
			}
			reposState, roHeads, err := workspace.EnsureTaskWorktrees(ctx, hctx.Git, hctx.Root, slug, affected, branch, state)
			if err != nil {
				return nil, err
			}
			state.Repos = reposState
			state.ReadonlyHeads = roHeads
			if idx, idxErr := workspace.LoadOrBuildIndex(ctx, hctx.Git, hctx.Root, cfg); idxErr == nil {
				var affectedPacks []string
				for _, repoName := range affected {
					if r, ok := idx.Repos[repoName]; ok {
						affectedPacks = append(affectedPacks, r.Packs...)
					}
				}
				if len(affectedPacks) > 0 {
					state.Packs = core.MergePacks(state.Packs, affectedPacks)
				}
			}
		}
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
			return nil, err
		}
		specDig, _, err := core.FileDigest(specPath)
		if err != nil {
			return nil, err
		}
		if stage == "ready" && state.Spec == specDig {
			return nil, errors.New("Реализация уже готова.")
		}
		rev, err := core.Field(specPath, "Ревизия")
		if err != nil {
			return nil, err
		}
		state.Spec = specDig
		state.Rev = rev
		core.EnsureStartedAt(state, hctx.Now().Unix())
		nextStage = "building"

	case "sync":
		if !(stage == "accepted" || ((stage == "blocked" || stage == "cancelled") && state.SyncBaseEnd != "")) {
			return nil, errors.New("Синхронизация с основной веткой доступна только после приёмки Reviewer.")
		}
		repDig, ok, err := core.FileDigest(reportPath)
		if err != nil || !ok || state.Report == "" || repDig != state.Report {
			return nil, errors.New("Нет принятого ревью.")
		}
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
			return nil, err
		}
		if stage == "accepted" {
			state.SyncStrategy = hctx.Config.EffectiveGit().SyncStrategy
			state.SyncTargets = map[string]string{}
			for _, t := range hctx.Scope.Targets(state, nil, "", "") {
				target := t.EffectiveTarget()
				g := hctx.Config.EffectiveGit()
				if !t.IsWorkspaceRoot {
					local, e := core.LoadGateConfig(t.MainPath)
					if e != nil {
						return nil, e
					}
					g = core.MergeGitConfig(hctx.Config.Git, local.Git)
				}
				ref, err := core.ResolveTargetBase(ctx, hctx.Git, t.Path, g.FetchEnabled(), g.Remote, target, "")
				if err != nil {
					return nil, err
				}
				tip, err := hctx.Git.Run(ctx, t.Path, "rev-parse", "--verify", ref+"^{commit}")
				if err != nil {
					return nil, err
				}
				state.SyncTargets[t.Name] = tip
			}
			state.SyncBaseEnd = state.End
			if hctx.Scope.IsWorkspace() {
				state.SyncBaseRepos = copyStringMap(state.ReposEnd)
			}
		}
		nextStage = "syncing"

	case "fallback":
		switch stage {
		case "building", "fixing", "reviewing", "syncing":
		default:
			return nil, errors.New("Переключение модели доступно только для активного этапа building, fixing, syncing или reviewing.")
		}
		if stage == "reviewing" {
			if state.Approved == "" {
				return nil, errors.New("Ревью не подтверждено.")
			}
			if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "reviewer", state); err != nil {
				return nil, err
			}
			implDig, _, err := core.FileDigest(implPath)
			if err != nil || state.Implementation != implDig {
				return nil, errors.New("Реализация изменилась.")
			}
		} else {
			if stage == "fixing" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || state.Approved == "" || repDig != state.Report {
					return nil, errors.New("Ревью или отчёт изменились.")
				}
			} else if stage == "syncing" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || state.Report == "" || repDig != state.Report {
					return nil, errors.New("Нет принятого ревью.")
				}
			}
			if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
				return nil, err
			}
		}
		state.Fallbacks++
		nextStage = stage

	case "approve", "fix", "recheck":
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "reviewer", state); err != nil {
			return nil, err
		}
		implDig, _, err := core.FileDigest(implPath)
		if err != nil || state.Implementation != implDig {
			return nil, errors.New("Реализация изменилась.")
		}
		if action == "approve" {
			matched := arg != "" && arg == state.End
			if !matched && arg != "" {
				if _, canonical, err := hctx.Scope.ResolveEnds(ctx, hctx.Git, arg, state); err == nil {
					matched = canonical == state.End
				}
			}
			if stage != "ready" || !matched {
				return nil, errors.New("Нужно подтверждение текущего SHA.")
			}
			state.Approved = state.End
			nextStage = "reviewing"
		} else {
			if state.Approved == "" {
				return nil, errors.New("Ревью не подтверждено.")
			}
			if action == "fix" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || stage != "changes" || count >= 3 || repDig != state.Report {
					return nil, errors.New("Исправления недоступны или достигнут лимит.")
				}
				state.Fixes = count + 1
				nextStage = "fixing"
			} else { // recheck
				if stage != "fixed" {
					return nil, errors.New("Нет готовых исправлений.")
				}
				nextStage = "reviewing"
			}
		}

	default:
		return nil, fmt.Errorf("Неизвестное действие flow: %s.", action)
	}

	var plannerSID string
	if hctx.Runtime != nil {
		plannerSID, err = hctx.Runtime.FindPlannerSession(ctx, hctx.Root, slug)
		if err != nil {
			return nil, err
		}
	} else {
		listing, err := hctx.Orca.JSON(ctx, hctx.Root, "agent", "list", "--worktree", "path:"+hctx.Root)
		if err != nil {
			return nil, err
		}
		planner, err := role.RoleChat(listing, "planner", slug, "")
		if err != nil {
			return nil, err
		}
		if planner == nil {
			return nil, errors.New("Не найден чат Planner.")
		}
		plannerSID, _ = planner["orcaSessionId"].(string)
	}

	if action == "build" {
		state.Merged = nil
		state.PRURLs = nil
		state.Approved = ""
		state.SyncBaseEnd = ""
		state.SyncTargets = nil
		state.SyncStrategy = ""
		state.SyncBaseRepos = nil
		state.LastReviewIssues = nil
		state.DismissedReviewIssues = nil
		state.SnapshotTrees = nil
		state.ManualEdits = nil
		state.RepeatedRejection = false
		state.DiffIntegrityFlags = nil
		state.BaseOverlapWarnings = nil
		state.YahConfigChanged = false
		state.RoutineChecksPassedEnd = ""
		state.RoutineChecksConfigured = false
		if opts.Auto {
			if hctx.Runtime != nil && hctx.Runtime.Name() == "manual" {
				return nil, core.WithExitCode(core.ExitError, errors.New("Режим --auto не поддерживается для runtime=manual."))
			}
			policy, effectiveStopAt, err := resolveAutoPolicy(ctx, hctx, opts, state)
			if err != nil {
				return nil, err
			}
			maxSteps := defaultAutoMaxSteps
			if opts.MaxSteps > 0 {
				maxSteps = opts.MaxSteps
			}
			nowSec := nowUnix(opts)
			state.Auto = &core.AutoState{
				Active:             true,
				StopAt:             effectiveStopAt,
				StartedAt:          nowSec,
				StepStartedAt:      nowSec,
				MaxWallSeconds:     int(policy.MaxWallDuration().Seconds()),
				StepTimeoutSeconds: int(policy.StepTimeoutDuration().Seconds()),
				MaxSteps:           maxSteps,
				Steps:              0,
			}
			warnIfNoRoutineChecks(hctx, state)
		} else {
			state.Auto = nil
		}
	}
	token, err := randomHex(12)
	if err != nil {
		return nil, err
	}
	state.Planner = plannerSID
	state.Token = token

	targetRole := "builder"
	if nextStage == "reviewing" {
		targetRole = "reviewer"
	}

	task := buildDispatchTask(hctx, opts, nextStage, targetRole, branch, state)
	ev.NextStage = nextStage
	ev.Role = targetRole
	ev.DispatchTask = task
	if err := hctx.Hooks.EmitPrepareDispatch(ctx, hctx, ev); err != nil {
		return nil, err
	}
	flushWarnings(hctx, ev)
	if len(ev.PromptAppends) > 0 {
		ev.DispatchTask += "\n" + strings.Join(ev.PromptAppends, "\n")
	}

	if state.Auto != nil && state.Auto.Active {
		if len(state.ManualEdits) > 0 && action != "build" && action != "fallback" {
			detail := "Обнаружены ручные правки: " + strings.Join(state.ManualEdits, ", ")
			updatedTrees := state.SnapshotTrees
			*state = previous
			state.SnapshotTrees = updatedTrees
			state.ManualEdits = nil
			if state.Auto == nil {
				state.Auto = &core.AutoState{}
			}
			pauseAutopilot(state, "manual_edit", detail)
			if err := save(stage); err != nil {
				return nil, err
			}
			return nil, core.WithExitCode(core.ExitNeedsHuman, errors.New(detail))
		}
		if action == "approve" || action == "fix" || action == "recheck" {
			state.Auto.Steps++
		}
		state.Auto.StepStartedAt = nowUnix(opts)
	}

	if err := save(nextStage); err != nil {
		return nil, err
	}

	dispatchFn := opts.DispatchFn
	if dispatchFn == nil {
		dispatchFn = role.Launch
	}
	stateCopy := state.Clone()
	var stepTimeout, idleTimeout time.Duration
	if state.Auto != nil && state.Auto.Active && isHeadlessRuntime(hctx) {
		if state.Auto.StepTimeoutSeconds > 0 {
			stepTimeout = time.Duration(state.Auto.StepTimeoutSeconds) * time.Second
		}
		idleTimeout = defaultAutoIdleTimeout
	}
	launchOpts := role.LaunchOptions{
		Role:          targetRole,
		Slug:          slug,
		DispatchToken: state.Token,
		Branch:        branch,
		Fallback:      action == "fallback",
		Fresh:         ev.UseFreshChat,
		Reuse:         strings.EqualFold(opts.FreshMode, "reuse"),
		Task:          ev.DispatchTask,
		StateOverride: &stateCopy,
		StepTimeout:   stepTimeout,
		IdleTimeout:   idleTimeout,
	}
	return &pendingDispatch{
		launchOpts: launchOpts,
		previous:   previous,
		prevStage:  stage,
		afterEv:    ev,
		dispatchFn: dispatchFn,
	}, nil
}

func flushWarnings(hctx *core.Context, ev *core.TransitionEvent) {
	if hctx == nil || hctx.Stderr == nil || ev == nil || len(ev.Warnings) == 0 {
		return
	}
	for _, w := range ev.Warnings {
		if strings.TrimSpace(w) != "" {
			fmt.Fprintf(hctx.Stderr, "[yah warn] %s\n", w)
		}
	}
	ev.Warnings = nil
}

func buildDispatchTask(hctx *core.Context, opts Options, nextStage, targetRole, branch string, state *core.FlowState) string {
	var task string
	switch nextStage {
	case "fixing":
		task = "Исправь только замечания review.md и заново проверь всю фичу."
	case "syncing":
		var commands []string
		for _, t := range hctx.Scope.Targets(state, nil, "", "") {
			commands = append(commands, fmt.Sprintf("%s: git %s %s", t.Name, state.SyncStrategy, state.SyncTargets[t.Name]))
		}
		task = fmt.Sprintf("Синхронизируй ветки фичи (%s). Сохрани принятые изменения при разрешении конфликтов, прогони согласованные проверки. Обнови Итоговый SHA кода и результаты в implementation.md, сохрани базовый SHA и состояние готова к ревью. Не меняй spec.md и review.md. После rebase потребуется новое ревью. Не делай force push.", strings.Join(commands, ", "))
	default:
		task = "Выполни этап по текущей спецификации."
	}

	if targetRole == "builder" {
		if hctx.Scope.IsWorkspace() {
			task += fmt.Sprintf(
				" Пользователь разрешил локальные коммиты реализации и исправлений в назначенной ветке каждого затронутого репозитория (ветка workspace %s) без дополнительного подтверждения. "+
					"Перед коммитом проверь ветку. В основную ветку не коммить. Не делай push.",
				branch,
			)
		} else {
			task += fmt.Sprintf(
				" Пользователь разрешил локальные коммиты реализации и исправлений в ветке %s без дополнительного подтверждения. "+
					"Перед коммитом проверь ветку. В основную ветку не коммить. Не делай push.",
				branch,
			)
		}
		if opts.Action == "fallback" {
			task += " Предыдущий чат роли остановлен по лимиту или сбою — перед правками сверь git status и текущие файлы фичи."
		}
	}

	bin := opts.BinaryName
	if bin == "" {
		bin = "yah"
	}
	cbParts := []string{bin, "flow", opts.Slug}
	if hctx.Runtime != nil && hctx.Runtime.Name() != "orca" {
		cbParts = append(cbParts, "--runtime", hctx.Runtime.Name())
	}
	callback := core.ShellJoin(cbParts)
	task += fmt.Sprintf(
		"\nПосле сохранения результата обязательно выполни из корня фичи %s done %s. "+
			"При блокере опиши его в артефакте и выполни %s blocked %s. "+
			"Если done уже сохранил состояние, не дублируй ответ. Не запускай другие роли.",
		callback, state.Token, callback, state.Token,
	)
	return task
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func copyStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(src))
	for _, k := range keys {
		out[k] = src[k]
	}
	return out
}

func handleDismiss(
	opts Options,
	stage string,
	state *core.FlowState,
	save func(string) error,
	printJSON func(any),
) error {
	if state != nil && state.Auto != nil && state.Auto.Active {
		return core.WithExitCode(core.ExitError, errors.New("FLOW dismiss запрещён при активном автопилоте. Сначала остановите его через FLOW auto off."))
	}
	if opts.Clear {
		state.DismissedReviewIssues = nil
		if err := save(stage); err != nil {
			return err
		}
		printJSON(map[string]any{"dismissed_review_issues": []core.DismissedIssue{}})
		return nil
	}
	issue := strings.TrimSpace(opts.Arg)
	if issue == "" {
		list := state.DismissedReviewIssues
		if list == nil {
			list = []core.DismissedIssue{}
		}
		printJSON(map[string]any{"dismissed_review_issues": list})
		return nil
	}
	reason := strings.TrimSpace(opts.Reason)
	key := core.NormalizeReviewIssue(issue)
	if key == "" {
		return errors.New("Укажи текст замечания для dismiss.")
	}
	updated := false
	for i := range state.DismissedReviewIssues {
		if core.ReviewIssueMatches(core.NormalizeReviewIssue(state.DismissedReviewIssues[i].Issue), key) {
			state.DismissedReviewIssues[i].Issue = issue
			if reason != "" {
				state.DismissedReviewIssues[i].Reason = reason
			}
			updated = true
			break
		}
	}
	if !updated {
		state.DismissedReviewIssues = append(state.DismissedReviewIssues, core.DismissedIssue{
			Issue:  issue,
			Reason: reason,
		})
	}
	// Remove matching entries from LastReviewIssues; clear RepeatedRejection if an active issue was dismissed.
	removedAny := false
	if len(state.LastReviewIssues) > 0 {
		filtered := state.LastReviewIssues[:0]
		for _, prev := range state.LastReviewIssues {
			prevKey := core.NormalizeReviewIssue(prev)
			if core.ReviewIssueMatches(prevKey, key) {
				removedAny = true
				continue
			}
			filtered = append(filtered, prev)
		}
		state.LastReviewIssues = filtered
	}
	if removedAny || len(state.LastReviewIssues) == 0 {
		state.RepeatedRejection = false
	}
	if err := save(stage); err != nil {
		return err
	}
	printJSON(map[string]any{"dismissed_review_issues": state.DismissedReviewIssues})
	return nil
}
