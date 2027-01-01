package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/templates"
	"yah/internal/workspace"
)

// Options configures a non-interactive `yah install` invocation.
type Options struct {
	Target         string
	DryRun         bool
	WithHooks      bool
	WithClaudeHook bool
	WorkspaceMode  bool
	NoCommit       bool
	SkipHints      bool

	Stdout io.Writer
	Stderr io.Writer
}

// BaseLayerOptions configures the shared base installation/sync layer.
type BaseLayerOptions struct {
	Target         string
	DryRun         bool
	WorkspaceMode  bool
	InitWorkspace  bool
	SyncWorkspace  bool
	WithHooks      bool
	WithClaudeHook bool
	Stdout         io.Writer
	Stderr         io.Writer
}

// BaseLayerResult describes files and hooks touched by ApplyBaseLayer.
type BaseLayerResult struct {
	Target           string
	WorkspaceMode    bool
	WorkspaceExisted bool
	RootTouched      []string
	HadUpdates       bool
	AgentsResult     agentsSyncResult
	ManagedHints     []string
	ManagedWarnings  []string
}

// ValidateBaseLayer checks that base templates can be planned safely within target
// without modifying any files on disk.
func ValidateBaseLayer(target string, workspaceMode bool) error {
	absTarget, err := resolveTargetDir(target)
	if err != nil {
		return err
	}
	if isSelfHost(absTarget) {
		return nil
	}
	wsMode := workspaceMode || workspace.IsWorkspace(absTarget)
	_, err = planTemplates(absTarget, wsMode)
	return err
}

