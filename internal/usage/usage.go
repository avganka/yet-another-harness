package usage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"yah/internal/core"
)

// SessionUsage records normalized token usage for a single agent session.
type SessionUsage struct {
	Provider  string          `json:"provider"` // "antigravity" | "codex" | "claude" | "opencode"
	SessionID string          `json:"session_id"`
	Role      string          `json:"role"` // "planner" | "builder" | "reviewer" | "researcher" | "unknown"
	Model     string          `json:"model,omitempty"`
	Source    string          `json:"source"` // "local_log" | "cli_dispatch"
	Usage     core.TokenUsage `json:"usage"`
}

// TaskReport aggregates token usage for one feature slug across all sessions.
type TaskReport struct {
	Slug         string                     `json:"slug"`
	Worktree     string                     `json:"worktree,omitempty"`
	Source       string                     `json:"source"` // "live" | "metrics_history"
	DurationSec  int64                      `json:"duration_sec,omitempty"`
	YahVersion   string                     `json:"yah_version,omitempty"`
	TargetBranch string                     `json:"target_branch,omitempty"`
	DiffLines    int                        `json:"diff_lines,omitempty"`
	Total        core.TokenUsage            `json:"total"`
	CacheHit     float64                    `json:"cache_hit_pct"`
	ByRole       map[string]core.TokenUsage `json:"by_role,omitempty"`
	ByProvider   map[string]core.TokenUsage `json:"by_provider,omitempty"`
	ByModel      map[string]core.TokenUsage `json:"by_model,omitempty"`
	Sessions     []SessionUsage             `json:"sessions,omitempty"`
}

// MetricsSnapshot is the compact usage block embedded into yah-metrics.jsonl.
type MetricsSnapshot struct {
	core.TokenUsage
	TotalTokens int64                      `json:"total_tokens"`
	CacheHitPct float64                    `json:"cache_hit_pct"`
	ByRole      map[string]core.TokenUsage `json:"by_role,omitempty"`
	ByProvider  map[string]core.TokenUsage `json:"by_provider,omitempty"`
	ByModel     map[string]core.TokenUsage `json:"by_model,omitempty"`
}

// TaskSummary represents one task row read from yah-metrics.jsonl for `yah usage --all`.
type TaskSummary struct {
	Slug         string          `json:"slug"`
	Event        string          `json:"event"`
	Timestamp    int64           `json:"ts"`
	DurationSec  int64           `json:"duration_sec,omitempty"`
	YahVersion   string          `json:"yah_version,omitempty"`
	TargetBranch string          `json:"target_branch,omitempty"`
	DiffLines    int             `json:"diff_lines,omitempty"`
	Fixes        int             `json:"fixes"`
	Fallbacks    int             `json:"fallbacks"`
	Usage        MetricsSnapshot `json:"usage"`
}

// Options configures usage collection and allows overriding local log directories in tests.
type Options struct {
	Slug              string
	Worktree          string
	AgySessionsDir    string
	CodexSessionsDir  string
	ClaudeProjectsDir string
	OpenCodeDBPath    string
	DisableLocalScan  bool
	Now               func() time.Time
	YahVersion        string
}

// DispatchUsageRecord describes one headless CLI dispatch usage measurement.
type DispatchUsageRecord struct {
	Slug      string
	Role      string
	Provider  string
	SessionID string
	Model     string
	Usage     core.TokenUsage
}

type dispatchUsageEntry struct {
	TS        int64           `json:"ts"`
	Slug      string          `json:"slug"`
	Role      string          `json:"role"`
	Provider  string          `json:"provider"`
	SessionID string          `json:"session_id"`
	Model     string          `json:"model,omitempty"`
	Usage     core.TokenUsage `json:"usage"`
}

// ToMetricsSnapshot converts a TaskReport into the compact MetricsSnapshot stored in yah-metrics.jsonl.
func (r TaskReport) ToMetricsSnapshot() MetricsSnapshot {
	return MetricsSnapshot{
		TokenUsage:  r.Total,
		TotalTokens: r.Total.TotalTokens(),
		CacheHitPct: r.Total.CacheHitPercent(),
		ByRole:      r.ByRole,
		ByProvider:  r.ByProvider,
		ByModel:     r.ByModel,
	}
}

