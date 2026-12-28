package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ReadFileOptions configures clean-ref file reads via `workspace read`.
type ReadFileOptions struct {
	Repo      string
	RelPath   string
	Ref       string // optional explicit ref; defaults to mounted worktree or ResolveCleanRef
	Remote    string
	StartLine int // 1-indexed inclusive; 0 means start from line 1
	EndLine   int // 1-indexed inclusive; 0 means up to MaxLines (default 400)
	MaxLines  int // default 400 when EndLine == 0
}

// ReadFileResult holds the clean file content returned by `workspace read`.
type ReadFileResult struct {
	Repo       string `json:"repo"`
	Path       string `json:"path"`
	Ref        string `json:"ref"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Truncated  bool   `json:"truncated,omitempty"`
	Content    string `json:"content"`
}

// ParseRepoPathSpec parses "<repo>:<rel/path>" into repo name and normalized relative path.
func ParseRepoPathSpec(spec string) (repo, relPath string, err error) {
	idx := strings.Index(spec, ":")
	if idx <= 0 || idx == len(spec)-1 {
		return "", "", fmt.Errorf("Ожидается формат <repo>:<path>, получено: %q.", spec)
	}
	repo = strings.TrimSpace(spec[:idx])
	relPath = normalizeGitRelPath(spec[idx+1:])
	if repo == "" || relPath == "" {
		return "", "", fmt.Errorf("Некорректный путь %q (ожидается <repo>:<path>).", spec)
	}
	return repo, relPath, nil
}

func validateGitRef(ref string) error {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "-") || strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return fmt.Errorf("Недопустимый git ref: %q.", ref)
	}
	return nil
}

func normalizeGitRelPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.TrimLeft(s, "/")
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}

// ReadRepoFile reads a file from a workspace repository cleanly:
//   - if the repo is mounted in repos/<name> and no explicit --ref is given, reads from the mounted worktree;
//   - otherwise reads directly from git's object database at ResolveCleanRef (origin/<default_branch> or <default_branch>),
//     completely ignoring dirty files or non-default branches in MainPath.
func ReadRepoFile(ctx context.Context, git core.GitRunner, root string, cfg Config, opts ReadFileOptions) (ReadFileResult, error) {
	repoName := strings.TrimSpace(opts.Repo)
	entry, ok := cfg.Repos[repoName]
	if !ok {
		return ReadFileResult{}, fmt.Errorf("Неизвестный репозиторий «%s». Проверь %s.", repoName, ConfigName)
	}
	rel := normalizeGitRelPath(opts.RelPath)
	if rel == "" {
		return ReadFileResult{}, fmt.Errorf("Некорректный относительный путь: %q.", opts.RelPath)
	}

	var rawContent string
	refLabel := strings.TrimSpace(opts.Ref)
	if err := validateGitRef(refLabel); err != nil {
		return ReadFileResult{}, err
	}
	wtPath := RepoWorktreePath(root, cfg, repoName)

	if refLabel == "" && isDir(wtPath) && fileExists(filepath.Join(wtPath, ".git")) {
		full := filepath.Join(wtPath, filepath.FromSlash(rel))
		if !core.IsContainedPath(wtPath, full) {
			return ReadFileResult{}, fmt.Errorf("Путь выходит за пределы репозитория: %s", rel)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return ReadFileResult{}, fmt.Errorf("Не удалось прочитать %s:%s из worktree: %w", repoName, rel, err)
		}
		rawContent = string(data)
		refLabel = "worktree"
	} else {
		fullRef := refLabel
		if fullRef == "" {
			fullRef, refLabel = ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, opts.Remote)
		}
		out, err := git.RunRaw(ctx, entry.MainPath, "show", "--end-of-options", fullRef+":"+rel)
		if err != nil {
			return ReadFileResult{}, fmt.Errorf("Файл %s:%s не найден в %s: %w", repoName, rel, refLabel, err)
		}
		rawContent = out
	}

	normalized := strings.ReplaceAll(rawContent, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)
	start := opts.StartLine
	if start < 1 {
		start = 1
	}
	maxLines := opts.MaxLines
	if maxLines <= 0 {
		maxLines = 400
	}
	end := opts.EndLine
	truncated := false
	if end <= 0 {
		end = start + maxLines - 1
		if end < total {
			truncated = true
		}
	}
	if end > total {
		end = total
	}
	var slice []string
	if start <= total && start <= end {
		slice = lines[start-1 : end]
	}
	return ReadFileResult{
		Repo:       repoName,
		Path:       rel,
		Ref:        refLabel,
		TotalLines: total,
		StartLine:  start,
		EndLine:    end,
		Truncated:  truncated,
		Content:    strings.Join(slice, "\n"),
	}, nil
}

// FileExistsInCleanRef checks whether relPath exists as a blob in the repo's clean default/remote ref
// (or in a mounted worktree if mounted). Completely ignores dirty files or non-default branches in MainPath.
func FileExistsInCleanRef(ctx context.Context, git core.GitRunner, root string, cfg Config, repoName, relPath, remote string) bool {
	entry, ok := cfg.Repos[repoName]
	if !ok {
		return false
	}
	rel := normalizeGitRelPath(relPath)
	if rel == "" {
		return false
	}
	wtPath := RepoWorktreePath(root, cfg, repoName)
	if isDir(wtPath) && fileExists(filepath.Join(wtPath, ".git")) {
		full := filepath.Join(wtPath, filepath.FromSlash(rel))
		if core.IsContainedPath(wtPath, full) {
			if info, err := os.Stat(full); err == nil && !info.IsDir() {
				return true
			}
		}
	}
	fullRef, _ := ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, remote)
	out, _, code, _ := git.RunWithEnv(ctx, entry.MainPath, nil, "", "cat-file", "-t", fullRef+":"+rel)
	return code == 0 && strings.TrimSpace(out) == "blob"
}

// ListTreeOptions configures directory listing in a repo's clean ref via `workspace ls`.
type ListTreeOptions struct {
	Repo      string
	Subdir    string
	Ref       string
	Remote    string
	Recursive bool
	Limit     int
}

// ListTreeResult holds clean directory entries returned by `workspace ls`.
type ListTreeResult struct {
	Repo      string   `json:"repo"`
	Subdir    string   `json:"subdir,omitempty"`
	Ref       string   `json:"ref"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated,omitempty"`
	Entries   []string `json:"entries"`
}

