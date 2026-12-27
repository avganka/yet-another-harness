package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const FSObservationHeading = "Проверенные файлы и контракты"

var (
	backtickPathRe = regexp.MustCompile("`([^`]+)`")
	leadingPathRe  = regexp.MustCompile(`^-\s+([A-Za-z0-9_./-]+(?::[A-Za-z0-9_./-]+)?)`)
	lineAnchorRe   = regexp.MustCompile(`(?::\d+(?:-\d+)?|#L\d+(?:-L\d+)?)$`)
)

// FSObservationPlugin enforces that Builder records actually read files/contracts
// in implementation.md under "## Проверенные файлы и контракты" and verifies
// that listed paths exist and cover every affected repo.
type FSObservationPlugin struct{}

func NewFSObservationPlugin() *FSObservationPlugin { return &FSObservationPlugin{} }
func (p *FSObservationPlugin) Name() string        { return "fsobservation" }

func (p *FSObservationPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(35, p.validate)
	return nil
}

func (p *FSObservationPlugin) validate(_ context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.FromStage == "reviewing" {
		return nil
	}
	policy := strings.ToLower(strings.TrimSpace(hctx.Config.FSObservation))
	if policy == "" {
		policy = "workspace"
	}
	switch policy {
	case "off":
		return nil
	case "workspace":
		if !hctx.Scope.IsWorkspace() {
			return nil
		}
	case "always":
		// enforce in both single-repo and workspace
	default:
		if !hctx.Scope.IsWorkspace() {
			return nil
		}
	}

	implPath := filepath.Join(hctx.Root, "docs", "features", ev.Slug, "implementation.md")
	data, err := os.ReadFile(implPath)
	if err != nil {
		return err
	}
	sections := core.SplitH2Sections(string(data))
	var body string
	foundSection := false
	for _, sec := range sections {
		if sec.Title == FSObservationHeading {
			body = sec.Body
			foundSection = true
			break
		}
	}
	if !foundSection {
		return fmt.Errorf("Гейт fs-observation: в implementation.md нужен раздел «## %s» со списком прочитанных файлов/контрактов.", FSObservationHeading)
	}

	rawPaths := extractObservedPaths(body)
	if len(rawPaths) == 0 {
		return fmt.Errorf("Гейт fs-observation: заполни раздел «## %s» в implementation.md реальными путями прочитанных файлов.", FSObservationHeading)
	}

	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	targetByName := map[string]core.RepoTarget{}
	for _, t := range targets {
		targetByName[t.Name] = t
	}

	coveredRepos := map[string]bool{}
	var missing []string
	validCount := 0

	for _, raw := range rawPaths {
		cleaned := cleanObservedPath(raw)
		if cleaned == "" {
			continue
		}
		if resolvedRepo, ok := resolveObservedPath(hctx.Root, cleaned, targets, targetByName); ok {
			validCount++
			if resolvedRepo != "" {
				coveredRepos[resolvedRepo] = true
			}
		} else {
			missing = append(missing, cleaned)
		}
	}

	if len(missing) > 0 {
		if len(missing) > 5 {
			missing = missing[:5]
		}
		return fmt.Errorf("Гейт fs-observation: указанные в «%s» файлы не найдены: %s.", FSObservationHeading, strings.Join(missing, ", "))
	}
	if validCount == 0 {
		return fmt.Errorf("Гейт fs-observation: в разделе «%s» не найдено ни одного корректного пути файла.", FSObservationHeading)
	}

	if hctx.Scope.IsWorkspace() && len(targets) > 0 {
		var uncovered []string
		for _, t := range targets {
			if !coveredRepos[t.Name] {
				uncovered = append(uncovered, t.Name)
			}
		}
		if len(uncovered) > 0 {
			sort.Strings(uncovered)
			return fmt.Errorf("Гейт fs-observation: в «%s» не покрыты затронутые репозитории: %s.", FSObservationHeading, strings.Join(uncovered, ", "))
		}
	}
	return nil
}

func extractObservedPaths(body string) []string {
	var paths []string
	seen := map[string]bool{}
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		if matches := backtickPathRe.FindAllStringSubmatch(line, -1); len(matches) > 0 {
			for _, m := range matches {
				cand := strings.TrimSpace(m[1])
				if looksLikePath(cand) && !seen[cand] {
					seen[cand] = true
					paths = append(paths, cand)
				}
			}
			continue
		}
		if m := leadingPathRe.FindStringSubmatch(line); len(m) == 2 {
			cand := strings.TrimSpace(m[1])
			if looksLikePath(cand) && !seen[cand] {
				seen[cand] = true
				paths = append(paths, cand)
			}
		}
	}
	return paths
}

func looksLikePath(s string) bool {
	if s == "" || s == "..." || s == "…" || strings.Contains(s, " ") {
		return false
	}
	return strings.Contains(s, "/") || strings.Contains(s, ".") || strings.Contains(s, ":")
}

func cleanObservedPath(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "`")
	s = lineAnchorRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func resolveObservedPath(root, rel string, targets []core.RepoTarget, byName map[string]core.RepoTarget) (string, bool) {
	// Format 1: "<repo>:<relative/path>"
	if idx := strings.Index(rel, ":"); idx > 0 {
		repoName := rel[:idx]
		subPath := strings.TrimLeft(rel[idx+1:], "/")
		if target, ok := byName[repoName]; ok && subPath != "" {
			if pathExists(filepath.Join(target.Path, subPath)) {
				return target.Name, true
			}
			return "", false
		}
	}

	// Format 2: path relative to workspace root (e.g. "repos/api/internal/handler.go" or "src/app.ts")
	full := rel
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, rel)
	}
	if pathExists(full) {
		absFull, err := filepath.Abs(full)
		if err != nil {
			absFull = full
		}
		if resolved, err := filepath.EvalSymlinks(absFull); err == nil {
			absFull = resolved
		}
		// Match against the most specific target path (child repo beats workspace root).
		bestName := ""
		bestLen := -1
		for _, t := range targets {
			tPath := t.Path
			if r, err := filepath.EvalSymlinks(tPath); err == nil {
				tPath = r
			}
			relToTarget, err := filepath.Rel(tPath, absFull)
			if err == nil && !strings.HasPrefix(relToTarget, "..") && len(tPath) > bestLen {
				bestName = t.Name
				bestLen = len(tPath)
			}
		}
		return bestName, true
	}

	// Format 3: path relative to one of the target repos directly (e.g. "internal/handler.go")
	for _, t := range targets {
		if pathExists(filepath.Join(t.Path, rel)) {
			return t.Name, true
		}
	}
	return "", false
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
