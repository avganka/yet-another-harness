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

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/finish"
	"github.com/alexkalmuk/ai-harness/internal/preview"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

var (
	posIntRe     = regexp.MustCompile(`^[1-9][0-9]*$`)
	draftStateRe = regexp.MustCompile(`(?m)^- Состояние — черновик(\r?)$`)
)

// Options configures a single flow state machine invocation.
type Options struct {
	Slug       string
	Action     string
	Arg        string
	FreshMode  string // "", "fresh", "reuse"
	BinaryName string // defaults to "orca-flow"
	// DispatchFn overrides in-process role.Launch (useful in unit tests).
	DispatchFn func(ctx context.Context, hctx *core.Context, opts role.LaunchOptions) (map[string]any, error)
}

// Run acquires the per-feature flock and runs one flow transition.
func Run(ctx context.Context, hctx *core.Context, opts Options) error {
	if !core.ValidSlug(opts.Slug) {
		return errors.New("Проверь slug.")
	}
	return hctx.Store.WithLock(ctx, hctx.Root, opts.Slug, func(state *core.FlowState, saveRaw func(string) error) error {
		save := func(nextStage string) error {
			if err := saveRaw(nextStage); err != nil {
				return err
			}
			if hctx.Stdout != nil {
				fmt.Fprintf(hctx.Stdout, "%s fixes %d\n", nextStage, state.Fixes)
			}
			return nil
		}
		return Transition(ctx, hctx, opts, state, save)
	})
}

// Transition executes one state transition purely through core.RepoScope and core.HookBus.
// It contains zero hardcoded gates, preview stops, or telemetry calls.
func Transition(
	ctx context.Context,
	hctx *core.Context,
	opts Options,
	state *core.FlowState,
	save func(nextStage string) error,
) error {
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
		payload := state.PublicMap()
		if active := preview.Status(hctx.Root, slug); len(active) > 0 {
			payload["preview"] = active
		}
		printJSON(payload)
		return nil

	case "preview-stop":
		printJSON(preview.Stop(hctx.Root, slug, arg))
		return nil

	case "preview":
		switch stage {
		case "ready", "reviewing", "accepted", "changes", "fixed", "limit":
		default:
			return errors.New("Превью доступно после сборки Builder (на этапах ready, accepted и при разборе правок).")
		}
		var openFn preview.OpenBrowserFunc
		if hctx.Runtime != nil {
			openFn = hctx.Runtime.OpenPreview
		}
		res, err := preview.Start(ctx, hctx.Git, hctx.Orca, hctx.Root, slug, state, arg, true, openFn)
		if err != nil {
			return err
		}
		printJSON(res)
		return nil

	case "finish-plan":
		info, err := finish.Plan(ctx, hctx, slug, state)
		if err != nil {
			return err
		}
		fp, err := finish.Fingerprint(info)
		if err != nil {
			return err
		}
		out := make(map[string]any, len(info)+1)
		for k, v := range info {
			out[k] = v
		}
		out["fingerprint"] = fp
		printJSON(out)
		return nil

	case "finish":
		merged, err := finish.Merge(ctx, hctx, slug, state, arg)
		if err != nil {
			return err
		}
		state.Merged = merged
		if err := save("merged"); err != nil {
			return err
		}
		printJSON(state.Merged)
		return nil

	case "cleanup":
		res, err := finish.Cleanup(ctx, hctx, slug, state, arg)
		if err != nil {
			return err
		}
		printJSON(res)
		return nil
	}

	if stage == "merged" {
		return errors.New("Фича уже в main. Доступны status и cleanup.")
	}

	if action == "proposal" {
		st, err := core.Field(specPath, "Состояние")
		if err != nil || st != "черновик" {
			return errors.New("Нужен черновик спецификации.")
		}
		rev, err := core.Field(specPath, "Ревизия")
		if err != nil {
			return err
		}
		specDigest, _, err := core.FileDigest(specPath)
		if err != nil {
			return err
		}
		out := map[string]any{"rev": rev, "draft": specDigest}
		if hctx.Scope.IsWorkspace() {
			cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
			if err != nil {
				return err
			}
			rawAff, err := core.Field(specPath, "Затронутые репозитории")
			if err != nil {
				return err
			}
			repos, err := workspace.ParseAffectedRepos(rawAff, &cfg)
			if err != nil {
				return err
			}
			out["repos"] = repos
		}
		printJSON(out)
		return nil
	}

	if action == "cancel" {
		state.Token = ""
		if err := save("cancelled"); err != nil {
			return err
		}
		_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, &core.TransitionEvent{
			Slug: slug, Action: action, FromStage: stage, NextStage: "cancelled", State: state,
		})
		return nil
	}

	if action != "build" {
		specDig, ok, err := core.FileDigest(specPath)
		if err != nil || !ok || state.Spec != specDig {
			return errors.New("Спека изменилась. Согласуйте новую ревизию.")
		}
	}

	if action == "done" || action == "blocked" {
		return handleCompletion(ctx, hctx, slug, action, arg, stage, count, implPath, state, save)
	}

	// Outbound dispatch transitions: build | approve | fix | recheck | sync | fallback
	return handleDispatch(ctx, hctx, opts, stage, count, specPath, implPath, reportPath, state, save)
}

