package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"yah/internal/core"
)

// DiffIntegrityPlugin runs deterministic checks on git diff BASE..END after
// building/fixing:
// 1. OnValidateDone(15): blocking config-loosening guard for protected configs & hooks.
// 2. OnValidateDone(35): non-blocking flags for test skips, suppressors, check-config, no-tests.
type DiffIntegrityPlugin struct{}

func NewDiffIntegrityPlugin() *DiffIntegrityPlugin { return &DiffIntegrityPlugin{} }
func (p *DiffIntegrityPlugin) Name() string          { return "diffintegrity" }

func (p *DiffIntegrityPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(15, p.checkConfigGuard)
	ctx.Hooks.OnValidateDone(35, p.checkDiffIntegrity)
	ctx.Hooks.OnPromptDynamic(48, p.injectDiffIntegrity)
	return nil
}

var testSkipMarkers = []string{
	"t.Skip",
	".skip(",
	"xit(",
	"xdescribe(",
	"xtest(",
	"@pytest.mark.skip",
	"#[ignore",
}

var suppressorMarkers = []string{
	"//nolint",
	"// nolint",
	"eslint-disable",
	"@ts-ignore",
	"@ts-expect-error",
	"# type: ignore",
	"# noqa",
	"#[allow(",
	"@SuppressWarnings",
}

var yahConfigPaths = map[string]bool{
	".yah.json":                       true,
	"docs/agent-workflow/config.json": true,
}

var yahPolicyKeys = []string{
	"routine_checks",
	"timeout_seconds",
	"hooks",
	"git",
	"auto",
}

var hookManagerExactNames = map[string]bool{
	".pre-commit-config.yaml": true,
	".pre-commit-config.yml":  true,
	"lefthook.yml":            true,
	"lefthook.yaml":           true,
	".lefthook.yml":           true,
	".lefthook.yaml":          true,
	"lefthook-local.yml":      true,
	"lefthook-local.yaml":     true,
	".lefthook-local.yml":     true,
	".lefthook-local.yaml":    true,
}

var checkConfigExactNames = map[string]bool{
	"pyproject.toml":   true,
	"ruff.toml":        true,
	".ruff.toml":       true,
	"biome.json":       true,
	"biome.jsonc":      true,
	"rustfmt.toml":     true,
	".rustfmt.toml":    true,
	"clippy.toml":      true,
	".clippy.toml":     true,
	"pytest.ini":       true,
	"tox.ini":          true,
	"setup.cfg":        true,
	".flake8":          true,
	"mypy.ini":         true,
	".mypy.ini":        true,
	".coveragerc":      true,
	"detekt.yml":       true,
	".detekt.yml":      true,
	"checkstyle.xml":   true,
	".swiftlint.yml":   true,
	".rubocop.yml":     true,
	"phpunit.xml":      true,
	"phpunit.xml.dist": true,
}

var checkConfigPatterns = []string{
	".golangci.*",
	".eslintrc*",
	"eslint.config.*",
	"tsconfig*.json",
	".prettierrc*",
	"prettier.config.*",
	".stylelintrc*",
	"stylelint.config.*",
	"jest.config.*",
	"vitest.config.*",
	"playwright.config.*",
	"cypress.config.*",
}

