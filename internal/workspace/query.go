package workspace

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// FindOptions configures fast indexed search across workspace repositories.
type FindOptions struct {
	Query  string
	Domain string
	Kind   string
	Lang   string
	Tag    string
	Limit  int
}

// FindMatch represents one ranked repository search result.
type FindMatch struct {
	Name          string   `json:"name"`
	Domain        string   `json:"domain,omitempty"`
	Kind          string   `json:"kind"`
	IsFrontend    bool     `json:"is_frontend"`
	Languages     []string `json:"languages,omitempty"`
	UIStack       []string `json:"ui_stack,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	Contracts     []string `json:"contracts,omitempty"`
	DependsOn     []string `json:"depends_on,omitempty"`
	MainPath      string   `json:"main_path"`
	DefaultBranch string   `json:"default_branch"`
	Score         int      `json:"score"`
}

// FindResult wraps ranked matches and totals for `workspace find`.
type FindResult struct {
	TotalRepos int         `json:"total_repos"`
	Matched    int         `json:"matched"`
	Showing    int         `json:"showing"`
	Matches    []FindMatch `json:"matches"`
}

// FindRepos searches the cached workspace index with optional structured filters and query tokens.
func FindRepos(idx Index, opts FindOptions) FindResult {
	limit := opts.Limit
	if limit <= 0 {
		limit = 15
	}
	wantDomain := strings.ToLower(strings.TrimSpace(opts.Domain))
	wantKind := strings.ToLower(strings.TrimSpace(opts.Kind))
	wantLang := strings.ToLower(strings.TrimSpace(opts.Lang))
	wantTag := strings.ToLower(strings.TrimSpace(opts.Tag))
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(opts.Query)))

	var all []FindMatch
	for _, r := range idx.Repos {
		if wantDomain != "" {
			dom := strings.ToLower(strings.TrimSpace(r.Domain))
			if dom == "" {
				dom = "general"
			}
			if dom != wantDomain {
				continue
			}
		}
		if wantKind != "" {
			switch wantKind {
			case "frontend":
				if !r.IsFrontend {
					continue
				}
			case "backend":
				if r.IsFrontend {
					continue
				}
			default:
				if strings.ToLower(r.Kind) != wantKind {
					continue
				}
			}
		}
		if wantLang != "" && !containsFold(r.Languages, wantLang) && !containsFold(r.UIStack, wantLang) {
			continue
		}
		if wantTag != "" && !containsFold(r.Tags, wantTag) {
			continue
		}

		score := 1
		if len(tokens) > 0 {
			s, ok := scoreRepoMatch(r, tokens)
			if !ok {
				continue
			}
			score = s
		}
		all = append(all, FindMatch{
			Name:          r.Name,
			Domain:        r.Domain,
			Kind:          r.Kind,
			IsFrontend:    r.IsFrontend,
			Languages:     r.Languages,
			UIStack:       r.UIStack,
			Summary:       r.Summary,
			Contracts:     r.Contracts,
			DependsOn:     r.DependsOn,
			MainPath:      r.MainPath,
			DefaultBranch: r.DefaultBranch,
			Score:         score,
		})
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].Name < all[j].Name
	})

	matched := len(all)
	if len(all) > limit {
		all = all[:limit]
	}
	return FindResult{
		TotalRepos: len(idx.Repos),
		Matched:    matched,
		Showing:    len(all),
		Matches:    all,
	}
}

func scoreRepoMatch(r RepoIndexEntry, tokens []string) (int, bool) {
	nameL := strings.ToLower(r.Name)
	domL := strings.ToLower(r.Domain)
	summaryL := strings.ToLower(r.Summary)
	tagsL := strings.ToLower(strings.Join(r.Tags, " "))
	stackL := strings.ToLower(strings.Join(append(append([]string(nil), r.Languages...), r.UIStack...), " "))
	contractsL := strings.ToLower(strings.Join(r.Contracts, " "))
	archL := strings.ToLower(strings.Join(r.ArchDigest, " "))

	total := 0
	for _, tok := range tokens {
		tokScore := 0
		if nameL == tok {
			tokScore += 20
		} else if strings.Contains(nameL, tok) {
			tokScore += 10
		}
		if domL != "" && strings.Contains(domL, tok) {
			tokScore += 6
		}
		if strings.Contains(tagsL, tok) {
			tokScore += 5
		}
		if strings.Contains(summaryL, tok) {
			tokScore += 4
		}
		if strings.Contains(stackL, tok) {
			tokScore += 3
		}
		if strings.Contains(contractsL, tok) {
			tokScore += 3
		}
		if strings.Contains(archL, tok) {
			tokScore += 2
		}
		if tokScore == 0 {
			return 0, false
		}
		total += tokScore
	}
	return total, true
}

func containsFold(items []string, needle string) bool {
	for _, item := range items {
		if strings.EqualFold(item, needle) {
			return true
		}
	}
	return false
}

// ResolveCleanRef returns the cleanest git ref representing defaultBranch without reading
// the MainPath working tree. It prefers refs/remotes/<remote>/<defaultBranch> when present
// and at least as fresh as (or diverged from) refs/heads/<defaultBranch>, otherwise falls back
// to refs/heads/<defaultBranch> or HEAD.
func ResolveCleanRef(ctx context.Context, git core.GitRunner, repoPath, defaultBranch, remote string) (fullRef, shortRef string) {
	branch := strings.TrimSpace(defaultBranch)
	if branch == "" {
		branch = "main"
	}
	if strings.TrimSpace(remote) == "" {
		remote = "origin"
	}
	localRef := "refs/heads/" + branch
	remoteRef := "refs/remotes/" + remote + "/" + branch

	out, _, code, _ := git.RunWithEnv(ctx, repoPath, nil, "", "show-ref", localRef, remoteRef)
	if code != 0 || strings.TrimSpace(out) == "" {
		return "HEAD", "HEAD"
	}
	var localSHA, remoteSHA string
	for _, line := range splitNonEmptyLines(out) {
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		switch parts[1] {
		case localRef:
			localSHA = parts[0]
		case remoteRef:
			remoteSHA = parts[0]
		}
	}
	switch {
	case remoteSHA != "" && localSHA == "":
		return remoteRef, remote + "/" + branch
	case localSHA != "" && remoteSHA == "":
		return localRef, branch
	case localSHA == remoteSHA:
		return remoteRef, remote + "/" + branch
	default:
		// Both exist and differ: check ancestry.
		if _, _, c, _ := git.RunWithEnv(ctx, repoPath, nil, "", "merge-base", "--is-ancestor", localSHA, remoteSHA); c == 0 {
			// Remote is strictly ahead of local.
			return remoteRef, remote + "/" + branch
		}
		if _, _, c, _ := git.RunWithEnv(ctx, repoPath, nil, "", "merge-base", "--is-ancestor", remoteSHA, localSHA); c == 0 {
			// Local has unpushed commits ahead of remote.
			return localRef, branch
		}
		// Diverged: prefer upstream remote default branch as clean reference.
		return remoteRef, remote + "/" + branch
	}
}

// RepoDetail is the full inspection card returned by `workspace info`.
type RepoDetail struct {
	RepoIndexEntry
	Mounted     bool     `json:"mounted"`
	MountedPath string   `json:"mounted_path,omitempty"`
	CleanRef    string   `json:"clean_ref,omitempty"`
	MainBranch  string   `json:"main_branch,omitempty"`
	MainDirty   bool     `json:"main_dirty,omitempty"`
	DependedBy  []string `json:"depended_by,omitempty"`
}

// EnrichRepoDetails populates live git state (clean_ref, current MainPath branch, dirty flag)
// in parallel across the requested repo cards so agents know when MainPath cannot be read raw.
func EnrichRepoDetails(ctx context.Context, git core.GitRunner, remote string, details []RepoDetail) {
	runPool(len(details), DefaultWorkerConcurrency, func(i int) {
		d := &details[i]
		if !d.Exists || d.MainPath == "" {
			return
		}
		_, shortRef := ResolveCleanRef(ctx, git, d.MainPath, d.DefaultBranch, remote)
		d.CleanRef = shortRef
		if b, err := git.Run(ctx, d.MainPath, "branch", "--show-current"); err == nil {
			if b == "" {
				d.MainBranch = "(detached)"
			} else {
				d.MainBranch = b
			}
		}
		if st, err := git.Run(ctx, d.MainPath, "status", "--porcelain", "--untracked-files=normal"); err == nil && st != "" {
			d.MainDirty = true
		}
	})
}

// InspectRepos returns full metadata cards for the requested repository names.
func InspectRepos(idx Index, root string, cfg Config, names []string, withDeps bool) ([]RepoDetail, error) {
	if len(names) == 0 {
		return nil, errors.New("Укажи хотя бы одно имя репозитория.")
	}
	var unknown []string
	seen := map[string]bool{}
	ordered := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := idx.Repos[name]; !ok {
			unknown = append(unknown, name)
			continue
		}
		ordered = append(ordered, name)
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("Неизвестные репозитории: %s. Проверь %s или используй `agent-flow workspace find`.", strings.Join(unknown, ", "), ConfigName)
	}

	var reverseDeps map[string][]string
	if withDeps {
		reverseDeps = map[string][]string{}
		for name, entry := range idx.Repos {
			for _, dep := range entry.DependsOn {
				reverseDeps[dep] = append(reverseDeps[dep], name)
			}
		}
		for dep := range reverseDeps {
			sort.Strings(reverseDeps[dep])
		}
	}

	details := make([]RepoDetail, 0, len(ordered))
	for _, name := range ordered {
		entry := idx.Repos[name]
		wtPath := RepoWorktreePath(root, cfg, name)
		mounted := isDir(wtPath)
		d := RepoDetail{
			RepoIndexEntry: entry,
			Mounted:        mounted,
		}
		if mounted {
			d.MountedPath = wtPath
		}
		if withDeps {
			d.DependedBy = reverseDeps[name]
		}
		details = append(details, d)
	}
	return details, nil
}

// GrepOptions configures parallel live `git grep` across workspace repositories.
type GrepOptions struct {
	Pattern      string
	Repos        []string
	Domain       string
	Kind         string
	Lang         string
	Remote       string
	CountOnly    bool
	FilesOnly    bool
	IgnoreCase   bool
	FixedStrings bool
	Limit        int
	PerRepoLimit int
}

// RepoGrepMatch holds matches for a single repository.
type RepoGrepMatch struct {
	Repo       string   `json:"repo"`
	Domain     string   `json:"domain,omitempty"`
	Kind       string   `json:"kind"`
	Ref        string   `json:"ref,omitempty"`
	SearchPath string   `json:"search_path"`
	Count      int      `json:"count"`
	Files      []string `json:"files,omitempty"`
	Lines      []string `json:"lines,omitempty"`
}

// GrepResult aggregates parallel `git grep` results across matching workspace repos.
type GrepResult struct {
	Pattern      string          `json:"pattern"`
	ReposScanned int             `json:"repos_scanned"`
	ReposMatched int             `json:"repos_matched"`
	TotalMatches int             `json:"total_matches"`
	Truncated    bool            `json:"truncated,omitempty"`
	Matches      []RepoGrepMatch `json:"matches"`
}

// GrepWorkspace executes parallel bounded `git grep` across matching workspace repositories.
// Only git-tracked files are searched (ignoring node_modules, build outputs, etc.).
func GrepWorkspace(ctx context.Context, git core.GitRunner, root string, cfg Config, idx Index, opts GrepOptions) (GrepResult, error) {
	pattern := opts.Pattern
	if strings.TrimSpace(pattern) == "" {
		return GrepResult{}, errors.New("Укажи шаблон поиска для `workspace grep`.")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	perRepoLimit := opts.PerRepoLimit
	if perRepoLimit <= 0 {
		perRepoLimit = 10
	}

	var candidates []RepoIndexEntry
	if len(opts.Repos) > 0 {
		seen := map[string]bool{}
		var unknown []string
		for _, raw := range opts.Repos {
			name := strings.TrimSpace(raw)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			entry, ok := idx.Repos[name]
			if !ok {
				unknown = append(unknown, name)
				continue
			}
			if entry.Exists {
				candidates = append(candidates, entry)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return GrepResult{}, fmt.Errorf("Неизвестные репозитории: %s.", strings.Join(unknown, ", "))
		}
	} else {
		filtered := FindRepos(idx, FindOptions{
			Domain: opts.Domain,
			Kind:   opts.Kind,
			Lang:   opts.Lang,
			Limit:  len(idx.Repos) + 1,
		})
		for _, m := range filtered.Matches {
			if entry, ok := idx.Repos[m.Name]; ok && entry.Exists {
				candidates = append(candidates, entry)
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

	grepArgs := []string{"grep", "-I", "--no-color"}
	if opts.IgnoreCase {
		grepArgs = append(grepArgs, "-i")
	}
	if opts.FixedStrings {
		grepArgs = append(grepArgs, "-F")
	}
	switch {
	case opts.CountOnly:
		grepArgs = append(grepArgs, "-c")
	case opts.FilesOnly:
		grepArgs = append(grepArgs, "-l")
	default:
		grepArgs = append(grepArgs, "-n")
	}
	grepArgs = append(grepArgs, "-e", pattern)

	rawMatches := make([]*RepoGrepMatch, len(candidates))
	runPool(len(candidates), DefaultWorkerConcurrency, func(i int) {
		entry := candidates[i]
		searchDir := entry.MainPath
		wtPath := RepoWorktreePath(root, cfg, entry.Name)
		args := append([]string(nil), grepArgs...)
		refLabel := "worktree"
		stripPrefix := ""
		if isDir(wtPath) && fileExists(filepath.Join(wtPath, ".git")) {
			searchDir = wtPath
		} else {
			// Search strictly in the clean default/remote branch tree from git objects,
			// completely ignoring dirty files or non-default branches in MainPath.
			fullRef, shortRef := ResolveCleanRef(ctx, git, entry.MainPath, entry.DefaultBranch, opts.Remote)
			args = append(args, fullRef)
			refLabel = shortRef
			stripPrefix = fullRef + ":"
		}
		stdout, _, code, _ := git.RunWithEnv(ctx, searchDir, nil, "", args...)
		if code != 0 || strings.TrimSpace(stdout) == "" {
			return
		}
		outLines := splitNonEmptyLines(stdout)
		if len(outLines) == 0 {
			return
		}
		if stripPrefix != "" {
			for j, l := range outLines {
				outLines[j] = strings.TrimPrefix(l, stripPrefix)
			}
		}
		m := &RepoGrepMatch{
			Repo:       entry.Name,
			Domain:     entry.Domain,
			Kind:       entry.Kind,
			Ref:        refLabel,
			SearchPath: searchDir,
		}
		switch {
		case opts.CountOnly:
			total := 0
			for _, l := range outLines {
				if idxColon := strings.LastIndex(l, ":"); idxColon > 0 {
					if n, err := strconv.Atoi(strings.TrimSpace(l[idxColon+1:])); err == nil {
						total += n
					}
					m.Files = append(m.Files, l[:idxColon])
				}
			}
			m.Count = total
		case opts.FilesOnly:
			m.Count = len(outLines)
			if len(outLines) > perRepoLimit {
				m.Files = outLines[:perRepoLimit]
			} else {
				m.Files = outLines
			}
		default:
			m.Count = len(outLines)
			capLines := outLines
			if len(capLines) > perRepoLimit {
				capLines = capLines[:perRepoLimit]
			}
			m.Lines = make([]string, len(capLines))
			for j, l := range capLines {
				m.Lines[j] = trimLineLen(l, 180)
			}
		}
		rawMatches[i] = m
	})

	res := GrepResult{
		Pattern:      pattern,
		ReposScanned: len(candidates),
	}
	emittedLines := 0
	for _, m := range rawMatches {
		if m == nil {
			continue
		}
		res.ReposMatched++
		res.TotalMatches += m.Count
		if opts.CountOnly {
			if len(res.Matches) < limit {
				res.Matches = append(res.Matches, *m)
			} else {
				res.Truncated = true
			}
			continue
		}
		if emittedLines >= limit {
			res.Truncated = true
			continue
		}
		remaining := limit - emittedLines
		if opts.FilesOnly {
			if len(m.Files) > remaining {
				m.Files = m.Files[:remaining]
				res.Truncated = true
			}
			emittedLines += len(m.Files)
		} else {
			if len(m.Lines) > remaining {
				m.Lines = m.Lines[:remaining]
				res.Truncated = true
			}
			emittedLines += len(m.Lines)
		}
		res.Matches = append(res.Matches, *m)
	}
	return res, nil
}

func splitNonEmptyLines(s string) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if raw != "" {
			out = append(out, raw)
		}
	}
	return out
}

func trimLineLen(s string, max int) string {
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max-3]) + "..."
	}
	return s
}

// FormatFindText renders a compact token-efficient text summary for `workspace find`.
func FormatFindText(res FindResult) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Найдено сервисов: %d из %d (показано %d)\n", res.Matched, res.TotalRepos, res.Showing))
	for _, m := range res.Matches {
		stack := append([]string(nil), m.Languages...)
		if len(m.UIStack) > 0 {
			stack = append(stack, m.UIStack...)
		}
		meta := m.Kind
		if m.Domain != "" {
			meta = m.Domain + "/" + meta
		}
		if len(stack) > 0 {
			meta += " · " + strings.Join(stack, ",")
		}
		line := fmt.Sprintf("- `%s` [%s]", m.Name, meta)
		if m.Summary != "" {
			line += " — " + m.Summary
		}
		if len(m.Contracts) > 0 {
			line += fmt.Sprintf(" (контракты: %d)", len(m.Contracts))
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatInfoText renders compact detailed cards for `workspace info`.
func FormatInfoText(details []RepoDetail) string {
	var b strings.Builder
	for i, d := range details {
		if i > 0 {
			b.WriteString("\n")
		}
		header := fmt.Sprintf("## %s [`%s`", d.Name, d.Kind)
		if d.Domain != "" {
			header += " · " + d.Domain
		}
		header += fmt.Sprintf(" · `%s`]", d.DefaultBranch)
		b.WriteString(header + "\n")

		pathLine := fmt.Sprintf("- Путь: `%s`", d.MainPath)
		if d.Mounted {
			pathLine += fmt.Sprintf(" (worktree: `%s`)", d.MountedPath)
		}
		if d.CleanRef != "" {
			pathLine += fmt.Sprintf(" · чистый ref: `%s`", d.CleanRef)
		}
		b.WriteString(pathLine + "\n")
		if !d.Mounted && (d.MainDirty || (d.MainBranch != "" && d.MainBranch != d.DefaultBranch)) {
			var reasons []string
			if d.MainBranch != "" && d.MainBranch != d.DefaultBranch {
				reasons = append(reasons, fmt.Sprintf("ветка `%s` ≠ `%s`", d.MainBranch, d.DefaultBranch))
			}
			if d.MainDirty {
				reasons = append(reasons, "есть несохранённые правки")
			}
			b.WriteString(fmt.Sprintf("- ⚠ MainPath (%s) — читай файлы через `agent-flow workspace read %s:<path>` или `agent-flow workspace mount %s`\n",
				strings.Join(reasons, ", "), d.Name, d.Name))
		}

		if d.Summary != "" {
			b.WriteString("- Описание: " + d.Summary + "\n")
		}
		var stackParts []string
		if len(d.Languages) > 0 {
			stackParts = append(stackParts, strings.Join(d.Languages, ", "))
		}
		if d.IsFrontend {
			fe := strings.Join(d.UIStack, ", ")
			if fe == "" {
				fe = "UI"
			}
			if d.HasDesignDoc {
				fe += ", DESIGN.md"
			} else {
				fe += ", без DESIGN.md"
			}
			stackParts = append(stackParts, "frontend: "+fe)
		}
		if len(stackParts) > 0 {
			b.WriteString("- Стек: " + strings.Join(stackParts, " | ") + "\n")
		}
		if len(d.Contracts) > 0 {
			b.WriteString("- Контракты: `" + strings.Join(d.Contracts, "`, `") + "`\n")
		}
		if len(d.RoutineChecks) > 0 {
			b.WriteString("- Проверки: `" + strings.Join(d.RoutineChecks, "`; `") + "`\n")
		}
		if len(d.LocalSkills) > 0 {
			skills := make([]string, len(d.LocalSkills))
			for j, s := range d.LocalSkills {
				skills[j] = filepath.ToSlash(filepath.Join(".agents", "skills", s, "SKILL.md"))
			}
			b.WriteString("- Скиллы: `" + strings.Join(skills, "`, `") + "`\n")
		}
		if len(d.DependsOn) > 0 || len(d.DependedBy) > 0 {
			var depParts []string
			if len(d.DependsOn) > 0 {
				depParts = append(depParts, "depends_on: `"+strings.Join(d.DependsOn, "`, `")+"`")
			}
			if len(d.DependedBy) > 0 {
				depParts = append(depParts, "depended_by: `"+strings.Join(d.DependedBy, "`, `")+"`")
			}
			b.WriteString("- Связи: " + strings.Join(depParts, "; ") + "\n")
		}
		if len(d.ArchDigest) > 0 {
			limit := len(d.ArchDigest)
			if limit > 3 {
				limit = 3
			}
			parts := make([]string, limit)
			for j := 0; j < limit; j++ {
				parts[j] = strings.TrimLeft(strings.TrimLeft(d.ArchDigest[j], "- "), "# ")
			}
			b.WriteString("- ARCHITECTURE: " + strings.Join(parts, " / ") + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatGrepText renders compact service-grouped grep results for agents.
func FormatGrepText(res GrepResult, countOnly, filesOnly bool) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("grep %q: совпадений %d в %d/%d сервисах\n", res.Pattern, res.TotalMatches, res.ReposMatched, res.ReposScanned))
	for _, m := range res.Matches {
		dom := ""
		if m.Domain != "" {
			dom = " (" + m.Domain + ")"
		}
		refTag := ""
		if m.Ref != "" {
			refTag = " @ `" + m.Ref + "`"
		}
		switch {
		case countOnly:
			b.WriteString(fmt.Sprintf("- `%s`%s%s: %d совп. в %d файлах\n", m.Repo, dom, refTag, m.Count, len(m.Files)))
		case filesOnly:
			b.WriteString(fmt.Sprintf("- `%s`%s%s (%d файлов):\n", m.Repo, dom, refTag, m.Count))
			for _, f := range m.Files {
				b.WriteString("  - " + f + "\n")
			}
		default:
			b.WriteString(fmt.Sprintf("- `%s`%s%s (%d совп.):\n", m.Repo, dom, refTag, m.Count))
			for _, l := range m.Lines {
				b.WriteString("  " + l + "\n")
			}
		}
	}
	if res.Truncated {
		b.WriteString("… результат усечён по --limit; уточни --domain / --kind / --repo или увеличь --limit.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