// ApplyBaseLayer applies templates (or embedded AGENTS.md), updates the managed AGENTS.md block,
// initializes/syncs multi-repo workspace files, and installs/updates git hooks when requested.
func ApplyBaseLayer(ctx context.Context, git core.GitRunner, opts BaseLayerOptions) (BaseLayerResult, error) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	absTarget, err := resolveTargetDir(opts.Target)
	if err != nil {
		return BaseLayerResult{}, err
	}

	wsExisted := workspace.IsWorkspace(absTarget)
	wsMode := opts.WorkspaceMode || wsExisted
	selfHost := isSelfHost(absTarget)

	res := BaseLayerResult{
		Target:           absTarget,
		WorkspaceMode:    wsMode,
		WorkspaceExisted: wsExisted,
	}

	if selfHost {
		fmt.Fprintln(stdout, "Режим self-host (исходники YAH): шаблоны не копируются, инструкции читаются через yah doc.")
	} else {
		plan, err := planTemplates(absTarget, wsMode)
		if err != nil {
			return res, err
		}
		planTouched, planUpdates, err := plan.install(opts.DryRun, stdout)
		if err != nil {
			return res, err
		}
		res.RootTouched = append(res.RootTouched, planTouched...)
		res.HadUpdates = planUpdates
	}

	for _, managedFile := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		mRes, err := syncManagedInstructionFile(absTarget, managedFile, opts.DryRun)
		if err != nil {
			return res, err
		}
		if managedFile == "AGENTS.md" {
			res.AgentsResult = mRes
		}
		if mRes.Hint != "" {
			res.ManagedHints = append(res.ManagedHints, mRes.Hint)
		}
		if mRes.Warning != "" {
			res.ManagedWarnings = append(res.ManagedWarnings, mRes.Warning)
		}
		if mRes.Touched {
			if !slices.Contains(res.RootTouched, managedFile) {
				res.RootTouched = append(res.RootTouched, managedFile)
			}
			fmt.Fprintf(stdout, "Обновить — %s (управляемый блок)\n", managedFile)
		}
	}

	if opts.InitWorkspace {
		if opts.DryRun {
			if wsExisted {
				fmt.Fprintln(stdout, "Сохранить существующий — workspace.json")
			} else {
				fmt.Fprintln(stdout, "Добавить — workspace.json (пустой контейнер multi-repo)")
			}
			if !selfHost {
				missing, err := core.MissingIgnoreLines(
					filepath.Join(absTarget, ".gitignore"),
					workspace.DefaultReposDir+"/",
					workspace.LocalConfigName,
					core.ResearchGitignoreEntry,
				)
				if err != nil {
					return res, err
				}
				if len(missing) > 0 {
					fmt.Fprintf(stdout, "Обновить — .gitignore (%s)\n", strings.Join(missing, ", "))
				}
			}
		} else {
			_, _, created, err := workspace.InitWorkspaceFile(absTarget, false)
			if err != nil {
				return res, err
			}
			if created {
				res.RootTouched = append(res.RootTouched, workspace.ConfigName)
			}
			if !selfHost {
				added, err := workspace.EnsureGitignore(absTarget)
				if err != nil {
					return res, err
				}
				if len(added) > 0 && !slices.Contains(res.RootTouched, ".gitignore") {
					res.RootTouched = append(res.RootTouched, ".gitignore")
				}
			}
			fmt.Fprintln(stdout, "Готов — workspace.json и .gitignore (multi-repo контейнер)")
		}
	} else if !selfHost {
		gitignorePath := filepath.Join(absTarget, ".gitignore")
		if opts.DryRun {
			missing, err := core.MissingIgnoreLines(gitignorePath, core.ResearchGitignoreEntry)
			if err != nil {
				return res, err
			}
			if len(missing) > 0 {
				fmt.Fprintf(stdout, "Обновить — .gitignore (%s)\n", strings.Join(missing, ", "))
			}
		} else {
			added, err := core.EnsureIgnoreLines(gitignorePath, core.ResearchGitignoreEntry)
			if err != nil {
				return res, err
			}
			if len(added) > 0 {
				if !slices.Contains(res.RootTouched, ".gitignore") {
					res.RootTouched = append(res.RootTouched, ".gitignore")
				}
				fmt.Fprintf(stdout, "Обновить — .gitignore (%s)\n", strings.Join(added, ", "))
			}
		}
	}

	if (wsMode || opts.InitWorkspace) && opts.SyncWorkspace && !opts.DryRun && workspace.IsWorkspace(absTarget) {
		syncRes, err := workspace.SyncWorkspace(ctx, git, absTarget)
		if err != nil {
			return res, err
		}
		encoded, _ := json.MarshalIndent(syncRes, "", "  ")
		fmt.Fprintln(stdout, string(encoded))
		res.RootTouched = append(res.RootTouched, workspace.ServicesDoc)
		if !selfHost {
			res.RootTouched = append(res.RootTouched, ".agents/skills")
		}
	}

	if opts.WithHooks {
		if opts.DryRun {
			fmt.Fprintln(stdout, "Установить git-хуки — .git/hooks/{pre-commit,pre-push}")
		} else if workspace.IsGitRepo(ctx, git, absTarget) {
			if workspace.IsWorkspace(absTarget) {
				hookRes, err := workspace.InstallWorkspaceGuardrails(ctx, git, absTarget)
				if err != nil {
					return res, err
				}
				printWorkspaceGuardrailsResult(stdout, hookRes)
			} else {
				hookRes, err := guardrails.Install(ctx, git, absTarget, nil)
				if err != nil {
					return res, err
				}
				printGuardrailsResult(stdout, hookRes, "")
			}
		}
	}

	if opts.WithClaudeHook {
		changed, err := EnsureClaudeSessionStartHook(absTarget, opts.DryRun)
		if err != nil {
			return res, err
		}
		if changed {
			if opts.DryRun {
				fmt.Fprintln(stdout, "Подключить Claude Code SessionStart хук — .claude/settings.json")
			} else {
				res.RootTouched = append(res.RootTouched, ".claude/settings.json")
				fmt.Fprintln(stdout, "Подключён Claude Code SessionStart хук — .claude/settings.json")
			}
		}
	}

	return res, nil
}

func resolveTargetDir(targetDir string) (string, error) {
	targetDir = strings.TrimSpace(targetDir)
	if targetDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		targetDir = wd
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = resolved
	}
	if info, err := os.Stat(absTarget); err != nil || !info.IsDir() {
		return "", fmt.Errorf("Папка проекта недоступна: %s", targetDir)
	}
	return absTarget, nil
}

