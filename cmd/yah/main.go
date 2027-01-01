package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"yah/internal/agentrt"
	"yah/internal/ask"
	"yah/internal/core"
	"yah/internal/dump"
	"yah/internal/flow"
	"yah/internal/guardrails"
	"yah/internal/installer"
	"yah/internal/plugins"
	"yah/internal/preview"
	"yah/internal/role"
	"yah/internal/templates"
	"yah/internal/updater"
	"yah/internal/usage"
	"yah/internal/wizard"
	"yah/internal/workspace"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

type exitCodeError struct {
	code int
	msg  string
}

func (e exitCodeError) Error() string { return e.msg }

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		return 0
	}
	ctx := context.Background()
	sub := args[0]
	rest := args[1:]

	var err error
	switch sub {
	case "version", "--version":
		if commit != "none" && date != "unknown" {
			fmt.Printf("yah %s (%s, %s)\n", version, commit, date)
		} else {
			fmt.Println("yah " + version)
		}
		return 0
	case "install":
		err = cmdInstall(ctx, rest)
	case "sync":
		err = cmdSync(ctx, rest)
	case "update":
		err = cmdUpdate(ctx, rest)
	case "migrate":
		err = cmdMigrate(ctx, rest)
	case "workspace":
		err = cmdWorkspace(ctx, rest)
	case "gates":
		err = cmdGates(ctx, rest)
	case "ext":
		err = cmdExt(ctx, rest)
	case "doc":
		err = cmdDoc(rest, os.Stdout)
	case "info":
		err = cmdInfo(ctx, rest)
	case "usage":
		err = cmdUsage(ctx, rest)
	case "dump":
		err = cmdDump(ctx, rest)
	case "council":
		err = cmdCouncil(ctx, rest)
	case "flow":
		err = cmdFlow(ctx, rest)
	case "role":
		err = cmdRole(ctx, rest)
	case "worktree":
		err = cmdWorktree(ctx, rest)
	case "preview":
		err = cmdPreview(ctx, rest)
	case "ask":
		err = cmdAsk(ctx, rest)
	default:
		fmt.Fprintf(os.Stderr, "Неизвестная подкоманда: %s\n", sub)
		printUsage()
		return 2
	}

	if err != nil {
		var coreEC core.ExitCodeError
		if errors.As(err, &coreEC) {
			if msg := coreEC.Error(); msg != "" {
				fmt.Fprintln(os.Stderr, msg)
			}
			return coreEC.Code
		}
		var ec exitCodeError
		if errors.As(err, &ec) {
			if ec.msg != "" {
				fmt.Fprintln(os.Stderr, ec.msg)
			}
			return ec.code
		}
		fmt.Fprintln(os.Stderr, err.Error())
		if role.IsChatSelectionError(err) {
			return role.ChatSelectionFailed
		}
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Print(`yah — единый Go-движок Yet Another Harness (YAH)

Проект и обновления:
  yah install [target] [флаги]             Установить и настроить харнесс (интерактивно в TTY или --yes)
  yah sync [target] [флаги]                Синхронизировать файлы и хуки проекта с текущим yah
  yah update [--check] [--version TAG]     Обновить бинарник yah из GitHub Releases
  yah migrate [target]                     Перенести существующий/чужой харнесс (через агента)
  yah workspace <подкоманда>               Multi-repo контейнер и поиск по сервисам

Инструменты и диагностика:
  yah gates install-hooks | check | slop   Git-гардрейлы и проверки качества
  yah ext list|actions|schema|call|doctor|trust|secrets
                                           Внешние коннекторы и их секреты
  yah doc <name>                          Встроенная инструкция роли или процесса
  yah info [runtime|models|config|git]         Окружение, рантаймы, модели и схема .yah.json
  yah usage [<slug>] [--all] [--json]      Статистика токенов и cache hit
  yah dump <slug> [--with-artifacts]       Диагностический .tar.gz архив задачи
  yah council [--slug <slug>] [--file ...] Независимый консилиум моделей (read-only)
  yah version                              Версия yah

Движок (для агентов и скриптов):
  yah flow <slug> <action> [arg]           Стейт-машина фичи (FLOW)
  yah role <role> <slug> [флаги]           Запуск роли (researcher|planner|builder|reviewer)
  yah worktree <repo> <slug> [флаги]       Создание/поиск worktree фичи
  yah preview start|stop|status|serve      Локальный dev-сервер и превью
  yah ask [--confirm ...]                  Системный диалог подтверждения
`)
}

// hasHelpFlag reports whether -h or --help appears before any "--" separator.
func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

// buildHarnessContext is the Composition Root wiring Git, Orca, Runtime, RepoScope, Config, StateStore, and all DI plugins.
func buildHarnessContext(ctx context.Context, root, runtimeFlag string) (*core.Context, error) {
	return buildHarnessContextWithOptions(ctx, root, runtimeFlag, true)
}

func buildHarnessContextWithOptions(ctx context.Context, root, runtimeFlag string, needRuntime bool) (*core.Context, error) {
	git := core.NewExecGitRunner()
	orca := core.NewExecOrcaClient()
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	var rt core.Runtime
	if needRuntime {
		rt, err = agentrt.Resolve(ctx, git, orca, root, runtimeFlag, cfg.Runtime)
		if err != nil {
			return nil, err
		}
	}
	var scope core.RepoScope
	if workspace.IsWorkspace(root) {
		wsCfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return nil, err
		}
		scope = workspace.NewWorkspaceRepoScope(root, wsCfg)
	} else {
		scope = core.NewSingleRepoScope(root, cfg.EffectiveGit().DefaultBranch)
	}
	store := core.NewFileStateStore(git)
	hctx := core.NewContext(root, git, orca, scope, store, cfg)
	hctx.Runtime = rt
	hctx.Version = version
	hctx.UsageSnapshot = func(c context.Context, r, slug string) any {
		rep, uerr := usage.Collect(c, git, r, usage.Options{Slug: slug})
		if uerr != nil || rep.Total.IsZero() {
			return nil
		}
		return rep.ToMetricsSnapshot()
	}
	if err := plugins.RegisterAll(hctx, templates.ReadDoc); err != nil {
		return nil, err
	}
	return hctx, nil
}

func gitTopLevel(ctx context.Context) (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	git := core.NewExecGitRunner()
	top, err := git.Run(ctx, wd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		return resolved, nil
	}
	return top, nil
}

func cmdDump(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah dump <slug> [--with-artifacts] [-o|--output <path>]")
		return nil
	}
	var (
		positional    []string
		withArtifacts bool
		outputPath    string
	)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--with-artifacts":
			withArtifacts = true
		case "-o", "--output":
			if i+1 >= len(args) {
				return errors.New("-o/--output требует путь.")
			}
			outputPath = args[i+1]
			i++
		default:
			if strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("Неизвестный флаг: %s", args[i])
			}
			positional = append(positional, args[i])
		}
	}
	if len(positional) != 1 {
		return errors.New("Использование: yah dump <slug> [--with-artifacts] [-o|--output <path>]")
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	git := core.NewExecGitRunner()
	store := core.NewFileStateStore(git)
	res, err := dump.Create(ctx, git, store, dump.Options{
		Root:          root,
		Slug:          positional[0],
		OutputPath:    outputPath,
		WithArtifacts: withArtifacts,
	})
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))
	return nil
}

