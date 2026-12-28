package installer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/templates"
	"yah/internal/workspace"
)

// Options configures an `yah install` invocation.
type Options struct {
	Target         string
	Profile        string // "", "minimal", "standard", "full"
	DryRun         bool
	WithHooks      bool
	WorkspaceMode  bool
	NoCommit       bool
	NonInteractive bool

	// Workspace proxy actions (parity with install.sh):
	Action        string // "", "register", "unregister", "sync", "list", "status", "migrate"
	RegisterPath  string
	RegisterName  string
	DefaultBranch string
	Kind          string
	Unregister    string
	RemoveHooks   bool
	KeepArtifacts bool

	Stdout io.Writer
	Stderr io.Writer
}

// SyncOptions configures `yah sync` — synchronizing harness files in an existing project or workspace.
type SyncOptions struct {
	Target    string
	Profile   string // optional override; auto-detected from installed-files.txt when empty
	DryRun    bool
	WithHooks bool
	NoCommit  bool
	Stdout    io.Writer
	Stderr    io.Writer
}

// Sync updates harness files in an already-initialized project (or multi-repo workspace)
// to match the templates embedded in the current yah binary.
func Sync(ctx context.Context, git core.GitRunner, opts SyncOptions) error {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	targetDir := strings.TrimSpace(opts.Target)
	if targetDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		targetDir = wd
		if top, err := git.Run(ctx, wd, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
			targetDir = strings.TrimSpace(top)
		}
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = resolved
	}
	if info, err := os.Stat(absTarget); err != nil || !info.IsDir() {
		return fmt.Errorf("Папка проекта недоступна: %s", targetDir)
	}

	wsMode := workspace.IsWorkspace(absTarget)
	if !wsMode && !hasInstalledHarness(absTarget) {
		return fmt.Errorf("Харнесс не установлен в %s. Для первичной установки запусти: yah setup (или yah install).", absTarget)
	}

	profile := strings.TrimSpace(opts.Profile)
	if profile == "" {
		profile = detectInstalledProfile(absTarget, wsMode)
	}

	withHooks := opts.WithHooks
	if !withHooks && workspace.IsGitRepo(ctx, git, absTarget) && guardrails.HasManagedHooks(ctx, git, absTarget) {
		withHooks = true
	}

	if err := Run(ctx, git, Options{
		Target:        absTarget,
		Profile:       profile,
		DryRun:        opts.DryRun,
		WithHooks:     withHooks,
		WorkspaceMode: wsMode,
		NoCommit:      opts.NoCommit,
		Stdout:        opts.Stdout,
		Stderr:        opts.Stderr,
	}); err != nil {
		return err
	}

	if wsMode && !opts.DryRun {
		return Run(ctx, git, Options{
			Target:   absTarget,
			Action:   "sync",
			NoCommit: opts.NoCommit,
			Stdout:   opts.Stdout,
			Stderr:   opts.Stderr,
		})
	}
	return nil
}

func hasInstalledHarness(absTarget string) bool {
	for _, rel := range []string{
		"docs/agent-workflow/installed-files.txt",
		"docs/agent-workflow",
		".yah.json",
	} {
		if _, err := os.Stat(filepath.Join(absTarget, filepath.FromSlash(rel))); err == nil {
			return true
		}
	}
	return false
}

func detectInstalledProfile(absTarget string, wsMode bool) string {
	if wsMode {
		return string(templates.ProfileFull)
	}
	data, err := os.ReadFile(filepath.Join(absTarget, "docs", "agent-workflow", "installed-files.txt"))
	if err != nil {
		return string(templates.ProfileStandard)
	}
	text := string(data)
	if strings.Contains(text, "docs/agent-workflow/workspace-services-guide.md") {
		return string(templates.ProfileFull)
	}
	if strings.Contains(text, "docs/agent-workflow/ADR-FORMAT.md") {
		return string(templates.ProfileStandard)
	}
	return string(templates.ProfileMinimal)
}