func isCheckConfigPath(relPath string) (isCheckCfg bool, isYahCfg bool) {
	norm := strings.ToLower(filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./")))
	if yahConfigPaths[norm] {
		return true, true
	}
	if strings.HasPrefix(norm, ".husky/") || strings.Contains(norm, "/.husky/") ||
		strings.HasPrefix(norm, ".githooks/") || strings.Contains(norm, "/.githooks/") {
		return true, false
	}
	base := path.Base(norm)
	if hookManagerExactNames[base] || checkConfigExactNames[base] {
		return true, false
	}
	for _, pat := range checkConfigPatterns {
		if ok, _ := path.Match(pat, base); ok {
			return true, false
		}
	}
	return false, false
}

const archBaselinePath = "internal/arch_baseline.json"

type archBaselineConfig struct {
	EnvRoots        []string       `json:"env_roots"`
	LegacyEnvCounts map[string]int `json:"legacy_env_counts"`
}

func isArchBaselineWeakened(ctx context.Context, git core.GitRunner, repoPath, baseSHA, endSHA, status, relPath string) (bool, string) {
	baseRaw, _, baseCode, baseErr := git.RunWithEnv(ctx, repoPath, nil, "", "show", baseSHA+":"+relPath)
	if baseErr != nil || baseCode != 0 {
		// Primary creation when file did not exist in baseSHA is allowed.
		return false, ""
	}
	if status == "D" {
		return true, "файл удалён"
	}
	endRaw, _, endCode, endErr := git.RunWithEnv(ctx, repoPath, nil, "", "show", endSHA+":"+relPath)
	if endErr != nil || endCode != 0 {
		return true, "не удалось прочитать arch_baseline.json на end-коммите"
	}
	var baseCfg, endCfg archBaselineConfig
	if err := json.Unmarshal([]byte(baseRaw), &baseCfg); err != nil {
		return true, "невалидный JSON в базовом коммите"
	}
	if err := json.Unmarshal([]byte(endRaw), &endCfg); err != nil {
		return true, "невалидный JSON в arch_baseline.json"
	}
	baseRoots := make(map[string]bool, len(baseCfg.EnvRoots))
	for _, r := range baseCfg.EnvRoots {
		baseRoots[r] = true
	}
	for _, r := range endCfg.EnvRoots {
		if !baseRoots[r] {
			return true, fmt.Sprintf("добавлена новая запись в env_roots (%s)", r)
		}
	}
	for pkg, endCount := range endCfg.LegacyEnvCounts {
		if endCount <= 0 {
			return true, fmt.Sprintf("некорректный счётчик <= 0 для %s (%d)", pkg, endCount)
		}
		baseCount, existed := baseCfg.LegacyEnvCounts[pkg]
		if !existed {
			return true, fmt.Sprintf("добавлен новый пакет в legacy_env_counts (%s)", pkg)
		}
		if endCount > baseCount {
			return true, fmt.Sprintf("увеличен счётчик legacy_env_counts для %s (%d -> %d)", pkg, baseCount, endCount)
		}
	}
	return false, ""
}

func isTestFilePath(relPath string) bool {
	norm := strings.ToLower(filepath.ToSlash(strings.TrimSpace(relPath)))
	base := path.Base(norm)
	if strings.Contains(norm, "/__tests__/") || strings.HasPrefix(norm, "__tests__/") ||
		strings.Contains(norm, "/tests/") || strings.HasPrefix(norm, "tests/") ||
		strings.Contains(norm, "/test/") || strings.HasPrefix(norm, "test/") {
		return true
	}
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, "_test.rs") ||
		strings.HasSuffix(base, "_test.py") || strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") ||
		strings.HasSuffix(base, "test.java") || strings.HasSuffix(base, "tests.java") ||
		strings.HasSuffix(base, "test.kt") || strings.HasSuffix(base, "tests.kt") ||
		strings.HasSuffix(base, "tests.swift") || strings.HasSuffix(base, "test.swift") ||
		strings.HasSuffix(base, "_spec.rb") || strings.HasSuffix(base, "test.php") {
		return true
	}
	for _, marker := range []string{".test.", ".spec."} {
		if strings.Contains(base, marker) {
			return true
		}
	}
	return false
}

var sourceCodeExts = map[string]bool{
	".go":    true,
	".ts":    true,
	".tsx":   true,
	".js":    true,
	".jsx":   true,
	".mjs":   true,
	".cjs":   true,
	".py":    true,
	".rs":    true,
	".java":  true,
	".kt":    true,
	".swift": true,
	".rb":    true,
	".php":   true,
	".cs":    true,
	".c":     true,
	".cc":    true,
	".cpp":   true,
}

func isSourceCodePath(relPath, featurePrefix string) bool {
	norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	if featurePrefix != "" && strings.HasPrefix(norm, featurePrefix) {
		return false
	}
	if isTestFilePath(norm) {
		return false
	}
	ext := strings.ToLower(path.Ext(norm))
	return sourceCodeExts[ext]
}