func cmdUsage(ctx context.Context, args []string) error {
	var (
		positional []string
		allFlag    bool
		jsonFlag   bool
		wtPath     string
	)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			fmt.Println("Использование: yah usage [<slug>] [--all] [--worktree <path>] [--json]")
			return nil
		case "--all":
			allFlag = true
		case "--json":
			jsonFlag = true
		case "--worktree":
			if i+1 >= len(args) {
				return errors.New("--worktree требует путь.")
			}
			wtPath = args[i+1]
			i++
		default:
			if strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("Неизвестный флаг: %s", args[i])
			}
			positional = append(positional, args[i])
		}
	}
	if len(positional) > 1 || (allFlag && len(positional) > 0) {
		return errors.New("Использование: yah usage [<slug>] [--all] [--worktree <path>] [--json]")
	}

	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	git := core.NewExecGitRunner()

	if allFlag {
		summaries, err := usage.LoadMetricsSummaries(ctx, git, root)
		if err != nil {
			return err
		}
		if jsonFlag {
			if summaries == nil {
				summaries = []usage.TaskSummary{}
			}
			encoded, err := json.MarshalIndent(summaries, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(encoded))
			return nil
		}
		fmt.Print(usage.FormatAllSummaries(summaries))
		return nil
	}

	slug := ""
	if len(positional) == 1 {
		slug = positional[0]
	}
	rep, err := usage.Collect(ctx, git, root, usage.Options{
		Slug:       slug,
		Worktree:   wtPath,
		YahVersion: version,
	})
	if err != nil {
		return err
	}
	if jsonFlag {
		encoded, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(encoded))
		return nil
	}
	fmt.Print(usage.FormatReport(rep))
	return nil
}

func cmdFlow(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah flow [<slug>] <action> [arg] [--reorient] [--auto] [--until accepted|draft-pr|finish] [--max-wall-time 30m] [--step-timeout 15m] [--max-steps 8] [--draft] [--cleanup] [--fresh|--reuse] [--reason ...] [--clear] [--runtime auto|orca|opencode|codex|claude|manual]")
		return nil
	}
	// Parse flexible order: flags may appear anywhere.
	var positional []string
	freshMode := ""
	runtimeFlag := ""
	reasonFlag := ""
	clearFlag := false
	autoFlag := false
	untilFlag := ""
	maxWallFlag := ""
	stepTimeoutFlag := ""
	maxStepsFlag := 0
	draftFlag := false
	cleanupFlag := false
	reorientFlag := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--fresh":
			freshMode = "fresh"
		case "--reuse":
			freshMode = "reuse"
		case "--clear":
			clearFlag = true
		case "--auto":
			autoFlag = true
		case "--draft":
			draftFlag = true
		case "--cleanup":
			cleanupFlag = true
		case "--reorient":
			reorientFlag = true
		case "--until":
			if i+1 >= len(args) {
				return errors.New("--until требует значение.")
			}
			untilFlag = args[i+1]
			i++
		case "--max-wall-time":
			if i+1 >= len(args) {
				return errors.New("--max-wall-time требует значение.")
			}
			maxWallFlag = args[i+1]
			i++
		case "--step-timeout":
			if i+1 >= len(args) {
				return errors.New("--step-timeout требует значение.")
			}
			stepTimeoutFlag = args[i+1]
			i++
		case "--max-steps":
			if i+1 >= len(args) {
				return errors.New("--max-steps требует целое число.")
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				return fmt.Errorf("некорректное значение --max-steps: %q (ожидается положительное целое число)", args[i+1])
			}
			maxStepsFlag = n
			i++
		case "--reason":
			if i+1 >= len(args) {
				return errors.New("--reason требует значение.")
			}
			reasonFlag = args[i+1]
			i++
		case "--runtime":
			if i+1 >= len(args) {
				return errors.New("--runtime требует значение.")
			}
			runtimeFlag = args[i+1]
			i++
		default:
			positional = append(positional, args[i])
		}
	}
	var slug, action, arg string
	if len(positional) == 1 && positional[0] == "status" && reorientFlag {
		action = "status"
	} else if len(positional) >= 2 && len(positional) <= 3 {
		slug = positional[0]
		action = positional[1]
		if len(positional) == 3 {
			arg = positional[2]
		}
	} else {
		return errors.New("Использование: yah flow [<slug>] <action> [arg] [--reorient] [--auto] [--until ...] [--max-wall-time ...] [--step-timeout ...] [--max-steps ...] [--draft] [--fresh|--reuse] [--reason ...] [--clear] [--cleanup] [--runtime ...]")
	}
	if reorientFlag && action != "status" {
		return errors.New("Флаг --reorient поддерживается только для action=status.")
	}
	if cleanupFlag && action != "finish" {
		return errors.New("Флаг --cleanup поддерживается только для action=finish.")
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	if reorientFlag && slug == "" {
		resolved, err := flow.ResolveActiveSlug(ctx, core.NewExecGitRunner(), root)
		if err != nil {
			return err
		}
		if resolved == "" {
			return nil
		}
		slug = resolved
	}
	hctx, err := buildHarnessContextWithOptions(ctx, root, runtimeFlag, !reorientFlag)
	if err != nil {
		return err
	}
	return flow.Run(ctx, hctx, flow.Options{
		Slug:        slug,
		Action:      action,
		Arg:         arg,
		Reason:      reasonFlag,
		Clear:       clearFlag,
		FreshMode:   freshMode,
		BinaryName:  "yah",
		Auto:        autoFlag,
		Until:       untilFlag,
		MaxWallTime: maxWallFlag,
		StepTimeout: stepTimeoutFlag,
		MaxSteps:    maxStepsFlag,
		Draft:       draftFlag,
		Cleanup:     cleanupFlag,
		Reorient:    reorientFlag,
	})
}

func validateFeatureBranch(g core.GitConfig, slug, branchName, ticket string) error {
	candidate := branchName
	if candidate == "" {
		candidate = g.RenderBranchName(slug, ticket)
	}
	if g.Protected(candidate) {
		return fmt.Errorf("ветка %s защищена", candidate)
	}
	if err := plugins.CheckBranchPolicy(candidate, ticket, g, ""); err != nil {
		return err
	}

	return nil
}

func cmdRole(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah role <researcher|planner|builder|reviewer> <slug> [--dispatch TOK] [--base REF] [--branch NAME] [--ticket ID] [--type KEY] [--target [repo=]branch] [--pack PACKS] [--research SLUG] [--quick] [--no-worktree] [--cleanup] [--fallback] [--fresh|--reuse] [--runtime ...]")
		return nil
	}
	var sel core.TaskSelection
	var (
		dispatchToken string
		baseRef       string
		ticket        string
		packs         []string
		branchName    string
		researchSlug  string
		runtimeFlag   string
		quick         bool
		noWorktree    bool
		cleanup       bool
		fallback      bool
		fresh         bool
		reuse         bool
		positional    []string
	)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dispatch":
			if i+1 >= len(args) {
				return errors.New("--dispatch требует значение.")
			}
			dispatchToken = args[i+1]
			i++
		case "--base":
			if i+1 >= len(args) {
				return errors.New("--base требует значение.")
			}
			baseRef = args[i+1]
			i++
		case "--type", "--target":
			if err := consumeTaskFlag(&sel, args, &i); err != nil {
				return err
			}
		case "--ticket":
			if i+1 >= len(args) {
				return errors.New("--ticket требует ID")
			}
			ticket = args[i+1]
			i++
		case "--pack":
			if i+1 >= len(args) {
				return errors.New("--pack требует значение (например, backend или backend,frontend).")
			}
			packs = append(packs, args[i+1])
			i++
		case "--branch":
			if i+1 >= len(args) {
				return errors.New("--branch требует значение.")
			}
			branchName = args[i+1]
			i++
		case "--research":
			if i+1 >= len(args) {
				return errors.New("--research требует значение.")
			}
			researchSlug = args[i+1]
			i++
		case "--runtime":
			if i+1 >= len(args) {
				return errors.New("--runtime требует значение.")
			}
			runtimeFlag = args[i+1]
			i++
		case "--quick":
			quick = true
		case "--no-worktree":
			noWorktree = true
		case "--cleanup":
			cleanup = true
		case "--fallback":
			fallback = true
		case "--fresh":
			fresh = true
		case "--reuse":
			reuse = true
		default:
			positional = append(positional, args[i])
		}
	}
	if len(positional) != 2 {
		return errors.New("Использование: yah role <researcher|planner|builder|reviewer> <slug> [флаги]")
	}
	roleName, slug := positional[0], positional[1]
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	hctx, err := buildHarnessContext(ctx, root, runtimeFlag)
	if err != nil {
		return err
	}
	if cleanup {
		if roleName != "researcher" {
			return errors.New("--cleanup доступен только Researcher.")
		}
		res, err := role.CleanupResearchWorktree(ctx, hctx.Git, hctx.Orca, hctx.Runtime, root, slug)
		if err != nil {
			return err
		}
		encoded, _ := json.Marshal(res)
		fmt.Println(string(encoded))
		return nil
	}

	if roleName == "planner" {
		if !noWorktree {
			if err := sel.HydrateExisting(ctx, hctx.Git, hctx.Store, root, slug, &branchName, &ticket); err != nil {
				return err
			}
		}
		g := hctx.Config.EffectiveGit()
		if err := workspace.ResolveSelection(ctx, hctx.Git, root, g, &sel); err != nil {
			return err
		}
		key := sel.WorkType
		if key == "" {
			key = g.DefaultType()
		}
		if err := validateFeatureBranch(g.ForTask(key), slug, branchName, ticket); err != nil {
			return err
		}
	}
	task := ""
	if stat, err := os.Stdin.Stat(); err == nil && (stat.Mode()&os.ModeCharDevice) == 0 {
		if raw, err := io.ReadAll(os.Stdin); err == nil {
			task = strings.TrimSpace(string(raw))
		}
	}
	_, err = role.Launch(ctx, hctx, role.LaunchOptions{
		Role: roleName, Selection: sel,
		Slug:          slug,
		DispatchToken: dispatchToken,
		Base:          baseRef,
		Branch:        branchName,
		Ticket:        ticket,
		Packs:         packs,
		ResearchSlug:  researchSlug,
		Quick:         quick,
		NoWorktree:    noWorktree,
		Fallback:      fallback,
		Fresh:         fresh,
		Reuse:         reuse,
		Task:          task,
	})
	return err
}