// Run executes template installation, upgrade, or workspace management actions.
func Run(ctx context.Context, git core.GitRunner, opts Options) error {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	targetDir := opts.Target
	if targetDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		targetDir = wd
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = resolved
	}
	if info, err := os.Stat(absTarget); err != nil || !info.IsDir() {
		return fmt.Errorf("Папка проекта недоступна: %s", targetDir)
	}

	if opts.Action != "" {
		return runWorkspaceAction(ctx, git, absTarget, opts, stdout, stderr)
	}

	if opts.RegisterName != "" || opts.DefaultBranch != "" || opts.Kind != "" || opts.RemoveHooks || opts.KeepArtifacts {
		return errors.New("Флаги --name, --default-branch, --kind, --remove-hooks и --keep-artifacts используются только с командами workspace.")
	}

	profile, err := templates.ParseProfile(opts.Profile, opts.WorkspaceMode)
	if err != nil {
		return err
	}
	plan, err := planTemplates(absTarget, profile)
	if err != nil {
		return err
	}
	touched, hadUpdates, err := plan.install(opts.DryRun, stdout)
	if err != nil {
		return err
	}

	wsExisted := workspace.IsWorkspace(absTarget)
	if opts.WorkspaceMode {
		if opts.DryRun {
			if wsExisted {
				fmt.Fprintln(stdout, "Сохранить существующий — workspace.json")
			} else {
				fmt.Fprintln(stdout, "Добавить — workspace.json (пустой контейнер multi-repo)")
			}
			fmt.Fprintln(stdout, "Обновить — .gitignore (repos/, workspace.local.json)")
		} else {
			if _, _, _, err := workspace.InitWorkspaceFile(absTarget, false); err != nil {
				return err
			}
			if _, err := workspace.EnsureGitignore(absTarget); err != nil {
				return err
			}
			touched = append(touched, workspace.ConfigName, ".gitignore")
			fmt.Fprintln(stdout, "Готов — workspace.json и .gitignore (multi-repo контейнер)")
		}
	}

	if !opts.DryRun && len(touched) > 0 {
		msg := fmt.Sprintf("chore(harness): install workflow files (%s)", profile)
		if opts.WorkspaceMode {
			if wsExisted {
				msg = "chore(harness): update multi-repo workspace"
			} else {
				msg = "chore(harness): initialize multi-repo workspace"
			}
		} else if hadUpdates {
			msg = fmt.Sprintf("chore(harness): update workflow files (%s)", profile)
		}
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, msg, stdout, stderr, touched)
	}

	if opts.WithHooks {
		if opts.DryRun {
			fmt.Fprintln(stdout, "Установить git-хуки — .git/hooks/{pre-commit,pre-push}")
		} else {
			var res any
			if workspace.IsWorkspace(absTarget) {
				res, err = workspace.InstallWorkspaceGuardrails(ctx, git, absTarget)
			} else {
				res, err = guardrails.Install(ctx, git, absTarget, nil)
			}
			if err != nil {
				return err
			}
			encoded, _ := json.Marshal(res)
			fmt.Fprintln(stdout, string(encoded))
		}
	} else if !opts.DryRun {
		hooksInstalled := false
		isGit := workspace.IsGitRepo(ctx, git, absTarget)
		if isGit {
			hooksInstalled = guardrails.HasManagedHooks(ctx, git, absTarget)
			if !hooksInstalled && !opts.NonInteractive && isTerminal(os.Stdin) && isTerminal(stdout) {
				fmt.Fprint(stdout, "\nУстановить git-гардрейлы (запрет прямых коммитов в main, на этапе reviewing и git push)? [y/N]: ")
				reader := bufio.NewReader(os.Stdin)
				line, _ := reader.ReadString('\n')
				ans := strings.ToLower(strings.TrimSpace(line))
				if ans == "y" || ans == "yes" || ans == "д" || ans == "да" {
					var res any
					if workspace.IsWorkspace(absTarget) {
						res, err = workspace.InstallWorkspaceGuardrails(ctx, git, absTarget)
					} else {
						res, err = guardrails.Install(ctx, git, absTarget, nil)
					}
					if err == nil {
						encoded, _ := json.Marshal(res)
						fmt.Fprintln(stdout, string(encoded))
						hooksInstalled = true
					}
				}
			}
		}
		printOptionalHints(absTarget, opts.WorkspaceMode, wsExisted, isGit, hooksInstalled, stdout)
	}

	return nil
}

