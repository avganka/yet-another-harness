package bench

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"yah/internal/usage"
)

// ReportOptions configures `yahbench report` aggregation over yah-metrics.jsonl.
type ReportOptions struct {
	MetricsPath string
	Since       string // YYYY-MM-DD
	Target      string
	Versions    []string
}

// StatSummary holds median and p90 for a numeric metric.
type StatSummary struct {
	Median float64 `json:"median"`
	P90    float64 `json:"p90"`
}

// VersionMetrics aggregates task metrics for one yah_version.
type VersionMetrics struct {
	Version        string      `json:"yah_version"`
	Tasks          int         `json:"tasks"`
	Turns          StatSummary `json:"turns"`
	PlannerTurns   StatSummary `json:"planner_turns"`
	UserTurns      StatSummary `json:"user_turns"`
	OutputTokens   StatSummary `json:"output_tokens"`
	OutPerTurn     StatSummary `json:"out_per_turn"`
	VisibleChars   StatSummary `json:"visible_chars"`
	OutPerDiffLine StatSummary `json:"out_per_diff_line"`
	FixesRate      float64     `json:"fixes_rate_pct"`
	CacheHitPct    StatSummary `json:"cache_hit_pct"`
}

// ReportResult holds the aggregated per-version metrics.
type ReportResult struct {
	TotalTasks int              `json:"total_tasks"`
	Versions   []VersionMetrics `json:"versions"`
}

type rawMetricRow struct {
	TS           int64                  `json:"ts"`
	Slug         string                 `json:"slug"`
	Event        string                 `json:"event"`
	YahVersion   string                 `json:"yah_version"`
	TargetBranch string                 `json:"target_branch"`
	DiffLines    int                    `json:"diff_lines"`
	Fixes        int                    `json:"fixes"`
	Usage        *usage.MetricsSnapshot `json:"usage"`
}

// Report reads yah-metrics.jsonl, deduplicates tasks by latest event, filters, and aggregates by yah_version.
func Report(opts ReportOptions) (ReportResult, error) {
	if strings.TrimSpace(opts.MetricsPath) == "" {
		return ReportResult{}, errors.New("metrics path is required")
	}
	var sinceUnix int64
	if s := strings.TrimSpace(opts.Since); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return ReportResult{}, fmt.Errorf("invalid --since %q (expected YYYY-MM-DD): %w", s, err)
		}
		sinceUnix = t.UTC().Unix()
	}

	versionFilter := map[string]bool{}
	for _, v := range opts.Versions {
		for _, part := range strings.Split(v, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				versionFilter[p] = true
			}
		}
	}

	fh, err := os.Open(opts.MetricsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ReportResult{}, nil
		}
		return ReportResult{}, err
	}
	defer fh.Close()

	bySlug := map[string]rawMetricRow{}
	reader := bufio.NewReader(fh)
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var row rawMetricRow
			if json.Unmarshal(line, &row) == nil && row.Slug != "" && row.Usage != nil {
				if sinceUnix > 0 && row.TS < sinceUnix {
					goto nextLine
				}
				if opts.Target != "" && row.TargetBranch != opts.Target {
					goto nextLine
				}
				prev, exists := bySlug[row.Slug]
				if !exists || row.TS > prev.TS || (row.TS == prev.TS && eventPriority(row.Event) >= eventPriority(prev.Event)) {
					bySlug[row.Slug] = row
				}
			}
		}
	nextLine:
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return ReportResult{}, rerr
		}
	}

	byVersion := map[string][]rawMetricRow{}
	for _, row := range bySlug {
		ver := strings.TrimSpace(row.YahVersion)
		if ver == "" {
			ver = "unknown"
		}
		if len(versionFilter) > 0 && !versionFilter[ver] {
			continue
		}
		byVersion[ver] = append(byVersion[ver], row)
	}

	versions := make([]string, 0, len(byVersion))
	for v := range byVersion {
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareVersions(versions[i], versions[j]) < 0
	})

	res := ReportResult{
		Versions: make([]VersionMetrics, 0, len(versions)),
	}
	for _, v := range versions {
		rows := byVersion[v]
		res.TotalTasks += len(rows)
		vm := aggregateVersionMetrics(v, rows)
		res.Versions = append(res.Versions, vm)
	}
	return res, nil
}

func eventPriority(ev string) int {
	switch ev {
	case "merged":
		return 3
	case "accepted":
		return 2
	default:
		return 1
	}
}

func aggregateVersionMetrics(version string, rows []rawMetricRow) VersionMetrics {
	var turns, plannerTurns, userTurns, outTokens, outPerTurn, visibleChars, outPerDiff, cacheHit []float64
	fixesCount := 0

	for _, r := range rows {
		u := r.Usage.TokenUsage
		turns = append(turns, float64(u.Turns))
		if p, ok := r.Usage.ByRole["planner"]; ok {
			plannerTurns = append(plannerTurns, float64(p.Turns))
		} else {
			plannerTurns = append(plannerTurns, 0)
		}
		userTurns = append(userTurns, float64(u.UserTurns))
		out := u.TotalOutput()
		outTokens = append(outTokens, float64(out))
		outPerTurn = append(outPerTurn, float64(u.OutputPerTurn()))
		visibleChars = append(visibleChars, float64(u.VisibleChars))
		if r.DiffLines > 0 {
			outPerDiff = append(outPerDiff, float64(out)/float64(r.DiffLines))
		}
		if r.Fixes > 0 {
			fixesCount++
		}
		cacheHit = append(cacheHit, r.Usage.CacheHitPct)
	}

	fixesRate := 0.0
	if len(rows) > 0 {
		fixesRate = math.Round(float64(fixesCount)*1000.0/float64(len(rows))) / 10.0
	}

	return VersionMetrics{
		Version:        version,
		Tasks:          len(rows),
		Turns:          calcStatSummary(turns),
		PlannerTurns:   calcStatSummary(plannerTurns),
		UserTurns:      calcStatSummary(userTurns),
		OutputTokens:   calcStatSummary(outTokens),
		OutPerTurn:     calcStatSummary(outPerTurn),
		VisibleChars:   calcStatSummary(visibleChars),
		OutPerDiffLine: calcStatSummary(outPerDiff),
		FixesRate:      fixesRate,
		CacheHitPct:    calcStatSummary(cacheHit),
	}
}