func (p *DiffIntegrityPlugin) checkDiffIntegrity(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if hctx == nil || hctx.Git == nil || hctx.Scope == nil || ev == nil || ev.State == nil {
		return nil
	}
	if ev.FromStage == "reviewing" {
		return nil
	}
	ev.State.DiffIntegrityFlags = nil
	ev.State.YahConfigChanged = false

	featurePrefix := ""
	if ev.Slug != "" {
		featurePrefix = "docs/features/" + ev.Slug + "/"
	}

	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	flagSet := map[string]bool{}
	var sourceChanged, testsChanged bool

	for _, t := range targets {
		if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
			continue
		}
		prefix := ""
		if hctx.Scope.IsWorkspace() && t.Name != "" {
			prefix = t.Name + ":"
		}

		changedFiles, err := hctx.Git.Lines(ctx, t.Path, "diff", "--name-only", t.BaseSHA+".."+t.EndSHA)
		if err != nil {
			return err
		}
		for _, f := range changedFiles {
			if isCfg, isYah := isCheckConfigPath(f); isCfg {
				flagSet[fmt.Sprintf("check-config: изменён конфиг проверок %s%s", prefix, f)] = true
				if isYah {
					ev.State.YahConfigChanged = true
				}
			}
			if isTestFilePath(f) {
				testsChanged = true
			} else if isSourceCodePath(f, featurePrefix) {
				sourceChanged = true
			}
		}

		rawDiff, err := hctx.Git.RunRaw(ctx, t.Path, "diff", "--unified=0", "--no-color", t.BaseSHA+".."+t.EndSHA)
		if err != nil {
			return err
		}
		currentFile := ""
		for _, line := range strings.Split(strings.ReplaceAll(rawDiff, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(line, "+++ ") {
				rawPath := strings.TrimPrefix(line, "+++ ")
				if unquoted, uerr := strconv.Unquote(rawPath); uerr == nil {
					rawPath = unquoted
				}
				currentFile = strings.TrimPrefix(rawPath, "b/")
				continue
			}
			if !strings.HasPrefix(line, "+") {
				continue
			}
			if featurePrefix != "" && strings.HasPrefix(filepath.ToSlash(currentFile), featurePrefix) {
				continue
			}
			added := line[1:]
			for _, m := range testSkipMarkers {
				if strings.Contains(added, m) {
					flagSet[fmt.Sprintf("test-skip: добавлен пропуск теста (%s) в %s%s", m, prefix, currentFile)] = true
					break
				}
			}
			for _, m := range suppressorMarkers {
				if strings.Contains(added, m) {
					flagSet[fmt.Sprintf("suppressor: добавлен супрессор (%s) в %s%s", m, prefix, currentFile)] = true
					break
				}
			}
		}
	}

	if sourceChanged && !testsChanged {
		flagSet["no-tests: изменены исходные файлы без изменений в тест-файлах"] = true
	}

	if len(flagSet) > 0 {
		flags := make([]string, 0, len(flagSet))
		for f := range flagSet {
			flags = append(flags, f)
		}
		sort.Strings(flags)
		ev.State.DiffIntegrityFlags = flags
	}
	return nil
}

func (p *DiffIntegrityPlugin) injectDiffIntegrity(_ context.Context, _ *core.Context, ev *core.PromptEvent) error {
	if ev == nil || ev.State == nil || strings.ToLower(ev.Role) != "reviewer" {
		return nil
	}
	if len(ev.State.DiffIntegrityFlags) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("## Сигналы Diff Integrity Check\n")
	for _, f := range ev.State.DiffIntegrityFlags {
		b.WriteString("- ")
		b.WriteString(f)
		b.WriteString("\n")
	}
	ev.AddDynamic("diff-integrity", 48, strings.TrimSpace(b.String()))
	return nil
}

type configAllowPattern struct {
	repo    string
	pattern string
}

func isOverlyBroadConfigPattern(pat string) bool {
	norm := path.Clean(filepath.ToSlash(strings.TrimSpace(pat)))
	norm = strings.TrimPrefix(norm, "./")
	norm = strings.TrimPrefix(norm, "/")
	norm = strings.TrimSuffix(norm, "/")
	if norm == "" || norm == "." || norm == ".." || strings.HasPrefix(norm, "../") {
		return true
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg != "*" && seg != "**" {
			return false
		}
	}
	return true
}

func loadAllowedConfigPatterns(root, slug string) []configAllowPattern {
	if root == "" || slug == "" {
		return nil
	}
	specPath := filepath.Join(root, "docs", "features", slug, "spec.md")
	val, err := core.Field(specPath, "Разрешённые изменения конфигов")
	if err != nil {
		return nil
	}
	var out []configAllowPattern
	for _, raw := range strings.Split(val, ",") {
		item := strings.TrimSpace(raw)
		item = strings.Trim(item, "`")
		item = strings.TrimSpace(item)
		if item == "" || item == "—" || item == "-" || item == "…" || item == "..." ||
			strings.EqualFold(item, "нет") || strings.EqualFold(item, "none") {
			continue
		}
		var repo, pat string
		if idx := strings.IndexByte(item, ':'); idx > 0 {
			repo = strings.TrimSpace(item[:idx])
			pat = strings.TrimSpace(item[idx+1:])
		} else {
			pat = item
		}
		if isOverlyBroadConfigPattern(pat) {
			continue
		}
		out = append(out, configAllowPattern{repo: repo, pattern: pat})
	}
	return out
}