// ListRepoTree lists tracked files/directories from a repo's clean default/remote ref
// via `git ls-tree` without touching MainPath's working tree.
func ListRepoTree(ctx context.Context, git core.GitRunner, cfg Config, opts ListTreeOptions) (ListTreeResult, error) {
	repoName := strings.TrimSpace(opts.Repo)
	entry, ok := cfg.Repos[repoName]
	if !ok {
		return ListTreeResult{}, fmt.Errorf("Неизвестный репозиторий «%s». Проверь %s.", repoName, ConfigName)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 200
	}
	fullRef := strings.TrimSpace(opts.Ref)
	if err := validateGitRef(fullRef); err != nil {
		return ListTreeResult{}, err
	}
	refLabel := fullRef
	if fullRef == "" {
		fullRef, refLabel = ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, opts.Remote)
	}

	rawSubdir := strings.TrimSpace(opts.Subdir)
	subdir := ""
	if rawSubdir != "" && rawSubdir != "." && rawSubdir != "./" && rawSubdir != "/" {
		subdir = normalizeGitRelPath(rawSubdir)
		if subdir == "" {
			return ListTreeResult{}, fmt.Errorf("Некорректный подкаталог: %q.", opts.Subdir)
		}
	}
	args := []string{"ls-tree", "--name-only"}
	if opts.Recursive {
		args = append(args, "-r")
	}
	treeSpec := fullRef
	if subdir != "" {
		treeSpec = fullRef + ":" + subdir
	}
	args = append(args, "--end-of-options", treeSpec)

	out, err := git.Run(ctx, entry.MainPath, args...)
	if err != nil {
		return ListTreeResult{}, fmt.Errorf("Не удалось получить список файлов %s (%s): %w", repoName, refLabel, err)
	}
	entries := splitNonEmptyLines(out)
	if subdir != "" {
		for i, e := range entries {
			entries[i] = subdir + "/" + e
		}
	}
	total := len(entries)
	truncated := false
	if len(entries) > limit {
		entries = entries[:limit]
		truncated = true
	}
	return ListTreeResult{
		Repo:      repoName,
		Subdir:    subdir,
		Ref:       refLabel,
		Total:     total,
		Truncated: truncated,
		Entries:   entries,
	}, nil
}

// FetchOptions configures parallel non-destructive `git fetch` across workspace repos.
type FetchOptions struct {
	Repos  []string
	Domain string
	Kind   string
	Remote string
}

// RepoFetchStatus holds the outcome of fetching a single repository.
type RepoFetchStatus struct {
	Repo     string `json:"repo"`
	Remote   string `json:"remote,omitempty"`
	Status   string `json:"status"` // "fetched" | "no_remote" | "error"
	CleanRef string `json:"clean_ref,omitempty"`
	Error    string `json:"error,omitempty"`
}