// SyncOptions configures `yah sync` — synchronizing harness files in an existing project or workspace.
type SyncOptions struct {
	Target    string
	DryRun    bool
	NoCommit  bool
	Yes       bool
	SkipHints bool
	LookPath  func(string) (string, error)
	Stdout    io.Writer
	Stderr    io.Writer
}

// Sync updates harness files in an already-initialized project (or multi-repo workspace)
// to match the templates embedded in the current yah binary.
func Sync(ctx context.Context, git core.GitRunner, opts SyncOptions) error {
	rep, err := SyncWithReport(ctx, git, opts)
	if err != nil {
		return err
	}
	if !opts.SkipHints {
		PrintSyncSummary(ctx, git, rep, opts.Stdout)
	}
	return nil
}

// SyncWithReport runs layers 1, 2, and 4 of `yah sync`, returning a SyncReport for
// optional interactive upgrade (layer 3) and post-commit summary rendering.
func SyncWithReport(ctx context.Context, git core.GitRunner, opts SyncOptions) (SyncReport, error) {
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

	targetDir := strings.TrimSpace(opts.Target)
	if targetDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return SyncReport{}, err
		}
		targetDir = wd
		if top, err := git.Run(ctx, wd, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
			targetDir = strings.TrimSpace(top)
		}
	}
	absTarget, err := resolveTargetDir(targetDir)
	if err != nil {
		return SyncReport{}, err
	}

	wsMode := workspace.IsWorkspace(absTarget)
	if !wsMode && !hasInstalledHarness(absTarget) && !isSelfHost(absTarget) {
		return SyncReport{}, fmt.Errorf("Харнесс не установлен в %s. Для первичной установки запусти: yah install.", absTarget)
	}

	withHooks := workspace.IsGitRepo(ctx, git, absTarget) && guardrails.HasManagedHooks(ctx, git, absTarget)

	// Layers 1 & 2: templates, managed AGENTS.md block, workspace sync, and hooks.
	baseRes, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{
		Target:        absTarget,
		DryRun:        opts.DryRun,
		WorkspaceMode: wsMode,
		InitWorkspace: wsMode,
		SyncWorkspace: wsMode,
		WithHooks:     withHooks,
		Stdout:        stdout,
		Stderr:        stderr,
	})
	if err != nil {
		return SyncReport{}, err
	}

	rep := SyncReport{
		Target:           absTarget,
		WorkspaceMode:    wsMode,
		WorkspaceExisted: wsMode,
		DryRun:           opts.DryRun,
		Yes:              opts.Yes,
	}
	rep.Hints = append(rep.Hints, baseRes.ManagedHints...)
	rep.Warnings = append(rep.Warnings, baseRes.ManagedWarnings...)
	if hasLegacyEmbeddedDocsTrue(absTarget) {
		rep.Warnings = append(rep.Warnings, `Предупреждение: режим "embedded_docs": true удалён — используются стандартные локальные шаблоны (docs/agent-workflow/, .agents/skills/) и управляемый блок AGENTS.md. Ключ "embedded_docs" в конфиге игнорируется; удалите его вручную при необходимости.`)
	}
	if !isSelfHost(absTarget) {
		if cbStatus, cbErr := InspectClaudeBridge(absTarget); cbErr == nil && cbStatus == ClaudeBridgeShadowing && !HasValidManagedBlock(absTarget, "CLAUDE.md") {
			rep.Warnings = append(rep.Warnings, "Предупреждение: CLAUDE.md в корне проекта не содержит @AGENTS.md и затеняет инструкции YAH для Claude Code — добавь @AGENTS.md или подключи мост через `yah install`.")
		}
		if gbStatus, gbErr := InspectGeminiBridge(absTarget); gbErr == nil && gbStatus == ClaudeBridgeShadowing && !HasValidManagedBlock(absTarget, "GEMINI.md") {
			rep.Warnings = append(rep.Warnings, "Предупреждение: GEMINI.md в корне проекта не содержит @AGENTS.md и затеняет инструкции YAH для Gemini — добавь @AGENTS.md или оберни управляемый блок маркерами <!-- yah:start --> / <!-- yah:end -->.")
		}
	}
	if wsMode && !isSelfHost(absTarget) {
		if cfg, cerr := workspace.LoadConfig(ctx, git, absTarget); cerr == nil {
			if idx, ierr := workspace.LoadOrBuildIndex(ctx, git, absTarget, cfg); ierr == nil {
				rep.Warnings = append(rep.Warnings, formatNestedInstructionWarnings(workspace.AuditWorkspaceInstructions(absTarget, cfg, idx))...)
			}
		}
	}

	rootTouched := append([]string(nil), baseRes.RootTouched...)

	// Layer 4: safe JSON migrations and legacy CLI audit.
	migTouched, migActions, migWarnings, err := MigrateWorkspaceDefaultBranch(absTarget, opts.DryRun)
	if err != nil {
		return SyncReport{}, err
	}
	for _, a := range migActions {
		fmt.Fprintln(stdout, a)
	}
	rep.Warnings = append(rep.Warnings, migWarnings...)
	rootTouched = append(rootTouched, migTouched...)

	pending, err := PendingSyncSteps(absTarget, opts.LookPath)
	if err != nil {
		return SyncReport{}, err
	}
	rep.PendingSteps = pending
	if len(pending) == 0 && !isSelfHost(absTarget) {
		bumped, berr := BumpConfigVersion(absTarget, opts.DryRun)
		if berr != nil {
			return SyncReport{}, berr
		}
		if bumped {
			rootTouched = append(rootTouched, ActiveConfigRelPath(absTarget))
		}
	}

	if !opts.DryRun && len(rootTouched) > 0 {
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, "chore(harness): sync config and AGENTS.md", stdout, stderr, rootTouched)
	}

	if !isSelfHost(absTarget) {
		hits, err := AuditLegacyCLI(absTarget)
		if err != nil {
			return SyncReport{}, err
		}
		rep.LegacyCLI = hits
	}

	return rep, nil
}

