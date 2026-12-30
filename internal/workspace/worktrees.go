package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/worktree"
)

func runPool(n, limit int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	if limit == 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(idx)
		}(i)
	}
	wg.Wait()
}

// IsGitRepo reports whether path is inside a valid Git working tree.
func IsGitRepo(ctx context.Context, git core.GitRunner, path string) bool {
	if !isDir(path) {
		return false
	}
	out, err := git.Run(ctx, path, "rev-parse", "--is-inside-work-tree")
	return err == nil && out == "true"
}

func hasCommits(ctx context.Context, git core.GitRunner, repoPath string) bool {
	out, err := git.Run(ctx, repoPath, "rev-list", "--max-count=1", "--all")
	return err == nil && out != ""
}

// DetectDefaultBranch detects the active/default branch of a local git repo.
func DetectDefaultBranch(ctx context.Context, git core.GitRunner, repoPath string) string {
	if branch, err := git.Run(ctx, repoPath, "symbolic-ref", "--short", "HEAD"); err == nil && branch != "" {
		return branch
	}
	for _, candidate := range []string{"main", "master"} {
		if _, err := git.Run(ctx, repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+candidate); err == nil {
			return candidate
		}
	}
	return "main"
}

func verifyRepoReady(ctx context.Context, git core.GitRunner, info RepoEntry) (string, error) {
	if !IsGitRepo(ctx, git, info.MainPath) {
		return "", fmt.Errorf("Репозиторий «%s» не найден или не является Git-репо: %s", info.Name, info.MainPath)
	}
	if !hasCommits(ctx, git, info.MainPath) {
		return "", fmt.Errorf("В репозитории «%s» (%s) нет коммитов. Создай первый коммит.", info.Name, info.MainPath)
	}
	if _, err := git.Run(ctx, info.MainPath, "rev-parse", "--verify", fmt.Sprintf("refs/heads/%s^{commit}", info.DefaultBranch)); err != nil {
		return "", fmt.Errorf("В репозитории «%s» нет ветки «%s». Проверь default_branch в %s.", info.Name, info.DefaultBranch, ConfigName)
	}
	return info.MainPath, nil
}

func worktreeBranch(ctx context.Context, git core.GitRunner, wtPath string) string {
	out, err := git.Run(ctx, wtPath, "branch", "--show-current")
	if err != nil {
		return ""
	}
	return out
}

func removeGitWorktree(ctx context.Context, git core.GitRunner, repoMain, wtPath string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, wtPath)
	_, err := git.Run(ctx, repoMain, args...)
	return err
}

// PrepareReadonly mounts detached read-only worktrees for all registered repos not yet mounted.
// In "auto" mode (default), workspaces with <= LargeThreshold repos mount eagerly, while larger
// workspaces use "lazy" mode (0 eager worktrees; use MountReadonly / clean-ref reads on demand).
func PrepareReadonly(ctx context.Context, git core.GitRunner, root string, stderr io.Writer) (map[string]any, error) {
	resolvedRoot := resolveClean(root)
	cfg, err := LoadConfig(ctx, git, resolvedRoot)
	if err != nil {
		return nil, err
	}
	if cfg.EffectiveMountMode() == "lazy" {
		return map[string]any{}, nil
	}
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	return mountReadonlyList(ctx, git, resolvedRoot, cfg, names, MountOptions{}, stderr, true)
}

// MountOptions controls on-demand read-only mounting behavior.
type MountOptions struct {
	Fetch  bool
	Remote string
}

// MountReadonly mounts detached read-only worktrees for the explicitly requested repo names.
func MountReadonly(ctx context.Context, git core.GitRunner, root string, names []string, stderr io.Writer) (map[string]any, error) {
	return MountReadonlyWithOptions(ctx, git, root, names, MountOptions{}, stderr)
}

