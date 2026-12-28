package plugins

import "github.com/alexkalmuk/ai-harness/internal/core"

// RegisterAll registers the complete set of built-in DI plugins on ctx.
func RegisterAll(ctx *core.Context, fallbackReadDoc func(rel string) (string, bool)) error {
	return ctx.Register(
		NewWriteZonesPlugin(),
		NewEditGuardPlugin(),
		NewSecretsPlugin(),
		NewGitPolicyPlugin(),
		NewReviewPolicyPlugin(),
		NewProjectGatesPlugin(),
		NewFSObservationPlugin(),
		NewPreviewLifecyclePlugin(),
		NewTelemetryPlugin(),
		NewPromptCorePlugin(fallbackReadDoc),
		NewWorkspaceContextPlugin(),
		ExtContextPlugin{},
		NewFrontendUIPlugin(fallbackReadDoc),
		NewFreshContextPlugin(),
	)
}