// HasInstalledHarness reports whether YAH files or config already exist in absTarget.
func HasInstalledHarness(absTarget string) bool {
	return hasInstalledHarness(absTarget)
}

// IsSelfHost reports whether absTarget is the YAH repository itself.
func IsSelfHost(absTarget string) bool {
	return isSelfHost(absTarget)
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

// Run executes non-interactive template installation or upgrade.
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

	absTarget, err := resolveTargetDir(opts.Target)
	if err != nil {
		return err
	}

	isGit := workspace.IsGitRepo(ctx, git, absTarget)
	withHooks := isGit && (opts.WithHooks || guardrails.HasManagedHooks(ctx, git, absTarget))
	wsExisted := workspace.IsWorkspace(absTarget)
	wsMode := opts.WorkspaceMode || wsExisted

	baseRes, err := ApplyBaseLayer(ctx, git, BaseLayerOptions{
		Target:         absTarget,
		DryRun:         opts.DryRun,
		WorkspaceMode:  wsMode,
		InitWorkspace:  opts.WorkspaceMode,
		SyncWorkspace:  wsMode,
		WithHooks:      withHooks,
		WithClaudeHook: opts.WithClaudeHook,
		Stdout:         stdout,
		Stderr:         stderr,
	})
	if err != nil {
		return err
	}

	if !opts.DryRun && len(baseRes.RootTouched) > 0 {
		msg := "chore(harness): install workflow files"
		if opts.WorkspaceMode {
			if wsExisted {
				msg = "chore(harness): update multi-repo workspace"
			} else {
				msg = "chore(harness): initialize multi-repo workspace"
			}
		} else if baseRes.HadUpdates {
			msg = "chore(harness): update workflow files"
		}
		commitManagedFiles(ctx, git, absTarget, opts.NoCommit, msg, stdout, stderr, baseRes.RootTouched)
	}

	if !opts.DryRun && !opts.SkipHints {
		for _, w := range baseRes.ManagedWarnings {
			fmt.Fprintln(stdout, w)
		}
		for _, h := range baseRes.ManagedHints {
			fmt.Fprintln(stdout, "Подсказка:", h)
		}
		PrintOptionalHints(ctx, git, absTarget, wsMode, wsExisted, stdout)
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
)

type fileAction struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

func (a fileAction) modifies() bool {
	return a.Action == addTemplate || a.Action == updateTemplate
}

func (p *templatePlan) add(rel, action string) {
	p.actions = append(p.actions, fileAction{rel, action})
}

func planTemplates(absTarget string, workspaceMode bool) (*templatePlan, error) {
	files, err := templates.Files(workspaceMode)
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
			if err := writeAtomic(dst, p.files[item.Path]); err != nil {
				return nil, false, err
			}
			touched = append(touched, item.Path)
			hadUpdates = hadUpdates || item.Action != addTemplate
		}
		fmt.Fprintf(stdout, "%s — %s\n", item.Action, item.Path)
	}
	return touched, hadUpdates, nil
}