// MountReadonlyWithOptions mounts detached read-only worktrees for the explicitly requested
// repo names, optionally fetching from remote first so detached worktrees start from fresh
// origin/<default_branch> without touching any dirty MainPath checkout.
func MountReadonlyWithOptions(ctx context.Context, git core.GitRunner, root string, names []string, opts MountOptions, stderr io.Writer) (map[string]any, error) {
	resolvedRoot := resolveClean(root)
	cfg, err := LoadConfig(ctx, git, resolvedRoot)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("Укажи хотя бы один репозиторий для монтирования.")
	}
	if !opts.Fetch {
		if rootCfg, err := core.LoadGateConfig(resolvedRoot); err == nil && rootCfg.EffectiveGit().FetchEnabled() {
			opts.Fetch = true
			if opts.Remote == "" {
				opts.Remote = rootCfg.EffectiveGit().Remote
			}
		}
	}
	seen := map[string]bool{}
	unique := make([]string, 0, len(names))
	var unknown []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := cfg.Repos[name]; !ok {
			unknown = append(unknown, name)
			continue
		}
		unique = append(unique, name)
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("Неизвестные репозитории: %s. Проверь %s.", strings.Join(unknown, ", "), ConfigName)
	}
	sort.Strings(unique)
	return mountReadonlyList(ctx, git, resolvedRoot, cfg, unique, opts, stderr, false)
}

func mountReadonlyList(
	ctx context.Context,
	git core.GitRunner,
	resolvedRoot string,
	cfg Config,
	names []string,
	opts MountOptions,
	stderr io.Writer,
	skipUnavailable bool,
) (map[string]any, error) {
	container := filepath.Join(resolvedRoot, cfg.ReposDir)
	if len(names) > 0 {
		if err := os.MkdirAll(container, 0o755); err != nil {
			return nil, err
		}
	}

	type mountOutcome struct {
		name  string
		entry map[string]any
		warn  string
		err   error
	}
	outcomes := make([]mountOutcome, len(names))
	runPool(len(names), DefaultWorkerConcurrency, func(i int) {
		name := names[i]
		info := cfg.Repos[name]
		wtPath := filepath.Join(container, name)
		if _, statErr := os.Stat(wtPath); statErr == nil {
			if IsGitRepo(ctx, git, wtPath) {
				b := worktreeBranch(ctx, git, wtPath)
				head, _ := git.Run(ctx, wtPath, "rev-parse", "HEAD")
				mode := "detached"
				branchLabel := "HEAD"
				if b != "" {
					mode = "branch"
					branchLabel = b
				}
				outcomes[i] = mountOutcome{
					name: name,
					entry: map[string]any{
						"path":           wtPath,
						"branch":         branchLabel,
						"head":           head,
						"mode":           mode,
						"default_branch": info.DefaultBranch,
					},
				}
			}
			return
		}
		if !IsGitRepo(ctx, git, info.MainPath) || !hasCommits(ctx, git, info.MainPath) {
			if skipUnavailable {
				outcomes[i] = mountOutcome{
					name: name,
					warn: fmt.Sprintf("Пропускаю «%s» (%s): репозиторий недоступен или пуст.\n", name, info.MainPath),
				}
			} else {
				outcomes[i] = mountOutcome{
					name: name,
					err:  fmt.Errorf("Репозиторий «%s» (%s) недоступен или пуст.", name, info.MainPath),
				}
			}
			return
		}
		startPoint := "HEAD"
		if opts.Fetch {
			remote := opts.Remote
			if remote == "" {
				remote = "origin"
			}
			if refreshed, rerr := core.RefreshBase(ctx, git, info.MainPath, remote, info.DefaultBranch, ""); rerr == nil && refreshed != "" {
				startPoint = refreshed
			}
		}
		if startPoint == "HEAD" {
			fullRef, _ := ResolveCleanRef(ctx, git, info.MainPath, info.DefaultBranch, opts.Remote)
			if fullRef != "" {
				startPoint = fullRef
			}
		}
		if _, err := git.Run(ctx, info.MainPath, "worktree", "add", "--quiet", "--detach", wtPath, startPoint); err != nil {
			outcomes[i] = mountOutcome{name: name, err: err}
			return
		}
		head, err := git.Run(ctx, wtPath, "rev-parse", "HEAD")
		if err != nil {
			outcomes[i] = mountOutcome{name: name, err: err}
			return
		}
		outcomes[i] = mountOutcome{
			name: name,
			entry: map[string]any{
				"path":           wtPath,
				"branch":         "HEAD",
				"head":           head,
				"mode":           "detached",
				"default_branch": info.DefaultBranch,
			},
		}
	})

	mounted := map[string]any{}
	for _, out := range outcomes {
		if out.warn != "" && stderr != nil {
			fmt.Fprint(stderr, out.warn)
		}
		if out.err != nil {
			return nil, out.err
		}
		if out.entry != nil {
			mounted[out.name] = out.entry
		}
	}
	return mounted, nil
}