type templatePlan struct {
	root      string
	files     map[string][]byte
	actions   []fileAction
	before    map[string]string
	conflicts []string
}

const (
	addTemplate       = "Добавить"
	updateTemplate    = "Обновить"
	keepExisting      = "Сохранить существующий"
	unchangedTemplate = "Уже на месте"
	keepLegacy        = "Сохранить изменённый"
	removeLegacy      = "Удалить устаревший"
)

type fileAction struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

func (a fileAction) modifies() bool {
	return a.Action == addTemplate || a.Action == updateTemplate || a.Action == removeLegacy
}

func (p *templatePlan) add(rel, action string) {
	p.actions = append(p.actions, fileAction{rel, action})
}

func planTemplates(absTarget string, profile templates.Profile) (*templatePlan, error) {
	files, err := templates.FilesForProfile(profile)
	if err != nil {
		return nil, err
	}
	manifestBytes := templates.RenderInstalledManifest(files)
	files["docs/agent-workflow/installed-files.txt"] = manifestBytes

	prevHashes := templates.PreviousHashes()
	// Also record any currently installed-files.txt hashes in target as known managed copies.
	manifest := "docs/agent-workflow/installed-files.txt"
	if err := checkParentDirsInsideTarget(absTarget, manifest); err != nil {
		return nil, err
	}
	manifestPath := filepath.Join(absTarget, manifest)
	if info, err := os.Lstat(manifestPath); err == nil && info.Mode().IsRegular() {
		existingManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			return nil, err
		}
		if prevHashes["docs/agent-workflow/installed-files.txt"] == nil {
			prevHashes["docs/agent-workflow/installed-files.txt"] = map[string]bool{}
		}
		prevHashes["docs/agent-workflow/installed-files.txt"][core.BytesDigest(existingManifest)] = true
		for _, line := range strings.Split(strings.ReplaceAll(string(existingManifest), "\r\n", "\n"), "\n") {
			parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
			if len(parts) == 2 {
				rel := strings.TrimSpace(parts[1])
				dig := strings.TrimSpace(parts[0])
				if prevHashes[rel] == nil {
					prevHashes[rel] = map[string]bool{}
				}
				prevHashes[rel][dig] = true
			}
		}
	}

	// Sort relative paths deterministically: AGENTS.md first, then alphabetical.
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Slice(rels, func(i, j int) bool {
		if rels[i] == "AGENTS.md" {
			return true
		}
		if rels[j] == "AGENTS.md" {
			return false
		}
		return rels[i] < rels[j]
	})

	// Phase 1: Validate all destinations before mutating anything.
	plan := &templatePlan{root: absTarget, files: files, before: map[string]string{}}
	for _, rel := range rels {
		if err := checkParentDirsInsideTarget(absTarget, rel); err != nil {
			return nil, err
		}
		dst := filepath.Join(absTarget, filepath.FromSlash(rel))
		linfo, lerr := os.Lstat(dst)
		if rel == "AGENTS.md" && lerr == nil && linfo.Mode().IsRegular() {
			plan.add(rel, keepExisting)
			continue
		}
		if lerr == nil {
			if !linfo.Mode().IsRegular() {
				return nil, fmt.Errorf("Ожидался обычный файл: %s", dst)
			}
			curData, rerr := os.ReadFile(dst)
			if rerr != nil {
				return nil, rerr
			}
			plan.before[rel] = core.BytesDigest(curData)
			if bytes.Equal(curData, files[rel]) {
				plan.add(rel, unchangedTemplate)
			} else if prevHashes[rel][plan.before[rel]] {
				plan.add(rel, updateTemplate)
			} else {
				plan.conflicts = append(plan.conflicts, rel)
			}
		} else if os.IsNotExist(lerr) {
			plan.add(rel, addTemplate)
		} else {
			return nil, lerr
		}
	}

	// Phase 2: Check legacy Python scripts for safe cleanup during upgrade.
	for _, rel := range templates.LegacyPythonFiles {
		if err := checkParentDirsInsideTarget(absTarget, rel); err != nil {
			return nil, err
		}
		dst := filepath.Join(absTarget, filepath.FromSlash(rel))
		linfo, lerr := os.Lstat(dst)
		if lerr != nil || !linfo.Mode().IsRegular() {
			continue
		}
		curData, rerr := os.ReadFile(dst)
		if rerr != nil {
			continue
		}
		plan.before[rel] = core.BytesDigest(curData)
		if prevHashes[rel][plan.before[rel]] {
			plan.add(rel, removeLegacy)
		} else {
			plan.add(rel, keepLegacy)
		}
	}

	return plan, nil
}

