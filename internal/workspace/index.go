package workspace

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yah/internal/core"
)

const (
	indexVersion  = 3
	indexFileName = "yah-workspace-index.json"
)

// RepoIndexEntry holds cached metadata auto-extracted from a registered repository.
type RepoIndexEntry struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	MainPath      string   `json:"main_path"`
	DefaultBranch string   `json:"default_branch"`
	Exists        bool     `json:"exists"`
	Kind          string   `json:"kind"`
	IsFrontend    bool     `json:"is_frontend"`
	Packs         []string `json:"packs,omitempty"`
	UIStack       []string `json:"ui_stack,omitempty"`
	BrowserTools  []string `json:"browser_tools,omitempty"`
	HasDesignDoc  bool     `json:"has_design_doc"`
	Languages     []string `json:"languages,omitempty"`
	Contracts     []string `json:"contracts,omitempty"`
	Domain        string   `json:"domain,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	DependsOn     []string `json:"depends_on,omitempty"`
	ProfileFiles  []string `json:"profile_files,omitempty"`
	RoutineChecks []string `json:"routine_checks,omitempty"`
	ArchDigest    []string `json:"arch_digest,omitempty"`
	LocalSkills      []string                   `json:"local_skills,omitempty"`
	SyncedSkills     []string                   `json:"synced_skills,omitempty"`
	InstructionFiles []NestedInstructionFinding `json:"instruction_files,omitempty"`
}

// Index is the persisted cache of all repositories in a workspace.
type Index struct {
	Version      int                       `json:"version"`
	GeneratedAt  string                    `json:"generated_at"`
	ConfigDigest string                    `json:"config_digest"`
	ReposDir     string                    `json:"repos_dir"`
	Repos        map[string]RepoIndexEntry `json:"repos"`
}

// DomainCount summarizes repository counts within a domain.
type DomainCount struct {
	Domain   string `json:"domain"`
	Total    int    `json:"total"`
	Frontend int    `json:"frontend"`
	Backend  int    `json:"backend"`
}

// IndexPath returns the path to the workspace metadata cache stored in git common dir
// so it is shared across all feature worktrees and never pollutes git status.
func IndexPath(ctx context.Context, git core.GitRunner, root string) string {
	resolved := resolveClean(root)
	// Fast path: primary checkout has a .git directory directly.
	dotGit := filepath.Join(resolved, ".git")
	if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
		return filepath.Join(dotGit, indexFileName)
	}
	if git == nil {
		return ""
	}
	commonDir, err := core.GitCommonDir(ctx, git, resolved)
	if err != nil || strings.TrimSpace(commonDir) == "" {
		return ""
	}
	return filepath.Join(commonDir, indexFileName)
}

func computeWorkspaceConfigDigest(root, baseDir string) string {
	var parts []string
	if data, err := os.ReadFile(ConfigPath(root)); err == nil {
		parts = append(parts, "cfg:"+core.BytesDigest(data))
	}
	for _, cand := range []string{filepath.Join(root, LocalConfigName), filepath.Join(baseDir, LocalConfigName)} {
		if data, err := os.ReadFile(cand); err == nil {
			parts = append(parts, "local:"+core.BytesDigest(data))
			break
		}
	}
	return core.BytesDigest([]byte(strings.Join(parts, "|")))
}

// BuildIndex scans all registered repositories in parallel and persists the cache file.
func BuildIndex(ctx context.Context, git core.GitRunner, root string, cfg Config) (Index, error) {
	resolved := resolveClean(root)
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]RepoIndexEntry, len(names))
	runPool(len(names), DefaultWorkerConcurrency, func(i int) {
		name := names[i]
		info := cfg.Repos[name]
		entries[i] = inspectRepoIndexEntry(ctx, git, resolved, info)
	})

	reposMap := make(map[string]RepoIndexEntry, len(names))
	for _, e := range entries {
		reposMap[e.Name] = e
	}

	idx := Index{
		Version:      indexVersion,
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		ConfigDigest: computeWorkspaceConfigDigest(resolved, cfg.BaseDir),
		ReposDir:     cfg.ReposDir,
		Repos:        reposMap,
	}
	_ = saveIndex(ctx, git, resolved, idx)
	return idx, nil
}

// LoadOrBuildIndex returns the cached workspace index if valid for the current config,
// otherwise builds and caches it on the fly.
func LoadOrBuildIndex(ctx context.Context, git core.GitRunner, root string, cfg Config) (Index, error) {
	resolved := resolveClean(root)
	wantDigest := computeWorkspaceConfigDigest(resolved, cfg.BaseDir)
	if idxPath := IndexPath(ctx, git, resolved); idxPath != "" {
		if data, err := os.ReadFile(idxPath); err == nil {
			var idx Index
			if json.Unmarshal(data, &idx) == nil &&
				idx.Version == indexVersion &&
				idx.ConfigDigest == wantDigest &&
				len(idx.Repos) == len(cfg.Repos) {
				if idx.Repos == nil {
					idx.Repos = map[string]RepoIndexEntry{}
				}
				return idx, nil
			}
		}
	}
	return BuildIndex(ctx, git, resolved, cfg)
}

func saveIndex(ctx context.Context, git core.GitRunner, root string, idx Index) error {
	idxPath := IndexPath(ctx, git, root)
	if idxPath == "" {
		return nil
	}
	data, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(idxPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(idxPath), ".ws-index-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, idxPath)
}

func inspectRepoIndexEntry(ctx context.Context, git core.GitRunner, workspaceRoot string, info RepoEntry) RepoIndexEntry {
	exists := IsGitRepo(ctx, git, info.MainPath)
	entry := RepoIndexEntry{
		Name:          info.Name,
		Path:          info.Path,
		MainPath:      info.MainPath,
		DefaultBranch: info.DefaultBranch,
		Exists:        exists,
		Kind:          info.Kind,
		Domain:        info.Domain,
		Summary:       info.Summary,
		Tags:          info.Tags,
		DependsOn:     info.DependsOn,
		SyncedSkills:  ListServiceSkills(workspaceRoot, info.Name),
	}
	if !exists {
		if entry.Kind == "" {
			entry.Kind = "service"
		}
		entry.IsFrontend = entry.Kind == "frontend"
		if core.IsBuiltinPack(entry.Kind) {
			entry.Packs = []string{entry.Kind}
		}
		return entry
	}

	sctx := inspectServiceContext(info.MainPath, info)
	entry.Kind = sctx.Kind
	entry.IsFrontend = sctx.IsFrontend
	entry.Packs = sctx.Packs
	entry.UIStack = sctx.UIStack
	entry.BrowserTools = sctx.BrowserTools
	entry.HasDesignDoc = sctx.HasDesignDoc
	entry.ProfileFiles = sctx.ProfileFiles
	entry.RoutineChecks = sctx.RoutineChecks
	entry.ArchDigest = sctx.ArchDigest
	entry.Languages = detectLanguages(info.MainPath)
	entry.Contracts = detectContractFiles(info.MainPath)
	entry.LocalSkills = ListCustomSkills(info.MainPath)
	entry.InstructionFiles = scanInstructionFiles(info.MainPath, "service", info.Name, 3, nil)
	if entry.Summary == "" {
		entry.Summary = detectRepoSummary(info.MainPath, sctx.ArchDigest)
	}
	return entry
}

// DomainCounts aggregates repository counts by domain (using "general" for unnamed domains).
func DomainCounts(idx Index) []DomainCount {
	byDomain := map[string]*DomainCount{}
	for _, r := range idx.Repos {
		dom := strings.TrimSpace(r.Domain)
		if dom == "" {
			dom = "general"
		}
		dc, ok := byDomain[dom]
		if !ok {
			dc = &DomainCount{Domain: dom}
			byDomain[dom] = dc
		}
		dc.Total++
		if r.IsFrontend {
			dc.Frontend++
		} else {
			dc.Backend++
		}
	}
	out := make([]DomainCount, 0, len(byDomain))
	for _, dc := range byDomain {
		out = append(out, *dc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return out[i].Domain < out[j].Domain
	})
	return out
}

// FrontendBackendCounts returns (frontendCount, nonFrontendCount).
func FrontendBackendCounts(idx Index) (frontend, other int) {
	for _, r := range idx.Repos {
		if r.IsFrontend {
			frontend++
		} else {
			other++
		}
	}
	return frontend, other
}

func detectLanguages(repoPath string) []string {
	var langs []string
	add := func(l string) {
		for _, cur := range langs {
			if cur == l {
				return
			}
		}
		langs = append(langs, l)
	}
	if isFile(filepath.Join(repoPath, "go.mod")) {
		add("go")
	}
	if isFile(filepath.Join(repoPath, "tsconfig.json")) {
		add("typescript")
	} else if isFile(filepath.Join(repoPath, "package.json")) {
		add("javascript")
	}
	if isFile(filepath.Join(repoPath, "pyproject.toml")) ||
		isFile(filepath.Join(repoPath, "requirements.txt")) ||
		isFile(filepath.Join(repoPath, "setup.py")) {
		add("python")
	}
	if isFile(filepath.Join(repoPath, "Cargo.toml")) {
		add("rust")
	}
	if isFile(filepath.Join(repoPath, "pom.xml")) ||
		isFile(filepath.Join(repoPath, "build.gradle")) ||
		isFile(filepath.Join(repoPath, "build.gradle.kts")) {
		add("java/kotlin")
	}
	if isFile(filepath.Join(repoPath, "Gemfile")) {
		add("ruby")
	}
	if isFile(filepath.Join(repoPath, "composer.json")) {
		add("php")
	}
	if matches, err := filepath.Glob(filepath.Join(repoPath, "*.csproj")); err == nil && len(matches) > 0 {
		add("dotnet")
	}
	return langs
}

var skipContractDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".next":        true,
	".nuxt":        true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
}

var contractProbeDirs = []string{
	"",
	"api",
	"apis",
	"proto",
	"protos",
	"contracts",
	"schema",
	"schemas",
	"graphql",
	"spec",
	"specs",
	"docs",
}

func detectContractFiles(repoPath string) []string {
	const maxContracts = 12
	seen := map[string]bool{}
	var found []string

	record := func(rel string) {
		rel = filepath.ToSlash(rel)
		if seen[rel] || len(found) >= maxContracts {
			return
		}
		seen[rel] = true
		found = append(found, rel)
	}

	for _, sub := range contractProbeDirs {
		if len(found) >= maxContracts {
			break
		}
		base := repoPath
		maxDepth := 1
		if sub != "" {
			base = filepath.Join(repoPath, sub)
			maxDepth = 3
		}
		if !isDir(base) {
			continue
		}
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if len(found) >= maxContracts {
				return fs.SkipAll
			}
			if d.IsDir() {
				if p != base {
					if skipContractDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
						return filepath.SkipDir
					}
					relFromBase, _ := filepath.Rel(base, p)
					depth := strings.Count(filepath.ToSlash(relFromBase), "/") + 1
					if depth >= maxDepth {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if isContractFileName(d.Name()) {
				if rel, rerr := filepath.Rel(repoPath, p); rerr == nil {
					record(rel)
				}
			}
			return nil
		})
	}
	sort.Strings(found)
	return found
}

func isContractFileName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".proto") || strings.HasSuffix(lower, ".graphql") || strings.HasSuffix(lower, ".gql") {
		return true
	}
	for _, prefix := range []string{"openapi", "swagger", "asyncapi"} {
		if strings.HasPrefix(lower, prefix) &&
			(strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".json")) {
			return true
		}
	}
	return false
}

func detectRepoSummary(repoPath string, archDigest []string) string {
	// 1. package.json description (concise, authoritative for JS/TS repos).
	if data, err := os.ReadFile(filepath.Join(repoPath, "package.json")); err == nil {
		var pkg struct {
			Description string `json:"description"`
		}
		if json.Unmarshal(data, &pkg) == nil {
			if s := trimSummary(pkg.Description); s != "" {
				return s
			}
		}
	}
	// 2. First meaningful non-heading line from ARCHITECTURE.md digest.
	for _, line := range archDigest {
		clean := strings.TrimSpace(line)
		if clean == "" || strings.HasPrefix(clean, "#") {
			continue
		}
		clean = strings.TrimLeft(clean, "-* ")
		if s := trimSummary(clean); s != "" {
			return s
		}
	}
	// 3. First meaningful non-badge line from README.md.
	if data, err := os.ReadFile(filepath.Join(repoPath, "README.md")); err == nil {
		for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "<!--") || strings.HasPrefix(line, "![") || strings.HasPrefix(line, "[![") {
				continue
			}
			line = strings.TrimLeft(line, "# ")
			if s := trimSummary(line); s != "" {
				return s
			}
		}
	}
	return ""
}

func trimSummary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > 120 {
		return string(runes[:117]) + "..."
	}
	return s
}