func cmdWorktree(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah worktree <repository> <slug> [--base REF] [--branch NAME] [--ticket ID] [--type KEY] [--target [repo=]branch] [--existing] [--activate] [--runtime ...]")
		return nil
	}
	var sel core.TaskSelection
	var (
		baseRef     string
		ticket      string
		branchName  string
		runtimeFlag string
		existing    bool
		activate    bool
		positional  []string
	)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--base":
			if i+1 >= len(args) {
				return errors.New("--base требует значение.")
			}
			baseRef = args[i+1]
			i++
		case "--type", "--target":
			if err := consumeTaskFlag(&sel, args, &i); err != nil {
				return err
			}
		case "--ticket":
			if i+1 >= len(args) {
				return errors.New("--ticket требует ID")
			}
			ticket = args[i+1]
			i++
		case "--branch":
			if i+1 >= len(args) {
				return errors.New("--branch требует значение.")
			}
			branchName = args[i+1]
			i++
		case "--runtime":
			if i+1 >= len(args) {
				return errors.New("--runtime требует значение.")
			}
			runtimeFlag = args[i+1]
			i++
		case "--existing":
			existing = true
		case "--activate":
			activate = true
		default:
			positional = append(positional, args[i])
		}
	}
	if len(positional) != 2 {
		return errors.New("Использование: yah worktree <repository> <slug> [--base REF] [--branch NAME] [--ticket ID] [--type KEY] [--target [repo=]branch] [--existing] [--activate] [--runtime ...]")
	}
	git := core.NewExecGitRunner()
	orca := core.NewExecOrcaClient()
	cfg, err := core.LoadGateConfig(positional[0])
	if err != nil {
		return err
	}
	g := cfg.EffectiveGit()
	rt, err := agentrt.Resolve(ctx, git, orca, positional[0], runtimeFlag, cfg.Runtime)
	if err != nil {
		return err
	}
	store := core.NewFileStateStore(git)
	if err := sel.HydrateExisting(ctx, git, store, positional[0], positional[1], &branchName, &ticket); err != nil {
		return err
	}
	if err := workspace.ResolveSelection(ctx, git, positional[0], g, &sel); err != nil {
		return err
	}
	g = g.ForTask(sel.WorkType)
	if err := validateFeatureBranch(g, positional[1], branchName, ticket); err != nil {
		return err
	}

	wtInfo, err := rt.PrepareWorktree(ctx, core.WorktreeRequest{
		Repository:        positional[0],
		Slug:              positional[1],
		Base:              baseRef,
		Branch:            branchName,
		Ticket:            ticket,
		BranchTemplate:    g.BranchTemplate,
		TargetBranch:      sel.TargetBranch,
		FetchBeforeBranch: g.FetchEnabled(),
		Remote:            g.Remote,
		Existing:          existing,
		Activate:          activate,
		DefaultBranchFn: func(r string) (string, error) {
			if workspace.IsWorkspace(r) {
				cfg, err := workspace.LoadConfig(ctx, git, r)
				if err == nil {
					return cfg.DefaultBranch, nil
				}
			}
			return g.DefaultBranch, nil
		},
	})
	if err != nil {
		return fmt.Errorf("Не удалось подготовить worktree — %w", err)
	}
	if err := sel.Remember(ctx, store, wtInfo.Path, positional[1], ticket); err != nil {
		return err
	}
	payload := wtInfo.ToMap()
	if sel.TargetBranch != "" {
		payload["target_branch"] = sel.TargetBranch
		payload["work_type"] = sel.WorkType
	}
	if workspace.IsWorkspace(wtInfo.Path) {
		mounted, err := workspace.PrepareReadonly(ctx, git, wtInfo.Path, os.Stderr)
		if err != nil {
			return fmt.Errorf("Не удалось подготовить worktree — %w", err)
		}
		payload["workspace"] = true
		payload["repos"] = mounted
	}
	encoded, _ := json.Marshal(payload)
	fmt.Println(string(encoded))
	return nil
}

func cmdGates(ctx context.Context, args []string) error {
	const usage = `Использование:
  yah gates install-hooks [--only-current]   Установить/обновить bash git-гардрейлы (автоматически обновляет устаревшие # orca-git-guardrail)
  yah gates check [base] [end]               Проверить git-политику, секреты и routine_checks (по умолчанию base=HEAD, end=HEAD)
  yah gates slop (<files...> | --code [--base <ref>] [paths...] | learn | rules)  Проверить тексты/Go-код на AI-slop и вести правила проекта (.yah/slop.json)`
	if len(args) == 0 {
		fmt.Println(usage)
		return nil
	}
	if args[0] == "slop" {
		return runGatesSlop(args[1:])
	}
	if hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	git := core.NewExecGitRunner()
	switch args[0] {
	case "install-hooks":
		onlyCurrent := false
		for _, a := range args[1:] {
			if a == "--only-current" {
				onlyCurrent = true
			}
		}
		var res any
		if !onlyCurrent && workspace.IsWorkspace(root) {
			res, err = workspace.InstallWorkspaceGuardrails(ctx, git, root)
		} else {
			res, err = guardrails.Install(ctx, git, root, nil)
		}
		if err != nil {
			return err
		}
		encoded, _ := json.Marshal(res)
		fmt.Println(string(encoded))
		return nil

	case "check":
		baseSHA := "HEAD"
		endSHA := "HEAD"
		if len(args) >= 2 {
			baseSHA = args[1]
		}
		if len(args) >= 3 {
			endSHA = args[2]
		}
		if err := plugins.CheckConfigGuard(ctx, git, root, baseSHA, endSHA); err != nil {
			return plugins.EnsureResultFail(err, "config-guard")
		}
		if err := plugins.CheckGitPolicy(ctx, git, root, baseSHA, endSHA); err != nil {
			return plugins.EnsureResultFail(err, "git-policy")
		}
		if err := plugins.CheckSecrets(ctx, git, root, baseSHA, endSHA); err != nil {
			return plugins.EnsureResultFail(err, "secrets")
		}
		if baseSHA != endSHA {
			if err := plugins.CheckCodeSlop(ctx, git, root, baseSHA, endSHA); err != nil {
				return plugins.EnsureResultFail(err, "code-slop")
			}
		}
		if err := plugins.CheckProjectGateWithStderr(ctx, root, nil, 120, os.Stderr); err != nil {
			return plugins.EnsureResultFail(err, "routine-checks")
		}
		fmt.Println(plugins.FormatGateVerdict(true, nil, nil, 0))
		return nil
	default:
		return fmt.Errorf("Неизвестная команда gates: %s", args[0])
	}
}

