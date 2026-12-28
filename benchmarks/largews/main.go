package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/plugins"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/templates"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

type roleBench struct {
	Role               string  `json:"role"`
	FullTotalTok       int     `json:"full_total_tokens"`
	FullCachedTok      int     `json:"full_cached_tokens"`
	FullUncachedTok    int     `json:"full_uncached_tokens"`
	FullCacheHitPct    float64 `json:"full_cache_hit_pct"`
	CompactTotalTok    int     `json:"compact_total_tokens"`
	CompactCachedTok   int     `json:"compact_cached_tokens"`
	CompactUncachedTok int     `json:"compact_uncached_tokens"`
	CompactCacheHitPct float64 `json:"compact_cache_hit_pct"`
	UncachedReductionX float64 `json:"uncached_reduction_x"`
}

type timingBench struct {
	Label      string  `json:"label"`
	BeforeMs   float64 `json:"before_ms"`
	AfterMs    float64 `json:"after_ms"`
	SpeedupX   float64 `json:"speedup_x"`
	BeforeNote string  `json:"before_note,omitempty"`
	AfterNote  string  `json:"after_note,omitempty"`
}

type discoveryBudget struct {
	FindTok          int     `json:"find_tokens"`
	GrepCountTok     int     `json:"grep_count_tokens"`
	Info15ReadTok    int     `json:"info_15_services_tokens"`
	CompactStartUnc  int     `json:"compact_planner_uncached_start_tokens"`
	CompactWithDisc  int     `json:"compact_total_uncached_with_discovery_tokens"`
	FullStartUnc     int     `json:"full_planner_uncached_start_tokens"`
	ServicesDocFullT int     `json:"services_doc_full_tokens"`
	ServicesDocCompT int     `json:"services_doc_compact_tokens"`
	NetSavingsPct    float64 `json:"net_uncached_savings_pct"`
}

type largeWSReport struct {
	GeneratedAt string          `json:"generated_at"`
	Platform    string          `json:"platform"`
	GoVersion   string          `json:"go_version"`
	TotalRepos  int             `json:"total_repos"`
	Frontend    int             `json:"frontend"`
	Backend     int             `json:"backend"`
	Affected    int             `json:"affected"`
	Roles       []roleBench     `json:"roles"`
	Discovery   discoveryBudget `json:"discovery"`
	Timings     []timingBench   `json:"timings"`
}

func main() {
	nFrontend := flag.Int("frontend", 15, "Number of frontend repositories")
	nBackend := flag.Int("backend", 100, "Number of backend repositories")
	outMD := flag.String("out-md", "", "Optional markdown report path")
	outJSON := flag.String("out-json", "", "Optional JSON report path")
	flag.Parse()

	rep, err := runBench(*nFrontend, *nBackend)
	if err != nil {
		fmt.Fprintf(os.Stderr, "largews benchmark error: %v\n", err)
		os.Exit(1)
	}
	md := renderMD(rep)
	fmt.Print(md)
	if *outMD != "" {
		_ = os.WriteFile(*outMD, []byte(md), 0o644)
	}
	if *outJSON != "" {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		_ = os.WriteFile(*outJSON, append(raw, '\n'), 0o644)
	}
}

