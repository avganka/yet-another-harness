package main

import (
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
	"yah/internal/slop"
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
	case "flow":
		err = cmdFlow(ctx, rest)
	case "role":
		err = cmdRole(ctx, rest)
	case "worktree":
		err = cmdWorktree(ctx, rest)
	case "gates":
		err = cmdGates(ctx, rest)
	case "workspace":
		err = cmdWorkspace(ctx, rest)
	case "preview":
		err = cmdPreview(ctx, rest)
	case "ask":
		err = cmdAsk(ctx, rest)
	case "slop-check":
		return cmdSlopCheck(rest)
	case "dump":
		err = cmdDump(ctx, rest)
	case "usage":
		err = cmdUsage(ctx, rest)
	case "migrate":
		err = cmdMigrate(ctx, rest)
	case "install":
		err = cmdInstall(ctx, rest)
	case "sync":
		err = cmdSync(ctx, rest)
	case "update":
		err = cmdUpdate(ctx, rest)
	case "setup":
		err = cmdSetup(ctx, rest)
	case "models":
		err = cmdModels(ctx, rest)
	case "ext":
		err = cmdExt(ctx, rest)
	case "secrets":
		err = cmdSecrets(ctx, rest)
	case "runtime":
		err = cmdRuntime(ctx, rest)
	case "config":
		err = cmdConfig(rest)
	default:
		fmt.Fprintf(os.Stderr, "Неизвестная подкоманда: %s\n", sub)
		printUsage()
		return 2
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		if role.IsChatSelectionError(err) {
			return role.ChatSelectionFailed
		}
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Print(`yah — единый Go-движок Yet Another Harness (YAH) (DI + HookBus + встроенные шаблоны)

Подкоманды:
  yah flow <slug> <action> [arg] [--fresh|--reuse] [--runtime auto|orca|opencode|codex|claude|manual]
  yah role <role> <slug> [--dispatch TOK] [--base REF] [--branch NAME] [--ticket ID] [--pack PACKS] [--research SLUG] [--quick] [--no-worktree] [--cleanup] [--fallback] [--fresh|--reuse] [--runtime ...]
  yah worktree <repo> <slug> [--base REF] [--branch NAME] [--ticket ID] [--existing] [--activate] [--runtime ...]
  yah gates install-hooks [--only-current] | check [base] [end]
  yah workspace init|register|unregister|sync|list|status|find|info|grep|read|ls|fetch|mount|migrate ...
  yah preview start|stop|status|serve [--runtime ...] ...
  yah ask [--confirm spec|review|sync|finish] ...
  yah slop-check <files...>
  yah dump <slug> [--with-artifacts] [-o|--output <path>]
  yah usage [<slug>] [--all] [--worktree <path>] [--json]
  yah install [target] [-i|--interactive] [--yes|--non-interactive] [--profile minimal|standard|full] [--workspace] [--with-hooks] [--dry-run] [--no-commit]
  yah sync [target] [--profile minimal|standard|full] [--with-hooks] [--dry-run] [--no-commit]
  yah update [--check] [--version TAG] [--force] [--repo OWNER/REPO]
  yah migrate [target]   Открыть чат с помощником по миграции
  yah setup [target]
  yah config schema|defaults
  yah models [--runtime auto|orca|opencode|codex|claude]
  yah runtime [--runtime auto|orca|opencode|codex|claude|manual]
  yah ext list|actions|schema|call|doctor|trust ...
  yah secrets set|unset|list ...
  yah version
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
	git := core.NewExecGitRunner()
	orca := core.NewExecOrcaClient()
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	rt, err := agentrt.Resolve(ctx, git, orca, root, runtimeFlag, cfg.Runtime)
	if err != nil {
		return nil, err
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
		Slug:     slug,
		Worktree: wtPath,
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
		fmt.Println("Использование: yah flow <slug> <action> [arg] [--fresh|--reuse] [--reason ...] [--clear] [--runtime auto|orca|opencode|codex|claude|manual]")
		return nil
	}
	// Parse flexible order: flags like --fresh / --reuse / --runtime / --reason / --clear may appear anywhere.
	var positional []string
	freshMode := ""
	runtimeFlag := ""
	reasonFlag := ""
	clearFlag := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--fresh":
			freshMode = "fresh"
		case "--reuse":
			freshMode = "reuse"
		case "--clear":
			clearFlag = true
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
	if len(positional) < 2 || len(positional) > 3 {
		return errors.New("Использование: yah flow <slug> <action> [arg] [--fresh|--reuse] [--reason ...] [--clear] [--runtime ...]")
	}
	slug := positional[0]
	action := positional[1]
	arg := ""
	if len(positional) == 3 {
		arg = positional[2]
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	hctx, err := buildHarnessContext(ctx, root, runtimeFlag)
	if err != nil {
		return err
	}
	return flow.Run(ctx, hctx, flow.Options{
		Slug:       slug,
		Action:     action,
		Arg:        arg,
		Reason:     reasonFlag,
		Clear:      clearFlag,
		FreshMode:  freshMode,
		BinaryName: "yah",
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
		fmt.Println("Использование: yah role <researcher|planner|builder|reviewer> <slug> [--dispatch TOK] [--base REF] [--branch NAME] [--ticket ID] [--pack PACKS] [--research SLUG] [--quick] [--no-worktree] [--cleanup] [--fallback] [--fresh|--reuse] [--runtime ...]")
		return nil
	}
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
		if err := validateFeatureBranch(hctx.Config.EffectiveGit(), slug, branchName, ticket); err != nil {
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
		Role:          roleName,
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
		fmt.Println("Использование: yah worktree <repository> <slug> [--base REF] [--branch NAME] [--ticket ID] [--existing] [--activate] [--runtime ...]")
		return nil
	}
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
		return errors.New("Использование: yah worktree <repository> <slug> [--base REF] [--branch NAME] [--ticket ID] [--existing] [--activate] [--runtime ...]")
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
	if err := core.RememberTicket(ctx, core.NewFileStateStore(git), wtInfo.Path, positional[1], ticket); err != nil {
		return err
	}
	payload := wtInfo.ToMap()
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
  yah gates check [base] [end]               Проверить git-политику, секреты и routine_checks (по умолчанию base=HEAD, end=HEAD)`
	if len(args) == 0 || hasHelpFlag(args) {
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
		if err := plugins.CheckGitPolicy(ctx, git, root, baseSHA, endSHA); err != nil {
			return err
		}
		if err := plugins.CheckSecrets(ctx, git, root, baseSHA, endSHA); err != nil {
			return err
		}
		if err := plugins.CheckProjectGate(ctx, root, nil, 120); err != nil {
			return err
		}
		fmt.Println("PASS")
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
		res, err := workspace.MigrateSingleRepo(ctx, git, wsRoot, pathArg, workspace.MigrateOptions{
			Name:          name,
			DefaultBranch: branch,
			Kind:          kind,
			WithHooks:     withHooks,
			KeepArtifacts: keepArtifacts,
			DryRun:        dryRun,
			KnownHashes:   templates.PreviousHashes(),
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

func cmdSlopCheck(args []string) int {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah slop-check <files...>")
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Использование: yah slop-check <files...>")
		return 2
	}
	total := 0
	for _, p := range args {
		findings, err := slop.ScanFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p, err)
			return 1
		}
		for _, f := range findings {
			fmt.Printf("%s:%d: [%s] %s\n", p, f.Line, f.Category, f.Snippet)
			total++
		}
	}
	if total == 0 {
		fmt.Println("CLEAN")
		return 0
	}
	return 1
}

func cmdMigrate(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println(`yah migrate [target] — обсудить перенос харнесса в чате.
В терминале откроется помощник. Уточните пожелания и подтвердите план прямо в разговоре.
В уже открытом чате после установки вызовите $migrate.

Параметры: --from ПАПКА, --runtime ИМЯ, --profile minimal|standard|full, --workspace, --config-only.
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
		case "--from", "--profile", "--apply", "--runtime":
			i++
			if i >= len(args) || args[i] == "" || strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("%s требует значение", a)
			}
			switch a {
			case "--runtime":
				runtime = args[i]
			case "--from":
				opts.From = args[i]
			case "--profile":
				opts.Profile = args[i]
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
	if opts.Profile != "" {
		args = append(args, "--profile", opts.Profile)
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

Устанавливает шаблоны харнесса в проект или управляет multi-repo workspace.

Флаги:
  -i, --interactive                 Запустить интерактивный мастер настройки
  -y, --yes, --non-interactive      Не запрашивать интерактивный ввод (для скриптов и агентов)
  --profile minimal|standard|full   Профиль шаблонов
  --workspace                       Инициализировать multi-repo контейнер (workspace.json)
  --with-hooks                      Установить/обновить git-гардрейлы
  --dry-run                         Показать план без записи
  --no-commit                       Не создавать автоматический коммит
`)
		return nil
	}
	var opts installer.Options
	setAction := func(act string) error {
		if opts.Action != "" {
			return fmt.Errorf("Нельзя совмещать --%s и --%s.", opts.Action, act)
		}
		opts.Action = act
		return nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-i", "--interactive":
			var targetArg string
			for _, a := range args {
				if !strings.HasPrefix(a, "-") {
					targetArg = a
					break
				}
			}
			_, err := wizard.Run(ctx, wizard.Options{Target: targetArg})
			return err
		case "-y", "--yes", "--non-interactive":
			opts.NonInteractive = true
		case "--dry-run":
			opts.DryRun = true
		case "--with-hooks":
			opts.WithHooks = true
		case "--workspace":
			opts.WorkspaceMode = true
		case "--no-commit":
			opts.NoCommit = true
		case "--remove-hooks":
			opts.RemoveHooks = true
		case "--keep-artifacts":
			opts.KeepArtifacts = true
		case "--profile":
			if i+1 >= len(args) {
				return errors.New("Флаг --profile требует значение (minimal|standard|full).")
			}
			opts.Profile = args[i+1]
			i++
		case "--register":
			if i+1 >= len(args) {
				return errors.New("Флаг --register требует значение.")
			}
			if err := setAction("register"); err != nil {
				return err
			}
			opts.RegisterPath = args[i+1]
			i++
		case "--migrate-from":
			if i+1 >= len(args) {
				return errors.New("Флаг --migrate-from требует значение.")
			}
			if err := setAction("migrate"); err != nil {
				return err
			}
			opts.RegisterPath = args[i+1]
			i++
		case "--unregister":
			if i+1 >= len(args) {
				return errors.New("Флаг --unregister требует значение.")
			}
			if err := setAction("unregister"); err != nil {
				return err
			}
			opts.Unregister = args[i+1]
			i++
		case "--name":
			if i+1 >= len(args) {
				return errors.New("Флаг --name требует значение.")
			}
			opts.RegisterName = args[i+1]
			i++
		case "--default-branch":
			if i+1 >= len(args) {
				return errors.New("Флаг --default-branch требует значение.")
			}
			opts.DefaultBranch = args[i+1]
			i++
		case "--kind":
			if i+1 >= len(args) {
				return errors.New("Флаг --kind требует значение.")
			}
			opts.Kind = args[i+1]
			i++
		case "--sync":
			if err := setAction("sync"); err != nil {
				return err
			}
		case "--list":
			if err := setAction("list"); err != nil {
				return err
			}
		case "--status":
			if err := setAction("status"); err != nil {
				return err
			}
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
	return installer.Run(ctx, core.NewExecGitRunner(), opts)
}

func cmdSync(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Print(`Использование: yah sync [путь-к-проекту] [флаги]

Синхронизирует файлы харнесса в проекте (или multi-repo workspace) с текущей версией бинарника yah.
Профиль (minimal|standard|full) определяется автоматически по установленному манифесту.

Флаги:
  --profile minimal|standard|full   Переопределить профиль шаблонов
  --with-hooks                      Установить/обновить git-гардрейлы
  --dry-run                         Показать план изменений без записи
  --no-commit                       Не создавать автоматический коммит
`)
		return nil
	}
	var opts installer.SyncOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--dry-run":
			opts.DryRun = true
		case "--with-hooks":
			opts.WithHooks = true
		case "--no-commit":
			opts.NoCommit = true
		case "--profile":
			if i+1 >= len(args) {
				return errors.New("Флаг --profile требует значение (minimal|standard|full).")
			}
			opts.Profile = args[i+1]
			i++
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
	return installer.Sync(ctx, core.NewExecGitRunner(), opts)
}

func cmdUpdate(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Print(`Использование: yah update [флаги]

Обновляет бинарник yah до последнего (или указанного) релиза из GitHub Releases.
Опционально использует YAH_GITHUB_TOKEN / GH_TOKEN / GITHUB_TOKEN или gh auth token (для лимитов API или приватных форков).

Флаги:
  --check             Только проверить наличие новой версии, не обновлять
  --version TAG       Установить конкретную версию (например, v0.1.0)
  --force             Переустановить даже если версия совпадает
  --repo OWNER/REPO   Переопределить GitHub-репозиторий (по умолчанию avganka/yet-another-harness)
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
			if i+1 >= len(args) {
				return errors.New("Флаг --version требует значение (например, v0.1.0).")
			}
			opts.TargetVersion = args[i+1]
			i++
		case "--repo":
			if i+1 >= len(args) {
				return errors.New("Флаг --repo требует значение в формате owner/repo.")
			}
			opts.Repo = args[i+1]
			i++
		default:
			return fmt.Errorf("Неизвестный параметр: %s", arg)
		}
	}
	_, err := updater.Run(ctx, opts)
	return err
}

func cmdRuntime(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah runtime [--runtime auto|orca|opencode|codex|claude|manual]")
		return nil
	}
	runtimeFlag := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--runtime" && i+1 < len(args) {
			runtimeFlag = args[i+1]
			i++
		}
	}
	root, _ := gitTopLevel(ctx)
	cfg, _ := core.LoadGateConfig(root)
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

func cmdSetup(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah setup [target] — интерактивный мастер первичной настройки харнесса")
		return nil
	}
	target := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && target == "" {
			target = a
		}
	}
	_, err := wizard.Run(ctx, wizard.Options{Target: target})
	return err
}

func cmdModels(ctx context.Context, args []string) error {
	if hasHelpFlag(args) {
		fmt.Println("Использование: yah models [--runtime auto|orca|opencode|codex|claude]")
		return nil
	}
	runtimeFlag := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--runtime" && i+1 < len(args) {
			runtimeFlag = args[i+1]
			i++
		}
	}
	root, _ := gitTopLevel(ctx)
	cfg, _ := core.LoadGateConfig(root)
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

func cmdConfig(args []string) error {
	const usage = `Использование:
  yah config schema     Показать полную схему .yah.json, дефолты и допустимые enum-значения
  yah config defaults   Псевдоним для yah config schema`
	if len(args) == 0 || hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}
	switch args[0] {
	case "schema", "defaults":
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(core.ConfigSchema())
	default:
		return fmt.Errorf("Неизвестная команда config: %s\n%s", args[0], usage)
	}
}