// EnsureFeatureWorktrees creates or promotes feature branch worktrees for affected repos.
func EnsureFeatureWorktrees(
	ctx context.Context,
	git core.GitRunner,
	root, slug string,
	affected []string,
	branch string,
	existing map[string]core.RepoState, tickets ...string,
) (map[string]core.RepoState, map[string]string, error) {
	state := &core.FlowState{Repos: existing}
	if len(tickets) > 0 {
		state.Ticket = tickets[0]
	}
	return EnsureTaskWorktrees(ctx, git, root, slug, affected, branch, state)
}

func EnsureTaskWorktrees(ctx context.Context, git core.GitRunner, root, slug string, affected []string, branch string, state *core.FlowState) (map[string]core.RepoState, map[string]string, error) {
	existing := state.Repos
	resolvedRoot := resolveClean(root)
	cfg, err := LoadConfig(ctx, git, resolvedRoot)
	if err != nil {
		return nil, nil, err
	}
	if len(affected) == 0 {
		return nil, nil, errors.New("В spec.md нужно указать хотя бы один репозиторий в «Затронутые репозитории».")
	}
	var unknown []string
	hasChild := false
	for _, name := range affected {
		if name == WorkspaceRepoName {
			continue
		}
		hasChild = true
		if _, ok := cfg.Repos[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return nil, nil, fmt.Errorf("Неизвестные репозитории в spec.md: %s. Проверь %s.", strings.Join(unknown, ", "), ConfigName)
	}

	container := filepath.Join(resolvedRoot, cfg.ReposDir)
	if hasChild {
		if err := os.MkdirAll(container, 0o755); err != nil {
			return nil, nil, err
		}
	}

	rootCfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, nil, err
	}
	reposState := make(map[string]core.RepoState, len(affected))
	for _, name := range affected {
		prev, hasPrev := existing[name]
		if name == WorkspaceRepoName {
			baseSHA := prev.Base
			if baseSHA == "" {
				baseSHA, err = git.Run(ctx, resolvedRoot, "rev-parse", "HEAD")
				if err != nil {
					return nil, nil, err
				}
			}
			reposState[name] = core.RepoState{
				Base:          baseSHA,
				Branch:        branch,
				DefaultBranch: cfg.DefaultBranch, TargetBranch: state.TargetBranch, WorkType: state.WorkType,
				MainPath: resolvedRoot,
			}
			continue
		}

		info := cfg.Repos[name]
		repoMain, err := verifyRepoReady(ctx, git, info)
		if err != nil {
			return nil, nil, err
		}
		localCfg, err := core.LoadGateConfig(repoMain)
		if err != nil {
			return nil, nil, err
		}
		g := core.MergeGitConfig(rootCfg.Git, localCfg.Git)
		g.DefaultBranch = info.DefaultBranch
		key, target := prev.WorkType, prev.TargetBranch
		if !hasPrev {
			key = state.WorkType
			if g.Branches[key].Into == "" {
				key = g.DefaultType()
			}
			target = state.RepoTargets[name]
			if target == "" && (localCfg.Git == nil || localCfg.Git.Branches == nil) && g.DefaultType() != "" {
				target = state.TargetBranch
			}
			key, target, err = g.ResolveTask(ctx, git, repoMain, key, target)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		baseBranch := target
		if baseBranch == "" {
			baseBranch = info.DefaultBranch
		}
		g = g.ForTask(key)
		serviceBranch := branch
		if hasPrev && prev.Branch != "" {
			serviceBranch = prev.Branch
		} else if localCfg.Git != nil && (localCfg.Git.BranchTemplate != "" || localCfg.Git.Branches != nil) {
			ticket := g.ExtractTicket(branch)
			if state.Ticket != "" {
				ticket = state.Ticket
			}
			serviceBranch = g.RenderBranchName(slug, ticket)
		}
		branch := serviceBranch
		startRef := "refs/heads/" + baseBranch
		if !hasPrev {
			startRef, err = core.ResolveTargetBase(ctx, git, repoMain, g.FetchEnabled(), g.Remote, baseBranch, "")
			if err != nil {
				return nil, nil, err
			}
		}
		if branch == baseBranch || branch == info.DefaultBranch || g.Protected(branch) {
			return nil, nil, fmt.Errorf("Ветка фичи «%s» совпадает с основной веткой «%s» репо «%s».", branch, info.DefaultBranch, name)
		}
		wtPath := filepath.Join(container, name)

		if _, statErr := os.Stat(wtPath); statErr == nil {
			if !IsGitRepo(ctx, git, wtPath) {
				return nil, nil, fmt.Errorf("Путь %s занят и не является Git worktree.", wtPath)
			}
			curBranch := worktreeBranch(ctx, git, wtPath)
			if curBranch == branch {
				if _, err := worktree.CopyIncludedFiles(ctx, git, repoMain, wtPath); err != nil {
					return nil, nil, err
				}
				baseSHA := prev.Base
				if !hasPrev || baseSHA == "" {
					baseSHA, err = git.Run(ctx, repoMain, "rev-parse", startRef)
					if err != nil {
						return nil, nil, err
					}
				}
				reposState[name] = core.RepoState{
					Base:          baseSHA,
					Branch:        branch,
					DefaultBranch: info.DefaultBranch, TargetBranch: target, WorkType: key,
					MainPath: repoMain,
				}
				continue
			}
			if curBranch != "" {
				return nil, nil, fmt.Errorf("В %s открыта ветка «%s» вместо «%s».", wtPath, curBranch, branch)
			}
			// Detached read-only worktree -> promote cleanly onto feature branch.
			status, err := git.Run(ctx, wtPath, "status", "--porcelain", "--untracked-files=all")
			if err != nil {
				return nil, nil, err
			}
			if status != "" {
				return nil, nil, fmt.Errorf("В read-only worktree %s есть незакоммиченные правки:\n%s", wtPath, status)
			}
			baseSHA, err := git.Run(ctx, repoMain, "rev-parse", startRef)
			if err != nil {
				return nil, nil, err
			}
			existingRef, err := git.Run(ctx, repoMain, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
			if err != nil {
				return nil, nil, err
			}
			if existingRef != "" {
				return nil, nil, fmt.Errorf("Ветка %s уже существует в репозитории «%s». Удали или используй её явно.", branch, name)
			}
			if _, err := git.Run(ctx, wtPath, "checkout", "-q", "-b", branch, baseSHA); err != nil {
				return nil, nil, err
			}
			if _, err := worktree.CopyIncludedFiles(ctx, git, repoMain, wtPath); err != nil {
				return nil, nil, err
			}
			reposState[name] = core.RepoState{
				Base:          baseSHA,
				Branch:        branch,
				DefaultBranch: info.DefaultBranch, TargetBranch: target, WorkType: key,
				MainPath: repoMain,
			}
			continue
		}

		existingRef, err := git.Run(ctx, repoMain, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
		if err != nil {
			return nil, nil, err
		}
		if existingRef != "" {
			return nil, nil, fmt.Errorf("Ветка %s уже существует в репозитории «%s». Проверь существующие worktree.", branch, name)
		}
		baseSHA, err := git.Run(ctx, repoMain, "rev-parse", startRef)
		if err != nil {
			return nil, nil, err
		}
		if _, err := git.Run(ctx, repoMain, "worktree", "add", "--quiet", "-b", branch, wtPath, baseSHA); err != nil {
			return nil, nil, err
		}
		if _, err := worktree.CopyIncludedFiles(ctx, git, repoMain, wtPath); err != nil {
			return nil, nil, err
		}
		reposState[name] = core.RepoState{
			Base:          baseSHA,
			Branch:        branch,
			DefaultBranch: info.DefaultBranch, TargetBranch: target, WorkType: key,
			MainPath: repoMain,
		}
	}

	readonlyHeads := map[string]string{}
	affectedSet := map[string]bool{}
	for _, n := range affected {
		affectedSet[n] = true
	}
	var roCandidates []string
	for name := range cfg.Repos {
		if affectedSet[name] {
			continue
		}
		wtPath := filepath.Join(container, name)
		if isDir(wtPath) {
			roCandidates = append(roCandidates, name)
		}
	}
	sort.Strings(roCandidates)
	roResults := make([]string, len(roCandidates))
	runPool(len(roCandidates), DefaultWorkerConcurrency, func(i int) {
		wtPath := filepath.Join(container, roCandidates[i])
		if IsGitRepo(ctx, git, wtPath) {
			if head, err := git.Run(ctx, wtPath, "rev-parse", "HEAD"); err == nil {
				roResults[i] = head
			}
		}
	})
	for i, name := range roCandidates {
		if roResults[i] != "" {
			readonlyHeads[name] = roResults[i]
		}
	}
	return reposState, readonlyHeads, nil
}

// RemoveMountedWorktrees safely removes all child git worktrees inside root/repos/.
func RemoveMountedWorktrees(
	ctx context.Context,
	git core.GitRunner,
	root string,
	mergedRepos map[string]map[string]any,
	deleteBranches bool,
) ([]string, error) {
	resolvedRoot := resolveClean(root)
	cfg, err := LoadConfig(ctx, git, resolvedRoot)
	if err != nil {
		return nil, err
	}
	container := filepath.Join(resolvedRoot, cfg.ReposDir)
	if !isDir(container) {
		return nil, nil
	}
	var mountedNames []string
	for name := range cfg.Repos {
		wtPath := filepath.Join(container, name)
		if _, statErr := os.Stat(wtPath); statErr == nil {
			mountedNames = append(mountedNames, name)
		}
	}
	sort.Strings(mountedNames)

	rootGate, _ := core.LoadGateConfig(resolvedRoot)

	type removeOutcome struct {
		name string
		err  error
	}
	outcomes := make([]removeOutcome, len(mountedNames))
	runPool(len(mountedNames), DefaultWorkerConcurrency, func(i int) {
		name := mountedNames[i]
		info := cfg.Repos[name]
		wtPath := filepath.Join(container, name)
		if !IsGitRepo(ctx, git, wtPath) {
			outcomes[i] = removeOutcome{err: fmt.Errorf("В %s находится посторонняя папка %s. Удали её вручную.", container, name)}
			return
		}
		status, err := git.Run(ctx, wtPath, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
		if err != nil {
			outcomes[i] = removeOutcome{err: err}
			return
		}
		if status != "" {
			outcomes[i] = removeOutcome{err: fmt.Errorf("Есть несохранённые изменения в %s:\n%s", wtPath, status)}
			return
		}
		remaining, err := worktree.PurgeDisposableIgnored(ctx, git, wtPath)
		if err != nil {
			outcomes[i] = removeOutcome{err: err}
			return
		}
		if len(remaining) > 0 {
			outcomes[i] = removeOutcome{err: fmt.Errorf(
				"В worktree «%s» (%s) есть игнорируемые файлы (%s). Сохрани или удали их перед очисткой. Слияние уже выполнено.",
				name, wtPath, remaining[0],
			)}
			return
		}
		curBranch := worktreeBranch(ctx, git, wtPath)
		var verifyDelete func() error
		if m, ok := mergedRepos[name]; ok && deleteBranches && curBranch != "" {
			target, _ := m["target_branch"].(string)
			if target == "" {
				target, _ = m["default_branch"].(string)
			}
			if target == "" {
				target = info.DefaultBranch
			}
			src, _ := m["source"].(string)
			commit, _ := m["commit"].(string)
			if commit == "" {
				commit = src
			}
			strategy, _ := m["merge_strategy"].(string)
			head, err := git.Run(ctx, wtPath, "rev-parse", "HEAD")
			if err != nil || src == "" || head != src || m["branch"] != nil && m["branch"] != curBranch || curBranch == target {
				outcomes[i] = removeOutcome{err: fmt.Errorf("%s: worktree изменился после слияния", name)}
				return
			}
			// Pre-check ancestry before removing the worktree directory.
			localGate, _ := core.LoadGateConfig(info.MainPath)
			remote := core.MergeGitConfig(rootGate.Git, localGate.Git).Normalized().Remote
			targetRef := core.ResolveTargetRef(ctx, git, info.MainPath, target, remote)
			if _, err := git.Run(ctx, info.MainPath, "merge-base", "--is-ancestor", "--end-of-options", commit, targetRef); err != nil {
				outcomes[i] = removeOutcome{err: err}
				return
			}
			if strategy != "squash" {
				if _, err := git.Run(ctx, info.MainPath, "merge-base", "--is-ancestor", "--end-of-options", src, commit); err != nil {
					outcomes[i] = removeOutcome{err: err}
					return
				}
			}
			verifyDelete = func() error {
				return core.VerifyAndDeleteMergedRefForRemote(ctx, git, info.MainPath, curBranch, target, remote, src, commit, strategy)
			}
		}
		if err := removeGitWorktree(ctx, git, info.MainPath, wtPath, false); err != nil {
			outcomes[i] = removeOutcome{err: err}
			return
		}
		if verifyDelete != nil {
			if err := verifyDelete(); err != nil {
				outcomes[i] = removeOutcome{err: err}
				return
			}
		}
		outcomes[i] = removeOutcome{name: name}
	})

	var removed []string
	for _, out := range outcomes {
		if out.err != nil {
			return nil, out.err
		}
		if out.name != "" {
			removed = append(removed, out.name)
		}
	}

	if entries, err := os.ReadDir(container); err == nil {
		if len(entries) > 0 {
			var leftover []string
			for i, e := range entries {
				if i >= 5 {
					break
				}
				leftover = append(leftover, e.Name())
			}
			return nil, fmt.Errorf("В %s остались неизвестные файлы/папки: %s. Удали их вручную.", container, strings.Join(leftover, ", "))
		}
		_ = os.Remove(container)
	}
	return removed, nil
}

// InstallWorkspaceGuardrails installs git guardrails in workspace root and all registered repos,
// honoring git.push_policy and git.protected_branches from .yah.json (with workspace inheritance).
func InstallWorkspaceGuardrails(ctx context.Context, git core.GitRunner, root string) (map[string]any, error) {
	cfg, err := LoadConfig(ctx, git, root)
	if err != nil {
		return nil, err
	}
	wsGateCfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	wsGit := wsGateCfg.EffectiveGit()
	wsGit.DefaultBranch = cfg.DefaultBranch
	wsRes, err := guardrails.InstallConfig(ctx, git, root, wsGit)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	type guardOutcome struct {
		name string
		res  any
		err  error
	}
	outcomes := make([]guardOutcome, len(names))
	runPool(len(names), DefaultWorkerConcurrency, func(i int) {
		name := names[i]
		info := cfg.Repos[name]
		if !IsGitRepo(ctx, git, info.MainPath) {
			outcomes[i] = guardOutcome{name: name, res: "skipped (repo not found)"}
			return
		}
		localGateCfg, err := core.LoadGateConfig(info.MainPath)
		if err != nil {
			outcomes[i] = guardOutcome{name: name, err: err}
			return
		}
		repoGit := core.MergeGitConfig(wsGateCfg.Git, localGateCfg.Git)
		repoGit.DefaultBranch = info.DefaultBranch
		res, err := guardrails.InstallConfig(ctx, git, info.MainPath, repoGit)
		if err != nil {
			outcomes[i] = guardOutcome{name: name, err: err}
			return
		}
		outcomes[i] = guardOutcome{name: name, res: res}
	})
	repoResults := make(map[string]any, len(names))
	for _, out := range outcomes {
		if out.err != nil {
			return nil, out.err
		}
		repoResults[out.name] = out.res
	}
	return map[string]any{
		"workspace": wsRes,
		"repos":     repoResults,
	}, nil
}

// ResolveSelection resolves the root now and validates service overrides or service-defined task types.
func ResolveSelection(ctx context.Context, git core.GitRunner, root string, g core.GitConfig, sel *core.TaskSelection) error {
	if !IsWorkspace(root) {
		if len(sel.RepoTargets) > 0 {
			return errors.New("--target repo=branch доступен только в multi-repo workspace")
		}
		var err error
		sel.WorkType, sel.TargetBranch, err = g.ResolveTask(ctx, git, root, sel.WorkType, sel.TargetBranch)
		return err
	}
	cfg, err := LoadConfig(ctx, git, root)
	if err != nil {
		return err
	}
	rootGate, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}
	loadServiceGit := func(info RepoEntry) (core.GitConfig, bool, error) {
		if !IsGitRepo(ctx, git, info.MainPath) {
			return core.GitConfig{}, false, nil
		}
		localCfg, err := core.LoadGateConfig(info.MainPath)
		if err != nil {
			return core.GitConfig{}, false, err
		}
		sg := core.MergeGitConfig(rootGate.Git, localCfg.Git)
		sg.DefaultBranch = info.DefaultBranch
		return sg, true, nil
	}
	for name, target := range sel.RepoTargets {
		info, ok := cfg.Repos[name]
		if !ok {
			return fmt.Errorf("--target: неизвестный сервис %s", name)
		}
		sg, ready, err := loadServiceGit(info)
		if err != nil {
			return err
		}
		if ready {
			svcKey := sel.WorkType
			if svcKey != "" && sg.Branches[svcKey].Into == "" {
				svcKey = sg.DefaultType()
			}
			if _, _, err := sg.ResolveTask(ctx, git, info.MainPath, svcKey, target); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if sel.WorkType != "" && g.Branches[sel.WorkType].Into == "" {
		knownInService := false
		for _, info := range cfg.Repos {
			sg, ready, err := loadServiceGit(info)
			if err != nil {
				return err
			}
			if ready && sg.Branches[sel.WorkType].Into != "" {
				knownInService = true
				break
			}
		}
		if !knownInService {
			return fmt.Errorf("неизвестный --type %q", sel.WorkType)
		}
		_, rootTarget, err := g.ResolveTask(ctx, git, root, "", sel.TargetBranch)
		if err != nil {
			return err
		}
		sel.TargetBranch = rootTarget
		return nil
	}
	sel.WorkType, sel.TargetBranch, err = g.ResolveTask(ctx, git, root, sel.WorkType, sel.TargetBranch)
	return err
}