func runBench(nFE, nBE int) (largeWSReport, error) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	total := nFE + nBE
	domains := []string{"checkout", "billing", "catalog", "identity", "orders", "shipping", "notifications", "analytics", "search", "web-store"}

	tmpDir, err := os.MkdirTemp("", "agent-flow-largews-*")
	if err != nil {
		return largeWSReport{}, err
	}
	defer os.RemoveAll(tmpDir)

	wsDir := filepath.Join(tmpDir, "ws")
	initGit(ctx, wsDir, map[string]string{"README.md": "Large workspace benchmark\n"})
	servicesDir := filepath.Join(tmpDir, "services")
	_ = os.MkdirAll(servicesDir, 0o755)

	// Create 15 frontend + 100 backend synthetic git repos in parallel.
	paths := make([]string, total)
	names := make([]string, total)
	sem := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			dom := domains[idx%len(domains)]
			var name string
			files := map[string]string{}
			if idx < nFE {
				name = fmt.Sprintf("web-%s-%02d", dom, idx+1)
				files["package.json"] = fmt.Sprintf(`{"name":%q,"description":"Frontend micro-app for %s domain","dependencies":{"react":"^19.0.0","tailwindcss":"^4.0.0","vite":"^6.0.0"}}`, name, dom)
				files["tsconfig.json"] = `{}`
				if idx%2 == 0 {
					files["DESIGN.md"] = "# Design System\n"
				}
				files["ARCHITECTURE.md"] = fmt.Sprintf("# %s\nReact storefront for %s\n- Entry: src/main.tsx\n", name, dom)
				if idx < 5 {
					files["src/api.ts"] = "export const CANCEL_ORDER = '/api/v2/orders/cancel';\n"
				} else {
					files["src/api.ts"] = fmt.Sprintf("export const BASE = '/api/v2/%s';\n", dom)
				}
			} else {
				num := idx - nFE + 1
				name = fmt.Sprintf("svc-%s-%03d", dom, num)
				files["go.mod"] = fmt.Sprintf("module example.com/%s\n\ngo 1.24\n", name)
				files["ARCHITECTURE.md"] = fmt.Sprintf("# %s\nGo microservice in %s domain handling core workflows.\n", name, dom)
				files["main.go"] = fmt.Sprintf("package main\nconst service = %q\n", name)
				if num <= 10 {
					files["api/openapi.yaml"] = fmt.Sprintf("openapi: 3.1.0\ninfo:\n  title: %s\npaths:\n  /api/v2/orders/cancel: {}\n", name)
					files["handler.go"] = "package main\n// handles /api/v2/orders/cancel\n"
				} else if num%5 == 0 {
					files["proto/service.proto"] = "syntax = \"proto3\";\nservice RPC {}\n"
				}
			}
			dir := filepath.Join(servicesDir, name)
			initGit(ctx, dir, files)
			paths[idx] = dir
			names[idx] = name
		}(i)
	}
	wg.Wait()

	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.EnsureGitignore(wsDir)
	if _, err := workspace.AddReposBulk(ctx, git, wsDir, paths, workspace.AddRepoOptions{}); err != nil {
		return largeWSReport{}, err
	}

	// Assign domains & sample dependencies in workspace.json.
	assignDomains(wsDir, names, domains)

	// Measure full/eager docs size & mount time first.
	setWSModes(wsDir, "eager", "full", "never")
	tSyncFull := time.Now()
	if _, err := workspace.SyncWorkspace(ctx, git, wsDir); err != nil {
		return largeWSReport{}, err
	}
	_ = time.Since(tSyncFull)
	fullServicesDoc, _ := os.ReadFile(filepath.Join(wsDir, workspace.ServicesDoc))

	// Measure eager PrepareReadonly (115 worktrees) + RemoveMountedWorktrees.
	tEagerStart := time.Now()
	if _, err := workspace.PrepareReadonly(ctx, git, wsDir, nil); err != nil {
		return largeWSReport{}, err
	}
	eagerMountMs := float64(time.Since(tEagerStart).Milliseconds())

	// Select up to 2 FE + 3 BE affected repos (scales cleanly down to small workspaces like 1 FE + 3 BE).
	var affectedNames []string
	feLimit := min(2, nFE)
	if total <= 6 && nFE >= 1 {
		feLimit = 1
	}
	for i := 0; i < feLimit; i++ {
		affectedNames = append(affectedNames, names[i])
	}
	beLimit := min(3, nBE)
	if total <= 6 && nBE >= 1 {
		beLimit = 1
	}
	for i := 0; i < beLimit; i++ {
		affectedNames = append(affectedNames, names[nFE+i])
	}
	reposStateEager, roHeadsEager, err := workspace.EnsureFeatureWorktrees(ctx, git, wsDir, "bench", affectedNames, "feature/bench", nil)
	if err != nil {
		return largeWSReport{}, err
	}
	cfgEager, _ := workspace.LoadConfig(ctx, git, wsDir)
	scopeEager := workspace.NewWorkspaceRepoScope(wsDir, cfgEager)
	endMap := map[string]string{}
	for _, a := range affectedNames {
		endMap[a] = reposStateEager[a].Base
	}
	stEager := &core.FlowState{Repos: reposStateEager, ReposEnd: endMap, ReadonlyHeads: roHeadsEager}
	tWZEager := time.Now()
	if err := plugins.CheckWriteZones(ctx, git, scopeEager, "bench", "builder", stEager, endMap, "", ""); err != nil {
		return largeWSReport{}, err
	}
	wzEagerMs := float64(time.Since(tWZEager).Milliseconds())

	// Measure FULL prompts (2 features: csv-export vs dark-mode) across all 4 roles.
	fullPrompts, fullBuildMs, err := measureRolePrompts(ctx, git, wsDir, cfgEager, stEager)
	if err != nil {
		return largeWSReport{}, err
	}

	// Clean up the 115 eager worktrees.
	tCleanEager := time.Now()
	if _, err := workspace.RemoveMountedWorktrees(ctx, git, wsDir, nil, false); err != nil {
		return largeWSReport{}, err
	}
	cleanEagerMs := float64(time.Since(tCleanEager).Milliseconds())
	for _, a := range affectedNames {
		_, _ = git.Run(ctx, cfgEager.Repos[a].MainPath, "branch", "-D", "feature/bench")
	}

	// Now switch to AUTO (lazy + compact) and measure everything!
	setWSModes(wsDir, "auto", "auto", "auto")
	tSyncCompact := time.Now()
	if _, err := workspace.SyncWorkspace(ctx, git, wsDir); err != nil {
		return largeWSReport{}, err
	}
	syncCompactMs := float64(time.Since(tSyncCompact).Milliseconds())
	compactServicesDoc, _ := os.ReadFile(filepath.Join(wsDir, workspace.ServicesDoc))

	tLazyStart := time.Now()
	if _, err := workspace.PrepareReadonly(ctx, git, wsDir, nil); err != nil {
		return largeWSReport{}, err
	}
	lazyMountMs := float64(time.Since(tLazyStart).Microseconds()) / 1000.0

	// Feature build mounts ONLY 5 affected repos.
	reposStateLazy, roHeadsLazy, err := workspace.EnsureFeatureWorktrees(ctx, git, wsDir, "bench", affectedNames, "feature/bench", nil)
	if err != nil {
		return largeWSReport{}, err
	}
	cfgLazy, _ := workspace.LoadConfig(ctx, git, wsDir)
	scopeLazy := workspace.NewWorkspaceRepoScope(wsDir, cfgLazy)
	stLazy := &core.FlowState{Repos: reposStateLazy, ReposEnd: endMap, ReadonlyHeads: roHeadsLazy}

	tWZLazy := time.Now()
	if err := plugins.CheckWriteZones(ctx, git, scopeLazy, "bench", "builder", stLazy, endMap, "", ""); err != nil {
		return largeWSReport{}, err
	}
	wzLazyMs := float64(time.Since(tWZLazy).Microseconds()) / 1000.0

	// Measure COMPACT prompts (warm index).
	compactPrompts, compactBuildMs, err := measureRolePrompts(ctx, git, wsDir, cfgLazy, stLazy)
	if err != nil {
		return largeWSReport{}, err
	}

	// Measure realtime discovery commands on 115 repos (find, grep --count, info for 15 services).
	idx, err := workspace.LoadOrBuildIndex(ctx, git, wsDir, cfgLazy)
	if err != nil {
		return largeWSReport{}, err
	}
	tFind := time.Now()
	findRes := workspace.FindRepos(idx, workspace.FindOptions{Domain: "checkout", Limit: 15})
	findMs := float64(time.Since(tFind).Microseconds()) / 1000.0
	findText := workspace.FormatFindText(findRes)

	tGrep := time.Now()
	grepRes, err := workspace.GrepWorkspace(ctx, git, wsDir, cfgLazy, idx, workspace.GrepOptions{
		Pattern:   "/api/v2/orders/cancel",
		CountOnly: true,
	})
	if err != nil {
		return largeWSReport{}, err
	}
	grepMs := float64(time.Since(tGrep).Milliseconds())
	grepText := workspace.FormatGrepText(grepRes, true, false)

	// Info for matched services (or affected if none matched).
	infoTargets := make([]string, 0, len(grepRes.Matches))
	for _, m := range grepRes.Matches {
		infoTargets = append(infoTargets, m.Repo)
	}
	if len(infoTargets) == 0 {
		infoTargets = affectedNames
	}
	tInfo := time.Now()
	details, err := workspace.InspectRepos(idx, wsDir, cfgLazy, infoTargets, true)
	if err != nil {
		return largeWSReport{}, err
	}
	infoMs := float64(time.Since(tInfo).Microseconds()) / 1000.0
	infoText := workspace.FormatInfoText(details)

	tCleanLazy := time.Now()
	if _, err := workspace.RemoveMountedWorktrees(ctx, git, wsDir, nil, false); err != nil {
		return largeWSReport{}, err
	}
	cleanLazyMs := float64(time.Since(tCleanLazy).Milliseconds())

	var roleRows []roleBench
	var fullPlannerUnc, compPlannerUnc int
	for _, rName := range []string{"planner", "builder", "reviewer", "researcher"} {
		fp := fullPrompts[rName]
		cp := compactPrompts[rName]
		row := roleBench{
			Role:               rName,
			FullTotalTok:       fp.totalTok,
			FullCachedTok:      fp.cachedTok,
			FullUncachedTok:    fp.uncachedTok,
			FullCacheHitPct:    fp.cacheHitPct,
			CompactTotalTok:    cp.totalTok,
			CompactCachedTok:   cp.cachedTok,
			CompactUncachedTok: cp.uncachedTok,
			CompactCacheHitPct: cp.cacheHitPct,
			UncachedReductionX: round2(safeDiv(float64(fp.uncachedTok), float64(cp.uncachedTok))),
		}
		if rName == "planner" {
			fullPlannerUnc = fp.uncachedTok
			compPlannerUnc = cp.uncachedTok
		}
		roleRows = append(roleRows, row)
	}

	findTok := estTokens(findText)
	grepTok := estTokens(grepText)
	infoTok := estTokens(infoText)
	compWithDisc := compPlannerUnc + findTok + grepTok + infoTok
	netSav := 0.0
	if fullPlannerUnc > 0 {
		netSav = round2(100.0 * float64(fullPlannerUnc-compWithDisc) / float64(fullPlannerUnc))
	}

	timings := []timingBench{
		{
			Label:      fmt.Sprintf("Feature start: PrepareReadonly (%d repos)", total),
			BeforeMs:   round2(eagerMountMs),
			AfterMs:    round2(lazyMountMs),
			SpeedupX:   round2(safeDiv(eagerMountMs, maxFloat(lazyMountMs, 0.1))),
			BeforeNote: fmt.Sprintf("%d detached worktrees", total),
			AfterNote:  "0 eager worktrees (lazy)",
		},
		{
			Label:      fmt.Sprintf("WriteZones check (%d affected + readonly)", len(affectedNames)),
			BeforeMs:   round2(wzEagerMs),
			AfterMs:    round2(wzLazyMs),
			SpeedupX:   round2(safeDiv(wzEagerMs, maxFloat(wzLazyMs, 0.1))),
			BeforeNote: fmt.Sprintf("%d readonly git checks", total-len(affectedNames)),
			AfterNote:  "0 unmounted readonly checks",
		},
		{
			Label:      "FLOW cleanup: RemoveMountedWorktrees",
			BeforeMs:   round2(cleanEagerMs),
			AfterMs:    round2(cleanLazyMs),
			SpeedupX:   round2(safeDiv(cleanEagerMs, maxFloat(cleanLazyMs, 0.1))),
			BeforeNote: fmt.Sprintf("%d worktrees removed", total),
			AfterNote:  fmt.Sprintf("%d affected worktrees removed", len(affectedNames)),
		},
		{
			Label:      "Prompt assembly (4 roles × 2 features)",
			BeforeMs:   round2(fullBuildMs),
			AfterMs:    round2(compactBuildMs),
			SpeedupX:   round2(safeDiv(fullBuildMs, maxFloat(compactBuildMs, 0.1))),
			BeforeNote: "full prompt",
			AfterNote:  "compact + cached index",
		},
		{
			Label:     fmt.Sprintf("Realtime discovery: workspace find (%d repos)", total),
			BeforeMs:  0,
			AfterMs:   round2(findMs),
			AfterNote: fmt.Sprintf("%d matches, ~%d tok", findRes.Showing, findTok),
		},
		{
			Label:     fmt.Sprintf("Realtime discovery: workspace grep --count (%d repos)", total),
			BeforeMs:  0,
			AfterMs:   round2(grepMs),
			AfterNote: fmt.Sprintf("%d/%d repos matched, ~%d tok", grepRes.ReposMatched, grepRes.ReposScanned, grepTok),
		},
		{
			Label:     fmt.Sprintf("Realtime discovery: workspace info (%d services)", len(infoTargets)),
			BeforeMs:  0,
			AfterMs:   round2(infoMs),
			AfterNote: fmt.Sprintf("~%d tok", infoTok),
		},
		{
			Label:     fmt.Sprintf("workspace sync (%d repos, parallel pool)", total),
			BeforeMs:  0,
			AfterMs:   round2(syncCompactMs),
			AfterNote: "index + compact services doc",
		},
	}

	return largeWSReport{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Platform:    fmt.Sprintf("%s/%s (%d CPUs)", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()),
		GoVersion:   runtime.Version(),
		TotalRepos:  total,
		Frontend:    nFE,
		Backend:     nBE,
		Affected:    len(affectedNames),
		Roles:       roleRows,
		Discovery: discoveryBudget{
			FindTok:          findTok,
			GrepCountTok:     grepTok,
			Info15ReadTok:    infoTok,
			CompactStartUnc:  compPlannerUnc,
			CompactWithDisc:  compWithDisc,
			FullStartUnc:     fullPlannerUnc,
			ServicesDocFullT: estTokens(string(fullServicesDoc)),
			ServicesDocCompT: estTokens(string(compactServicesDoc)),
			NetSavingsPct:    netSav,
		},
		Timings: timings,
	}, nil
}