func cmdWorkspace(ctx context.Context, args []string) error {
	const usage = `Использование: yah workspace <подкоманда> [аргументы]

Подкоманды:
  init [dir] [--overwrite]                                   Инициализировать workspace.json
  register <path> [--name N] [--default-branch B] [--kind K] [--domain D] [--summary S] [--with-hooks]
  register --from-dir <dir> [--domain D] [--with-hooks]      Пакетная регистрация репозиториев
  unregister <name> [--remove-hooks]                         Отвязать репозиторий
  sync                                                       Перегенерировать docs/workspace-services.md и индекс
  list | status                                              Показать сервисы workspace
  find [query] [--domain D] [--kind K] [--lang L] [--tag T] [--limit N] [--json]
  info <repo...> [--with-deps] [--json]                      Детальный профиль сервисов
  grep <pattern> [флаги]                                     Поиск по чистой ветке сервисов
  read <repo>:<path> [флаги]                                 Чтение файла по чистой ветке
  ls <repo> [dir]                                            Список файлов сервиса
  fetch [--domain D] [--repo R]                              Обновить origin/* без правки checkout
  mount <repo...> [--fetch]                                  Примонтировать read-only worktree
  migrate <path> [--name N] [--default-branch B] [--kind K] [--with-hooks] [--keep-artifacts] [--dry-run]`
	if len(args) == 0 || hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}
	git := core.NewExecGitRunner()
	sub := args[0]
	rest := args[1:]

	if sub == "init" {
		fs := flag.NewFlagSet("workspace init", flag.ContinueOnError)
		overwrite := fs.Bool("overwrite", false, "")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		target := "."
		if fs.NArg() > 0 {
			target = fs.Arg(0)
		}
		cfgFile, payload, created, err := workspace.InitWorkspaceFile(target, *overwrite)
		if err != nil {
			return err
		}
		added, err := workspace.EnsureGitignore(target)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(map[string]any{
			"config":          cfgFile,
			"created":         created,
			"repos":           payload["repos"],
			"gitignore_added": added,
		}, "", "  ")
		fmt.Println(string(encoded))
		return nil
	}

	root, err := gitTopLevel(ctx)
	if err != nil {
		root, _ = os.Getwd()
	}

	switch sub {
	case "register", "add":
		var name, branch, kind, domain, summary, fromDir string
		var paths []string
		var withHooks bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--name":
				i++
				if i < len(rest) {
					name = rest[i]
				}
			case "--default-branch":
				i++
				if i < len(rest) {
					branch = rest[i]
				}
			case "--kind":
				i++
				if i < len(rest) {
					kind = rest[i]
				}
			case "--domain":
				i++
				if i < len(rest) {
					domain = rest[i]
				}
			case "--summary":
				i++
				if i < len(rest) {
					summary = rest[i]
				}
			case "--from-dir":
				i++
				if i < len(rest) {
					fromDir = rest[i]
				}
			case "--with-hooks":
				withHooks = true
			default:
				paths = append(paths, rest[i])
			}
		}
		if fromDir != "" {
			discovered, err := workspace.DiscoverGitReposInDir(ctx, git, fromDir)
			if err != nil {
				return err
			}
			paths = append(paths, discovered...)
		}
		if len(paths) == 0 {
			return errors.New("Использование: yah workspace register <path...> [--from-dir DIR] [--name NAME] [--default-branch BRANCH] [--kind KIND] [--domain DOMAIN] [--summary TEXT] [--with-hooks]")
		}
		if len(paths) > 1 || fromDir != "" {
			res, err := workspace.AddReposBulk(ctx, git, root, paths, workspace.AddRepoOptions{
				DefaultBranch: branch, Kind: kind, Domain: domain, WithHooks: withHooks,
			})
			if err != nil {
				return err
			}
			encoded, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(encoded))
			return nil
		}
		res, err := workspace.AddRepo(ctx, git, root, paths[0], workspace.AddRepoOptions{
			Name: name, DefaultBranch: branch, Kind: kind, Domain: domain, Summary: summary, WithHooks: withHooks,
		})
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "unregister", "remove":
		var name string
		var removeHooks bool
		for _, a := range rest {
			if a == "--remove-hooks" {
				removeHooks = true
			} else if name == "" {
				name = a
			}
		}
		if name == "" {
			return errors.New("Использование: yah workspace unregister <name> [--remove-hooks]")
		}
		res, err := workspace.RemoveRepo(ctx, git, root, name, removeHooks)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "sync":
		res, err := workspace.SyncWorkspace(ctx, git, root)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "list", "status":
		res, err := workspace.ListRepos(ctx, git, root, sub == "status")
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "find":
		var domain, kind, lang, tag string
		var queryParts []string
		limit := 15
		asJSON := false
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--domain":
				i++
				if i < len(rest) {
					domain = rest[i]
				}
			case "--kind":
				i++
				if i < len(rest) {
					kind = rest[i]
				}
			case "--lang":
				i++
				if i < len(rest) {
					lang = rest[i]
				}
			case "--tag":
				i++
				if i < len(rest) {
					tag = rest[i]
				}
			case "--limit":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						limit = n
					}
				}
			case "--json":
				asJSON = true
			default:
				queryParts = append(queryParts, rest[i])
			}
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		idx, err := workspace.LoadOrBuildIndex(ctx, git, root, cfg)
		if err != nil {
			return err
		}
		res := workspace.FindRepos(idx, workspace.FindOptions{
			Query:  strings.Join(queryParts, " "),
			Domain: domain,
			Kind:   kind,
			Lang:   lang,
			Tag:    tag,
			Limit:  limit,
		})
		if asJSON {
			encoded, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(encoded))
		} else {
			fmt.Println(workspace.FormatFindText(res))
		}
		return nil

	case "info":
		var names []string
		withDeps := false
		asJSON := false
		for _, a := range rest {
			switch a {
			case "--with-deps":
				withDeps = true
			case "--json":
				asJSON = true
			default:
				names = append(names, a)
			}
		}
		if len(names) == 0 {
			return errors.New("Использование: yah workspace info <repo1> [repo2...] [--with-deps] [--json]")
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		idx, err := workspace.LoadOrBuildIndex(ctx, git, root, cfg)
		if err != nil {
			return err
		}
		details, err := workspace.InspectRepos(idx, root, cfg, names, withDeps)
		if err != nil {
			return err
		}
		remote := "origin"
		if gateCfg, gerr := core.LoadGateConfig(root); gerr == nil {
			remote = gateCfg.EffectiveGit().Remote
		}
		workspace.EnrichRepoDetails(ctx, git, remote, details)
		if asJSON {
			encoded, _ := json.MarshalIndent(details, "", "  ")
			fmt.Println(string(encoded))
		} else {
			fmt.Println(workspace.FormatInfoText(details))
		}
		return nil

	case "grep":
		var domain, kind, lang string
		var reposList []string
		var patternParts []string
		countOnly, filesOnly, ignoreCase, fixedStrings, asJSON := false, false, false, false, false
		limit, perRepoLimit := 50, 10
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--domain":
				i++
				if i < len(rest) {
					domain = rest[i]
				}
			case "--kind":
				i++
				if i < len(rest) {
					kind = rest[i]
				}
			case "--lang":
				i++
				if i < len(rest) {
					lang = rest[i]
				}
			case "--repo", "--repos":
				i++
				if i < len(rest) {
					for _, part := range strings.Split(rest[i], ",") {
						if trimmed := strings.TrimSpace(part); trimmed != "" {
							reposList = append(reposList, trimmed)
						}
					}
				}
			case "--count", "-c":
				countOnly = true
			case "--files-only", "-l":
				filesOnly = true
			case "--ignore-case", "-i":
				ignoreCase = true
			case "--fixed-strings", "-F":
				fixedStrings = true
			case "--limit":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						limit = n
					}
				}
			case "--per-repo":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						perRepoLimit = n
					}
				}
			case "--json":
				asJSON = true
			default:
				patternParts = append(patternParts, rest[i])
			}
		}
		pattern := strings.Join(patternParts, " ")
		if strings.TrimSpace(pattern) == "" {
			return errors.New("Использование: yah workspace grep <pattern> [--domain D] [--kind K] [--lang L] [--repo r1,r2] [--count|--files-only] [-i] [-F] [--limit N] [--json]")
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		idx, err := workspace.LoadOrBuildIndex(ctx, git, root, cfg)
		if err != nil {
			return err
		}
		remote := "origin"
		if gateCfg, gerr := core.LoadGateConfig(root); gerr == nil {
			remote = gateCfg.EffectiveGit().Remote
		}
		res, err := workspace.GrepWorkspace(ctx, git, root, cfg, idx, workspace.GrepOptions{
			Pattern:      pattern,
			Repos:        reposList,
			Domain:       domain,
			Kind:         kind,
			Lang:         lang,
			Remote:       remote,
			CountOnly:    countOnly,
			FilesOnly:    filesOnly,
			IgnoreCase:   ignoreCase,
			FixedStrings: fixedStrings,
			Limit:        limit,
			PerRepoLimit: perRepoLimit,
		})
		if err != nil {
			return err
		}
		if asJSON {
			encoded, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(encoded))
		} else {
			fmt.Println(workspace.FormatGrepText(res, countOnly, filesOnly))
		}
		return nil

	case "read":
		var spec, repoArg, pathArg, ref string
		var startLine, endLine int
		asJSON := false
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--ref":
				i++
				if i < len(rest) {
					ref = rest[i]
				}
			case "--start":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						startLine = n
					}
				}
			case "--end":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						endLine = n
					}
				}
			case "--json":
				asJSON = true
			default:
				if spec == "" {
					spec = rest[i]
				} else if pathArg == "" {
					pathArg = rest[i]
				}
			}
		}
		if spec == "" {
			return errors.New("Использование: yah workspace read <repo>:<path> [--ref R] [--start L] [--end L] [--json]")
		}
		if pathArg != "" {
			repoArg = spec
		} else {
			var perr error
			repoArg, pathArg, perr = workspace.ParseRepoPathSpec(spec)
			if perr != nil {
				return perr
			}
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		remote := "origin"
		if gateCfg, gerr := core.LoadGateConfig(root); gerr == nil {
			remote = gateCfg.EffectiveGit().Remote
		}
		res, err := workspace.ReadRepoFile(ctx, git, root, cfg, workspace.ReadFileOptions{
			Repo:      repoArg,
			RelPath:   pathArg,
			Ref:       ref,
			Remote:    remote,
			StartLine: startLine,
			EndLine:   endLine,
		})
		if err != nil {
			return err
		}
		if asJSON {
			encoded, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(encoded))
		} else {
			fmt.Println(workspace.FormatReadFileText(res))
		}
		return nil

	case "ls":
		var repoArg, subdir, ref string
		recursive, asJSON := false, false
		limit := 200
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--ref":
				i++
				if i < len(rest) {
					ref = rest[i]
				}
			case "-r", "--recursive":
				recursive = true
			case "--limit":
				i++
				if i < len(rest) {
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						limit = n
					}
				}
			case "--json":
				asJSON = true
			default:
				if repoArg == "" {
					repoArg = rest[i]
				} else if subdir == "" {
					subdir = rest[i]
				}
			}
		}
		if repoArg == "" {
			return errors.New("Использование: yah workspace ls <repo> [subdir] [--ref R] [-r|--recursive] [--limit N] [--json]")
		}
		if idx := strings.Index(repoArg, ":"); idx > 0 && subdir == "" {
			subdir = repoArg[idx+1:]
			repoArg = repoArg[:idx]
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		remote := "origin"
		if gateCfg, gerr := core.LoadGateConfig(root); gerr == nil {
			remote = gateCfg.EffectiveGit().Remote
		}
		res, err := workspace.ListRepoTree(ctx, git, cfg, workspace.ListTreeOptions{
			Repo:      repoArg,
			Subdir:    subdir,
			Ref:       ref,
			Remote:    remote,
			Recursive: recursive,
			Limit:     limit,
		})
		if err != nil {
			return err
		}
		if asJSON {
			encoded, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(encoded))
		} else {
			fmt.Println(workspace.FormatListTreeText(res))
		}
		return nil

	case "fetch":
		var reposList []string
		var domain, kind, remote string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--domain":
				i++
				if i < len(rest) {
					domain = rest[i]
				}
			case "--kind":
				i++
				if i < len(rest) {
					kind = rest[i]
				}
			case "--remote":
				i++
				if i < len(rest) {
					remote = rest[i]
				}
			case "--json":
				// always outputs structured JSON
			default:
				reposList = append(reposList, rest[i])
			}
		}
		cfg, err := workspace.LoadConfig(ctx, git, root)
		if err != nil {
			return err
		}
		if remote == "" {
			if gateCfg, gerr := core.LoadGateConfig(root); gerr == nil {
				remote = gateCfg.EffectiveGit().Remote
			}
		}
		idx, err := workspace.LoadOrBuildIndex(ctx, git, root, cfg)
		if err != nil {
			return err
		}
		res, err := workspace.FetchRepos(ctx, git, cfg, idx, workspace.FetchOptions{
			Repos:  reposList,
			Domain: domain,
			Kind:   kind,
			Remote: remote,
		})
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "mount":
		var mountNames []string
		var fetchFlag bool
		var remote string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--fetch":
				fetchFlag = true
			case "--remote":
				i++
				if i < len(rest) {
					remote = rest[i]
				}
			default:
				mountNames = append(mountNames, rest[i])
			}
		}
		if len(mountNames) == 0 {
			return errors.New("Использование: yah workspace mount <repo1> [repo2...] [--fetch] [--remote origin]")
		}
		mounted, err := workspace.MountReadonlyWithOptions(ctx, git, root, mountNames, workspace.MountOptions{
			Fetch:  fetchFlag,
			Remote: remote,
		}, os.Stderr)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(mounted, "", "  ")
		fmt.Println(string(encoded))
		return nil

	case "migrate":
		var pathArg, name, branch, kind, wsRoot string
		var withHooks, keepArtifacts, dryRun bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--name":
				i++
				if i < len(rest) {
					name = rest[i]
				}
			case "--default-branch":
				i++
				if i < len(rest) {
					branch = rest[i]
				}
			case "--kind":
				i++
				if i < len(rest) {
					kind = rest[i]
				}
			case "--workspace-root":
				i++
				if i < len(rest) {
					wsRoot = rest[i]
				}
			case "--with-hooks":
				withHooks = true
			case "--keep-artifacts":
				keepArtifacts = true
			case "--dry-run":
				dryRun = true
			default:
				if pathArg == "" {
					pathArg = rest[i]
				}
			}
		}
		if pathArg == "" {
			return errors.New("Использование: yah workspace migrate <path> [флаги]")
		}
		if wsRoot == "" {
			wsRoot = root
		}
		prevHashes := templates.PreviousHashes()
		if !dryRun && !workspace.IsWorkspace(wsRoot) {
			if _, err := workspace.MigrateSingleRepo(ctx, git, wsRoot, pathArg, workspace.MigrateOptions{
				Name:          name,
				DefaultBranch: branch,
				Kind:          kind,
				KeepArtifacts: keepArtifacts,
				DryRun:        true,
				KnownHashes:   prevHashes,
			}); err != nil {
				return err
			}
			if err := installer.Run(ctx, git, installer.Options{
				Target:        wsRoot,
				WorkspaceMode: true,
				WithHooks:     withHooks,
				NoCommit:      true,
				Stdout:        os.Stderr,
				Stderr:        os.Stderr,
			}); err != nil {
				return err
			}
		}
		res, err := workspace.MigrateSingleRepo(ctx, git, wsRoot, pathArg, workspace.MigrateOptions{
			Name:          name,
			DefaultBranch: branch,
			Kind:          kind,
			WithHooks:     withHooks,
			KeepArtifacts: keepArtifacts,
			DryRun:        dryRun,
			KnownHashes:   prevHashes,
		})
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(encoded))
		return nil

	default:
		return fmt.Errorf("Неизвестная команда workspace: %s", sub)
	}
}