// RecordDispatchUsage appends one headless CLI dispatch usage record into <git-dir>/yah-<slug>-usage.jsonl.
func RecordDispatchUsage(ctx context.Context, git core.GitRunner, root string, rec DispatchUsageRecord) error {
	slug := strings.TrimSpace(rec.Slug)
	if rec.Usage.IsZero() || slug == "" {
		return nil
	}
	if !core.ValidSlug(slug) {
		return fmt.Errorf("некорректный slug %q", rec.Slug)
	}
	if git == nil {
		git = core.NewExecGitRunner()
	}
	gitDir, err := resolveAbsGitDir(ctx, git, root)
	if err != nil {
		return err
	}
	entry := dispatchUsageEntry{
		TS:        time.Now().Unix(),
		Slug:      slug,
		Role:      normalizeRole(rec.Role),
		Provider:  strings.ToLower(strings.TrimSpace(rec.Provider)),
		SessionID: strings.TrimSpace(rec.SessionID),
		Model:     strings.TrimSpace(rec.Model),
		Usage:     rec.Usage,
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	path := filepath.Join(gitDir, fmt.Sprintf("yah-%s-usage.jsonl", slug))
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	_, err = fh.Write(append(line, '\n'))
	return err
}

// Collect gathers token usage for opts.Slug from headless CLI dispatch logs,
// local provider session logs (Antigravity, Codex, Claude Code, OpenCode),
// and falls back to saved yah-metrics.jsonl history when the worktree was cleaned up
// or no live sessions are found.
func Collect(ctx context.Context, git core.GitRunner, root string, opts Options) (TaskReport, error) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	slug := strings.TrimSpace(opts.Slug)
	if slug != "" && !core.ValidSlug(slug) {
		return TaskReport{}, fmt.Errorf("некорректный slug %q", opts.Slug)
	}
	explicitWorktree := strings.TrimSpace(opts.Worktree) != ""
	wtRoot, mainRoot := resolveWorktreeForSlug(ctx, git, root, slug, opts.Worktree)

	if slug == "" && wtRoot != "" {
		slug = inferSlugFromWorktree(ctx, git, wtRoot)
	}
	if slug == "" {
		return TaskReport{}, errors.New("укажи slug задачи: yah usage <slug> (или yah usage --all)")
	}
	if !core.ValidSlug(slug) {
		return TaskReport{}, fmt.Errorf("некорректный slug %q", slug)
	}

	// If the feature worktree no longer exists (e.g. after `finish cleanup`), prefer the
	// complete saved snapshot from yah-metrics.jsonl so CLI provider tokens are not lost
	// behind partial live Antigravity matches.
	if wtRoot == "" {
		if hist, ok := loadMetricsHistoryForSlug(ctx, git, root, slug); ok {
			return hist, nil
		}
	}

	var rawSessions []SessionUsage

	// 1. Load headless CLI dispatch usage recorded by yah itself.
	if wtRoot != "" {
		rawSessions = append(rawSessions, loadDispatchUsage(ctx, git, wtRoot, slug)...)
	}
	if root != "" && root != wtRoot {
		rawSessions = append(rawSessions, loadDispatchUsage(ctx, git, root, slug)...)
	}

	// 2. Scan local provider logs unless disabled.
	disableScan := opts.DisableLocalScan || os.Getenv("YAH_USAGE_DISABLE_LOCAL_SCAN") == "1"
	if !disableScan {
		agyDir := firstNonEmpty(opts.AgySessionsDir, os.Getenv("YAH_AGY_SESSIONS_DIR"), defaultAgySessionsDir())
		if agyDir != "" {
			rawSessions = append(rawSessions, scanAntigravity(agyDir, slug, wtRoot, mainRoot, explicitWorktree)...)
		}

		if wtRoot != "" {
			codexDir := firstNonEmpty(opts.CodexSessionsDir, os.Getenv("YAH_CODEX_SESSIONS_DIR"), defaultCodexSessionsDir())
			if codexDir != "" {
				rawSessions = append(rawSessions, scanCodex(codexDir, slug, wtRoot)...)
			}

			claudeDir := firstNonEmpty(opts.ClaudeProjectsDir, os.Getenv("YAH_CLAUDE_PROJECTS_DIR"), defaultClaudeProjectsDir())
			if claudeDir != "" {
				rawSessions = append(rawSessions, scanClaude(claudeDir, slug, wtRoot)...)
			}

			openCodeDB := firstNonEmpty(opts.OpenCodeDBPath, os.Getenv("YAH_OPENCODE_DB"), defaultOpenCodeDBPath())
			if openCodeDB != "" {
				rawSessions = append(rawSessions, scanOpenCode(ctx, openCodeDB, slug, wtRoot)...)
			}
		}
	}

	sessions := deduplicateSessions(rawSessions)
	report := buildReport(slug, wtRoot, "live", sessions)
	report.YahVersion = strings.TrimSpace(opts.YahVersion)
	if startedAt, targetBranch := loadLiveFlowMeta(ctx, git, slug, wtRoot, root); startedAt > 0 || targetBranch != "" {
		report.TargetBranch = targetBranch
		if startedAt > 0 {
			nowFn := opts.Now
			if nowFn == nil {
				nowFn = time.Now
			}
			if nowUnix := nowFn().Unix(); nowUnix >= startedAt {
				report.DurationSec = nowUnix - startedAt
			}
		}
	}

	// 3. Fallback to yah-metrics.jsonl if no live sessions were found.
	if report.Total.IsZero() {
		if hist, ok := loadMetricsHistoryForSlug(ctx, git, root, slug); ok {
			return hist, nil
		}
	}

	report.DiffLines = computeLiveDiffLines(ctx, git, slug, wtRoot, root)

	return report, nil
}