type promptStats struct {
	totalTok    int
	cachedTok   int
	uncachedTok int
	cacheHitPct float64
}

func measureRolePrompts(ctx context.Context, git core.GitRunner, wsDir string, cfg workspace.Config, st *core.FlowState) (map[string]promptStats, float64, error) {
	scope := workspace.NewWorkspaceRepoScope(wsDir, cfg)
	hctx := core.NewContext(wsDir, git, nil, scope, nil, core.DefaultGateConfig())
	if err := plugins.RegisterAll(hctx, templates.ReadDoc); err != nil {
		return nil, 0, err
	}

	out := map[string]promptStats{}
	t0 := time.Now()
	for _, rName := range []string{"planner", "builder", "reviewer", "researcher"} {
		ev1 := &core.PromptEvent{Role: rName, Slug: "csv-export", Branch: "feature/csv-export", Root: wsDir, State: st, Task: "Cancel order across checkout services"}
		ev1.AddDynamic("session-header", 10, fmt.Sprintf("Ты %s · csv-export. Работай только в %s, ветка feature/csv-export. HEAD на момент запроса 1111111.", strings.Title(rName), wsDir))
		ev2 := &core.PromptEvent{Role: rName, Slug: "dark-mode", Branch: "feature/dark-mode", Root: wsDir, State: st, Task: "Add invoice export across billing services"}
		ev2.AddDynamic("session-header", 10, fmt.Sprintf("Ты %s · dark-mode. Работай только в %s, ветка feature/dark-mode. HEAD на момент запроса 2222222.", strings.Title(rName), wsDir))

		_, _, p1, err := role.AssemblePrompt(ctx, hctx, ev1, false)
		if err != nil {
			return nil, 0, err
		}
		_, _, p2, err := role.AssemblePrompt(ctx, hctx, ev2, false)
		if err != nil {
			return nil, 0, err
		}
		common := commonPrefixLen(p1, p2)
		tot := estTokens(p1)
		cached := estTokens(p1[:common])
		uncached := tot - cached
		hit := round2(100.0 * float64(common) / float64(len(p1)))
		out[rName] = promptStats{totalTok: tot, cachedTok: cached, uncachedTok: uncached, cacheHitPct: hit}
	}
	elapsedMs := float64(time.Since(t0).Microseconds()) / 1000.0
	return out, elapsedMs, nil
}