func calcStatSummary(vals []float64) StatSummary {
	if len(vals) == 0 {
		return StatSummary{}
	}
	sorted := make([]float64, len(vals))
	copy(sorted, vals)
	sort.Float64s(sorted)
	return StatSummary{
		Median: round1(percentileSorted(sorted, 50)),
		P90:    round1(percentileSorted(sorted, 90)),
	}
}

func percentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	rank := (p / 100.0) * float64(n-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return sorted[lo]
	}
	frac := rank - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// FormatReportResult renders a table comparing yah_version metrics (median / p90).
func FormatReportResult(res ReportResult) string {
	if len(res.Versions) == 0 {
		return "В yah-metrics.jsonl нет подходящих записей.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "yahbench report (задач: %d)\n\n", res.TotalTasks)
	fmt.Fprintf(&b, "%-12s  %5s  %11s  %11s  %11s  %13s  %11s  %11s  %11s  %7s  %11s\n",
		"Версия", "Tasks", "Turns(m/p90)", "PlanT(m/p90)", "UserT(m/p90)", "OutTok(m/p90)", "Out/t(m/p90)", "VisCh(m/p90)", "Out/L(m/p90)", "FixRate", "Cache%(m/p90)")
	for _, vm := range res.Versions {
		fmt.Fprintf(&b, "%-12s  %5d  %5.1f/%-5.1f  %5.1f/%-5.1f  %5.1f/%-5.1f  %6.0f/%-6.0f  %5.0f/%-5.0f  %5.0f/%-5.0f  %5.1f/%-5.1f  %6.1f%%  %5.1f/%-5.1f\n",
			vm.Version, vm.Tasks,
			vm.Turns.Median, vm.Turns.P90,
			vm.PlannerTurns.Median, vm.PlannerTurns.P90,
			vm.UserTurns.Median, vm.UserTurns.P90,
			vm.OutputTokens.Median, vm.OutputTokens.P90,
			vm.OutPerTurn.Median, vm.OutPerTurn.P90,
			vm.VisibleChars.Median, vm.VisibleChars.P90,
			vm.OutPerDiffLine.Median, vm.OutPerDiffLine.P90,
			vm.FixesRate,
			vm.CacheHitPct.Median, vm.CacheHitPct.P90,
		)
	}
	return b.String()
}

func compareVersions(a, b string) int {
	if a == b {
		return 0
	}
	if a == "unknown" {
		return -1
	}
	if b == "unknown" {
		return 1
	}
	pa, okA := parseSemVer(a)
	pb, okB := parseSemVer(b)
	if okA && okB {
		return compareSemVer(pa, pb)
	}
	return strings.Compare(a, b)
}

type semVer struct {
	core [3]int
	pre  []string
}

func parseSemVer(v string) (semVer, bool) {
	var out semVer
	s := strings.TrimPrefix(strings.TrimSpace(v), "v")
	if coreAndPre, _, hasBuild := strings.Cut(s, "+"); hasBuild {
		s = coreAndPre
	}
	coreStr, preStr, hasPre := strings.Cut(s, "-")
	parts := strings.Split(coreStr, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" {
			return out, false
		}
		for j := 0; j < len(p); j++ {
			if p[j] < '0' || p[j] > '9' {
				return out, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out.core[i] = n
	}
	if hasPre {
		if preStr == "" {
			return out, false
		}
		out.pre = strings.Split(preStr, ".")
	}
	return out, true
}

func compareSemVer(a, b semVer) int {
	for i := 0; i < 3; i++ {
		if a.core[i] != b.core[i] {
			if a.core[i] < b.core[i] {
				return -1
			}
			return 1
		}
	}
	if len(a.pre) == 0 && len(b.pre) == 0 {
		return 0
	}
	if len(a.pre) == 0 {
		return 1
	}
	if len(b.pre) == 0 {
		return -1
	}
	minLen := len(a.pre)
	if len(b.pre) < minLen {
		minLen = len(b.pre)
	}
	for i := 0; i < minLen; i++ {
		if c := comparePreIdentifier(a.pre[i], b.pre[i]); c != 0 {
			return c
		}
	}
	if len(a.pre) < len(b.pre) {
		return -1
	}
	if len(a.pre) > len(b.pre) {
		return 1
	}
	return 0
}

func comparePreIdentifier(a, b string) int {
	if a == b {
		return 0
	}
	aNum := isASCIIDigits(a)
	bNum := isASCIIDigits(b)
	if aNum && bNum {
		aTrim := strings.TrimLeft(a, "0")
		bTrim := strings.TrimLeft(b, "0")
		if len(aTrim) != len(bTrim) {
			if len(aTrim) < len(bTrim) {
				return -1
			}
			return 1
		}
		return strings.Compare(aTrim, bTrim)
	}
	if aNum {
		return -1
	}
	if bNum {
		return 1
	}
	return strings.Compare(a, b)
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