// LoadMetricsSummaries reads <git-common-dir>/yah-metrics.jsonl and returns the latest
// recorded usage summary per slug, ordered newest-first.
func LoadMetricsSummaries(ctx context.Context, git core.GitRunner, root string) ([]TaskSummary, error) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(commonDir, "yah-metrics.jsonl")
	fh, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer fh.Close()

	bySlug := map[string]TaskSummary{}
	reader := bufio.NewReader(fh)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var row struct {
				TS           int64            `json:"ts"`
				Slug         string           `json:"slug"`
				Event        string           `json:"event"`
				DurationSec  int64            `json:"duration_sec"`
				YahVersion   string           `json:"yah_version"`
				TargetBranch string           `json:"target_branch"`
				DiffLines    int              `json:"diff_lines"`
				Fixes        int              `json:"fixes"`
				Fallbacks    int              `json:"fallbacks"`
				Usage        *MetricsSnapshot `json:"usage"`
			}
			if json.Unmarshal(line, &row) == nil && row.Slug != "" && row.Usage != nil && row.Usage.TotalTokens > 0 {
				prev, exists := bySlug[row.Slug]
				if !exists || row.TS >= prev.Timestamp {
					bySlug[row.Slug] = TaskSummary{
						Slug:         row.Slug,
						Event:        row.Event,
						Timestamp:    row.TS,
						DurationSec:  row.DurationSec,
						YahVersion:   row.YahVersion,
						TargetBranch: row.TargetBranch,
						DiffLines:    row.DiffLines,
						Fixes:        row.Fixes,
						Fallbacks:    row.Fallbacks,
						Usage:        *row.Usage,
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}

	out := make([]TaskSummary, 0, len(bySlug))
	for _, s := range bySlug {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Timestamp != out[j].Timestamp {
			return out[i].Timestamp > out[j].Timestamp
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

func loadMetricsHistoryForSlug(ctx context.Context, git core.GitRunner, root, slug string) (TaskReport, bool) {
	summaries, err := LoadMetricsSummaries(ctx, git, root)
	if err != nil {
		return TaskReport{}, false
	}
	for _, s := range summaries {
		if s.Slug == slug {
			total := s.Usage.TokenUsage
			return TaskReport{
				Slug:         slug,
				Source:       "metrics_history",
				DurationSec:  s.DurationSec,
				YahVersion:   s.YahVersion,
				TargetBranch: s.TargetBranch,
				DiffLines:    s.DiffLines,
				Total:        total,
				CacheHit:     total.CacheHitPercent(),
				ByRole:       s.Usage.ByRole,
				ByProvider:   s.Usage.ByProvider,
				ByModel:      s.Usage.ByModel,
			}, true
		}
	}
	return TaskReport{}, false
}

func loadDispatchUsage(ctx context.Context, git core.GitRunner, root, slug string) []SessionUsage {
	gitDir, err := resolveAbsGitDir(ctx, git, root)
	if err != nil {
		return nil
	}
	path := filepath.Join(gitDir, fmt.Sprintf("yah-%s-usage.jsonl", slug))
	fh, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer fh.Close()

	// Aggregate multiple headless dispatch calls belonging to the same (provider, session_id).
	type key struct {
		provider  string
		sessionID string
		role      string
	}
	agg := map[key]*SessionUsage{}
	var order []key

	reader := bufio.NewReader(fh)
	seq := 0
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var e dispatchUsageEntry
			if json.Unmarshal(line, &e) == nil && !e.Usage.IsZero() {
				seq++
				sid := strings.TrimSpace(e.SessionID)
				if sid == "" {
					sid = fmt.Sprintf("dispatch-%d", seq)
				}
				k := key{
					provider:  strings.ToLower(strings.TrimSpace(e.Provider)),
					sessionID: sid,
					role:      normalizeRole(e.Role),
				}
				cur, ok := agg[k]
				if !ok {
					cur = &SessionUsage{
						Provider:  k.provider,
						SessionID: sid,
						Role:      k.role,
						Model:     e.Model,
						Source:    "cli_dispatch",
					}
					agg[k] = cur
					order = append(order, k)
				}
				if cur.Model == "" && e.Model != "" {
					cur.Model = e.Model
				}
				cur.Usage.Add(e.Usage)
			}
		}
		if rerr != nil {
			break
		}
	}

	out := make([]SessionUsage, 0, len(order))
	for _, k := range order {
		out = append(out, *agg[k])
	}
	return out
}

func deduplicateSessions(in []SessionUsage) []SessionUsage {
	if len(in) == 0 {
		return nil
	}

	// Track which (provider, role) pairs already have real local_log sessions so
	// synthetic cli_dispatch entries (empty session_id -> "dispatch-N") are not double-counted.
	type prKey struct {
		provider string
		role     string
	}
	hasLocalLog := map[prKey]bool{}
	for _, s := range in {
		if !s.Usage.IsZero() && s.Source == "local_log" {
			hasLocalLog[prKey{provider: s.Provider, role: normalizeRole(s.Role)}] = true
		}
	}

	type key struct {
		provider  string
		sessionID string
	}
	best := map[key]SessionUsage{}
	var order []key
	for _, s := range in {
		if s.Usage.IsZero() {
			continue
		}
		s.Role = normalizeRole(s.Role)
		if s.Source == "cli_dispatch" && strings.HasPrefix(s.SessionID, "dispatch-") && hasLocalLog[prKey{provider: s.Provider, role: s.Role}] {
			continue
		}
		k := key{provider: s.Provider, sessionID: s.SessionID}
		if prev, exists := best[k]; exists {
			// Prefer the entry with higher total tokens (local log may include follow-up turns),
			// while preserving a known role/model from either source.
			winner := prev
			loser := s
			if s.Usage.TotalTokens() > prev.Usage.TotalTokens() ||
				(s.Usage.TotalTokens() == prev.Usage.TotalTokens() && s.Source == "local_log" && prev.Source != "local_log") {
				winner = s
				loser = prev
			}
			if winner.Role == "unknown" && loser.Role != "unknown" {
				winner.Role = loser.Role
			}
			if winner.Model == "" && loser.Model != "" {
				winner.Model = loser.Model
			}
			if winner.Usage.Turns == 0 && loser.Usage.Turns > 0 {
				winner.Usage.Turns = loser.Usage.Turns
			}
			if winner.Usage.UserTurns == 0 && loser.Usage.UserTurns > 0 {
				winner.Usage.UserTurns = loser.Usage.UserTurns
			}
			if winner.Usage.ToolTurns == 0 && loser.Usage.ToolTurns > 0 {
				winner.Usage.ToolTurns = loser.Usage.ToolTurns
			}
			if winner.Usage.VisibleChars == 0 && loser.Usage.VisibleChars > 0 {
				winner.Usage.VisibleChars = loser.Usage.VisibleChars
			}
			best[k] = winner
		} else {
			best[k] = s
			order = append(order, k)
		}
	}
	out := make([]SessionUsage, 0, len(order))
	for _, k := range order {
		out = append(out, best[k])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return roleSortOrder(out[i].Role) < roleSortOrder(out[j].Role)
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out
}

func buildReport(slug, wtRoot, source string, sessions []SessionUsage) TaskReport {
	report := TaskReport{
		Slug:       slug,
		Worktree:   wtRoot,
		Source:     source,
		ByRole:     map[string]core.TokenUsage{},
		ByProvider: map[string]core.TokenUsage{},
		ByModel:    map[string]core.TokenUsage{},
		Sessions:   sessions,
	}
	for _, s := range sessions {
		report.Total.Add(s.Usage)

		roleName := normalizeRole(s.Role)
		ru := report.ByRole[roleName]
		ru.Add(s.Usage)
		report.ByRole[roleName] = ru

		prov := s.Provider
		if prov == "" {
			prov = "unknown"
		}
		pu := report.ByProvider[prov]
		pu.Add(s.Usage)
		report.ByProvider[prov] = pu

		model := s.Model
		if model == "" {
			model = "unknown"
		}
		mu := report.ByModel[model]
		mu.Add(s.Usage)
		report.ByModel[model] = mu
	}
	report.CacheHit = report.Total.CacheHitPercent()
	if len(report.ByRole) == 0 {
		report.ByRole = nil
	}
	if len(report.ByProvider) == 0 {
		report.ByProvider = nil
	}
	if len(report.ByModel) == 0 {
		report.ByModel = nil
	}
	return report
}

func loadLiveFlowMeta(ctx context.Context, git core.GitRunner, slug, wtRoot, root string) (int64, string) {
	store := core.NewFileStateStore(git)
	for _, dir := range []string{wtRoot, root} {
		if dir == "" {
			continue
		}
		if stPath, err := store.StatePath(ctx, dir, slug); err == nil {
			if st, err := store.Load(stPath); err == nil && (st.StartedAt > 0 || st.TargetBranch != "") {
				defaultBranch := "main"
				if cfg, cerr := core.LoadGateConfig(dir); cerr == nil {
					if db := strings.TrimSpace(cfg.EffectiveGit().DefaultBranch); db != "" {
						defaultBranch = db
					}
				}
				return st.StartedAt, strings.TrimSpace(st.Target(defaultBranch))
			}
		}
	}
	return 0, ""
}

var reAnalysisBaseSHA = regexp.MustCompile(`(?m)^-\s*Базовый SHA всей фичи\s*[—:-]\s*` + "`?" + `([0-9a-fA-F]{7,64})` + "`?")

func computeLiveDiffLines(ctx context.Context, git core.GitRunner, slug, wtRoot, root string) int {
	exclude := "docs/features/" + slug + "/"
	store := core.NewFileStateStore(git)
	var state *core.FlowState
	for _, dir := range []string{wtRoot, root} {
		if dir == "" {
			continue
		}
		if stPath, err := store.StatePath(ctx, dir, slug); err == nil {
			if st, err := store.Load(stPath); err == nil {
				state = &st
				break
			}
		}
	}

	if state != nil && len(state.Repos) > 0 && wtRoot != "" {
		total := 0
		for repoName, rs := range state.Repos {
			if strings.TrimSpace(rs.Base) == "" {
				continue
			}
			repoDir := wtRoot
			if repoName != "" && repoName != "workspace" {
				cand := filepath.Join(wtRoot, repoName)
				if info, err := os.Stat(cand); err == nil && info.IsDir() {
					repoDir = cand
				}
			}
			endSHA := strings.TrimSpace(state.ReposEnd[repoName])
			if endSHA == "" {
				endSHA = "HEAD"
			}
			if n, err := core.CountDiffLines(ctx, git, repoDir, rs.Base, endSHA, exclude); err == nil {
				total += n
			}
		}
		return total
	}

	repoDir := wtRoot
	if repoDir == "" {
		repoDir = root
	}
	if repoDir == "" {
		return 0
	}
	baseSHA := ""
	endSHA := "HEAD"
	if state != nil {
		baseSHA = strings.TrimSpace(state.ReviewBase)
		if strings.TrimSpace(state.End) != "" {
			endSHA = strings.TrimSpace(state.End)
		}
	}
	if baseSHA == "" {
		for _, dir := range []string{wtRoot, root} {
			if dir == "" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, "docs", "features", slug, "analysis.md"))
			if err == nil {
				if m := reAnalysisBaseSHA.FindSubmatch(data); len(m) == 2 {
					baseSHA = string(m[1])
					break
				}
			}
		}
	}
	if baseSHA == "" {
		return 0
	}
	n, err := core.CountDiffLines(ctx, git, repoDir, baseSHA, endSHA, exclude)
	if err != nil {
		return 0
	}
	return n
}

func resolveAbsGitDir(ctx context.Context, git core.GitRunner, root string) (string, error) {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	gitDir = strings.TrimSpace(gitDir)
	if gitDir == "" {
		return "", errors.New("empty git-dir")
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	return gitDir, nil
}

func resolveWorktreeForSlug(ctx context.Context, git core.GitRunner, root, slug, explicit string) (wtRoot, mainRoot string) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err == nil {
			if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
				abs = resolved
			}
			wtRoot = filepath.Clean(abs)
		} else {
			wtRoot = filepath.Clean(explicit)
		}
	}

	raw, err := git.RunRaw(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err == nil && raw != "" {
		var firstPath string
		for _, block := range strings.Split(raw, "\x00\x00") {
			if strings.TrimSpace(block) == "" {
				continue
			}
			var p, b string
			for _, field := range strings.Split(block, "\x00") {
				if strings.HasPrefix(field, "worktree ") {
					p = strings.TrimPrefix(field, "worktree ")
				} else if strings.HasPrefix(field, "branch ") {
					b = strings.TrimPrefix(field, "branch ")
					b = strings.TrimPrefix(b, "refs/heads/")
				}
			}
			if p == "" {
				continue
			}
			if resolved, rerr := filepath.EvalSymlinks(p); rerr == nil {
				p = resolved
			}
			p = filepath.Clean(p)
			if firstPath == "" {
				firstPath = p
			}
			if wtRoot == "" && slug != "" {
				if branchMatchesSlug(b, slug) || filepath.Base(p) == slug {
					wtRoot = p
				}
			}
		}
		mainRoot = firstPath
	}

	if wtRoot == "" && root != "" {
		top, terr := git.Run(ctx, root, "rev-parse", "--show-toplevel")
		if terr == nil && top != "" {
			if resolved, rerr := filepath.EvalSymlinks(top); rerr == nil {
				top = resolved
			}
			top = filepath.Clean(top)
			if slug == "" {
				wtRoot = top
			} else {
				// Use current top only if it has state for slug.
				if gitDir, gerr := resolveAbsGitDir(ctx, git, top); gerr == nil {
					if _, serr := os.Stat(filepath.Join(gitDir, fmt.Sprintf("yah-%s.json", slug))); serr == nil {
						wtRoot = top
					}
				}
			}
		}
	}

	return wtRoot, mainRoot
}