func cmdPreview(ctx context.Context, args []string) error {
	if len(args) == 0 || hasHelpFlag(args) {
		fmt.Println("Использование: yah preview start|stop|status <slug> [service] [--no-browser] [--runtime ...] | serve [--port 8080] [--dir .]")
		return nil
	}
	sub := args[0]
	rest := args[1:]

	if sub == "serve" {
		fs := flag.NewFlagSet("preview serve", flag.ContinueOnError)
		port := fs.Int("port", 8080, "")
		dir := fs.String("dir", ".", "")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return preview.ServeStatic(*dir, *port)
	}

	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	slug := ""
	service := ""
	runtimeFlag := ""
	noBrowser := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--no-browser" {
			noBrowser = true
		} else if a == "--runtime" {
			if i+1 >= len(rest) {
				return errors.New("--runtime требует значение.")
			}
			runtimeFlag = rest[i+1]
			i++
		} else if slug == "" {
			slug = a
		} else if service == "" {
			service = a
		}
	}
	if slug == "" {
		return errors.New("Укажи slug фичи.")
	}
	switch sub {
	case "start":
		git := core.NewExecGitRunner()
		orca := core.NewExecOrcaClient()
		cfg, _ := core.LoadGateConfig(root)
		rt, err := agentrt.Resolve(ctx, git, orca, root, runtimeFlag, cfg.Runtime)
		if err != nil {
			return err
		}
		store := core.NewFileStateStore(git)
		stPath, _ := store.StatePath(ctx, root, slug)
		st, _ := store.Load(stPath)
		res, err := preview.Start(ctx, git, orca, root, slug, &st, service, !noBrowser, rt.OpenPreview)
		if err != nil {
			return err
		}
		encoded, _ := json.Marshal(res)
		fmt.Println(string(encoded))
		return nil
	case "stop":
		res := preview.Stop(root, slug, service)
		encoded, _ := json.Marshal(res)
		fmt.Println(string(encoded))
		return nil
	case "status":
		res := preview.Status(root, slug)
		encoded, _ := json.Marshal(res)
		fmt.Println(string(encoded))
		return nil
	default:
		return fmt.Errorf("Неизвестная команда preview: %s", sub)
	}
}