func (p *templatePlan) install(dryRun bool, stdout io.Writer) ([]string, bool, error) {
	if len(p.conflicts) > 0 {
		return nil, false, fmt.Errorf("В проекте уже есть другая версия: %s", filepath.Join(p.root, p.conflicts[0]))
	}
	var touched []string
	hadUpdates := false
	for _, item := range p.actions {
		if !dryRun && item.modifies() {
			dst := filepath.Join(p.root, filepath.FromSlash(item.Path))
			var err error
			if item.Action == removeLegacy {
				err = os.Remove(dst)
			} else {
				err = writeAtomic(dst, p.files[item.Path])
			}
			if err != nil {
				return nil, false, err
			}
			touched = append(touched, item.Path)
			hadUpdates = hadUpdates || item.Action != addTemplate
		}
		fmt.Fprintf(stdout, "%s — %s\n", item.Action, item.Path)
	}
	return touched, hadUpdates, nil
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && (info.Mode()&os.ModeCharDevice) != 0
}

func printOptionalHints(target string, wsMode, wsExisted, isGit, hooksInstalled bool, out io.Writer) {
	var hints []string
	if wsMode {
		hints = append(hints,
			fmt.Sprintf("Зарегистрировать сервис: yah install %s --register <путь-к-сервису> [--default-branch main] [--with-hooks]", target),
			fmt.Sprintf("Обновить подтянутые профили и скиллы сервисов: yah install %s --sync", target),
			fmt.Sprintf("Отвязать сервис: yah install %s --unregister <имя>", target),
		)
	}
	if isGit && !hooksInstalled {
		hints = append(hints, "Git-гардрейлы: yah gates install-hooks (или перезапусти install с --with-hooks)")
	}
	if _, err := os.Stat(filepath.Join(target, "ARCHITECTURE.md")); os.IsNotExist(err) {
		hints = append(hints, "Профиль проекта (экономит контекст): cp docs/agent-workflow/ARCHITECTURE-TEMPLATE.md ARCHITECTURE.md и заполни ≤60 строк")
	}
	_, mainErr := os.Stat(filepath.Join(target, ".yah.json"))
	_, fallbackErr := os.Stat(filepath.Join(target, "docs", "agent-workflow", "config.json"))
	if os.IsNotExist(mainErr) && os.IsNotExist(fallbackErr) {
		hasLegacy := false
		for _, rel := range legacyConfigPaths {
			if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err == nil {
				hasLegacy = true
				break
			}
		}
		if hasLegacy {
			hints = append(hints, "Найдены старые проверки. Запусти $migrate или yah migrate для переноса настроек.")
		} else if !wsMode && !wsExisted {
			hints = append(hints, `Быстрые проверки до Reviewer: создай .yah.json с {"routine_checks": ["..."]}`)
		}
	}
	if data, err := os.ReadFile(filepath.Join(target, "AGENTS.md")); err == nil {
		text := string(data)
		if !strings.Contains(text, "ARCHITECTURE.md") {
			hints = append(hints, "В AGENTS.md можно добавить строку: «Если в корне есть ARCHITECTURE.md, прочитай его перед разведкой репозитория.»")
		}
		if !strings.Contains(text, "role-orchestrator.md") {
			hints = append(hints, "Для защиты main от прямых правок добавь в AGENTS.md правило Оркестратора: «На основной ветке без роли фичи не правь код — работай как Оркестратор по docs/agent-workflow/role-orchestrator.md.»")
		}
	}
	if len(hints) > 0 {
		fmt.Fprintln(out, "\nОпциональные настройки для этого проекта:")
		for _, h := range hints {
			fmt.Fprintf(out, "  • %s\n", h)
		}
	}
}

