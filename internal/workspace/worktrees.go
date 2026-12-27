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

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/guardrails"
	"github.com/alexkalmuk/ai-harness/internal/worktree"
)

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
func PrepareReadonly(ctx context.Context, git core.GitRunner, root string, stderr io.Writer) (map[string]any, error) {
	resolvedRoot := resolveClean(root)
	cfg, err := LoadConfig(ctx, git, resolvedRoot)
	if err != nil {
		return nil, err
	}
	container := filepath.Join(resolvedRoot, cfg.ReposDir)
	mounted := map[string]any{}

	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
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
				mounted[name] = map[string]any{
					"path":           wtPath,
					"branch":         branchLabel,
					"head":           head,
					"mode":           mode,
					"default_branch": info.DefaultBranch,
				}
			}
			continue
		}
		if !IsGitRepo(ctx, git, info.MainPath) || !hasCommits(ctx, git, info.MainPath) {
			if stderr != nil {
				fmt.Fprintf(stderr, "Пропускаю «%s» (%s): репозиторий недоступен или пуст.\n", name, info.MainPath)
			}
			continue
		}
		if err := os.MkdirAll(container, 0o755); err != nil {
			return nil, err
		}
		startPoint := "HEAD"
		if _, err := git.Run(ctx, info.MainPath, "rev-parse", "--verify", fmt.Sprintf("refs/heads/%s^{commit}", info.DefaultBranch)); err == nil {
			startPoint = "refs/heads/" + info.DefaultBranch
		}
		if _, err := git.Run(ctx, info.MainPath, "worktree", "add", "--quiet", "--detach", wtPath, startPoint); err != nil {
			return nil, err
		}
		head, err := git.Run(ctx, wtPath, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
		mounted[name] = map[string]any{
			"path":           wtPath,
			"branch":         "HEAD",
			"head":           head,
			"mode":           "detached",
			"default_branch": info.DefaultBranch,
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
				DefaultBranch: cfg.DefaultBranch,
				MainPath:      resolvedRoot,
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
		serviceBranch := branch
		if localCfg.Git != nil && localCfg.Git.BranchTemplate != "" {
			ticket := g.ExtractTicket(branch)
			if len(tickets) > 0 && tickets[0] != "" {
				ticket = tickets[0]
			}
			serviceBranch = g.RenderBranchName(slug, ticket)
		}
		branch := serviceBranch
		startRef := "refs/heads/" + info.DefaultBranch
		if !hasPrev && g.FetchEnabled() {
			startRef, err = core.RefreshBase(ctx, git, repoMain, g.Remote, info.DefaultBranch, "")
			if err != nil {
				return nil, nil, err
			}
		}
		if branch == info.DefaultBranch || g.Protected(branch) {
			return nil, nil, fmt.Errorf("Ветка фичи «%s» совпадает с основной веткой «%s» репо «%s».", branch, info.DefaultBranch, name)
		}
		wtPath := filepath.Join(container, name)

		if _, statErr := os.Stat(wtPath); statErr == nil {
			if !IsGitRepo(ctx, git, wtPath) {
				return nil, nil, fmt.Errorf("Путь %s занят и не является Git worktree.", wtPath)
			}
			curBranch := worktreeBranch(ctx, git, wtPath)
			if curBranch == branch {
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
					DefaultBranch: info.DefaultBranch,
					MainPath:      repoMain,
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
			reposState[name] = core.RepoState{
				Base:          baseSHA,
				Branch:        branch,
				DefaultBranch: info.DefaultBranch,
				MainPath:      repoMain,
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
		reposState[name] = core.RepoState{
			Base:          baseSHA,
			Branch:        branch,
			DefaultBranch: info.DefaultBranch,
			MainPath:      repoMain,
		}
	}

	readonlyHeads := map[string]string{}
	affectedSet := map[string]bool{}
	for _, n := range affected {
		affectedSet[n] = true
	}
	for name := range cfg.Repos {
		if affectedSet[name] {
			continue
		}
		wtPath := filepath.Join(container, name)
		if isDir(wtPath) && IsGitRepo(ctx, git, wtPath) {
			if head, err := git.Run(ctx, wtPath, "rev-parse", "HEAD"); err == nil {
				readonlyHeads[name] = head
			}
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
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)

	var removed []string
	for _, name := range names {
		info := cfg.Repos[name]
		wtPath := filepath.Join(container, name)
		if _, statErr := os.Stat(wtPath); os.IsNotExist(statErr) {
			continue
		}
		if !IsGitRepo(ctx, git, wtPath) {
			return nil, fmt.Errorf("В %s находится посторонняя папка %s. Удали её вручную.", container, name)
		}
		status, err := git.Run(ctx, wtPath, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
		if err != nil {
			return nil, err
		}
		if status != "" {
			return nil, fmt.Errorf("Есть несохранённые изменения в %s:\n%s", wtPath, status)
		}
		remaining, err := worktree.PurgeDisposableIgnored(ctx, git, wtPath)
		if err != nil {
			return nil, err
		}
		if len(remaining) > 0 {
			return nil, fmt.Errorf(
				"В worktree «%s» (%s) есть игнорируемые файлы (%s). Сохрани или удали их перед очисткой. Слияние уже выполнено.",
				name, wtPath, remaining[0],
			)
		}
		curBranch := worktreeBranch(ctx, git, wtPath)
		if err := removeGitWorktree(ctx, git, info.MainPath, wtPath, false); err != nil {
			return nil, err
		}
		removed = append(removed, name)
		if deleteBranches && curBranch != "" {
			if mergedInfo, ok := mergedRepos[name]; ok {
				if mergedInfo["merge_strategy"] == "squash" {
					continue
				}
				targetBranch, _ := mergedInfo["default_branch"].(string)
				if targetBranch == "" {
					targetBranch = info.DefaultBranch
				}
				if srcSHA, _ := mergedInfo["source"].(string); srcSHA != "" {
					if _, err := git.Run(ctx, info.MainPath, "merge-base", "--is-ancestor", srcSHA, "refs/heads/"+targetBranch); err != nil {
						return nil, err
					}
				}
				if _, err := git.Run(ctx, info.MainPath, "branch", "-d", curBranch); err != nil {
					return nil, err
				}
			}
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
// honoring git.push_policy and git.protected_branches from .agent-flow.json (with workspace inheritance).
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
	wsProtected := append([]string{cfg.DefaultBranch}, wsGit.EffectiveProtectedBranches()...)
	wsRes, err := guardrails.InstallWithPolicy(ctx, git, root, wsGit.PushPolicy, wsProtected)
	if err != nil {
		return nil, err
	}
	repoResults := map[string]any{}
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		info := cfg.Repos[name]
		if IsGitRepo(ctx, git, info.MainPath) {
			localGateCfg, err := core.LoadGateConfig(info.MainPath)
			if err != nil {
				return nil, err
			}
			repoGit := core.MergeGitConfig(wsGateCfg.Git, localGateCfg.Git)
			protected := append([]string{info.DefaultBranch}, repoGit.EffectiveProtectedBranches()...)
			res, err := guardrails.InstallWithPolicy(ctx, git, info.MainPath, repoGit.PushPolicy, protected)
			if err != nil {
				return nil, err
			}
			repoResults[name] = res
		} else {
			repoResults[name] = "skipped (repo not found)"
		}
	}
	return map[string]any{
		"workspace": wsRes,
		"repos":     repoResults,
	}, nil
}
