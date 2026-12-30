package plugins

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"yah/internal/core"
)

// DiffIntegrityPlugin runs a deterministic Go check on git diff BASE..END after
// building/fixing to flag test skips, linter/typecheck suppressors, check-config edits,
// and source code edits without test file changes.
type DiffIntegrityPlugin struct{}

func NewDiffIntegrityPlugin() *DiffIntegrityPlugin { return &DiffIntegrityPlugin{} }
func (p *DiffIntegrityPlugin) Name() string          { return "diffintegrity" }

func (p *DiffIntegrityPlugin) Apply(ctx *core.Context) error {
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
	".yah.json":                   true,
	"docs/agent-workflow/config.json": true,
}

var checkConfigExactNames = map[string]bool{
	"pyproject.toml": true,
	"ruff.toml":      true,
	".ruff.toml":     true,
	"biome.json":     true,
	"rustfmt.toml":   true,
	"clippy.toml":    true,
}

var checkConfigPatterns = []string{
	".golangci.*",
	".eslintrc*",
	"eslint.config.*",
	"tsconfig*.json",
	".prettierrc*",
	".stylelintrc*",
}

func isCheckConfigPath(relPath string) (isCheckCfg bool, isYahCfg bool) {
	norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	if yahConfigPaths[norm] {
		return true, true
	}
	base := path.Base(norm)
	if checkConfigExactNames[base] {
		return true, false
	}
	for _, pat := range checkConfigPatterns {
		if ok, _ := path.Match(pat, base); ok {
			return true, false
		}
	}
	return false, false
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