func isConfigChangeAllowed(patterns []configAllowPattern, repoName, relPath string) bool {
	norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	for _, p := range patterns {
		if p.repo != "" && p.repo != repoName {
			continue
		}
		normPat := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(p.pattern), "./"))
		if norm == normPat || core.MatchPathGlob(normPat, norm) {
			return true
		}
	}
	return false
}

func parseJSONObject(raw string) (map[string]any, bool) {
	var v any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	if !ok || obj == nil {
		return nil, false
	}
	return obj, true
}

var yahPolicyKeySet = map[string]bool{
	"routine_checks":  true,
	"timeout_seconds": true,
	"hooks":           true,
	"git":             true,
	"auto":            true,
}

func canonicalPolicyBytes(obj map[string]any) ([]byte, bool) {
	sub := make(map[string]any, len(yahPolicyKeys))
	seenLower := make(map[string]bool, len(obj))
	for k, v := range obj {
		lk := strings.ToLower(k)
		if seenLower[lk] {
			return nil, false
		}
		seenLower[lk] = true
		if yahPolicyKeySet[lk] {
			sub[lk] = v
		}
	}
	b, _ := json.Marshal(sub)
	return b, true
}

func isYahConfigPolicyChanged(ctx context.Context, git core.GitRunner, repoPath, baseSHA, endSHA, status, relPath string) (bool, string) {
	if status == "D" {
		return true, "файл удалён"
	}
	endRaw, _, code, err := git.RunWithEnv(ctx, repoPath, nil, "", "show", endSHA+":"+relPath)
	if err != nil || code != 0 {
		return true, "не удалось прочитать конфиг на end-коммите"
	}
	endObj, ok := parseJSONObject(endRaw)
	if !ok {
		return true, "невалидный или не-объектный JSON"
	}
	endCanon, endValid := canonicalPolicyBytes(endObj)
	if !endValid {
		return true, "дублирующиеся ключи JSON в разном регистре"
	}
	baseRaw, _, baseCode, baseErr := git.RunWithEnv(ctx, repoPath, nil, "", "show", baseSHA+":"+relPath)
	var baseCanon []byte
	if baseErr != nil || baseCode != 0 {
		baseCanon, _ = canonicalPolicyBytes(map[string]any{})
	} else {
		baseObj, baseOK := parseJSONObject(baseRaw)
		if !baseOK {
			return true, "изменён (невалидный JSON в базовом коммите)"
		}
		var baseValid bool
		baseCanon, baseValid = canonicalPolicyBytes(baseObj)
		if !baseValid {
			return true, "изменён (дублирующиеся ключи JSON в базовом коммите)"
		}
	}
	if !bytes.Equal(baseCanon, endCanon) {
		return true, "изменены policy-секции (routine_checks, timeout_seconds, hooks, git, auto)"
	}
	return false, ""
}

type nameStatusEntry struct {
	status string
	path   string
}

func diffNameStatusNoRenames(ctx context.Context, git core.GitRunner, repoPath, baseSHA, endSHA string) ([]nameStatusEntry, error) {
	raw, err := git.RunRaw(ctx, repoPath, "diff", "--no-renames", "--name-status", "-z", baseSHA+".."+endSHA)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(raw, "\x00")
	var out []nameStatusEntry
	for i := 0; i+1 < len(parts); {
		st := parts[i]
		if st == "" {
			i++
			continue
		}
		p := filepath.ToSlash(parts[i+1])
		out = append(out, nameStatusEntry{status: st[:1], path: p})
		i += 2
	}
	return out, nil
}

