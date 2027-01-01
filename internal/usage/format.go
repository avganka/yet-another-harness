package usage

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"yah/internal/core"
)

// FormatTokens formats a token count compactly (e.g. 850, 14.3k, 1.82M).
func FormatTokens(n int64) string {
	if n < 0 {
		return "-" + FormatTokens(-n)
	}
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000.0)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000.0)
	case n >= 1_000:
		return fmt.Sprintf("%.2fk", float64(n)/1_000.0)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// FormatDuration formats a duration in seconds compactly (e.g. 45s, 12m34s, 1h05m).
func FormatDuration(sec int64) string {
	if sec <= 0 {
		return "0s"
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		m := sec / 60
		s := sec % 60
		if s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	return fmt.Sprintf("%dh%02dm", h, m)
}

// FormatReport renders a human-readable summary table for a single task.
func FormatReport(r TaskReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Задача: %s", r.Slug)
	if r.Source == "metrics_history" {
		b.WriteString(" (из yah-metrics.jsonl)")
	}
	b.WriteByte('\n')
	if r.Worktree != "" {
		fmt.Fprintf(&b, "Worktree: %s\n", r.Worktree)
	}
	if r.TargetBranch != "" {
		fmt.Fprintf(&b, "Целевая ветка: %s\n", r.TargetBranch)
	}
	if r.YahVersion != "" {
		fmt.Fprintf(&b, "Версия yah: %s\n", r.YahVersion)
	}

	if r.Total.IsZero() {
		b.WriteString("\nДанных о токенах для этой задачи не найдено.\n")
		return b.String()
	}

	b.WriteByte('\n')
	fmt.Fprintf(&b, "Итого: %s токенов (cache hit: %.1f%%)\n", FormatTokens(r.Total.TotalTokens()), r.CacheHit)
	fmt.Fprintf(&b, "  input (uncached): %s\n", FormatTokens(r.Total.InputTokens))
	fmt.Fprintf(&b, "  cache_read:       %s\n", FormatTokens(r.Total.CacheReadTokens))
	if r.Total.CacheWriteTokens > 0 {
		fmt.Fprintf(&b, "  cache_write:      %s\n", FormatTokens(r.Total.CacheWriteTokens))
	}
	fmt.Fprintf(&b, "  output:           %s\n", FormatTokens(r.Total.OutputTokens))
	if r.Total.ReasoningTokens > 0 {
		fmt.Fprintf(&b, "  reasoning:        %s\n", FormatTokens(r.Total.ReasoningTokens))
	}
	if r.Total.Turns > 0 {
		fmt.Fprintf(&b, "  шагов (turns):    %d\n", r.Total.Turns)
	}
	if r.DurationSec > 0 {
		fmt.Fprintf(&b, "  длительность:     %s\n", FormatDuration(r.DurationSec))
	}

	if len(r.ByRole) > 0 {
		b.WriteString("\nПо ролям:\n")
		roles := make([]string, 0, len(r.ByRole))
		for k := range r.ByRole {
			roles = append(roles, k)
		}
		sort.Slice(roles, func(i, j int) bool {
			return roleSortOrder(roles[i]) < roleSortOrder(roles[j])
		})
		writeUsageTable(&b, roles, r.ByRole)
	}

	if len(r.ByModel) > 0 {
		b.WriteString("\nПо моделям:\n")
		models := make([]string, 0, len(r.ByModel))
		for k := range r.ByModel {
			models = append(models, k)
		}
		sort.Slice(models, func(i, j int) bool {
			ti, tj := r.ByModel[models[i]].TotalTokens(), r.ByModel[models[j]].TotalTokens()
			if ti != tj {
				return ti > tj
			}
			return models[i] < models[j]
		})
		writeUsageTable(&b, models, r.ByModel)
	}

	if len(r.Sessions) > 0 {
		fmt.Fprintf(&b, "\nСессий учтено: %d\n", len(r.Sessions))
	}
	return b.String()
}

func writeUsageTable(b *strings.Builder, keys []string, m map[string]core.TokenUsage) {
	width := 10
	hasCacheWrite := false
	for _, k := range keys {
		if len(k) > width {
			width = len(k)
		}
		if m[k].CacheWriteTokens > 0 {
			hasCacheWrite = true
		}
	}
	if hasCacheWrite {
		fmt.Fprintf(b, "  %-*s  %9s  %10s  %10s  %9s  %9s  %7s\n", width, "Имя", "Input", "CacheRead", "CacheWrite", "Output", "Total", "Cache%")
		for _, k := range keys {
			u := m[k]
			out := u.OutputTokens + u.ReasoningTokens
			fmt.Fprintf(b, "  %-*s  %9s  %10s  %10s  %9s  %9s  %6.1f%%\n",
				width, k,
				FormatTokens(u.InputTokens),
				FormatTokens(u.CacheReadTokens),
				FormatTokens(u.CacheWriteTokens),
				FormatTokens(out),
				FormatTokens(u.TotalTokens()),
				u.CacheHitPercent(),
			)
		}
		return
	}
	fmt.Fprintf(b, "  %-*s  %9s  %10s  %9s  %9s  %7s\n", width, "Имя", "Input", "CacheRead", "Output", "Total", "Cache%")
	for _, k := range keys {
		u := m[k]
		out := u.OutputTokens + u.ReasoningTokens
		fmt.Fprintf(b, "  %-*s  %9s  %10s  %9s  %9s  %6.1f%%\n",
			width, k,
			FormatTokens(u.InputTokens),
			FormatTokens(u.CacheReadTokens),
			FormatTokens(out),
			FormatTokens(u.TotalTokens()),
			u.CacheHitPercent(),
		)
	}
}

// FormatAllSummaries renders a summary table across all tasks recorded in yah-metrics.jsonl.
func FormatAllSummaries(items []TaskSummary) string {
	if len(items) == 0 {
		return "В yah-metrics.jsonl пока нет записей с токенами.\n"
	}
	width := 12
	targetWidth := 6
	verWidth := 6
	for _, it := range items {
		if len(it.Slug) > width {
			width = len(it.Slug)
		}
		if len(it.TargetBranch) > targetWidth {
			targetWidth = len(it.TargetBranch)
		}
		if len(it.YahVersion) > verWidth {
			verWidth = len(it.YahVersion)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-*s  %-8s  %-*s  %-*s  %9s  %10s  %9s  %9s  %7s  %12s  %s\n",
		width, "Задача", "Статус", targetWidth, "Цель", verWidth, "Версия", "Input", "CacheRead", "Output", "Total", "Cache%", "Длительность", "Дата")
	for _, it := range items {
		out := it.Usage.OutputTokens + it.Usage.ReasoningTokens
		targetStr := it.TargetBranch
		if targetStr == "" {
			targetStr = "-"
		}
		verStr := it.YahVersion
		if verStr == "" {
			verStr = "-"
		}
		durStr := "-"
		if it.DurationSec > 0 {
			durStr = FormatDuration(it.DurationSec)
		}
		dateStr := ""
		if it.Timestamp > 0 {
			dateStr = time.Unix(it.Timestamp, 0).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(&b, "%-*s  %-8s  %-*s  %-*s  %9s  %10s  %9s  %9s  %6.1f%%  %12s  %s\n",
			width, it.Slug, it.Event,
			targetWidth, targetStr,
			verWidth, verStr,
			FormatTokens(it.Usage.InputTokens),
			FormatTokens(it.Usage.CacheReadTokens),
			FormatTokens(out),
			FormatTokens(it.Usage.TotalTokens),
			it.Usage.CacheHitPct,
			durStr,
			dateStr,
		)
	}
	return b.String()
}