func runWorkspaceAction(ctx context.Context, git core.GitRunner, absTarget string, opts Options, stdout, stderr io.Writer) error {
	if opts.WorkspaceMode {
		return fmt.Errorf("Не совмещай --workspace с --%s.", opts.Action)
	}
	switch opts.Action {
	case "migrate":
		if opts.RegisterPath == "" {
			return errors.New("Флаг --migrate-from требует путь к репозиторию.")
		}
		prevHashes := templates.PreviousHashes()
		if !opts.DryRun && !workspace.IsWorkspace(absTarget) {
			// Dry-run validation first so we don't half-init on invalid source repo.
			if _, err := workspace.MigrateSingleRepo(ctx, git, absTarget, opts.RegisterPath, workspace.MigrateOptions{
				Name:          opts.RegisterName,
				DefaultBranch: opts.DefaultBranch,
				Kind:          opts.Kind,
				KeepArtifacts: opts.KeepArtifacts,
				DryRun:        true,
				KnownHashes:   prevHashes,
			}); err != nil {
				return err
			}
			initOpts := Options{
				Target:        absTarget,
				Profile:       string(templates.ProfileFull),
				WorkspaceMode: true,
				WithHooks:     opts.WithHooks,
				NoCommit:      true,
				Stdout:        stderr,
				Stderr:        stderr,
			}
			if err := Run(ctx, git, initOpts); err != nil {
				return err
			}
		}
		res, err := workspace.MigrateSingleRepo(ctx, git, absTarget, opts.RegisterPath, workspace.MigrateOptions{
			Name:          opts.RegisterName,
			DefaultBranch: opts.DefaultBranch,
			Kind:          opts.Kind,
			WithHooks:     opts.WithHooks,
			KeepArtifacts: opts.KeepArtifacts,
			DryRun:        opts.DryRun,
			KnownHashes:   prevHashes,
		})
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		return nil

	case "register":
		if !workspace.IsWorkspace(absTarget) {
			return fmt.Errorf("Папка %s не инициализирована как workspace. Сначала выполни: yah install %s --workspace", absTarget, absTarget)
		}
		res, err := workspace.AddRepo(ctx, git, absTarget, opts.RegisterPath, workspace.AddRepoOptions{
			Name:          opts.RegisterName,
			DefaultBranch: opts.DefaultBranch,
			Kind:          opts.Kind,
			WithHooks:     opts.WithHooks,
		})
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		label, _ := res["name"].(string)
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, "chore(harness): register "+label, stderr, stderr, []string{workspace.ConfigName, workspace.ServicesDoc, ".agents/skills"})
		return nil

	case "unregister":
		if !workspace.IsWorkspace(absTarget) {
			return fmt.Errorf("Папка %s не инициализирована как workspace.", absTarget)
		}
		res, err := workspace.RemoveRepo(ctx, git, absTarget, opts.Unregister, opts.RemoveHooks)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, "chore(harness): unregister "+opts.Unregister, stderr, stderr, []string{workspace.ConfigName, workspace.ServicesDoc, ".agents/skills"})
		return nil

	case "sync":
		if !workspace.IsWorkspace(absTarget) {
			return fmt.Errorf("Папка %s не инициализирована как workspace.", absTarget)
		}
		res, err := workspace.SyncWorkspace(ctx, git, absTarget)
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, "chore(harness): sync workspace services", stderr, stderr, []string{workspace.ServicesDoc, ".agents/skills"})
		return nil

	case "list", "status":
		if !workspace.IsWorkspace(absTarget) {
			return fmt.Errorf("Папка %s не инициализирована как workspace.", absTarget)
		}
		res, err := workspace.ListRepos(ctx, git, absTarget, opts.Action == "status")
		if err != nil {
			return err
		}
		encoded, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		return nil

	default:
		return fmt.Errorf("Неизвестное действие install: %s.", opts.Action)
	}
}