func assignDomains(wsDir string, names []string, domains []string) {
	cfgPath := workspace.ConfigPath(wsDir)
	rawBytes, _ := os.ReadFile(cfgPath)
	var raw map[string]any
	_ = json.Unmarshal(rawBytes, &raw)
	rmap := raw["repos"].(map[string]any)
	depTarget := ""
	if len(names) > 15 {
		depTarget = names[15]
	} else if len(names) > 1 {
		depTarget = names[len(names)-1]
	}
	for i, name := range names {
		entry := rmap[name].(map[string]any)
		entry["domain"] = domains[i%len(domains)]
		if depTarget != "" && name != depTarget && i > 0 && i < 15 {
			entry["depends_on"] = []string{depTarget}
		}
	}
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(cfgPath, append(out, '\n'), 0o644)
}

func setWSModes(wsDir, mountMode, promptMode, syncSkills string) {
	cfgPath := workspace.ConfigPath(wsDir)
	rawBytes, _ := os.ReadFile(cfgPath)
	var raw map[string]any
	_ = json.Unmarshal(rawBytes, &raw)
	raw["mount_mode"] = mountMode
	raw["prompt_mode"] = promptMode
	raw["sync_service_skills"] = syncSkills
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(cfgPath, append(out, '\n'), 0o644)
}