func cmdAsk(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah ask [--confirm spec|review|sync|finish] <slug> <rev> | yah ask -- <вопрос> <вариант1> <вариант2> [вариант3]")
		return nil
	}
	confirmStage := ""
	var positional []string
	afterSep := false
	for i := 0; i < len(args); i++ {
		if !afterSep && args[i] == "--" {
			afterSep = true
			continue
		}
		if !afterSep && args[i] == "--confirm" {
			if i+1 >= len(args) {
				return errors.New("--confirm требует этап (spec|review|sync|finish).")
			}
			confirmStage = args[i+1]
			i++
			continue
		}
		positional = append(positional, args[i])
	}

	var answer string
	var err error
	if confirmStage != "" {
		if len(positional) != 2 {
			return errors.New("Для подтверждения нужны slug и ревизия или SHA.")
		}
		answer, err = ask.Confirm(ctx, nil, confirmStage, positional[0], positional[1])
	} else {
		if len(positional) < 3 || len(positional) > 4 {
			return errors.New("Нужны вопрос и два или три варианта.")
		}
		answer, err = ask.Question(ctx, nil, positional[0], positional[1:])
	}
	if err != nil {
		return err
	}
	var out any = answer
	if answer == "" {
		out = nil
	}
	encoded, _ := json.Marshal(map[string]any{"answer": out})
	fmt.Println(string(encoded))
	return nil
}

func cmdMigrate(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println(`yah migrate [target] — обсудить перенос харнесса в чате.
В терминале откроется помощник. Уточните пожелания и подтвердите план прямо в разговоре.
В уже открытом чате после установки вызовите $migrate.

Параметры: --from ПАПКА, --runtime ИМЯ, --workspace, --config-only.
Для автоматизации: --plan выводит JSON без записи, --apply FINGERPRINT применяет план.`)
		return nil
	}
	var runtime string
	var plan bool
	var opts installer.MigrationOptions
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--plan":
			plan = true
		case "--workspace":
			opts.Workspace = true
		case "--config-only":
			opts.ConfigOnly = true
		case "--prompt":
			opts.Prompt = true
		case "--from", "--apply", "--runtime":
			i++
			if i >= len(args) || args[i] == "" || strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("%s требует значение", a)
			}
			switch a {
			case "--runtime":
				runtime = args[i]
			case "--from":
				opts.From = args[i]
			case "--apply":
				opts.Apply = args[i]
			}
		default:
			if strings.HasPrefix(a, "-") || opts.Target != "" {
				return fmt.Errorf("Неизвестный аргумент migrate: %s", a)
			}
			opts.Target = a
		}
	}
	if plan && (opts.Apply != "" || opts.Prompt) {
		return errors.New("--plan несовместим с --apply и --prompt")
	}
	if plan || opts.Prompt || opts.Apply != "" || (runtime == "" && !interactiveTerminal()) {
		return installer.Migrate(opts, os.Stdout)
	}
	return migrationChat(ctx, opts, runtime)
}

func interactiveTerminal() bool {
	for _, file := range []*os.File{os.Stdin, os.Stdout} {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func migrationChat(ctx context.Context, opts installer.MigrationOptions, runtime string) error {
	// Validate the same paths and options as --plan before launching a client.
	if err := installer.Migrate(opts, io.Discard); err != nil {
		return err
	}
	root := core.ResolveClean(opts.Target)
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}
	rt, err := agentrt.Resolve(ctx, nil, nil, root, runtime, cfg.Runtime)
	if err != nil {
		return err
	}
	// The agent will run in target, which may differ from the calling directory.
	// Only async Orca chats outlive `go run`, so persist ephemeral `go-build`
	// binaries into a cache path without overwriting the user's installed binary.
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if rt.Name() == "orca" {
		exe = persistEphemeralBin(exe, defaultEphemeralCacheBinPath())
	}
	args := []string{exe, "migrate", "--prompt"}
	if opts.From != "" {
		args = append(args, "--from", core.ResolveClean(opts.From))
	}
	if opts.Workspace {
		args = append(args, "--workspace")
	}
	if opts.ConfigOnly {
		args = append(args, "--config-only")
	}
	prompt := "Помоги перенести харнесс проекта в yah и донастроить недостающие части нового FLOW. Сначала изучи проект и обсуди со мной план. До моего согласия ничего не меняй. Для начала выполни в каталоге проекта команду и следуй инструкции из её вывода:\n" + core.ShellJoin(args)
	return agentrt.OpenConversation(ctx, rt, root, cfg, "Миграция · "+filepath.Base(root), prompt)
}

func defaultEphemeralCacheBinPath() string {
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "yah", "yah")
	}
	if custom := strings.TrimSpace(os.Getenv("YAH_BIN")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin", "yah")
}

func persistEphemeralBin(exe, dst string) string {
	base := filepath.Base(exe)
	if dst == "" || (base != "yah" && base != "yah.exe") {
		return exe
	}
	cleanExe := core.ResolveClean(exe)
	if !strings.Contains(cleanExe, "go-build") {
		return exe
	}
	inTemp := false
	for _, dir := range []string{os.TempDir(), os.Getenv("GOTMPDIR")} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		resolved := core.ResolveClean(dir)
		if strings.HasPrefix(cleanExe, resolved+string(filepath.Separator)) {
			inTemp = true
			break
		}
	}
	if !inTemp {
		return exe
	}
	data, err := os.ReadFile(cleanExe)
	if err != nil {
		return exe
	}
	if err := core.WriteFileAtomic(dst, data, 0o755); err != nil {
		return exe
	}
	return dst
}

