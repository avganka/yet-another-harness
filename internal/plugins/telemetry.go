package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// TelemetryPlugin writes compact JSONL milestone metrics into <git-common-dir>/agent-flow-metrics.jsonl.
type TelemetryPlugin struct{}

func NewTelemetryPlugin() *TelemetryPlugin { return &TelemetryPlugin{} }
func (p *TelemetryPlugin) Name() string    { return "telemetry" }

func (p *TelemetryPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnAfterTransition(90, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		switch ev.NextStage {
		case "accepted", "limit", "blocked":
			_, err := RecordMetric(c, h.Git, h.Root, ev.Slug, ev.State, ev.NextStage, h.Now().Unix())
			return err
		}
		return nil
	})
	ctx.Hooks.OnAfterFinish(90, func(c context.Context, h *core.Context, ev *core.FinishEvent) error {
		if ev.Action == "merge" {
			_, err := RecordMetric(c, h.Git, h.Root, ev.Slug, ev.State, "merged", h.Now().Unix())
			return err
		}
		return nil
	})
	return nil
}

// RecordMetric appends one compact JSONL telemetry entry into <git-common-dir>/agent-flow-metrics.jsonl.
func RecordMetric(ctx context.Context, git core.GitRunner, root, slug string, state *core.FlowState, event string, ts int64) (string, error) {
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return "", err
	}
	fixes := 0
	fallbacks := 0
	repeated := false
	if state != nil {
		fixes = state.Fixes
		fallbacks = state.Fallbacks
		repeated = state.RepeatedRejection
	}
	entry := map[string]any{
		"ts":                 ts,
		"slug":               slug,
		"event":              event,
		"fixes":              fixes,
		"fallbacks":          fallbacks,
		"repeated_rejection": repeated,
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	metricsFile := filepath.Join(commonDir, "agent-flow-metrics.jsonl")
	fh, err := os.OpenFile(metricsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	if _, err := fh.Write(append(line, '\n')); err != nil {
		return "", err
	}
	return metricsFile, nil
}
