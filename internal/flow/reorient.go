package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
)

var excludedStateFiles = map[string]bool{
	"yah-sessions.json":        true,
	"yah-cli-sessions.json":    true,
	"yah-workspace-index.json": true,
	"yah-worktreeinclude.json": true,
}

type activeSlugCandidate struct {
	slug  string
	state core.FlowState
}

// ResolveActiveSlug scans <git-dir>/yah-*.json for an active FlowState
// (excluding service files and merged/cancelled stages).
func ResolveActiveSlug(ctx context.Context, git core.GitRunner, root string) (string, error) {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(gitDir)
	if err != nil {
		return "", err
	}
	var candidates []activeSlugCandidate
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "yah-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if excludedStateFiles[name] || strings.HasPrefix(name, "yah-preview-") {
			continue
		}
		slug := strings.TrimSuffix(strings.TrimPrefix(name, "yah-"), ".json")
		if !core.ValidSlug(slug) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(gitDir, name))
		if err != nil {
			continue
		}
		var st core.FlowState
		if err := json.Unmarshal(data, &st); err != nil {
			continue
		}
		stage := st.EffectiveStage()
		if stage == "merged" || stage == "cancelled" {
			continue
		}
		candidates = append(candidates, activeSlugCandidate{slug: slug, state: st})
	}
	if len(candidates) == 0 {
		return "", nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].slug < candidates[j].slug
	})
	if len(candidates) == 1 {
		return candidates[0].slug, nil
	}
	branch, err := git.Run(ctx, root, "symbolic-ref", "--short", "HEAD")
	if err != nil || branch == "" {
		return "", nil
	}
	for _, c := range candidates {
		if candidateMatchesBranch(c, branch) {
			return c.slug, nil
		}
	}
	return "", nil
}

func candidateMatchesBranch(c activeSlugCandidate, branch string) bool {
	for _, repo := range c.state.Repos {
		if repo.Branch == branch {
			return true
		}
	}
	return branch == "feature/"+c.slug || branch == c.slug || strings.HasSuffix(branch, "/"+c.slug)
}

func formatReorientAnchor(
	ctx context.Context,
	hctx *core.Context,
	slug string,
	state *core.FlowState,
	stage string,
	nextGuidance string,
) string {
	var lines []string
	lines = append(lines, "[YAH REORIENT] Файлы на диске и вывод команд главнее summary компакшна.")

	meta := []string{
		fmt.Sprintf("feature: %s", slug),
		fmt.Sprintf("stage: %s", stage),
		fmt.Sprintf("fixes: %d", state.Fixes),
	}
	if state.Rev != "" {
		meta = append(meta, "rev: "+state.Rev)
	}
	if state.WorkType != "" {
		meta = append(meta, "work_type: "+state.WorkType)
	}
	if state.TargetBranch != "" {
		meta = append(meta, "target: "+state.TargetBranch)
	}
	if state.Auto != nil && state.Auto.Active {
		autoDesc := "active"
		if state.Auto.StopAt != "" {
			autoDesc = state.Auto.StopAt
		}
		if state.Auto.MaxSteps > 0 {
			autoDesc = fmt.Sprintf("%s (%d/%d)", autoDesc, state.Auto.Steps, state.Auto.MaxSteps)
		}
		meta = append(meta, "auto: "+autoDesc)
	}
	lines = append(lines, strings.Join(meta, " | "))

	branch, branchErr := hctx.Git.Run(ctx, hctx.Root, "symbolic-ref", "--short", "HEAD")
	shortHead, headErr := hctx.Git.Run(ctx, hctx.Root, "rev-parse", "--short", "HEAD")
	switch {
	case headErr != nil:
		if branchErr == nil && branch != "" {
			lines = append(lines, fmt.Sprintf("git: %s @ (unborn)", branch))
		} else {
			lines = append(lines, "git: (unborn)")
		}
	case branchErr == nil && branch != "":
		lines = append(lines, fmt.Sprintf("git: %s @ %s", branch, shortHead))
	default:
		lines = append(lines, fmt.Sprintf("git: HEAD (detached) @ %s", shortHead))
	}

	if nextGuidance != "" {
		single := strings.Join(strings.Fields(nextGuidance), " ")
		lines = append(lines, "next: "+single)
	}

	if artifacts := existingFeatureArtifacts(hctx.Root, slug); len(artifacts) > 0 {
		lines = append(lines, "artifacts: "+strings.Join(artifacts, ", "))
	}

	statusLines, _ := hctx.Git.Lines(ctx, hctx.Root, "status", "--short")
	if len(statusLines) == 0 {
		lines = append(lines, "status: (clean)")
	} else {
		lines = append(lines, "status:")
		limit := 5
		if len(statusLines) < limit {
			limit = len(statusLines)
		}
		for i := 0; i < limit; i++ {
			lines = append(lines, "  "+statusLines[i])
		}
		if len(statusLines) > limit {
			lines = append(lines, fmt.Sprintf("  ... и ещё %d", len(statusLines)-limit))
		}
	}

	if headErr != nil {
		lines = append(lines, "recent commits: (нет коммитов)")
	} else if commits, err := hctx.Git.Lines(ctx, hctx.Root, "log", "--oneline", "-n", "3"); err == nil && len(commits) > 0 {
		lines = append(lines, "recent commits:")
		for _, c := range commits {
			lines = append(lines, "  "+c)
		}
	} else {
		lines = append(lines, "recent commits: (нет коммитов)")
	}

	if len(lines) > 20 {
		lines = lines[:20]
	}
	return strings.Join(lines, "\n")
}

func existingFeatureArtifacts(root, slug string) []string {
	dir := filepath.Join(root, "docs", "features", slug)
	matches, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		rel, err := filepath.Rel(root, m)
		if err != nil {
			rel = m
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}