func initGit(ctx context.Context, dir string, files map[string]string) {
	_ = os.MkdirAll(dir, 0o755)
	runGit(ctx, dir, "init", "-b", "main")
	runGit(ctx, dir, "config", "user.name", "Bench")
	runGit(ctx, dir, "config", "user.email", "bench@example.com")
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(content), 0o644)
	}
	runGit(ctx, dir, "add", ".")
	runGit(ctx, dir, "commit", "-q", "-m", "init")
}

func runGit(ctx context.Context, dir string, args ...string) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("git %v in %s: %v (%s)", args, dir, err, string(out)))
	}
}

func estTokens(s string) int {
	runes := len([]rune(s))
	if runes == 0 {
		return 0
	}
	return int(math.Round(float64(runes) / 3.5))
}

func commonPrefixLen(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func renderMD(r largeWSReport) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Бенчмарк большого multi-repo (%d сервисов: %d frontend + %d backend, %d affected)\n\n",
		r.TotalRepos, r.Frontend, r.Backend, r.Affected))
	b.WriteString(fmt.Sprintf("- **Платформа:** %s, %s\n\n", r.Platform, r.GoVersion))

	b.WriteString("## 1. Prompt Cache и стартовые токены (`full` vs `compact`, 2 разные фичи)\n\n")
	b.WriteString("| Роль | `full` всего (cached / **uncached**, hit%) | `compact` всего (cached / **uncached**, hit%) | Снижение uncached |\n")
	b.WriteString("|---|---:|---:|---:|\n")
	for _, row := range r.Roles {
		b.WriteString(fmt.Sprintf("| `%s` | ~%d (%d / **%d**, %.1f%%) | ~%d (%d / **%d**, **%.1f%%**) | **%.1fx** |\n",
			row.Role,
			row.FullTotalTok, row.FullCachedTok, row.FullUncachedTok, row.FullCacheHitPct,
			row.CompactTotalTok, row.CompactCachedTok, row.CompactUncachedTok, row.CompactCacheHitPct,
			row.UncachedReductionX,
		))
	}

	b.WriteString("\n## 2. Честный бюджет контекста с реалтайм-разведкой (15 прочитанных сервисов)\n\n")
	b.WriteString(fmt.Sprintf("- `full` стартовый uncached `Planner`: **~%d tok** (плюс `docs/workspace-services.md`: **~%d tok**)\n",
		r.Discovery.FullStartUnc, r.Discovery.ServicesDocFullT))
	b.WriteString(fmt.Sprintf("- `compact` стартовый uncached `Planner`: **~%d tok** (плюс компактная таблица `docs/workspace-services.md`: **~%d tok**)\n",
		r.Discovery.CompactStartUnc, r.Discovery.ServicesDocCompT))
	b.WriteString(fmt.Sprintf("- Реалтайм-разведка по запросу: `workspace find` (**~%d tok**) + `workspace grep --count` по %d репо (**~%d tok**) + `workspace info` по 15 сервисам (**~%d tok**)\n",
		r.Discovery.FindTok, r.TotalRepos, r.Discovery.GrepCountTok, r.Discovery.Info15ReadTok))
	b.WriteString(fmt.Sprintf("- **Итого uncached (`compact` + вся разведка по 15 сервисам):** **~%d tok** vs **~%d tok** одного только старта `full` (**экономия %.1f%%**)\n",
		r.Discovery.CompactWithDisc, r.Discovery.FullStartUnc, r.Discovery.NetSavingsPct))

	b.WriteString(fmt.Sprintf("\n## 3. Скорость операций (Wall-clock на %d репозиториях)\n\n", r.TotalRepos))
	b.WriteString("| Операция | До (`eager`+`full`) | После (`lazy`+`compact`) | Ускорение | Примечание |\n")
	b.WriteString("|---|---:|---:|---:|---|\n")
	for _, t := range r.Timings {
		before := "—"
		speed := "—"
		if t.BeforeMs > 0 {
			before = fmt.Sprintf("%.1f ms", t.BeforeMs)
			speed = fmt.Sprintf("**%.1fx**", t.SpeedupX)
		}
		note := t.AfterNote
		if t.BeforeNote != "" {
			note = t.BeforeNote + " → " + t.AfterNote
		}
		b.WriteString(fmt.Sprintf("| %s | %s | **%.1f ms** | %s | %s |\n",
			t.Label, before, t.AfterMs, speed, note))
	}
	return b.String()
}
