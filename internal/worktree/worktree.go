package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yah/internal/core"
)

var disposableIgnoredNames = map[string]bool{
	"node_modules":      true,
	"dist":              true,
	"build":             true,
	"out":               true,
	".next":             true,
	".nuxt":             true,
	".svelte-kit":       true,
	".astro":            true,
	".output":           true,
	".vite":             true,
	".turbo":            true,
	".parcel-cache":     true,
	".cache":            true,
	".storybook-static": true,
	"storybook-static":  true,
	"coverage":          true,
	".nyc_output":       true,
	"playwright-report": true,
	"test-results":      true,
	"__pycache__":       true,
	".pytest_cache":     true,
	".mypy_cache":       true,
	".ruff_cache":       true,
	".tox":              true,
	".nox":              true,
	".hypothesis":       true,
	".coverage":         true,
	"htmlcov":           true,
	".venv":             true,
	"venv":              true,
	"target":            true,
	".gradle":           true,
	".DS_Store":         true,
}

var disposableIgnoredSuffixes = []string{".tsbuildinfo", ".egg-info", ".pyc", ".pyo"}

func listIgnoredPaths(ctx context.Context, git core.GitRunner, root string) ([]string, error) {
	raw, err := git.RunRaw(ctx, root, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory", "--no-empty-directory")
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, entry := range strings.Split(raw, "\x00") {
		if entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func isDisposableIgnored(rel string) bool {
	name := filepath.Base(strings.TrimRight(rel, "/"))
	if disposableIgnoredNames[name] {
		return true
	}
	for _, suffix := range disposableIgnoredSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// PurgeDisposableIgnored removes disposable gitignored build/cache artifacts inside root
// and returns any remaining ignored paths.
func PurgeDisposableIgnored(ctx context.Context, git core.GitRunner, root string) ([]string, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		resolvedRoot = filepath.Clean(root)
	}
	entries, err := listIgnoredPaths(ctx, git, resolvedRoot)
	if err != nil {
		return nil, err
	}
	for _, rel := range entries {
		if !isDisposableIgnored(rel) {
			continue
		}
		target := filepath.Join(resolvedRoot, strings.TrimRight(rel, "/"))
		info, lerr := os.Lstat(target)
		if lerr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(target)
			continue
		}
		resolvedTarget, rerr := filepath.EvalSymlinks(target)
		if rerr != nil {
			continue
		}
		relCheck, rerr := filepath.Rel(resolvedRoot, resolvedTarget)
		if rerr != nil || strings.HasPrefix(relCheck, "..") {
			continue
		}
		if info.IsDir() {
			_ = os.RemoveAll(target)
		} else {
			_ = os.Remove(target)
		}
	}
	purgeUnmodifiedIncluded(ctx, git, resolvedRoot)
	return listIgnoredPaths(ctx, git, resolvedRoot)
}

// FindFeature finds a single Orca worktree for branch in repo.
func FindFeature(ctx context.Context, orca core.OrcaClient, root, repo, branch string) (map[string]any, error) {
	listing, err := orca.JSON(ctx, root, "worktree", "list", "--repo", repo, "--limit", "10000")
	if err != nil {
		return nil, err
	}
	if truncated, _ := listing["truncated"].(bool); truncated {
		return nil, errors.New("Orca вернула неполный список worktree проекта.")
	}
	rows, _ := listing["worktrees"].([]any)
	var matches []map[string]any
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		b, _ := row["branch"].(string)
		b = strings.TrimPrefix(b, "refs/heads/")
		if b == branch {
			matches = append(matches, row)
		}
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("Orca показала несколько worktree для ветки %s.", branch)
	}
	if len(matches) == 0 {
		return nil, nil
	}
	return matches[0], nil
}

// PrepareOptions configures feature worktree discovery/creation.
type PrepareOptions struct {
	TargetBranch      string
	Repository        string
	Slug              string
	Ticket            string
	Base              string
	Branch            string
	BranchTemplate    string
	FetchBeforeBranch bool
	Remote            string
	Existing          bool
	Activate          bool
	DefaultBranchFn   func(root string) (string, error)
	PrepareReadonly   func(workspacePath string) (map[string]any, error)
}

// Prepare creates or finds a shared Orca Git worktree for a feature.
func Prepare(ctx context.Context, git core.GitRunner, orca core.OrcaClient, opts PrepareOptions) (map[string]any, error) {
	if !core.ValidSlug(opts.Slug) {
		return nil, errors.New("Имя фичи должно состоять из строчных латинских букв, цифр и дефисов.")
	}
	expanded := expandUser(opts.Repository)
	absRepo, err := filepath.Abs(expanded)
	if err != nil {
		return nil, err
	}
	absRepo, err = filepath.EvalSymlinks(absRepo)
	if err != nil {
		return nil, err
	}
	top, err := git.Run(ctx, absRepo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(top)
	if err != nil {
		root = filepath.Clean(top)
	}
	branchArg := strings.TrimSpace(opts.Branch)
	if branchArg == "" {
		g := core.GitConfig{BranchTemplate: opts.BranchTemplate}
		branchArg = g.RenderBranchName(opts.Slug, opts.Ticket)
	}
	branch, err := git.Run(ctx, root, "check-ref-format", "--branch", branchArg)
	if err != nil {
		return nil, err
	}
	defaultBranch := "main"
	if opts.DefaultBranchFn != nil {
		if db, err := opts.DefaultBranchFn(root); err == nil && db != "" {
			defaultBranch = db
		}
	}
	target := opts.TargetBranch
	if target == "" {
		target = defaultBranch
	}
	if branch == "main" || branch == target || branch == defaultBranch {
		return nil, fmt.Errorf("Для фичи нужна отдельная ветка. В %s пишет только подтверждённый FLOW finish.", target)
	}

	showRes, err := orca.JSON(ctx, root, "worktree", "show", "--worktree", "path:"+root)
	if err != nil {
		return nil, err
	}
	proj, _ := showRes["worktree"].(map[string]any)
	repoID, _ := proj["repoId"].(string)
	if repoID == "" {
		return nil, errors.New("Orca не вернула repoId для текущего worktree.")
	}
	repoSelector := "id:" + repoID

	wt, err := FindFeature(ctx, orca, root, repoSelector, branch)
	if err != nil {
		return nil, err
	}
	created := wt == nil
	if created {
		if !opts.FetchBeforeBranch && opts.Base == "" && (opts.DefaultBranchFn != nil || opts.TargetBranch != "") && !opts.Existing {
			opts.Base = core.CachedBase(ctx, git, root, opts.Remote, target)
		}
		if opts.FetchBeforeBranch && !opts.Existing {
			opts.Base, err = core.RefreshBase(ctx, git, root, opts.Remote, target, opts.Base)
			if err != nil {
				return nil, err
			}
		}
		if opts.Existing {
			return nil, fmt.Errorf("Worktree для %s ещё нет.", branch)
		}
		existingRef, err := git.Run(ctx, root, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
		if err != nil {
			return nil, err
		}
		if existingRef != "" {
			return nil, fmt.Errorf("Ветка %s есть в Git. Открой её worktree в Orca перед повтором.", branch)
		}
		createArgs := []string{"worktree", "create", "--repo", repoSelector, "--no-parent", "--name", opts.Slug, "--branch", branch}
		if opts.Base != "" {
			base, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", opts.Base+"^{commit}")
			if err != nil {
				return nil, err
			}
			createArgs = append(createArgs, "--base-branch", base)
		} else {
			revList, err := git.Run(ctx, root, "rev-list", "--max-count=1", "--all")
			if err != nil || revList == "" {
				return nil, errors.New("Создай первый Git-коммит перед созданием worktree.")
			}
		}
		createdRes, err := orca.JSON(ctx, root, createArgs...)
		if err != nil {
			return nil, err
		}
		wt, _ = createdRes["worktree"].(map[string]any)
		if wt == nil {
			return nil, errors.New("Orca не вернула созданный worktree.")
		}
		gotBranch, _ := wt["branch"].(string)
		if strings.TrimPrefix(gotBranch, "refs/heads/") != branch {
			return nil, fmt.Errorf("Orca создала %s вместо %s. Проверь %v перед повтором.", gotBranch, branch, wt["path"])
		}
	}

	wtPathStr, _ := wt["path"].(string)
	wsPath, err := filepath.EvalSymlinks(wtPathStr)
	if err != nil {
		return nil, err
	}

	sourceRoot := mainWorktreeRoot(ctx, git, root)
	copiedFiles, err := CopyIncludedFiles(ctx, git, sourceRoot, wsPath)
	if err != nil {
		return nil, err
	}

	var mountedRepos map[string]any
	if opts.PrepareReadonly != nil {
		if _, err := os.Stat(filepath.Join(wsPath, "workspace.json")); err == nil {
			mountedRepos, err = opts.PrepareReadonly(wsPath)
			if err != nil {
				return nil, err
			}
		}
	}

	wtID, _ := wt["id"].(string)
	if opts.Activate && wtID != "" {
		if _, err := orca.JSON(ctx, root, "worktree", "activate", "--worktree", "id:"+wtID); err != nil {
			return nil, err
		}
	}

	head, err := git.Run(ctx, wsPath, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"worktree_id": wtID,
		"worktree":    wsPath,
		"branch":      branch,
		"head":        head,
		"created":     created,
	}
	if mountedRepos != nil {
		payload["workspace"] = true
		payload["repos"] = mountedRepos
	}
	if len(copiedFiles) > 0 {
		payload["copied_files"] = copiedFiles
	}
	return payload, nil
}

func mainWorktreeRoot(ctx context.Context, git core.GitRunner, root string) string {
	raw, err := git.RunRaw(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return root
	}
	for _, token := range strings.Split(raw, "\x00") {
		if strings.HasPrefix(token, "worktree ") {
			candidate := strings.TrimPrefix(token, "worktree ")
			if candidate != "" {
				if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
					return resolved
				}
				return filepath.Clean(candidate)
			}
		}
	}
	return root
}

func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
