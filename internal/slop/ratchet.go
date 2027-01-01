package slop

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"yah/internal/core"
)

// CodeRatchetOptions configures a Go AST code-slop scan and optional base-commit ratchet.
type CodeRatchetOptions struct {
	Root           string
	BaseRef        string
	EndRef         string
	Paths          []string
	ExplicitRules  *ProjectRules
	NoProjectRules bool
	RulesOnly      bool
}

// CategoryRatchet describes a single code-slop category that exceeded its base ceiling.
type CategoryRatchet struct {
	Category     string
	BaseCount    int
	CurrentCount int
}

// CodeRatchetResult holds the outcome of CheckCodeRatchet.
type CodeRatchetResult struct {
	Passed     bool
	Violations []CategoryRatchet
	Findings   []CodeFinding
}

// CheckCodeRatchet scans Go files and enforces a dynamic base-commit ratchet when BaseRef is set,
// or a strict zero ceiling when BaseRef is empty.
func CheckCodeRatchet(ctx context.Context, git core.GitRunner, opts CodeRatchetOptions) (CodeRatchetResult, error) {
	root := opts.Root
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return CodeRatchetResult{}, err
		}
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return CodeRatchetResult{}, err
	}

	filters, err := normalizeCodeFilters(absRoot, opts.Paths)
	if err != nil {
		return CodeRatchetResult{}, err
	}

	if strings.TrimSpace(opts.BaseRef) == "" {
		endSHA := ""
		if strings.TrimSpace(opts.EndRef) != "" {
			endSHA, err = ResolveCommitRef(ctx, git, absRoot, opts.EndRef)
			if err != nil {
				return CodeRatchetResult{}, err
			}
		}
		rules, err := resolveCurrentRules(ctx, git, absRoot, endSHA, opts)
		if err != nil {
			return CodeRatchetResult{}, err
		}
		if opts.RulesOnly {
			return CodeRatchetResult{Passed: true}, nil
		}
		currFiles, err := collectCurrentGoFiles(ctx, git, absRoot, endSHA, filters)
		if err != nil {
			return CodeRatchetResult{}, err
		}
		findings, err := ScanGoFiles(currFiles, rules)
		if err != nil {
			return CodeRatchetResult{}, err
		}
		if len(findings) == 0 {
			return CodeRatchetResult{Passed: true}, nil
		}
		counts := countByCategory(findings)
		var violations []CategoryRatchet
		for _, cat := range BuiltinCodeCategories() {
			if c := counts[cat]; c > 0 {
				violations = append(violations, CategoryRatchet{
					Category:     cat,
					BaseCount:    0,
					CurrentCount: c,
				})
			}
		}
		return CodeRatchetResult{
			Passed:     false,
			Violations: violations,
			Findings:   findings,
		}, nil
	}

	baseSHA, err := ResolveCommitRef(ctx, git, absRoot, opts.BaseRef)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	endSHA := ""
	if strings.TrimSpace(opts.EndRef) != "" {
		endSHA, err = ResolveCommitRef(ctx, git, absRoot, opts.EndRef)
		if err != nil {
			return CodeRatchetResult{}, err
		}
	}

	baseRules, err := loadRulesFromGitRef(ctx, git, absRoot, baseSHA)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	currRules, err := resolveCurrentRules(ctx, git, absRoot, endSHA, opts)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	if !opts.NoProjectRules && opts.ExplicitRules == nil {
		for _, cat := range BuiltinCodeCategories() {
			if !baseRules.isCategoryDisabled(cat) && currRules.isCategoryDisabled(cat) {
				return CodeRatchetResult{}, fmt.Errorf("запрещено отключать code-slop правило %q в %s: оно было включено в базовом коммите %s", cat, DefaultRulesRelPath, opts.BaseRef)
			}
		}
	}
	if opts.RulesOnly {
		return CodeRatchetResult{Passed: true}, nil
	}

	activeRules := currRules
	if opts.NoProjectRules {
		activeRules = &ProjectRules{}
	} else if opts.ExplicitRules != nil {
		activeRules = opts.ExplicitRules
	}

	baseFiles, err := collectGitGoFiles(ctx, git, absRoot, baseSHA, filters)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	baseFindings, err := ScanGoFiles(baseFiles, activeRules)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	baseCounts := countByCategory(baseFindings)

	currFiles, err := collectCurrentGoFiles(ctx, git, absRoot, endSHA, filters)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	currFindings, err := ScanGoFiles(currFiles, activeRules)
	if err != nil {
		return CodeRatchetResult{}, err
	}
	currCounts := countByCategory(currFindings)

	var violations []CategoryRatchet
	violatedCats := make(map[string]bool)
	for _, cat := range BuiltinCodeCategories() {
		if activeRules.isCategoryDisabled(cat) {
			continue
		}
		if currCounts[cat] > baseCounts[cat] {
			violations = append(violations, CategoryRatchet{
				Category:     cat,
				BaseCount:    baseCounts[cat],
				CurrentCount: currCounts[cat],
			})
			violatedCats[cat] = true
		}
	}

	if len(violations) == 0 {
		return CodeRatchetResult{Passed: true}, nil
	}

	var filteredFindings []CodeFinding
	for _, f := range currFindings {
		if violatedCats[f.Category] {
			filteredFindings = append(filteredFindings, f)
		}
	}
	return CodeRatchetResult{
		Passed:     false,
		Violations: violations,
		Findings:   filteredFindings,
	}, nil
}

func countByCategory(findings []CodeFinding) map[string]int {
	counts := make(map[string]int)
	for _, f := range findings {
		counts[f.Category]++
	}
	return counts
}