func printGuardrailsResult(out io.Writer, res map[string]string, prefix string) {
	if len(res) == 0 {
		return
	}
	var coreHooksMsg string
	allCoreHooks := true
	for _, k := range []string{"pre-commit", "pre-push"} {
		v, ok := res[k]
		if !ok || !strings.HasPrefix(v, "skipped (core.hooksPath=") {
			allCoreHooks = false
			break
		}
		coreHooksMsg = strings.TrimSuffix(strings.TrimPrefix(v, "skipped (core.hooksPath="), ")")
	}
	if allCoreHooks && coreHooksMsg != "" {
		fmt.Fprintf(out, "%sGit-хуки пропущены: настроен core.hooksPath=%s (.git/hooks и %s не изменены; перенеси проверки вручную или отключи core.hooksPath)\n", prefix, coreHooksMsg, coreHooksMsg)
		return
	}
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, name := range keys {
		status := res[name]
		switch status {
		case "installed":
			fmt.Fprintf(out, "%sGit-хук %s — установлен\n", prefix, name)
		case "skipped (custom hook exists)":
			fmt.Fprintf(out, "%sGit-хук %s — пропущен (существующий пользовательский хук сохранён)\n", prefix, name)
		default:
			fmt.Fprintf(out, "%sGit-хук %s — %s\n", prefix, name, status)
		}
	}
}

func printWorkspaceGuardrailsResult(out io.Writer, res map[string]any) {
	if wsRes, ok := res["workspace"].(map[string]string); ok {
		printGuardrailsResult(out, wsRes, "")
	}
	repos, ok := res["repos"].(map[string]any)
	if !ok {
		return
	}
	names := make([]string, 0, len(repos))
	for name := range repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		prefix := fmt.Sprintf("[%s] ", name)
		if m, ok := repos[name].(map[string]string); ok {
			printGuardrailsResult(out, m, prefix)
		} else {
			fmt.Fprintf(out, "%sGit-хуки — %v\n", prefix, repos[name])
		}
	}
}

