package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"yah/internal/core"
)

// TelemetryPlugin writes compact JSONL milestone metrics into <git-common-dir>/yah-metrics.jsonl.
type TelemetryPlugin struct{}

func NewTelemetryPlugin() *TelemetryPlugin { return &TelemetryPlugin{} }
func (p *TelemetryPlugin) Name() string    { return "telemetry" }

func (p *TelemetryPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnAfterTransition(90, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		switch ev.NextStage {
		case "accepted", "limit", "blocked":
			var usageSnap any
			if h.UsageSnapshot != nil {
				usageSnap = h.UsageSnapshot(c, h.Root, ev.Slug)
			}
			diffLines := 0
			if ev.NextStage == "accepted" {
				diffLines = computeScopeDiffLines(c, h.Git, h.Scope, ev.Slug, ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
			}
			_, err := recordMetricWithMeta(c, h.Git, h.Root, ev.Slug, ev.State, ev.NextStage, h.Now().Unix(), usageSnap, h.Version, h.Config.EffectiveGit().DefaultBranch, diffLines)
			return err
		}
		return nil
	})
	ctx.Hooks.OnAfterFinish(90, func(c context.Context, h *core.Context, ev *core.FinishEvent) error {
		if ev.Action == "merge" {
			var usageSnap any
			if h.UsageSnapshot != nil {
				usageSnap = h.UsageSnapshot(c, h.Root, ev.Slug)
			}
			diffLines := computeScopeDiffLines(c, h.Git, h.Scope, ev.Slug, ev.State, nil, "", "")
			_, err := recordMetricWithMeta(c, h.Git, h.Root, ev.Slug, ev.State, "merged", h.Now().Unix(), usageSnap, h.Version, h.Config.EffectiveGit().DefaultBranch, diffLines)
			return err
		}
		return nil
	})
	return nil
}

// RecordMetric appends one compact JSONL telemetry entry into <git-common-dir>/yah-metrics.jsonl.
func RecordMetric(ctx context.Context, git core.GitRunner, root, slug string, state *core.FlowState, event string, ts int64) (string, error) {
	return RecordMetricWithUsage(ctx, git, root, slug, state, event, ts, nil)
}

// RecordMetricWithUsage appends one compact JSONL telemetry entry with an optional usage snapshot.
func RecordMetricWithUsage(ctx context.Context, git core.GitRunner, root, slug string, state *core.FlowState, event string, ts int64, usageSnap any) (string, error) {
	return recordMetricWithMeta(ctx, git, root, slug, state, event, ts, usageSnap, "", "", 0)
}

func computeScopeDiffLines(ctx context.Context, git core.GitRunner, scope core.RepoScope, slug string, state *core.FlowState, endMap map[string]string, singleBase, singleEnd string) int {
	if scope == nil {
		return 0
	}
	if singleBase == "" && state != nil {
		singleBase = strings.TrimSpace(state.ReviewBase)
	}
	if singleEnd == "" && state != nil {
		singleEnd = strings.TrimSpace(state.End)
	}
	if endMap == nil && state != nil {
		endMap = state.ReposEnd
	}
	exclude := "docs/features/" + slug + "/"
	total := 0
	for _, t := range scope.Targets(state, endMap, singleBase, singleEnd) {
		if strings.TrimSpace(t.BaseSHA) == "" {
			continue
		}
		end := strings.TrimSpace(t.EndSHA)
		if end == "" {
			end = "HEAD"
		}
		if n, err := core.CountDiffLines(ctx, git, t.Path, t.BaseSHA, end, exclude); err == nil {
			total += n
		}
	}
	return total
}

func recordMetricWithMeta(ctx context.Context, git core.GitRunner, root, slug string, state *core.FlowState, event string, ts int64, usageSnap any, yahVersion, defaultBranch string, diffLines int) (string, error) {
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
	if usageSnap != nil {
		entry["usage"] = usageSnap
	}
	if diffLines > 0 {
		entry["diff_lines"] = diffLines
	}
	if state != nil && state.StartedAt > 0 && ts >= state.StartedAt {
		entry["duration_sec"] = ts - state.StartedAt
	}
	if v := strings.TrimSpace(yahVersion); v != "" {
		entry["yah_version"] = v
	}
	if state != nil {
		if tb := strings.TrimSpace(state.Target(defaultBranch)); tb != "" {
			entry["target_branch"] = tb
		}
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	metricsFile := filepath.Join(commonDir, "yah-metrics.jsonl")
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
