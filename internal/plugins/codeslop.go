package plugins

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"yah/internal/core"
	"yah/internal/slop"
)

func (p *ProjectGatesPlugin) runCodeSlopGate(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev == nil || ev.FromStage == "reviewing" {
		return nil
	}
	if !hctx.Scope.IsWorkspace() {
		baseSHA, endSHA := ev.BaseSHA, ev.EndSHA
		if ev.State != nil && endSHA == "" {
			endSHA = ev.State.End
		}
		return CheckCodeSlop(ctx, hctx.Git, hctx.Root, baseSHA, endSHA)
	}

	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	for _, t := range targets {
		if t.BaseSHA == "" || t.EndSHA == "" || t.BaseSHA == t.EndSHA {
			continue
		}
		if err := CheckCodeSlop(ctx, hctx.Git, t.Path, t.BaseSHA, t.EndSHA); err != nil {
			return fmt.Errorf("[%s] %w", t.Name, err)
		}
	}
	return nil
}

// CheckCodeSlop runs the Go AST code-slop ratchet on BASE..END when Go files or .yah/slop.json changed.
func CheckCodeSlop(ctx context.Context, git core.GitRunner, root, baseSHA, endSHA string) error {
	if git == nil || baseSHA == "" || endSHA == "" || baseSHA == endSHA {
		return nil
	}
	resolvedBase, err := slop.ResolveCommitRef(ctx, git, root, baseSHA)
	if err != nil {
		return fmt.Errorf("Code-slop гейт: %w", err)
	}
	resolvedEnd, err := slop.ResolveCommitRef(ctx, git, root, endSHA)
	if err != nil {
		return fmt.Errorf("Code-slop гейт: %w", err)
	}
	if resolvedBase == resolvedEnd {
		return nil
	}
	changed, err := git.Lines(ctx, root, "diff", "--name-only", resolvedBase+".."+resolvedEnd, "--")
	if err != nil {
		return err
	}
	var affectedDirs []string
	seenDirs := make(map[string]bool)
	rulesChanged := false

	for _, raw := range changed {
		slash := filepath.ToSlash(strings.TrimSpace(raw))
		if slash == "" {
			continue
		}
		if slash == slop.DefaultRulesRelPath {
			rulesChanged = true
			continue
		}
		if !strings.HasSuffix(slash, ".go") || slop.IsIgnoredGoPath(slash) {
			continue
		}
		dir := path.Dir(slash)
		if !seenDirs[dir] {
			seenDirs[dir] = true
			affectedDirs = append(affectedDirs, dir)
		}
	}

	if !rulesChanged && len(affectedDirs) == 0 {
		return nil
	}

	res, err := slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:      root,
		BaseRef:   resolvedBase,
		EndRef:    resolvedEnd,
		Paths:     affectedDirs,
		RulesOnly: len(affectedDirs) == 0,
	})
	if err != nil {
		return fmt.Errorf("Code-slop гейт: %w", err)
	}
	if res.Passed {
		return nil
	}

	var b strings.Builder
	b.WriteString("Code-slop ratchet не пройден:")
	for _, v := range res.Violations {
		fmt.Fprintf(&b, "\n  - %s: %d -> %d", v.Category, v.BaseCount, v.CurrentCount)
	}
	limit := len(res.Findings)
	if limit > 10 {
		limit = 10
	}
	for i := 0; i < limit; i++ {
		f := res.Findings[i]
		fmt.Fprintf(&b, "\n  %s:%d [%s] %s", f.File, f.Line, f.Category, f.Snippet)
	}
	if len(res.Findings) > limit {
		fmt.Fprintf(&b, "\n  ... и ещё %d", len(res.Findings)-limit)
	}
	return fmt.Errorf("%s", b.String())
}