// FetchResult aggregates parallel `workspace fetch` outcomes.
type FetchResult struct {
	Total    int               `json:"total"`
	Fetched  int               `json:"fetched"`
	NoRemote int               `json:"no_remote"`
	Failed   int               `json:"failed"`
	Repos    []RepoFetchStatus `json:"repos"`
}

// FetchRepos runs bounded parallel `git fetch` across selected (or all) workspace repositories
// without modifying any working trees or checked-out branches in MainPath.
func FetchRepos(ctx context.Context, git core.GitRunner, cfg Config, idx Index, opts FetchOptions) (FetchResult, error) {
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = "origin"
	}

	var names []string
	if len(opts.Repos) > 0 {
		seen := map[string]bool{}
		var unknown []string
		for _, raw := range opts.Repos {
			n := strings.TrimSpace(raw)
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			if _, ok := cfg.Repos[n]; !ok {
				unknown = append(unknown, n)
				continue
			}
			names = append(names, n)
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return FetchResult{}, fmt.Errorf("Неизвестные репозитории: %s.", strings.Join(unknown, ", "))
		}
	} else if opts.Domain != "" || opts.Kind != "" {
		found := FindRepos(idx, FindOptions{Domain: opts.Domain, Kind: opts.Kind, Limit: len(idx.Repos) + 1})
		for _, m := range found.Matches {
			names = append(names, m.Name)
		}
	} else {
		for n := range cfg.Repos {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return FetchResult{}, errors.New("Нет подходящих репозиториев для fetch.")
	}

	statuses := make([]RepoFetchStatus, len(names))
	runPool(len(names), DefaultWorkerConcurrency, func(i int) {
		name := names[i]
		entry := cfg.Repos[name]
		if !isDir(entry.MainPath) {
			statuses[i] = RepoFetchStatus{Repo: name, Status: "error", Error: "каталог не найден: " + entry.MainPath}
			return
		}
		remotes, err := git.Run(ctx, entry.MainPath, "remote")
		if err != nil {
			statuses[i] = RepoFetchStatus{Repo: name, Status: "error", Error: err.Error()}
			return
		}
		if strings.TrimSpace(remotes) == "" || !strings.Contains("\n"+remotes+"\n", "\n"+remote+"\n") {
			_, shortRef := ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, remote)
			statuses[i] = RepoFetchStatus{Repo: name, Status: "no_remote", CleanRef: shortRef}
			return
		}
		if _, err := git.Run(ctx, entry.MainPath, "fetch", "--quiet", "--", remote); err != nil {
			statuses[i] = RepoFetchStatus{Repo: name, Remote: remote, Status: "error", Error: err.Error()}
			return
		}
		_, shortRef := ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, remote)
		statuses[i] = RepoFetchStatus{Repo: name, Remote: remote, Status: "fetched", CleanRef: shortRef}
	})

	res := FetchResult{Total: len(statuses), Repos: statuses}
	for _, s := range statuses {
		switch s.Status {
		case "fetched":
			res.Fetched++
		case "no_remote":
			res.NoRemote++
		default:
			res.Failed++
		}
	}
	return res, nil
}

// FormatReadFileText renders clean file content with a compact header for agents.
func FormatReadFileText(res ReadFileResult) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# %s:%s @ %s (строки %d–%d из %d)\n",
		res.Repo, res.Path, res.Ref, res.StartLine, res.EndLine, res.TotalLines))
	b.WriteString(res.Content)
	if res.Truncated {
		b.WriteString(fmt.Sprintf("\n… усечено (показано до строки %d из %d; продолжение: `agent-flow workspace read %s:%s --start %d`).",
			res.EndLine, res.TotalLines, res.Repo, res.Path, res.EndLine+1))
	}
	return b.String()
}

// FormatListTreeText renders compact directory entries for `workspace ls`.
func FormatListTreeText(res ListTreeResult) string {
	var b strings.Builder
	scope := res.Repo
	if res.Subdir != "" {
		scope += ":" + res.Subdir
	}
	b.WriteString(fmt.Sprintf("%s @ %s (%d записей):\n", scope, res.Ref, res.Total))
	for _, e := range res.Entries {
		b.WriteString("- " + e + "\n")
	}
	if res.Truncated {
		b.WriteString(fmt.Sprintf("… показаны первые %d из %d; уточни подкаталог или --limit.\n", len(res.Entries), res.Total))
	}
	return strings.TrimRight(b.String(), "\n")
}