func (p *DiffIntegrityPlugin) checkConfigGuard(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if hctx == nil || hctx.Git == nil || hctx.Scope == nil || ev == nil || ev.State == nil {
		return nil
	}
	if ev.FromStage == "reviewing" {
		return nil
	}
	allowed := loadAllowedConfigPatterns(hctx.Root, ev.Slug)
	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	var violations []string

	for _, t := range targets {
		if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
			continue
		}
		entries, err := diffNameStatusNoRenames(ctx, hctx.Git, t.Path, t.BaseSHA, t.EndSHA)
		if err != nil {
			return err
		}
		prefix := ""
		if hctx.Scope.IsWorkspace() && t.Name != "" {
			prefix = t.Name + ":"
		}
		for _, entry := range entries {
			if filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(entry.path), "./")) == archBaselinePath {
				if isConfigChangeAllowed(allowed, t.Name, entry.path) {
					continue
				}
				if weakened, reason := isArchBaselineWeakened(ctx, hctx.Git, t.Path, t.BaseSHA, t.EndSHA, entry.status, entry.path); weakened {
					violations = append(violations, fmt.Sprintf("  - %s%s (%s)", prefix, entry.path, reason))
				}
				continue
			}
			isCfg, isYah := isCheckConfigPath(entry.path)
			if !isCfg {
				continue
			}
			if isConfigChangeAllowed(allowed, t.Name, entry.path) {
				continue
			}
			if isYah {
				changed, reason := isYahConfigPolicyChanged(ctx, hctx.Git, t.Path, t.BaseSHA, t.EndSHA, entry.status, entry.path)
				if !changed {
					continue
				}
				violations = append(violations, fmt.Sprintf("  - %s%s (%s)", prefix, entry.path, reason))
				continue
			}
			violations = append(violations, fmt.Sprintf("  - %s%s (статус %s)", prefix, entry.path, entry.status))
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		return fmt.Errorf(
			"Гейт anti-gaming: несанкционированное изменение защищённых конфигов проверок/линтеров/git-хуков:\n%s\nДля разрешения согласуй изменения в docs/features/%s/spec.md через поле `- Разрешённые изменения конфигов — <пути/глобы>`.",
			strings.Join(violations, "\n"), ev.Slug,
		)
	}
	return nil
}

var allowConfigTrailerRe = regexp.MustCompile(`(?i)^yah-allow-config\s*:\s*(.+)$`)

func hasAllowConfigTrailer(ctx context.Context, git core.GitRunner, root, baseSHA, endSHA, relPath string) bool {
	out, _, code, err := git.RunWithEnv(ctx, root, nil, "", "log", "-n", "1", "-z", "--format=%B", baseSHA+".."+endSHA, "--", relPath)
	if err != nil || code != 0 {
		return false
	}
	for _, msg := range strings.Split(out, "\x00") {
		for _, line := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
			m := allowConfigTrailerRe.FindStringSubmatch(strings.TrimSpace(line))
			if len(m) == 2 && strings.TrimSpace(m[1]) != "" {
				return true
			}
		}
	}
	return false
}

// CheckConfigGuard checks protected check/linter/hook config changes in baseSHA..endSHA
// for standalone `yah gates check`. Unlike FLOW done, standalone mode permits bypass via
// YAH_ALLOW_CONFIG_CHANGE=1 or a non-empty `Yah-Allow-Config: <reason>` trailer on a commit
// touching the protected path.
func CheckConfigGuard(ctx context.Context, git core.GitRunner, root, baseSHA, endSHA string) error {
	if baseSHA == "" || endSHA == "" || baseSHA == endSHA {
		return nil
	}
	if os.Getenv("YAH_ALLOW_CONFIG_CHANGE") == "1" {
		return nil
	}
	entries, err := diffNameStatusNoRenames(ctx, git, root, baseSHA, endSHA)
	if err != nil {
		return err
	}
	var violations []string
	for _, entry := range entries {
		if filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(entry.path), "./")) == archBaselinePath {
			if hasAllowConfigTrailer(ctx, git, root, baseSHA, endSHA, entry.path) {
				continue
			}
			if weakened, reason := isArchBaselineWeakened(ctx, git, root, baseSHA, endSHA, entry.status, entry.path); weakened {
				violations = append(violations, fmt.Sprintf("  - %s (%s)", entry.path, reason))
			}
			continue
		}
		isCfg, isYah := isCheckConfigPath(entry.path)
		if !isCfg {
			continue
		}
		if isYah {
			changed, reason := isYahConfigPolicyChanged(ctx, git, root, baseSHA, endSHA, entry.status, entry.path)
			if !changed {
				continue
			}
			if hasAllowConfigTrailer(ctx, git, root, baseSHA, endSHA, entry.path) {
				continue
			}
			violations = append(violations, fmt.Sprintf("  - %s (%s)", entry.path, reason))
			continue
		}
		if hasAllowConfigTrailer(ctx, git, root, baseSHA, endSHA, entry.path) {
			continue
		}
		violations = append(violations, fmt.Sprintf("  - %s (статус %s)", entry.path, entry.status))
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		return fmt.Errorf(
			"Гейт anti-gaming: несанкционированное изменение защищённых конфигов проверок/линтеров/git-хуков:\n%s\nДля standalone-разрешения задай YAH_ALLOW_CONFIG_CHANGE=1 или добавь trailer `Yah-Allow-Config: <причина>` в коммит.",
			strings.Join(violations, "\n"),
		)
	}
	return nil
}