func cmdInstall(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Print(`Использование: yah install [target] [флаги]

Устанавливает и настраивает харнесс в проекте.
В интерактивном терминале запускает компактный мастер настройки (в т.ч. с --no-commit / --workspace);
с -y/--yes, --dry-run, --with-hooks, --with-claude-hook или вне TTY работает неинтерактивно.

Флаги:
  -y, --yes                         Не запрашивать интерактивный ввод (для скриптов и агентов)
  --workspace                       Инициализировать multi-repo контейнер (workspace.json)
  --with-hooks                      Установить/обновить git-гардрейлы
  --with-claude-hook                Подключить SessionStart хук (yah flow status --reorient) в .claude/settings.json
  --dry-run                         Показать план без записи
  --no-commit                       Не создавать автоматический коммит
`)
		return nil
	}
	var opts installer.Options
	nonInteractiveFlag := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--git-flow" || strings.HasPrefix(arg, "--git-flow="):
			return errors.New("Флаг --git-flow удалён. Схема веток настраивается в интерактивном `yah install` / `yah sync` или через `git.branches` в `.yah.json` (см. `yah info git`).")
		case arg == "-y" || arg == "--yes":
			nonInteractiveFlag = true
		case arg == "--dry-run":
			opts.DryRun = true
			nonInteractiveFlag = true
		case arg == "--with-hooks":
			opts.WithHooks = true
			nonInteractiveFlag = true
		case arg == "--with-claude-hook":
			opts.WithClaudeHook = true
			nonInteractiveFlag = true
		case arg == "--workspace":
			opts.WorkspaceMode = true
		case arg == "--no-commit":
			opts.NoCommit = true
		case arg == "--register" || arg == "--unregister" || arg == "--migrate-from" || arg == "--sync" || arg == "--list" || arg == "--status":
			sub := strings.TrimPrefix(arg, "--")
			if sub == "migrate-from" {
				sub = "migrate"
			}
			return fmt.Errorf("Флаг %s перенесён в `yah workspace %s`.", arg, sub)
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("Неизвестный параметр: %s", arg)
			}
			if opts.Target != "" {
				return errors.New("Укажи только одну папку проекта.")
			}
			opts.Target = arg
		}
	}
	if !nonInteractiveFlag && interactiveTerminal() {
		_, err := wizard.Run(ctx, wizard.Options{
			Target:        opts.Target,
			WorkspaceMode: opts.WorkspaceMode,
			NoCommit:      opts.NoCommit,
		})
		return err
	}
	return installer.Run(ctx, core.NewExecGitRunner(), opts)
}

func cmdSync(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Print(`Использование: yah sync [путь-к-проекту] [флаги]

Синхронизирует файлы, конфигурацию и установленные хуки харнесса в проекте (или multi-repo workspace) с текущей версией yah.
Multi-repo режим и наличие хуков определяются автоматически.

Флаги:
  -y, --yes                         Пропустить интерактивный мастер обновления конфигурации
  --dry-run                         Показать план изменений без записи
  --no-commit                       Не создавать автоматический коммит
`)
		return nil
	}
	opts := installer.SyncOptions{
		SkipHints: true,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-y", "--yes":
			opts.Yes = true
		case "--dry-run":
			opts.DryRun = true
		case "--no-commit":
			opts.NoCommit = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("Неизвестный параметр: %s", arg)
			}
			if opts.Target != "" {
				return errors.New("Укажи только одну папку проекта.")
			}
			opts.Target = arg
		}
	}
	git := core.NewExecGitRunner()
	rep, err := installer.SyncWithReport(ctx, git, opts)
	if err != nil {
		return err
	}
	if !opts.DryRun && !opts.Yes && interactiveTerminal() && len(rep.PendingSteps) > 0 {
		upRep, err := wizard.RunSyncUpgrade(ctx, wizard.SyncUpgradeOptions{
			Target: rep.Target,
			Git:    git,
		})
		if err != nil {
			return err
		}
		if len(upRep.RootTouched) > 0 {
			installer.CommitSyncFiles(ctx, git, rep.Target, opts.NoCommit, "chore(harness): upgrade .yah.json config", os.Stdout, os.Stderr, upRep.RootTouched)
		}
		rep.PendingSteps = nil
		rep.SkippedSteps = upRep.SkippedSteps
		rep.ServiceGitReminders = append(rep.ServiceGitReminders, upRep.ServiceGitReminders...)
		rep.Hints = append(rep.Hints, upRep.Hints...)
		rep.Warnings = append(rep.Warnings, upRep.Warnings...)
	}
	installer.PrintSyncSummary(ctx, git, rep, os.Stdout)
	return nil
}

func cmdUpdate(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Print(`Использование: yah update [флаги]

Обновляет бинарник yah до последнего (или указанного) релиза из GitHub Releases.
Опционально использует YAH_REPO, YAH_GITHUB_TOKEN / GH_TOKEN / GITHUB_TOKEN или gh auth token.

Флаги:
  --check             Только проверить наличие новой версии, не обновлять
  --version TAG       Установить конкретную версию (например, v0.1.0)
  --force             Переустановить даже если версия совпадает
`)
		return nil
	}
	opts := updater.Options{
		CurrentVersion: version,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--check":
			opts.CheckOnly = true
		case "--force":
			opts.Force = true
		case "--version":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return errors.New("Флаг --version требует значение (например, v0.1.0).")
			}
			opts.TargetVersion = args[i+1]
			i++
		default:
			return fmt.Errorf("Неизвестный параметр: %s", arg)
		}
	}
	_, err := updater.Run(ctx, opts)
	return err
}

func cmdInfo(ctx context.Context, args []string) error {
	const usage = `Использование: yah info [подкоманда] [флаги]

Без подкоманды выводит сводку окружения и текущего проекта.

Подкоманды:
  runtime [--runtime auto|orca|opencode|codex|claude|manual]   Активный рантайм и Capabilities
  models [--runtime auto|orca|opencode|codex|claude]           Доступные модели на машине
  git [--json]                                                 Роли и активные ветки
  config [--schema] [--json] [ключ...]                         Выборочное чтение .yah.json или схемы`
	if len(args) > 0 {
		switch args[0] {
		case "runtime":
			return cmdInfoRuntime(ctx, args[1:])
		case "models":
			return cmdInfoModels(ctx, args[1:])
		case "git":
			return infoGit(ctx, args[1:])
		case "config":
			return cmdInfoConfig(ctx, args[1:])
		}
	}
	if hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}
	if len(args) > 0 {
		return fmt.Errorf("Неизвестная подкоманда info: %s\n%s", args[0], usage)
	}
	git := core.NewExecGitRunner()
	orca := core.NewExecOrcaClient()
	root, cfg := resolveInfoRoot(ctx)
	rtName := "manual"
	if rt, rerr := agentrt.Resolve(ctx, git, orca, root, "", cfg.Runtime); rerr == nil && rt != nil {
		rtName = rt.Name()
	}
	_, cfgErr := os.Stat(filepath.Join(root, ".yah.json"))
	_, hooksInstalled := guardrails.HooksInstalledNoGit(root)
	encoded, _ := json.MarshalIndent(map[string]any{
		"version":         version,
		"root":            root,
		"workspace":       workspace.IsWorkspace(root),
		"has_config":      cfgErr == nil,
		"hooks_installed": hooksInstalled,
		"runtime":         rtName,
	}, "", "  ")
	fmt.Println(string(encoded))
	return nil
}

func resolveInfoRoot(ctx context.Context) (string, core.GateConfig) {
	root, err := gitTopLevel(ctx)
	if err != nil {
		root, _ = os.Getwd()
	}
	cfg, _ := core.LoadGateConfig(root)
	return root, cfg
}

func cmdInfoConfig(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println(`Использование: yah info config [--schema] [--json] [ключ...]

Без аргументов и флагов выводит полную JSON-схему .yah.json с отступами.
С ключами выводит только запрошенные эффективные значения конфигурации:
  yah info config <ключ...> [--json]
  yah info config --schema [ключ...]`)
		return nil
	}
	var schemaMode, jsonMode bool
	var keys []string
	for _, arg := range args {
		switch arg {
		case "--schema":
			schemaMode = true
		case "--json":
			jsonMode = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("Неизвестный параметр info config: %s", arg)
			}
			keys = append(keys, arg)
		}
	}

	if schemaMode {
		res, err := core.QueryConfigSchema(keys...)
		if err != nil {
			return err
		}
		return encodeCompactJSON(os.Stdout, res)
	}

	if len(keys) == 0 {
		if jsonMode {
			return errors.New("Для --json укажите хотя бы один ключ или --schema")
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(core.ConfigSchema())
	}

	root, err := gitTopLevel(ctx)
	if err != nil {
		root, _ = os.Getwd()
	}
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}

	type configItem struct {
		key string
		val any
		set bool
	}
	items := make([]configItem, 0, len(keys))
	for _, k := range keys {
		val, set, err := core.QueryConfig(cfg, k)
		if err != nil {
			return err
		}
		items = append(items, configItem{key: k, val: val, set: set})
	}

	if jsonMode {
		out := make(map[string]any, len(items))
		for _, it := range items {
			out[it.key] = it.val
		}
		return encodeCompactJSON(os.Stdout, out)
	}

	if len(items) == 1 {
		it := items[0]
		if !it.set {
			return nil
		}
		if isConfigScalar(it.val) {
			_, err := fmt.Fprintln(os.Stdout, it.val)
			return err
		}
		return encodeCompactJSON(os.Stdout, it.val)
	}

	for _, it := range items {
		if !it.set {
			fmt.Fprintf(os.Stdout, "%s=\n", it.key)
			continue
		}
		formatted, err := formatMultiConfigVal(it.val)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stdout, "%s=%s\n", it.key, formatted)
	}
	return nil
}