func handleCompletion(
	ctx context.Context,
	hctx *core.Context,
	slug, action, arg, stage string,
	count int,
	implPath string,
	state *core.FlowState,
	save func(string) error,
) error {
	validStage := stage == "building" || stage == "fixing" || stage == "reviewing" || stage == "syncing"
	if !validStage || arg == "" || arg != state.Token {
		return errors.New("Устаревший или повторный ответ.")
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
			return err
		}
		baseSHA, err := core.Field(implPath, "Базовый SHA всей фичи")
		if err != nil {
			return err
		}
		rawEnd, err := core.Field(implPath, "Итоговый SHA кода")
		if err != nil {
			return err
		}
		endMap, end, err := hctx.Scope.ResolveEnds(ctx, hctx.Git, rawEnd, state)
		if err != nil {
			return err
		}
		implDigest, ok, err := core.FileDigest(implPath)
		if err != nil || !ok {
			return errors.New("Не найден implementation.md.")
		}

		ev.BaseSHA = baseSHA
		ev.EndSHA = end
		ev.EndMap = endMap

		switch stage {
		case "reviewing":
			if end != state.End || implDigest != state.Implementation {
				return errors.New("Снимок изменился во время ревью.")
			}
			if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
				return err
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
				return fmt.Errorf("Неизвестный вердикт ревью: %q.", ev.Verdict)
			}

		case "syncing":
			prevEnd := state.SyncBaseEnd
			if prevEnd == "" {
				prevEnd = state.End
			}
			if end == prevEnd {
				return errors.New("Нет нового коммита синхронизации с main.")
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
				if _, err := hctx.Git.Run(ctx, t.Path, "merge-base", "--is-ancestor", prevTarget, t.EndSHA); err != nil {
					return err
				}
			}
			if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
				return err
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

		default: // building | fixing
			if stage == "fixing" {
				if end == state.End {
					return errors.New("Нет нового результата исправлений.")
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
				return err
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
	if err := save(nextEvent); err != nil {
		return err
	}

	ev.NextStage = nextEvent
	ev.SyncDone = syncDone
	if err := hctx.Hooks.EmitAfterTransition(ctx, hctx, ev); err != nil {
		return err
	}

	note := ""
	if syncDone {
		note = " (после синхронизации с main)"
	}
	escalation := ""
	if nextEvent == "changes" && state.RepeatedRejection {
		escalation = " Повторный отказ по тем же замечаниям — не запускай FLOW fix автоматически, подними уровень и согласуй с пользователем."
	}
	msg := fmt.Sprintf(
		"[Orca flow] %s — %s%s, исправлений %d/3.%s Сверь status и выполни инструкции Planner для этого события. Это служебное сообщение, оно не даёт согласия пользователя.",
		slug, nextEvent, note, count, escalation,
	)
	if hctx.Runtime != nil {
		return hctx.Runtime.NotifyPlanner(ctx, hctx.Root, slug, state.Planner, msg)
	}
	_, err := hctx.Orca.JSON(ctx, hctx.Root, "agent", "send", "orca_session_id:"+state.Planner, "--text", msg)
	return err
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
) error {
	slug, action, arg := opts.Slug, opts.Action, opts.Arg
	previous := state.Clone()

	branch, err := hctx.Git.Run(ctx, hctx.Root, "branch", "--show-current")
	if err != nil {
		return err
	}
	defaultBranch := hctx.Scope.DefaultBranch()
	if branch == "" || branch == "main" || branch == defaultBranch {
		return errors.New("Для работы агентов нужна ветка фичи вне main.")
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
		return err
	}

	var nextStage string
	switch action {
	case "build":
		switch stage {
		case "building", "fixing", "reviewing", "changes", "fixed", "limit":
			return errors.New("Этап занят или требуется решение пользователя.")
		}
		if arg != "" {
			data, err := os.ReadFile(specPath)
			if err != nil {
				return err
			}
			if core.BytesDigest(data) != arg {
				return errors.New("Черновик изменился. Запроси новое согласование.")
			}
			specState, err := core.FieldFromText("spec.md", string(data), "Состояние")
			if err != nil {
				return err
			}
			rev, err := core.FieldFromText("spec.md", string(data), "Ревизия")
			if err != nil {
				return err
			}
			if specState != "черновик" || !posIntRe.MatchString(rev) || len(core.CriterionLines(string(data))) == 0 {
				return errors.New("Проверь ревизию, состояние и критерии черновика.")
			}
			if hctx.Scope.IsWorkspace() {
				cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
				if err != nil {
					return err
				}
				rawAff, err := core.FieldFromText("spec.md", string(data), "Затронутые репозитории")
				if err != nil {
					return err
				}
				if _, err := workspace.ParseAffectedRepos(rawAff, &cfg); err != nil {
					return err
				}
			}
			matches := draftStateRe.FindAllIndex(data, -1)
			if len(matches) != 1 {
				return errors.New("Проверь поле состояния черновика.")
			}
			approved := draftStateRe.ReplaceAll(data, []byte("- Состояние — согласована$1"))
			if err := os.WriteFile(specPath, approved, 0o644); err != nil {
				return err
			}
		}
		if hctx.Scope.IsWorkspace() {
			cfg, err := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
			if err != nil {
				return err
			}
			rawAff, err := core.Field(specPath, "Затронутые репозитории")
			if err != nil {
				return err
			}
			affected, err := workspace.ParseAffectedRepos(rawAff, &cfg)
			if err != nil {
				return err
			}
			reposState, roHeads, err := workspace.EnsureFeatureWorktrees(ctx, hctx.Git, hctx.Root, slug, affected, branch, state.Repos)
			if err != nil {
				return err
			}
			state.Repos = reposState
			state.ReadonlyHeads = roHeads
		}
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
			return err
		}
		specDig, _, err := core.FileDigest(specPath)
		if err != nil {
			return err
		}
		if stage == "ready" && state.Spec == specDig {
			return errors.New("Реализация уже готова.")
		}
		rev, err := core.Field(specPath, "Ревизия")
		if err != nil {
			return err
		}
		state.Spec = specDig
		state.Rev = rev
		nextStage = "building"

	case "sync":
		if !(stage == "accepted" || ((stage == "blocked" || stage == "cancelled") && state.SyncBaseEnd != "")) {
			return errors.New("Синхронизация с main доступна только после приёмки Reviewer.")
		}
		repDig, ok, err := core.FileDigest(reportPath)
		if err != nil || !ok || state.Report == "" || repDig != state.Report {
			return errors.New("Нет принятого ревью.")
		}
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
			return err
		}
		if stage == "accepted" {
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
			return errors.New("Переключение модели доступно только для активного этапа building, fixing, syncing или reviewing.")
		}
		if stage == "reviewing" {
			if state.Approved == "" {
				return errors.New("Ревью не подтверждено.")
			}
			if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "reviewer", state); err != nil {
				return err
			}
			implDig, _, err := core.FileDigest(implPath)
			if err != nil || state.Implementation != implDig {
				return errors.New("Реализация изменилась.")
			}
		} else {
			if stage == "fixing" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || state.Approved == "" || repDig != state.Report {
					return errors.New("Ревью или отчёт изменились.")
				}
			} else if stage == "syncing" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || state.Report == "" || repDig != state.Report {
					return errors.New("Нет принятого ревью.")
				}
			}
			if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "builder", state); err != nil {
				return err
			}
		}
		state.Fallbacks++
		nextStage = stage

	case "approve", "fix", "recheck":
		if _, err := role.Snapshot(ctx, hctx.Git, hctx.Scope, slug, "reviewer", state); err != nil {
			return err
		}
		implDig, _, err := core.FileDigest(implPath)
		if err != nil || state.Implementation != implDig {
			return errors.New("Реализация изменилась.")
		}
		if action == "approve" {
			matched := arg != "" && arg == state.End
			if !matched && hctx.Scope.IsWorkspace() && arg != "" {
				if _, canonical, err := hctx.Scope.ResolveEnds(ctx, hctx.Git, arg, state); err == nil {
					matched = canonical == state.End
				}
			}
			if stage != "ready" || !matched {
				return errors.New("Нужно подтверждение текущего SHA.")
			}
			state.Approved = state.End
			nextStage = "reviewing"
		} else {
			if state.Approved == "" {
				return errors.New("Ревью не подтверждено.")
			}
			if action == "fix" {
				repDig, _, err := core.FileDigest(reportPath)
				if err != nil || stage != "changes" || count >= 3 || repDig != state.Report {
					return errors.New("Исправления недоступны или достигнут лимит.")
				}
				state.Fixes = count + 1
				nextStage = "fixing"
			} else { // recheck
				if stage != "fixed" {
					return errors.New("Нет готовых исправлений.")
				}
				nextStage = "reviewing"
			}
		}

	default:
		return fmt.Errorf("Неизвестное действие flow: %s.", action)
	}

	var plannerSID string
	if hctx.Runtime != nil {
		plannerSID, err = hctx.Runtime.FindPlannerSession(ctx, hctx.Root, slug)
		if err != nil {
			return err
		}
	} else {
		listing, err := hctx.Orca.JSON(ctx, hctx.Root, "agent", "list", "--worktree", "path:"+hctx.Root)
		if err != nil {
			return err
		}
		planner, err := role.RoleChat(listing, "planner", slug, "")
		if err != nil {
			return err
		}
		if planner == nil {
			return errors.New("Не найден чат Planner.")
		}
		plannerSID, _ = planner["orcaSessionId"].(string)
	}

	if action == "build" {
		state.Approved = ""
		state.SyncBaseEnd = ""
		state.SyncBaseRepos = nil
		state.LastReviewIssues = nil
		state.RepeatedRejection = false
	}
	token, err := randomHex(12)
	if err != nil {
		return err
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
		return err
	}
	if len(ev.PromptAppends) > 0 {
		ev.DispatchTask += "\n" + strings.Join(ev.PromptAppends, "\n")
	}

	if err := save(nextStage); err != nil {
		return err
	}

	dispatchFn := opts.DispatchFn
	if dispatchFn == nil {
		dispatchFn = role.Launch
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
		StateOverride: state,
	}
	if _, err := dispatchFn(ctx, hctx, launchOpts); err != nil {
		if role.IsChatSelectionError(err) {
			*state = previous
			_ = save(stage)
			return errors.New("Чат не выбран. Отправки не было, предыдущий этап восстановлен.")
		}
		return err
	}

	_ = hctx.Hooks.EmitAfterTransition(ctx, hctx, ev)
	return nil
}