// PrintOptionalHints prints post-install optional setup hints at the end of install/sync.
func PrintOptionalHints(ctx context.Context, git core.GitRunner, target string, wsMode, wsExisted bool, out io.Writer, extraHints ...string) {
	if isSelfHost(target) {
		return
	}
	if git == nil {
		git = core.NewExecGitRunner()
	}
	if out == nil {
		out = os.Stdout
	}
	isGit := workspace.IsGitRepo(ctx, git, target)
	hooksInstalled := isGit && guardrails.HasManagedHooks(ctx, git, target)
	coreHooksPath := ""
	if isGit {
		coreHooksPath = guardrails.CoreHooksPath(ctx, git, target)
	}

	var hints []string
	if wsMode {
		hints = append(hints,
			"Зарегистрировать сервис: yah workspace register <путь-к-сервису> [--default-branch main] [--with-hooks]",
			"Обновить подтянутые профили и скиллы сервисов: yah workspace sync",
			"Отвязать сервис: yah workspace unregister <имя>",
		)
	}
	if isGit && !hooksInstalled {
		if coreHooksPath != "" {
			hints = append(hints, fmt.Sprintf("Git-гардрейлы пропущены из-за core.hooksPath=%s — при необходимости перенеси проверки или отключи core.hooksPath и запусти yah gates install-hooks", coreHooksPath))
		} else {
			hints = append(hints, "Git-гардрейлы: yah gates install-hooks (или перезапусти install с --with-hooks)")
		}
	}
	if _, err := os.Stat(filepath.Join(target, "ARCHITECTURE.md")); os.IsNotExist(err) {
		hints = append(hints, "Профиль проекта (экономит контекст): запусти $project-init в чате агента для создания ARCHITECTURE.md (≤60 строк) и настройки .yah.json")
		hints = append(hints, "Или вручную: cp docs/agent-workflow/ARCHITECTURE-TEMPLATE.md ARCHITECTURE.md и заполни ≤60 строк")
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
	if cfg, err := core.LoadGateConfig(target); err != nil || len(cfg.Hooks) == 0 {
		if candidates := DetectHookCandidates(target); len(candidates) > 0 {
			var sources []string
			for _, c := range candidates {
				if !slices.Contains(sources, c.Source) {
					sources = append(sources, c.Source)
				}
			}
			hints = append(hints, fmt.Sprintf("Найдены кандидаты проектных hooks (%s) — подключи нужные через $migrate / $project-init (см. docs/plugins-and-hooks.md)", strings.Join(sources, ", ")))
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
		if !strings.Contains(text, "critical-thinking.md") {
			hints = append(hints, "Для защиты от поддакивания добавь в AGENTS.md ссылку на docs/agent-workflow/critical-thinking.md (и `$council` в список служебных скиллов на main).")
		}
	}
	if _, err := os.Lstat(filepath.Join(target, ".worktreeinclude")); os.IsNotExist(err) {
		if wtHints := DetectWorktreeIncludeHints(target); len(wtHints) > 0 {
			hints = append(hints, fmt.Sprintf("Найдены локальные файлы (%s), но отсутствует .worktreeinclude — создай его через `yah install` (пункт 2 → .worktreeinclude), чтобы они копировались в worktree.", strings.Join(wtHints, ", ")))
		}
	}
	if cbStatus, err := InspectClaudeBridge(target); err == nil && cbStatus == ClaudeBridgeShadowing && !HasValidManagedBlock(target, "CLAUDE.md") {
		hints = append(hints, "CLAUDE.md не содержит @AGENTS.md и затеняет AGENTS.md для Claude Code — добавь @AGENTS.md или подключи мост через `yah install` (пункт 2 → Мост CLAUDE.md → @AGENTS.md).")
	}
	if gbStatus, err := InspectGeminiBridge(target); err == nil && gbStatus == ClaudeBridgeShadowing && !HasValidManagedBlock(target, "GEMINI.md") {
		hints = append(hints, "GEMINI.md не содержит @AGENTS.md и затеняет AGENTS.md для Gemini — добавь @AGENTS.md или оберни управляемый блок маркерами <!-- yah:start --> / <!-- yah:end -->.")
	}
	if hasClaudeProjectMarkers(target) {
		if chStatus, err := InspectClaudeSessionStartHook(target); err == nil && chStatus != ClaudeHookConnected && chStatus != ClaudeHookNonRegular {
			hints = append(hints, "Для авто-реориентации Claude Code после компакшна подключи SessionStart хук: `yah install --with-claude-hook` (или в `yah install` → Настроить опции).")
		}
	}
	hints = append(hints, extraHints...)
	if len(hints) > 0 {
		fmt.Fprintln(out, "\nОпциональные настройки для этого проекта:")
		for _, h := range hints {
			fmt.Fprintf(out, "  • %s\n", h)
		}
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

func isSelfHost(root string) bool {
	if data, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "module yah" {
				info, err := os.Stat(filepath.Join(root, "internal/templates/files/AGENTS.md"))
				if err == nil && info.Mode().IsRegular() {
					return true
				}
			}
		}
	}
	return false
}

func hasLegacyEmbeddedDocsTrue(root string) bool {
	if isSelfHost(root) {
		return false
	}
	rel := ActiveConfigRelPath(root)
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return false
	}
	var probe struct {
		EmbeddedDocs bool `json:"embedded_docs"`
	}
	if json.Unmarshal(data, &probe) != nil {
		return false
	}
	return probe.EmbeddedDocs
}