func inferSlugFromWorktree(ctx context.Context, git core.GitRunner, wtRoot string) string {
	if gitDir, err := resolveAbsGitDir(ctx, git, wtRoot); err == nil {
		if entries, derr := os.ReadDir(gitDir); derr == nil {
			var found []string
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, "yah-") && strings.HasSuffix(name, ".json") &&
					name != "yah-sessions.json" && name != "yah-cli-sessions.json" {
					cand := strings.TrimSuffix(strings.TrimPrefix(name, "yah-"), ".json")
					if core.ValidSlug(cand) {
						found = append(found, cand)
					}
				}
			}
			if len(found) == 1 {
				return found[0]
			}
		}
	}
	branch, err := git.Run(ctx, wtRoot, "branch", "--show-current")
	if err == nil && branch != "" && branch != "main" && branch != "master" {
		parts := strings.Split(branch, "/")
		cand := parts[len(parts)-1]
		if core.ValidSlug(cand) {
			return cand
		}
	}
	return ""
}

var ticketPrefixRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*-[0-9]+$`)

func branchMatchesSlug(branch, slug string) bool {
	if branch == "" || slug == "" {
		return false
	}
	if branch == slug || strings.HasSuffix(branch, "/"+slug) {
		return true
	}
	// Support ticket-prefixed branch templates like feat/PROJ-123-<slug> without matching feat/login-<slug>.
	leaf := branch
	if idx := strings.LastIndex(branch, "/"); idx >= 0 {
		leaf = branch[idx+1:]
	}
	if strings.HasSuffix(leaf, "-"+slug) {
		prefix := strings.TrimSuffix(leaf, "-"+slug)
		return ticketPrefixRe.MatchString(prefix)
	}
	return false
}

func normalizeRole(r string) string {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "planner", "builder", "reviewer", "researcher", "subagent":
		return strings.ToLower(strings.TrimSpace(r))
	default:
		return "unknown"
	}
}

func roleSortOrder(r string) int {
	switch r {
	case "researcher":
		return 0
	case "planner":
		return 1
	case "builder":
		return 2
	case "reviewer":
		return 3
	case "subagent":
		return 4
	default:
		return 5
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