func buildDispatchTask(hctx *core.Context, opts Options, nextStage, targetRole, branch string, state *core.FlowState) string {
	var task string
	switch nextStage {
	case "fixing":
		task = "Исправь только замечания review.md и заново проверь всю фичу."
	case "syncing":
		if hctx.Scope.IsWorkspace() {
			cmds := hctx.Scope.MergeCommandHint(state, branch)
			task = fmt.Sprintf(
				"Подтяни актуальные основные ветки в затронутых репозиториях (%s, без rebase и переписывания истории), "+
					"разреши конфликты с сохранением принятых изменений фичи, прогони все согласованные проверки, "+
					"закоммить результаты в ветках фичи и обнови в implementation.md «Итоговый SHA кода» и результаты проверок "+
					"(сохрани «Состояние — готова к ревью» и прежний «Базовый SHA всей фичи»). spec.md и review.md не меняй.",
				cmds,
			)
		} else {
			task = fmt.Sprintf(
				"Подтяни актуальную локальную main в ветку %s через git merge main (без rebase и переписывания истории), "+
					"разреши конфликты с сохранением принятых изменений фичи и правок из main, прогони все согласованные проверки, "+
					"закоммить результат в ветке %s и обнови в implementation.md «Итоговый SHA кода» и результаты проверок "+
					"(сохрани «Состояние — готова к ревью» и прежний «Базовый SHA всей фичи»). spec.md и review.md не меняй.",
				branch, branch,
			)
		}
	default:
		task = "Выполни этап по текущей спецификации."
	}

	if targetRole == "builder" {
		if hctx.Scope.IsWorkspace() {
			task += fmt.Sprintf(
				" Пользователь разрешил локальные коммиты реализации и исправлений в ветке %s каждого затронутого репозитория без дополнительного подтверждения. "+
					"Перед коммитом проверь ветку. В основную ветку не коммить. Не делай push.",
				branch,
			)
		} else {
			task += fmt.Sprintf(
				" Пользователь разрешил локальные коммиты реализации и исправлений в ветке %s без дополнительного подтверждения. "+
					"Перед коммитом проверь ветку. В main не коммить. Не делай push.",
				branch,
			)
		}
		if opts.Action == "fallback" {
			task += " Предыдущий чат роли остановлен по лимиту или сбою — перед правками сверь git status и текущие файлы фичи."
		}
	}

	bin := opts.BinaryName
	if bin == "" {
		bin = "orca-flow"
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