func checkParentDirsInsideTarget(absTarget, rel string) error {
	dir := filepath.Dir(filepath.FromSlash(rel))
	for dir != "." && dir != "" && dir != "/" {
		full := filepath.Join(absTarget, dir)
		if _, err := os.Lstat(full); err == nil {
			resolved, rerr := filepath.EvalSymlinks(full)
			if rerr != nil {
				return fmt.Errorf("Ожидалась папка: %s", full)
			}
			relCheck, cerr := filepath.Rel(absTarget, resolved)
			if cerr != nil || strings.HasPrefix(relCheck, "..") {
				return fmt.Errorf("Путь выходит за пределы проекта: %s", full)
			}
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

func writeAtomic(dst string, data []byte) error {
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".yah-install.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func commitManagedFiles(ctx context.Context, git core.GitRunner, target string, noCommit bool, msg string, reportOut, errOut io.Writer, paths []string) {
	if noCommit || len(paths) == 0 {
		return
	}
	if !workspace.IsGitRepo(ctx, git, target) {
		return
	}
	gitDir, err := git.Run(ctx, target, "rev-parse", "--absolute-git-dir")
	if err == nil && gitDir != "" {
		for _, op := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
			if _, serr := os.Stat(filepath.Join(gitDir, op)); serr == nil {
				fmt.Fprintf(errOut, "Предупреждение: автокоммит пропущен (не завершена операция Git: %s).\n", op)
				return
			}
		}
	}

	var dirtyPaths []string
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		st, _ := git.Run(ctx, target, "status", "--porcelain", "--untracked-files=all", "--", p)
		if st != "" {
			dirtyPaths = append(dirtyPaths, p)
		}
	}
	if len(dirtyPaths) == 0 {
		return
	}
	addArgs := append([]string{"add", "-A", "--"}, dirtyPaths...)
	if _, err := git.Run(ctx, target, addArgs...); err != nil {
		fmt.Fprintln(errOut, "Предупреждение: не удалось подготовить файлы харнесса к коммиту.")
		return
	}

	var commitArgs []string
	if _, err := git.Run(ctx, target, "rev-parse", "--verify", "HEAD"); err == nil {
		commitArgs = append([]string{"commit", "--only", "-m", msg, "--"}, dirtyPaths...)
	} else {
		commitArgs = append([]string{"commit", "-m", msg, "--"}, dirtyPaths...)
	}
	stdout, stderr, code, err := git.RunWithEnv(ctx, target, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", commitArgs...)
	if err != nil || code != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		fmt.Fprintf(errOut, "Предупреждение: не удалось автоматически закоммитить изменения харнесса: %s\n", detail)
		return
	}
	sha, _ := git.Run(ctx, target, "rev-parse", "--short", "HEAD")
	fmt.Fprintf(reportOut, "Автокоммит — %s (%s)\n", sha, msg)
}