func isConfigScalar(v any) bool {
	switch v.(type) {
	case string, bool, int, int64, float64:
		return true
	default:
		return false
	}
}

func formatMultiConfigVal(v any) (string, error) {
	if s, ok := v.(string); ok {
		if !strings.ContainsAny(s, "\r\n") {
			return s, nil
		}
		return marshalCompactJSONString(s)
	}
	if isConfigScalar(v) {
		return fmt.Sprint(v), nil
	}
	return marshalCompactJSONString(v)
}

func encodeCompactJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func marshalCompactJSONString(v any) (string, error) {
	var buf bytes.Buffer
	if err := encodeCompactJSON(&buf, v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func resolveInfoRuntimeContext(ctx context.Context, args []string) (root, runtimeFlag string, cfg core.GateConfig, err error) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--runtime" {
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return "", "", cfg, errors.New("Флаг --runtime требует значение.")
			}
			runtimeFlag = args[i+1]
			i++
			continue
		}
		return "", "", cfg, fmt.Errorf("Неизвестный параметр: %s", args[i])
	}
	root, cfg = resolveInfoRoot(ctx)
	return root, runtimeFlag, cfg, nil
}

func cmdInfoRuntime(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah info runtime [--runtime auto|orca|opencode|codex|claude|manual]")
		return nil
	}
	root, runtimeFlag, cfg, err := resolveInfoRuntimeContext(ctx, args)
	if err != nil {
		return err
	}
	rows, active, err := agentrt.InspectRuntimes(ctx, core.NewExecGitRunner(), core.NewExecOrcaClient(), root, runtimeFlag, cfg.Runtime)
	if err != nil {
		return err
	}
	encoded, _ := json.MarshalIndent(map[string]any{
		"active":   active,
		"runtimes": rows,
	}, "", "  ")
	fmt.Println(string(encoded))
	return nil
}

func cmdInfoModels(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah info models [--runtime auto|orca|opencode|codex|claude]")
		return nil
	}
	root, runtimeFlag, cfg, err := resolveInfoRuntimeContext(ctx, args)
	if err != nil {
		return err
	}
	rt, err := agentrt.Resolve(ctx, core.NewExecGitRunner(), core.NewExecOrcaClient(), root, runtimeFlag, cfg.Runtime)
	if err != nil {
		return err
	}
	models, source := agentrt.DiscoverModels(ctx, core.NewExecOrcaClient(), rt.Name())
	encoded, _ := json.MarshalIndent(map[string]any{
		"runtime": rt.Name(),
		"source":  source,
		"count":   len(models),
		"models":  models,
	}, "", "  ")
	fmt.Println(string(encoded))
	return nil
}

func consumeTaskFlag(sel *core.TaskSelection, args []string, idx *int) error {
	flag := args[*idx]
	if *idx+1 >= len(args) {
		return fmt.Errorf("%s требует значение", flag)
	}
	*idx++
	return parseTaskFlag(sel, flag, args[*idx])
}

func parseTaskFlag(sel *core.TaskSelection, flag, value string) error {
	if value == "" || strings.HasPrefix(value, "--") {
		return fmt.Errorf("%s требует значение", flag)
	}
	if flag == "--type" {
		sel.WorkType = value
		return nil
	}
	if name, target, ok := strings.Cut(value, "="); ok {
		if name == "" || target == "" {
			return errors.New("ожидается --target repo=branch")
		}
		if sel.RepoTargets == nil {
			sel.RepoTargets = map[string]string{}
		}
		sel.RepoTargets[name] = target
	} else {
		sel.TargetBranch = value
	}
	return nil
}

func infoGit(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah info git [--json]")
		return nil
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "--json" {
		return errors.New("yah info git [--json]")
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}
	g := cfg.EffectiveGit()
	active, err := g.ActiveBranches(ctx, core.NewExecGitRunner(), root)
	if err != nil {
		return err
	}
	merged, err := g.MergedBranches(ctx, core.NewExecGitRunner(), root, active)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"branches":           g.Branches,
			"default_branch":     g.DefaultBranch,
			"protected_branches": g.GuardedBranches(),
			"active":             active,
			"merged":             merged,
			"default_type":       g.DefaultType(),
		})
	}
	fmt.Printf("Основная ветка %s · %s\nЗащищены %s\n", g.DefaultBranch, g.FinishMode, strings.Join(g.GuardedBranches(), ", "))
	for _, k := range g.BranchKeys() {
		b := g.Branches[k]
		desc := b.Name(k)
		if b.Into != "" {
			desc += " → " + b.Into
		}
		if b.From != "" {
			desc += " от " + b.From
		}
		if len(b.MergeTo) > 0 {
			desc += " → " + strings.Join(b.MergeTo, ",")
		}
		if len(b.Backport) > 0 {
			desc += " backport " + strings.Join(b.Backport, ",")
		}
		if k == g.DefaultType() {
			desc += " (default)"
		}
		var labels []string
		for _, br := range active[k] {
			if dsts := merged[k][br]; len(dsts) > 0 {
				labels = append(labels, fmt.Sprintf("%s (уже в %s)", br, strings.Join(dsts, ", ")))
			} else {
				labels = append(labels, br)
			}
		}
		fmt.Printf("%s  %s  [%s]\n", k, desc, strings.Join(labels, ", "))
	}
	return nil
}

func isValidDocSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func cmdDoc(args []string, out io.Writer) error {
	if hasHelpFlag(args) {
		fmt.Fprintln(out, "yah doc <orchestrator|planner|builder|reviewer|researcher|roles|skill|skill/ref|packs/pack>")
		return nil
	}
	if len(args) != 1 || args[0] == "" || strings.Contains(args[0], "\\") {
		return errors.New("yah doc <name|skill/ref|packs/pack>")
	}
	parts := strings.Split(args[0], "/")
	if len(parts) > 2 {
		return errors.New("yah doc <name|skill/ref|packs/pack>")
	}
	for _, p := range parts {
		if !isValidDocSegment(p) {
			return fmt.Errorf("недопустимый путь документа %q", args[0])
		}
	}

	var candidates []string
	if len(parts) == 1 {
		name := strings.TrimSuffix(parts[0], ".md")
		if !isValidDocSegment(name) {
			return fmt.Errorf("недопустимый путь документа %q", args[0])
		}
		candidates = []string{
			"docs/agent-workflow/" + name + ".md",
			"docs/agent-workflow/role-" + name + ".md",
			".agents/skills/" + name + "/SKILL.md",
		}
	} else {
		dir := parts[0]
		file := strings.TrimSuffix(parts[1], ".md")
		if !isValidDocSegment(file) {
			return fmt.Errorf("недопустимый путь документа %q", args[0])
		}
		if dir == "packs" {
			candidates = []string{"docs/agent-workflow/packs/" + file + ".md"}
		} else {
			candidates = []string{".agents/skills/" + dir + "/references/" + file + ".md"}
		}
	}

	for _, rel := range candidates {
		if doc, ok := templates.ReadDoc(rel); ok {
			_, err := io.WriteString(out, doc)
			return err
		}
	}
	return fmt.Errorf("нет встроенного документа %q", args[0])
}