// ResolveCommitRef validates a git ref against flag injection and resolves it to a commit SHA.
func ResolveCommitRef(ctx context.Context, git core.GitRunner, absRoot, ref string) (string, error) {
	if git == nil {
		return "", fmt.Errorf("GitRunner is required to resolve ref %q", ref)
	}
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("некорректная ревизия %q", ref)
	}
	sha, err := git.Run(ctx, absRoot, "rev-parse", "--verify", "--end-of-options", trimmed+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("некорректная ревизия %q: %w", ref, err)
	}
	return sha, nil
}

func resolveCurrentRules(ctx context.Context, git core.GitRunner, absRoot, endSHA string, opts CodeRatchetOptions) (*ProjectRules, error) {
	if opts.NoProjectRules {
		return &ProjectRules{}, nil
	}
	if opts.ExplicitRules != nil {
		return opts.ExplicitRules, nil
	}
	if endSHA != "" {
		return loadRulesFromGitRef(ctx, git, absRoot, endSHA)
	}
	rulesPath := filepath.Join(absRoot, DefaultRulesRelPath)
	return LoadRules(rulesPath)
}

func loadRulesFromGitRef(ctx context.Context, git core.GitRunner, absRoot, ref string) (*ProjectRules, error) {
	raw, err := git.RunRaw(ctx, absRoot, "cat-file", "-p", ref+":"+DefaultRulesRelPath)
	if err != nil {
		// Absence of .yah/slop.json in ref means default (all built-in categories enabled).
		return &ProjectRules{}, nil
	}
	if len(strings.TrimSpace(raw)) == 0 {
		return &ProjectRules{}, nil
	}
	var rules ProjectRules
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("неверный JSON в %s:%s: %w", ref, DefaultRulesRelPath, err)
	}
	if err := rules.Validate(); err != nil {
		return nil, fmt.Errorf("ошибка правил в %s:%s: %w", ref, DefaultRulesRelPath, err)
	}
	return &rules, nil
}

type pathFilter struct {
	rel       string
	recursive bool
	isFile    bool
}

func normalizeCodeFilters(absRoot string, rawPaths []string) ([]pathFilter, error) {
	if len(rawPaths) == 0 {
		return []pathFilter{{rel: ".", recursive: true}}, nil
	}
	var filters []pathFilter
	for _, raw := range rawPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		recursive := false
		if trimmed == "./..." || trimmed == "..." {
			filters = append(filters, pathFilter{rel: ".", recursive: true})
			continue
		}
		if strings.HasSuffix(trimmed, "/...") {
			recursive = true
			trimmed = strings.TrimSuffix(trimmed, "/...")
			if trimmed == "" {
				trimmed = "."
			}
		}
		var absTarget string
		if filepath.IsAbs(trimmed) {
			absTarget = filepath.Clean(trimmed)
		} else {
			absTarget = filepath.Join(absRoot, trimmed)
		}
		rel, err := filepath.Rel(absRoot, absTarget)
		if err != nil {
			return nil, fmt.Errorf("путь %q вне корня %s: %w", raw, absRoot, err)
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".." || strings.HasPrefix(slashRel, "../") {
			return nil, fmt.Errorf("путь %q выходит за пределы корня %s", raw, absRoot)
		}
		isFile := strings.HasSuffix(slashRel, ".go")
		filters = append(filters, pathFilter{
			rel:       slashRel,
			recursive: recursive,
			isFile:    isFile,
		})
	}
	if len(filters) == 0 {
		return []pathFilter{{rel: ".", recursive: true}}, nil
	}
	return filters, nil
}

func matchesCodeFilters(slash string, filters []pathFilter) bool {
	if !strings.HasSuffix(slash, ".go") || IsIgnoredGoPath(slash) {
		return false
	}
	for _, f := range filters {
		if f.rel == "." {
			if f.recursive || path.Dir(slash) == "." {
				return true
			}
			continue
		}
		if f.isFile {
			if slash == f.rel {
				return true
			}
			continue
		}
		if f.recursive {
			if slash == f.rel || strings.HasPrefix(slash, f.rel+"/") {
				return true
			}
		} else if path.Dir(slash) == f.rel {
			return true
		}
	}
	return false
}

func collectCurrentGoFiles(ctx context.Context, git core.GitRunner, absRoot, endRef string, filters []pathFilter) (map[string][]byte, error) {
	if strings.TrimSpace(endRef) != "" {
		return collectGitGoFiles(ctx, git, absRoot, endRef, filters)
	}
	files := make(map[string][]byte)
	err := filepath.WalkDir(absRoot, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "vendor" || name == "testdata" || (strings.HasPrefix(name, ".") && name != ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(absRoot, fullPath)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if !matchesCodeFilters(slash, filters) {
			return nil
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return err
		}
		files[slash] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func collectGitGoFiles(ctx context.Context, git core.GitRunner, absRoot, ref string, filters []pathFilter) (map[string][]byte, error) {
	if git == nil {
		return nil, fmt.Errorf("GitRunner is required to read files from %s", ref)
	}
	out, err := git.RunRaw(ctx, absRoot, "ls-tree", "-r", "--name-only", "-z", ref)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, entry := range strings.Split(out, "\x00") {
		if entry == "" {
			continue
		}
		slash := filepath.ToSlash(entry)
		if !matchesCodeFilters(slash, filters) {
			continue
		}
		content, err := git.RunRaw(ctx, absRoot, "cat-file", "-p", ref+":"+slash)
		if err != nil {
			return nil, fmt.Errorf("не удалось прочитать %s:%s: %w", ref, slash, err)
		}
		files[slash] = []byte(content)
	}
	return files, nil
}
