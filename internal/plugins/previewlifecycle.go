package plugins

import (
	"context"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/preview"
)

// PreviewLifecyclePlugin stops active frontend preview dev servers automatically
// on build/fix/sync/approve transitions and before merge/cleanup.
type PreviewLifecyclePlugin struct{}

func NewPreviewLifecyclePlugin() *PreviewLifecyclePlugin { return &PreviewLifecyclePlugin{} }
func (p *PreviewLifecyclePlugin) Name() string           { return "previewlifecycle" }

func (p *PreviewLifecyclePlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnBeforeTransition(20, func(_ context.Context, h *core.Context, ev *core.TransitionEvent) error {
		switch ev.Action {
		case "build", "fix", "sync", "approve":
			preview.Stop(h.Root, ev.Slug, "")
		}
		return nil
	})
	ctx.Hooks.OnBeforeFinish(20, func(_ context.Context, h *core.Context, ev *core.FinishEvent) error {
		switch ev.Action {
		case "merge":
			preview.Stop(h.Root, ev.Slug, "")
		case "cleanup":
			preview.StopAll(h.Root)
		}
		return nil
	})
	return nil
}
