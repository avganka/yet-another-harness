package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// FreshContextPlugin implements clean-session handoff for Builder on FLOW fix rounds:
// - Policy fresh_builder_on_fix: "auto" (default: fixes >= 2), "always", "never"
// - Overridable per invocation via --fresh or --reuse (ev.FreshMode)
// - On fresh Builder prompts, injects a compact handoff packet (review.md + git diff --stat + spec pointer)
//   into PromptDynamic while keeping PromptStatic 100% cache-warm!
type FreshContextPlugin struct{}

func NewFreshContextPlugin() *FreshContextPlugin { return &FreshContextPlugin{} }
func (p *FreshContextPlugin) Name() string       { return "freshcontext" }

func (p *FreshContextPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPrepareDispatch(40, p.decideFreshMode)
	ctx.Hooks.OnPromptDynamic(50, p.addFreshHandoff)
	return nil
}

// ShouldUseFreshBuilder determines whether a Builder fix dispatch should start a clean session.
func ShouldUseFreshBuilder(policy, override string, fixes int) bool {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case "fresh":
		return true
	case "reuse":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "always":
		return true
	case "never":
		return false
	default: // "auto"
		return fixes >= 2
	}
}

func (p *FreshContextPlugin) decideFreshMode(_ context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.Action != "fix" || ev.Role != "builder" {
		return nil
	}
	fixes := 0
	if ev.State != nil {
		fixes = ev.State.Fixes
	}
	ev.UseFreshChat = ShouldUseFreshBuilder(hctx.Config.FreshBuilderOnFix, ev.FreshMode, fixes)
	return nil
}

func (p *FreshContextPlugin) addFreshHandoff(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	if ev.Role != "builder" || !ev.Fresh {
		return nil
	}
	folder := filepath.Join(hctx.Root, "docs", "features", ev.Slug)
	var b strings.Builder
	b.WriteString("## Fresh-context handoff (чистая сессия на раунде исправлений)\n")
	b.WriteString(fmt.Sprintf("Предыдущий чат Builder заархивирован для сохранения чистого контекста. Прочитай `docs/features/%s/spec.md` и `docs/features/%s/implementation.md` перед правками.\n", ev.Slug, ev.Slug))

	// Include compact git diff --stat across affected repos.
	targets := hctx.Scope.Targets(ev.State, nil, "", "")
	if !hctx.Scope.IsWorkspace() && ev.State != nil && ev.State.End != "" {
		baseSHA, err := core.Field(filepath.Join(folder, "implementation.md"), "Базовый SHA всей фичи")
		if err == nil && baseSHA != "" {
			targets = hctx.Scope.Targets(ev.State, nil, baseSHA, ev.State.End)
		}
	}
	for _, t := range targets {
		if t.BaseSHA == "" || t.EndSHA == "" {
			continue
		}
		statOut, err := hctx.Git.Run(ctx, t.Path, "diff", "--stat", t.BaseSHA+".."+t.EndSHA)
		if err == nil && statOut != "" {
			b.WriteString(fmt.Sprintf("\n### Изменения в `%s` (%s..%s)\n```\n%s\n```\n", t.Name, shortSHA(t.BaseSHA), shortSHA(t.EndSHA), statOut))
		}
	}

	// Include current review.md so Builder has every finding immediately.
	if reviewBytes, err := os.ReadFile(filepath.Join(folder, "review.md")); err == nil {
		reviewText := strings.TrimSpace(string(reviewBytes))
		if reviewText != "" {
			b.WriteString("\n### Актуальный review.md\n" + reviewText + "\n")
		}
	}

	ev.AddDynamic("fresh-context-handoff", 50, b.String())
	return nil
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
