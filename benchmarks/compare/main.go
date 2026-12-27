package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/guardrails"
	"github.com/alexkalmuk/ai-harness/internal/plugins"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/templates"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

type timingStats struct {
	Runs     int     `json:"runs"`
	MinMs    float64 `json:"min_ms"`
	MedianMs float64 `json:"median_ms"`
	P95Ms    float64 `json:"p95_ms"`
	MeanMs   float64 `json:"mean_ms"`
}

type benchRow struct {
	Name       string      `json:"name"`
	Category   string      `json:"category"`
	Python     timingStats `json:"python"`
	Go         timingStats `json:"go"`
	Speedup    float64     `json:"speedup"`
	Note       string      `json:"note,omitempty"`
}

type cacheRow struct {
	Role              string  `json:"role"`
	PythonPromptBytes int     `json:"python_prompt_bytes"`
	PythonCommonBytes int     `json:"python_common_bytes"`
	PythonCacheHitPct float64 `json:"python_cache_hit_pct"`
	GoPromptBytes     int     `json:"go_prompt_bytes"`
	GoCommonBytes     int     `json:"go_common_bytes"`
	GoCacheHitPct     float64 `json:"go_cache_hit_pct"`
}

type footprintRow struct {
	Label      string  `json:"label"`
	Files      int     `json:"files"`
	PyFiles    int     `json:"py_files"`
	TotalKB    float64 `json:"total_kb"`
	InstallMs  float64 `json:"install_ms"`
}

type rssRow struct {
	Command     string  `json:"command"`
	PythonRSSMB float64 `json:"python_rss_mb"`
	GoRSSMB     float64 `json:"go_rss_mb"`
	Ratio       float64 `json:"ratio"`
}

type roleContextRow struct {
	Role               string  `json:"role"`
	PythonChars        int     `json:"python_chars"`
	PythonEstTokens    int     `json:"python_est_tokens"`
	PythonUncachedToks int     `json:"python_uncached_tokens"`
	GoChars            int     `json:"go_chars"`
	GoEstTokens        int     `json:"go_est_tokens"`
	GoCachedToks       int     `json:"go_cached_tokens"`
	GoUncachedToks     int     `json:"go_uncached_tokens"`
	UncachedReduction  float64 `json:"uncached_reduction_x"`
}

type fixRoundContextRow struct {
	Round            string  `json:"round"`
	PythonActiveToks int     `json:"python_active_tokens"`
	GoActiveToks     int     `json:"go_active_tokens"`
	GoFresh          bool    `json:"go_fresh"`
	ReductionX       float64 `json:"reduction_x"`
}

type contextSummary struct {
	CharsPerToken          float64              `json:"chars_per_token"`
	PerRole                []roleContextRow     `json:"per_role"`
	FixLifecycle           []fixRoundContextRow `json:"fix_lifecycle"`
	FiveFeaturePyEffToks   int                  `json:"five_feature_python_effective_tokens"`
	FiveFeatureGoEffToks   int                  `json:"five_feature_go_effective_tokens"`
	FiveFeatureSavingsPct  float64              `json:"five_feature_savings_pct"`
	FixPeakPyToks          int                  `json:"fix_peak_python_tokens"`
	FixPeakGoToks          int                  `json:"fix_peak_go_tokens"`
	FixPeakReductionX      float64              `json:"fix_peak_reduction_x"`
}

type fullReport struct {
	GeneratedAt string          `json:"generated_at"`
	Platform    string          `json:"platform"`
	GoVersion   string          `json:"go_version"`
	PythonRef   string          `json:"python_ref"`
	GoRef       string          `json:"go_ref"`
	BinaryMB    float64         `json:"binary_mb"`
	Timings     []benchRow      `json:"timings"`
	PromptCache []cacheRow      `json:"prompt_cache"`
	Context     *contextSummary `json:"context,omitempty"`
	Footprint   []footprintRow  `json:"footprint"`
	MemoryRSS   []rssRow        `json:"memory_rss"`
}

func main() {
	pyRef := flag.String("python-ref", "main", "Git ref containing the legacy Python harness")
	outMD := flag.String("out-md", "", "Optional path to write Markdown report")
	outJSON := flag.String("out-json", "", "Optional path to write JSON report")
	iters := flag.Int("iters", 10, "Default iterations for fast CLI benchmarks")
	flag.Parse()

	if err := run(*pyRef, *outMD, *outJSON, *iters); err != nil {
		fmt.Fprintf(os.Stderr, "benchmark error: %v\n", err)
		os.Exit(1)
	}
}

func run(pyRef, outMD, outJSON string, fastIters int) error {
	ctx := context.Background()
	repoRoot, err := gitOut(ctx, ".", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	goRef, _ := gitOut(ctx, repoRoot, "rev-parse", "--short", "HEAD")
	pySHA, err := gitOut(ctx, repoRoot, "rev-parse", "--short", pyRef)
	if err != nil {
		return fmt.Errorf("cannot resolve python ref %q: %w", pyRef, err)
	}

	tmpDir, err := os.MkdirTemp("", "orca-bench-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	// 1. Extract legacy Python harness from git archive <pyRef>.
	pyBase := filepath.Join(tmpDir, "py-harness")
	if err := os.MkdirAll(pyBase, 0o755); err != nil {
		return err
	}
	if err := extractGitArchive(ctx, repoRoot, pyRef, pyBase); err != nil {
		return fmt.Errorf("extract %s: %w", pyRef, err)
	}
	pyWorkflow := filepath.Join(pyBase, "project", "docs", "agent-workflow")

	// 2. Build Go binary from current checkout.
	goBin := filepath.Join(tmpDir, "agent-flow")
	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", goBin, "./cmd/agent-flow")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build failed: %w\n%s", err, string(out))
	}
	binStat, err := os.Stat(goBin)
	if err != nil {
		return err
	}
	binMB := float64(binStat.Size()) / (1024 * 1024)

	fmt.Fprintf(os.Stderr, "Running benchmarks: Python (%s @ %s) vs Go (HEAD @ %s, %.1f MB)...\n", pyRef, pySHA, goRef, binMB)

	report := fullReport{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Platform:    fmt.Sprintf("%s/%s (%d CPUs)", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()),
		GoVersion:   runtime.Version(),
		PythonRef:   fmt.Sprintf("%s (%s)", pyRef, pySHA),
		GoRef:       fmt.Sprintf("HEAD (%s)", goRef),
		BinaryMB:    round2(binMB),
	}

	// --- Benchmark 1: slop-check cold CLI latency ---
	sampleDoc := filepath.Join(tmpDir, "sample.md")
	_ = os.WriteFile(sampleDoc, []byte(strings.Repeat("Чистый технический абзац с фактами, цифрами 123 и кодом `func main()`.\n", 80)), 0o644)
	pySlop := measureCmd(fastIters, tmpDir, "python3", "-B", filepath.Join(pyWorkflow, "slop_check.py"), sampleDoc)
	goSlop := measureCmd(fastIters, tmpDir, goBin, "slop-check", sampleDoc)
	report.Timings = append(report.Timings, makeRow("CLI cold start: slop-check (80 lines)", "CLI Latency", pySlop, goSlop, "Process startup + regex scan"))

	// --- Benchmark 2: flow status (locked state read) ---
	singleRepo, singleBase, singleEnd := makeSingleFixture(ctx, filepath.Join(tmpDir, "single-repo"))
	gitDir, _ := gitOut(ctx, singleRepo, "rev-parse", "--absolute-git-dir")
	statusJSON := []byte(`{"stage":"ready","fixes":1,"rev":"1","end":"` + singleEnd + `"}`)
	_ = os.WriteFile(filepath.Join(gitDir, "orca-demo.json"), statusJSON, 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "agent-flow-demo.json"), statusJSON, 0o600)
	pyStatus := measureCmd(fastIters, singleRepo, "python3", "-B", filepath.Join(pyWorkflow, "flow.py"), "demo", "status")
	goStatus := measureCmd(fastIters, singleRepo, goBin, "flow", "demo", "status")
	report.Timings = append(report.Timings, makeRow("CLI: flow status (flock + git + JSON)", "CLI Latency", pyStatus, goStatus, "Locked state read"))

	// --- Benchmark 3: single-repo gates check (secrets diff across 15 commits + routine check) ---
	gateCfg := []byte(`{"routine_checks":["true"],"timeout_seconds":30}`)
	_ = os.WriteFile(filepath.Join(singleRepo, ".orca-gates.json"), gateCfg, 0o644)
	_ = os.WriteFile(filepath.Join(singleRepo, ".agent-flow.json"), gateCfg, 0o644)
	pyGateSingle := measureCmd(fastIters, singleRepo, "python3", "-B", filepath.Join(pyWorkflow, "gates.py"), "check", singleBase, singleEnd)
	goGateSingle := measureCmd(fastIters, singleRepo, goBin, "gates", "check", singleBase, singleEnd)
	report.Timings = append(report.Timings, makeRow("Single-repo gates check (15 commits diff + check)", "Gates", pyGateSingle, goGateSingle, "Secrets scan + routine check"))

	// --- Benchmark 4: Multi-repo gates (4 services × 250ms routine_checks + secrets, BOTH cold CLI!) ---
	wsRoot, wsBase, wsState, wsEndMap := makeMultiRepoFixture(ctx, filepath.Join(tmpDir, "multi-ws"), 4)
	pyMultiGates := measureMultiRepoGatesPython(5, pyWorkflow, wsRoot, wsState, wsEndMap)
	goMultiGates := measureMultiRepoGatesGoColdCLI(ctx, 5, repoRoot, tmpDir, wsRoot, wsBase, wsState, wsEndMap)
	report.Timings = append(report.Timings, makeRow("Multi-repo gates (4 services × 250ms checks + secrets, cold CLI)", "Multi-repo Parallelism", pyMultiGates, goMultiGates, "Both cold CLI: sequential Python vs parallel Go goroutines"))

	// --- Benchmark 5: Multi-repo finish-plan (git merge-tree across 4 services, BOTH via cold CLI!) ---
	wsGitDir, _ := gitOut(ctx, wsRoot, "rev-parse", "--absolute-git-dir")
	wsStateBytes, _ := json.Marshal(wsState)
	_ = os.WriteFile(filepath.Join(wsGitDir, "orca-bench.json"), wsStateBytes, 0o600)
	_ = os.WriteFile(filepath.Join(wsGitDir, "agent-flow-bench.json"), wsStateBytes, 0o600)
	pyFinishPlan := measureCmd(5, wsRoot, "python3", "-B", filepath.Join(pyWorkflow, "flow.py"), "bench", "finish-plan")
	goFinishPlan := measureCmd(5, wsRoot, goBin, "flow", "bench", "finish-plan")
	report.Timings = append(report.Timings, makeRow("Multi-repo finish-plan (git merge-tree × 4, cold CLI)", "Multi-repo Parallelism", pyFinishPlan, goFinishPlan, "Both cold CLI: sequential Python vs parallel Go"))

	// --- Benchmark 6: git pre-commit hook latency ---
	pyHookStats, goHookStats := measurePreCommitHooks(ctx, 6, tmpDir, pyWorkflow)
	report.Timings = append(report.Timings, makeRow("Git pre-commit guardrail (feature branch commit)", "Git Guardrails", pyHookStats, goHookStats, "Go adds reviewing-stage check in pure bash"))

	// --- Benchmark 7: Installation speed + target project footprint ---
	fpRows, pyInstallStats, goInstallStdStats := measureInstallAndFootprint(ctx, 5, tmpDir, pyBase, goBin)
	report.Footprint = fpRows
	report.Timings = append(report.Timings, makeRow("Fresh project install (standard, --no-commit)", "Install", pyInstallStats, goInstallStdStats, "Bash+Python copy vs Go //go:embed"))

	// --- Benchmark 8: Prompt Cache Prefix Hit Rate & Full Context/Token Budget ---
	cacheRows, ctxSummary, err := measurePromptCacheAndContext(ctx, tmpDir, pyWorkflow)
	if err != nil {
		return fmt.Errorf("prompt cache/context benchmark: %w", err)
	}
	report.PromptCache = cacheRows
	report.Context = ctxSummary

	// --- Benchmark 9: Peak RSS Memory (macOS /usr/bin/time -l) ---
	if runtime.GOOS == "darwin" {
		pySlopRSS := measurePeakRSSMB(tmpDir, "python3", "-B", filepath.Join(pyWorkflow, "slop_check.py"), sampleDoc)
		goSlopRSS := measurePeakRSSMB(tmpDir, goBin, "slop-check", sampleDoc)
		report.MemoryRSS = append(report.MemoryRSS, rssRow{
			Command:     "slop-check",
			PythonRSSMB: round2(pySlopRSS),
			GoRSSMB:     round2(goSlopRSS),
			Ratio:       round2(safeDiv(pySlopRSS, goSlopRSS)),
		})
		pyStatusRSS := measurePeakRSSMB(singleRepo, "python3", "-B", filepath.Join(pyWorkflow, "flow.py"), "demo", "status")
		goStatusRSS := measurePeakRSSMB(singleRepo, goBin, "flow", "demo", "status")
		report.MemoryRSS = append(report.MemoryRSS, rssRow{
			Command:     "flow status",
			PythonRSSMB: round2(pyStatusRSS),
			GoRSSMB:     round2(goStatusRSS),
			Ratio:       round2(safeDiv(pyStatusRSS, goStatusRSS)),
		})
	}

	md := renderMarkdown(report)
	fmt.Println(md)

	if outMD != "" {
		if err := os.MkdirAll(filepath.Dir(outMD), 0o755); err == nil {
			_ = os.WriteFile(outMD, []byte(md), 0o644)
		}
	}
	if outJSON != "" {
		if err := os.MkdirAll(filepath.Dir(outJSON), 0o755); err == nil {
			encoded, _ := json.MarshalIndent(report, "", "  ")
			_ = os.WriteFile(outJSON, append(encoded, '\n'), 0o644)
		}
	}
	return nil
}

func makeRow(name, cat string, py, g timingStats, note string) benchRow {
	return benchRow{
		Name:     name,
		Category: cat,
		Python:   py,
		Go:       g,
		Speedup:  round2(safeDiv(py.MedianMs, g.MedianMs)),
		Note:     note,
	}
}

func computeStats(samples []float64) timingStats {
	if len(samples) == 0 {
		return timingStats{}
	}
	cp := append([]float64(nil), samples...)
	sort.Float64s(cp)
	sum := 0.0
	for _, v := range cp {
		sum += v
	}
	mid := cp[len(cp)/2]
	if len(cp)%2 == 0 {
		mid = (cp[len(cp)/2-1] + cp[len(cp)/2]) / 2
	}
	p95Idx := int(math.Ceil(0.95*float64(len(cp)))) - 1
	if p95Idx < 0 {
		p95Idx = 0
	}
	if p95Idx >= len(cp) {
		p95Idx = len(cp) - 1
	}
	return timingStats{
		Runs:     len(cp),
		MinMs:    round2(cp[0]),
		MedianMs: round2(mid),
		P95Ms:    round2(cp[p95Idx]),
		MeanMs:   round2(sum / float64(len(cp))),
	}
}

func measureCmd(iters int, dir, bin string, args ...string) timingStats {
	// Warmup 1 run
	warm := exec.Command(bin, args...)
	warm.Dir = dir
	_ = warm.Run()

	samples := make([]float64, 0, iters)
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("command failed (%s %v): %v\n%s", bin, args, err, string(out)))
		}
		samples = append(samples, float64(time.Since(t0).Microseconds())/1000.0)
	}
	return computeStats(samples)
}

func makeSingleFixture(ctx context.Context, dir string) (string, string, string) {
	_ = os.MkdirAll(dir, 0o755)
	mustGit(ctx, dir, "init", "-b", "main")
	mustGit(ctx, dir, "config", "user.name", "Bench")
	mustGit(ctx, dir, "config", "user.email", "bench@example.com")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Demo\n"), 0o644)
	mustGit(ctx, dir, "add", ".")
	mustGit(ctx, dir, "commit", "-m", "init")
	base, _ := gitOut(ctx, dir, "rev-parse", "HEAD")

	mustGit(ctx, dir, "checkout", "-b", "feature/demo")
	for i := 1; i <= 15; i++ {
		rel := filepath.Join(dir, fmt.Sprintf("src/mod_%02d.go", i))
		_ = os.MkdirAll(filepath.Dir(rel), 0o755)
		content := fmt.Sprintf("package src\n// Module %d\nfunc Fn%d(x int) int { return x + %d }\n", i, i, i)
		_ = os.WriteFile(rel, []byte(content), 0o644)
		mustGit(ctx, dir, "add", ".")
		mustGit(ctx, dir, "commit", "-m", fmt.Sprintf("add mod %d", i))
	}
	end, _ := gitOut(ctx, dir, "rev-parse", "HEAD")
	return dir, base, end
}

func makeMultiRepoFixture(ctx context.Context, baseDir string, numRepos int) (string, string, *core.FlowState, map[string]string) {
	wsMain := filepath.Join(baseDir, "ws-main")
	_ = os.MkdirAll(wsMain, 0o755)
	mustGit(ctx, wsMain, "init", "-b", "main")
	mustGit(ctx, wsMain, "config", "user.name", "Bench")
	mustGit(ctx, wsMain, "config", "user.email", "bench@example.com")
	_ = os.WriteFile(filepath.Join(wsMain, "README.md"), []byte("ws\n"), 0o644)
	mustGit(ctx, wsMain, "add", ".")
	mustGit(ctx, wsMain, "commit", "-m", "init ws")

	git := core.NewExecGitRunner()
	_, _, _, _ = workspace.InitWorkspaceFile(wsMain, false)
	_, _ = workspace.EnsureGitignore(wsMain)

	names := make([]string, numRepos)
	for i := 0; i < numRepos; i++ {
		name := fmt.Sprintf("svc-%d", i+1)
		names[i] = name
		svcDir := filepath.Join(baseDir, name)
		_ = os.MkdirAll(svcDir, 0o755)
		mustGit(ctx, svcDir, "init", "-b", "main")
		mustGit(ctx, svcDir, "config", "user.name", "Bench")
		mustGit(ctx, svcDir, "config", "user.email", "bench@example.com")
		_ = os.WriteFile(filepath.Join(svcDir, "app.go"), []byte("package app\n"), 0o644)
		// Each service has a realistic fast check (~250ms, e.g. typecheck/unit test).
		svcGate := []byte(`{"routine_checks":["sleep 0.25"],"timeout_seconds":30}`)
		_ = os.WriteFile(filepath.Join(svcDir, ".orca-gates.json"), svcGate, 0o644)
		_ = os.WriteFile(filepath.Join(svcDir, ".agent-flow.json"), svcGate, 0o644)
		mustGit(ctx, svcDir, "add", ".")
		mustGit(ctx, svcDir, "commit", "-m", "init "+name)
		if _, err := workspace.AddRepo(ctx, git, wsMain, svcDir, workspace.AddRepoOptions{Name: name}); err != nil {
			panic(err)
		}
	}
	mustGit(ctx, wsMain, "add", ".")
	mustGit(ctx, wsMain, "commit", "-m", "ws setup")
	wsBase, _ := gitOut(ctx, wsMain, "rev-parse", "HEAD")

	wsWT := filepath.Join(baseDir, "ws-feat")
	mustGit(ctx, wsMain, "worktree", "add", "-b", "feature/bench", wsWT, wsBase)
	if r, err := filepath.EvalSymlinks(wsWT); err == nil {
		wsWT = r
	}
	reposState, roHeads, err := workspace.EnsureFeatureWorktrees(ctx, git, wsWT, "bench", names, "feature/bench", nil)
	if err != nil {
		panic(err)
	}

	endMap := map[string]string{}
	for _, name := range names {
		wt := filepath.Join(wsWT, "repos", name)
		for j := 1; j <= 5; j++ {
			_ = os.WriteFile(filepath.Join(wt, fmt.Sprintf("f%d.go", j)), []byte(fmt.Sprintf("package app\nvar V%d = %d\n", j, j)), 0o644)
			mustGit(ctx, wt, "add", ".")
			mustGit(ctx, wt, "commit", "-m", fmt.Sprintf("change %d", j))
		}
		endMap[name], _ = gitOut(ctx, wt, "rev-parse", "HEAD")
	}

	featDir := filepath.Join(wsWT, "docs/features/bench")
	_ = os.MkdirAll(featDir, 0o755)
	specText := "# Spec\n- Ревизия — 1\n- Состояние — согласована\n- Затронутые репозитории — " + strings.Join(names, ", ") + "\n\n## Критерии приёмки\n- ok\n"
	analysisText := "# Analysis\n- Базовый SHA всей фичи — " + wsBase + "\n"
	canonicalEnd := workspace.FormatRepoSHAs(endMap)
	var obsLines []string
	for _, n := range names {
		obsLines = append(obsLines, fmt.Sprintf("- `%s:app.go` — verified", n))
	}
	implText := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + wsBase +
		"\n- Итоговый SHA кода — " + canonicalEnd + "\n\n## Проверенные файлы и контракты\n" + strings.Join(obsLines, "\n") + "\n"
	reviewText := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + wsBase + "\n- Итоговый SHA кода — " + canonicalEnd +
		"\n- Вердикт — принято\n\n## Spec\n- spec.md:7 — проверено → выполнено\n- Итог Spec — принято\n\n## Standards\n- Итог Standards — замечаний нет\n"
	summaryText := "# Summary\nDone\n"

	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(specText), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte(analysisText), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(implText), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(reviewText), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte(summaryText), 0o644)

	state := &core.FlowState{
		Stage:          "accepted",
		Rev:            "1",
		Spec:           core.BytesDigest([]byte(specText)),
		Implementation: core.BytesDigest([]byte(implText)),
		Report:         core.BytesDigest([]byte(reviewText)),
		End:            canonicalEnd,
		Repos:          reposState,
		ReposEnd:       endMap,
		ReadonlyHeads:  roHeads,
	}
	return wsWT, wsBase, state, endMap
}

func measureMultiRepoGatesPython(iters int, pyWorkflow, wsRoot string, state *core.FlowState, endMap map[string]string) timingStats {
	reposJSON, _ := json.Marshal(state.Repos)
	endsJSON, _ := json.Marshal(endMap)
	pyCode := fmt.Sprintf(`
import json, sys
from pathlib import Path
sys.path.insert(0, %q)
import workspace as ws, gates
root = Path(%q)
cfg = ws.load_config(root)
repos_state = json.loads(%q)
end_map = json.loads(%q)
gates.check_workspace_write_zones(root, "bench", "builder", cfg, repos_state, end_map)
gates.check_workspace_secrets(root, cfg, repos_state, end_map)
gates.check_workspace_project_gates(root, cfg, repos_state)
`, pyWorkflow, wsRoot, string(reposJSON), string(endsJSON))
	return measureCmd(iters, wsRoot, "python3", "-B", "-c", pyCode)
}

func measureMultiRepoGatesGoColdCLI(ctx context.Context, iters int, repoRoot, tmpDir, wsRoot, wsBase string, state *core.FlowState, endMap map[string]string) timingStats {
	// Build a standalone Go binary that runs LoadConfig + WriteZones + Secrets + ProjectGates + FSObservation
	// as a cold subprocess on every iteration (fair apples-to-apples against `python3 -B -c`).
	helperDir := filepath.Join(repoRoot, "benchmarks", ".tmp-gate-runner")
	_ = os.MkdirAll(helperDir, 0o755)
	defer os.RemoveAll(helperDir)
	stateBytes, _ := json.Marshal(state)
	endBytes, _ := json.Marshal(endMap)
	stateFile := filepath.Join(tmpDir, "gate-bench-state.json")
	endFile := filepath.Join(tmpDir, "gate-bench-end.json")
	_ = os.WriteFile(stateFile, stateBytes, 0o600)
	_ = os.WriteFile(endFile, endBytes, 0o600)

	src := `package main
import (
	"context"
	"encoding/json"
	"os"
	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/plugins"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)
func main() {
	ctx := context.Background()
	wsRoot, wsBase, statePath, endPath := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	git := core.NewExecGitRunner()
	cfg, err := workspace.LoadConfig(ctx, git, wsRoot)
	if err != nil { panic(err) }
	var st core.FlowState
	rawSt, _ := os.ReadFile(statePath)
	_ = json.Unmarshal(rawSt, &st)
	var endMap map[string]string
	rawEnd, _ := os.ReadFile(endPath)
	_ = json.Unmarshal(rawEnd, &endMap)
	hctx := core.NewContext(wsRoot, git, nil, workspace.NewWorkspaceRepoScope(wsRoot, cfg), nil, core.DefaultGateConfig())
	_ = hctx.Register(plugins.NewWriteZonesPlugin(), plugins.NewSecretsPlugin(), plugins.NewProjectGatesPlugin(), plugins.NewFSObservationPlugin())
	ev := &core.TransitionEvent{Slug: "bench", FromStage: "building", BaseSHA: wsBase, EndSHA: st.End, EndMap: endMap, State: &st}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil { panic(err) }
}
`
	_ = os.WriteFile(filepath.Join(helperDir, "main.go"), []byte(src), 0o644)
	helperBin := filepath.Join(tmpDir, "go-gate-bench")
	build := exec.CommandContext(ctx, "go", "build", "-o", helperBin, "./benchmarks/.tmp-gate-runner")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build gate bench helper: %v\n%s", err, string(out)))
	}
	return measureCmd(iters, wsRoot, helperBin, wsRoot, wsBase, stateFile, endFile)
}

func measurePreCommitHooks(ctx context.Context, iters int, tmpDir, pyWorkflow string) (timingStats, timingStats) {
	runCommits := func(repoDir string) timingStats {
		samples := make([]float64, 0, iters)
		for i := 0; i < iters; i++ {
			f := filepath.Join(repoDir, fmt.Sprintf("c%d.txt", i))
			_ = os.WriteFile(f, []byte("ok\n"), 0o644)
			mustGit(ctx, repoDir, "add", ".")
			t0 := time.Now()
			mustGit(ctx, repoDir, "commit", "-m", fmt.Sprintf("c%d", i))
			samples = append(samples, float64(time.Since(t0).Microseconds())/1000.0)
		}
		return computeStats(samples)
	}

	pyRepo, _, _ := makeSingleFixture(ctx, filepath.Join(tmpDir, "hook-py"))
	cmd := exec.Command("python3", "-B", filepath.Join(pyWorkflow, "gates.py"), "install-hooks")
	cmd.Dir = pyRepo
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(string(out))
	}
	pyStats := runCommits(pyRepo)

	goRepo, _, _ := makeSingleFixture(ctx, filepath.Join(tmpDir, "hook-go"))
	if _, err := guardrails.Install(ctx, core.NewExecGitRunner(), goRepo, nil); err != nil {
		panic(err)
	}
	goStats := runCommits(goRepo)
	return pyStats, goStats
}

func measureInstallAndFootprint(ctx context.Context, iters int, tmpDir, pyBase, goBin string) ([]footprintRow, timingStats, timingStats) {
	var pySamples, goStdSamples, goMinSamples []float64
	var pyLastDir, goStdLastDir, goMinLastDir string

	for i := 0; i < iters; i++ {
		dPy := filepath.Join(tmpDir, fmt.Sprintf("inst-py-%d", i))
		initEmptyGit(ctx, dPy)
		t0 := time.Now()
		cmd := exec.Command("bash", filepath.Join(pyBase, "install.sh"), dPy, "--no-commit", "--with-hooks")
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("py install: %v\n%s", err, string(out)))
		}
		pySamples = append(pySamples, float64(time.Since(t0).Microseconds())/1000.0)
		pyLastDir = dPy

		dGoStd := filepath.Join(tmpDir, fmt.Sprintf("inst-go-std-%d", i))
		initEmptyGit(ctx, dGoStd)
		t0 = time.Now()
		cmd = exec.Command(goBin, "install", dGoStd, "--profile", "standard", "--no-commit", "--with-hooks")
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("go install std: %v\n%s", err, string(out)))
		}
		goStdSamples = append(goStdSamples, float64(time.Since(t0).Microseconds())/1000.0)
		goStdLastDir = dGoStd

		dGoMin := filepath.Join(tmpDir, fmt.Sprintf("inst-go-min-%d", i))
		initEmptyGit(ctx, dGoMin)
		t0 = time.Now()
		cmd = exec.Command(goBin, "install", dGoMin, "--profile", "minimal", "--no-commit", "--with-hooks")
		if out, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("go install min: %v\n%s", err, string(out)))
		}
		goMinSamples = append(goMinSamples, float64(time.Since(t0).Microseconds())/1000.0)
		goMinLastDir = dGoMin
	}

	pySt := computeStats(pySamples)
	goStdSt := computeStats(goStdSamples)
	goMinSt := computeStats(goMinSamples)

	rows := []footprintRow{
		measureDirFootprint("Python (main)", pyLastDir, pySt.MedianMs),
		measureDirFootprint("Go agent-flow (standard)", goStdLastDir, goStdSt.MedianMs),
		measureDirFootprint("Go agent-flow (minimal)", goMinLastDir, goMinSt.MedianMs),
	}
	return rows, pySt, goStdSt
}

func measureDirFootprint(label, dir string, installMs float64) footprintRow {
	var files, pyFiles int
	var totalBytes int64
	for _, rel := range []string{"AGENTS.md", ".agents", "docs"} {
		root := filepath.Join(dir, rel)
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			files++
			if strings.HasSuffix(p, ".py") {
				pyFiles++
			}
			if info, serr := d.Info(); serr == nil {
				totalBytes += info.Size()
			}
			return nil
		})
	}
	return footprintRow{
		Label:     label,
		Files:     files,
		PyFiles:   pyFiles,
		TotalKB:   round2(float64(totalBytes) / 1024.0),
		InstallMs: installMs,
	}
}

func estTokens(s string) int {
	// Mixed Russian/English markdown averages ~3.5 Unicode chars per LLM token.
	runes := len([]rune(s))
	if runes == 0 {
		return 0
	}
	return int(math.Round(float64(runes) / 3.5))
}

func measurePromptCacheAndContext(ctx context.Context, tmpDir, pyWorkflow string) ([]cacheRow, *contextSummary, error) {
	// Create a realistic frontend single-repo directory for both engines.
	feDir := filepath.Join(tmpDir, "cache-fe-repo")
	initEmptyGit(ctx, feDir)
	_ = os.WriteFile(filepath.Join(feDir, "package.json"), []byte(`{"dependencies":{"react":"^19.0.0","tailwindcss":"^4.0.0"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(feDir, "DESIGN.md"), []byte("# Design\n"), 0o644)
	mustGit(ctx, feDir, "add", ".")
	mustGit(ctx, feDir, "commit", "-m", "fe setup")
	baseSHA, _ := gitOut(ctx, feDir, "rev-parse", "HEAD")

	// Add a realistic feature commit + review.md for measuring Go's real fresh-context handoff size.
	_ = os.WriteFile(filepath.Join(feDir, "src.tsx"), []byte("export const View = () => <div>Hello</div>\n"), 0o644)
	mustGit(ctx, feDir, "add", "src.tsx")
	mustGit(ctx, feDir, "commit", "-m", "feat ui")
	endSHA, _ := gitOut(ctx, feDir, "rev-parse", "HEAD")
	featDir := filepath.Join(feDir, "docs/features/csv-export")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte("- Базовый SHA всей фичи — "+baseSHA+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(
		"# Ревью\n- Вердикт — нужны правки\n\n## Spec\n- spec.md:5 — нет экранирования кавычек в CSV\n- spec.md:6 — пустое состояние таблицы не отображается\n- Итог Spec — нужны правки\n\n## Standards\n- src.tsx:1 — добавить aria-label на кнопку экспорта\n- Итог Standards — 1 замечание\n",
	), 0o644)

	// Measure Python prompts using main's exact feature_role.py prompt assembly.
	pyScript := fmt.Sprintf(`
import json, sys
from pathlib import Path
sys.path.insert(0, %q)
import feature_role as fr

root = Path(%q)
def build_py_prompt(role, slug, branch, head, task):
    title = f"{role.title()} · {slug}"
    scope = f"Согласована ревизия 1." if role == "builder" else ""
    ws_ctx = fr.workspace_prompt_context(root, role, slug)
    ui_ctx = fr.frontend_prompt_context(root, role, slug, include_skills=True)
    header = f"Ты {title}. Работай только в {root}, ветка {branch}. HEAD на момент запроса {head}. {scope}\n"
    body = ("Ты уже в целевом чате. Не запускай повторно скиллы ролей Orca. "
            "Учитывай правила проекта. Перед работой заново сверь актуальность файлов.\n"
            + fr.instructions(role, slug))
    return header + ws_ctx + ui_ctx + body + "\nЗапрос пользователя:\n" + task

out = {}
for role in ("planner", "builder", "reviewer", "researcher"):
    p1 = build_py_prompt(role, "csv-export", "feature/csv-export", "1111111", "Add CSV export")
    p2 = build_py_prompt(role, "dark-mode", "feature/dark-mode", "2222222", "Add dark mode")
    out[role] = [p1, p2]
print(json.dumps(out))
`, pyWorkflow, feDir)
	cmd := exec.Command("python3", "-B", "-c", pyScript)
	rawPy, err := cmd.CombinedOutput()
	if err != nil {
		return nil, nil, fmt.Errorf("python prompt build: %w\n%s", err, string(rawPy))
	}
	var pyPrompts map[string][]string
	if err := json.Unmarshal(rawPy, &pyPrompts); err != nil {
		return nil, nil, err
	}

	// Measure Go prompts using plugins.RegisterAll + role.AssemblePrompt.
	hctx := core.NewContext(feDir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(feDir, "main"), nil, core.DefaultGateConfig())
	if err := plugins.RegisterAll(hctx, templates.ReadDoc); err != nil {
		return nil, nil, err
	}

	var rows []cacheRow
	var roleCtxRows []roleContextRow
	var goBuilderBaseToks, goBuilderFreshToks, pyBuilderBaseToks int
	var fivePyEff, fiveGoEff float64

	for _, r := range []string{"planner", "builder", "reviewer", "researcher"} {
		py1, py2 := pyPrompts[r][0], pyPrompts[r][1]
		pyCommon := commonPrefixLen(py1, py2)

		ev1 := &core.PromptEvent{Role: r, Slug: "csv-export", Branch: "feature/csv-export", Root: feDir, Task: "Add CSV export"}
		ev1.AddDynamic("session-header", 10, fmt.Sprintf("Ты %s · csv-export. Работай только в %s, ветка feature/csv-export. HEAD на момент запроса 1111111.", strings.Title(r), feDir))
		ev2 := &core.PromptEvent{Role: r, Slug: "dark-mode", Branch: "feature/dark-mode", Root: feDir, Task: "Add dark mode"}
		ev2.AddDynamic("session-header", 10, fmt.Sprintf("Ты %s · dark-mode. Работай только в %s, ветка feature/dark-mode. HEAD на момент запроса 2222222.", strings.Title(r), feDir))

		_, _, go1, err := role.AssemblePrompt(ctx, hctx, ev1, false)
		if err != nil {
			return nil, nil, err
		}
		_, _, go2, err := role.AssemblePrompt(ctx, hctx, ev2, false)
		if err != nil {
			return nil, nil, err
		}
		goCommon := commonPrefixLen(go1, go2)

		if r != "researcher" {
			rows = append(rows, cacheRow{
				Role:              r,
				PythonPromptBytes: len(py1),
				PythonCommonBytes: pyCommon,
				PythonCacheHitPct: round2(100.0 * float64(pyCommon) / float64(len(py1))),
				GoPromptBytes:     len(go1),
				GoCommonBytes:     goCommon,
				GoCacheHitPct:     round2(100.0 * float64(goCommon) / float64(len(go1))),
			})
		}

		pyTok := estTokens(py1)
		pyCachedTok := estTokens(py1[:pyCommon])
		pyUncached := pyTok - pyCachedTok
		goTok := estTokens(go1)
		goCachedTok := estTokens(go1[:goCommon])
		goUncached := goTok - goCachedTok

		roleCtxRows = append(roleCtxRows, roleContextRow{
			Role:               r,
			PythonChars:        len([]rune(py1)),
			PythonEstTokens:    pyTok,
			PythonUncachedToks: pyUncached,
			GoChars:            len([]rune(go1)),
			GoEstTokens:        goTok,
			GoCachedToks:       goCachedTok,
			GoUncachedToks:     goUncached,
			UncachedReduction:  round2(safeDiv(float64(pyUncached), float64(goUncached))),
		})

		if r == "builder" {
			pyBuilderBaseToks = pyTok
			goBuilderBaseToks = goTok
		}
		// Accumulate 5-feature effective input tokens (feature 1 cold + features 2..5 warm at 0.1x cache cost).
		if r == "planner" || r == "builder" || r == "reviewer" {
			fivePyEff += float64(pyTok) + 4.0*(float64(pyUncached)+0.10*float64(pyCachedTok))
			fiveGoEff += float64(goTok) + 4.0*(float64(goUncached)+0.10*float64(goCachedTok))
		}
	}

	// Measure REAL Go fresh-context Builder prompt (static prefix + compact handoff with review.md & git diff --stat).
	evFresh := &core.PromptEvent{
		Role: "builder", Slug: "csv-export", Branch: "feature/csv-export", Root: feDir,
		Fresh: true, State: &core.FlowState{End: endSHA, Fixes: 2},
		Task: "Исправь только замечания review.md и заново проверь всю фичу.",
	}
	evFresh.AddDynamic("session-header", 10, fmt.Sprintf("Ты Builder · csv-export. Работай только в %s, ветка feature/csv-export. HEAD на момент запроса %s.", feDir, endSHA))
	_, _, goFreshPrompt, err := role.AssemblePrompt(ctx, hctx, evFresh, false)
	if err != nil {
		return nil, nil, err
	}
	goBuilderFreshToks = estTokens(goFreshPrompt)

	// Simulate realistic Builder work per round (~5,000 tokens of tool reads, diffs, edits, test logs).
	const workTokensPerRound = 5000
	const followUpDeltaToks = 350

	pyBuild := pyBuilderBaseToks + workTokensPerRound
	pyFix1 := pyBuild + followUpDeltaToks + workTokensPerRound
	pyFix2 := pyFix1 + followUpDeltaToks + workTokensPerRound
	pyFix3 := pyFix2 + followUpDeltaToks + workTokensPerRound

	goBuild := goBuilderBaseToks + workTokensPerRound
	goFix1 := goBuild + followUpDeltaToks + workTokensPerRound // auto policy reuses on round 1
	goFix2 := goBuilderFreshToks + workTokensPerRound          // auto policy resets on round 2!
	goFix3 := goBuilderFreshToks + workTokensPerRound          // auto policy resets on round 3!

	fixLifecycle := []fixRoundContextRow{
		{Round: "build (initial)", PythonActiveToks: pyBuild, GoActiveToks: goBuild, GoFresh: false, ReductionX: round2(safeDiv(float64(pyBuild), float64(goBuild)))},
		{Round: "FLOW fix #1 (reuse)", PythonActiveToks: pyFix1, GoActiveToks: goFix1, GoFresh: false, ReductionX: round2(safeDiv(float64(pyFix1), float64(goFix1)))},
		{Round: "FLOW fix #2 (fresh)", PythonActiveToks: pyFix2, GoActiveToks: goFix2, GoFresh: true, ReductionX: round2(safeDiv(float64(pyFix2), float64(goFix2)))},
		{Round: "FLOW fix #3 (fresh)", PythonActiveToks: pyFix3, GoActiveToks: goFix3, GoFresh: true, ReductionX: round2(safeDiv(float64(pyFix3), float64(goFix3)))},
	}

	savingsPct := 0.0
	if fivePyEff > 0 {
		savingsPct = round2(100.0 * (fivePyEff - fiveGoEff) / fivePyEff)
	}
	summary := &contextSummary{
		CharsPerToken:         3.5,
		PerRole:               roleCtxRows,
		FixLifecycle:          fixLifecycle,
		FiveFeaturePyEffToks:  int(math.Round(fivePyEff)),
		FiveFeatureGoEffToks:  int(math.Round(fiveGoEff)),
		FiveFeatureSavingsPct: savingsPct,
		FixPeakPyToks:         pyFix3,
		FixPeakGoToks:         goFix3,
		FixPeakReductionX:     round2(safeDiv(float64(pyFix3), float64(goFix3))),
	}
	return rows, summary, nil
}

var rssRe = regexp.MustCompile(`(\d+)\s+maximum resident set size`)

func measurePeakRSSMB(dir, bin string, args ...string) float64 {
	allArgs := append([]string{"-l", bin}, args...)
	cmd := exec.Command("/usr/bin/time", allArgs...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()
	if m := rssRe.FindStringSubmatch(stderr.String()); len(m) == 2 {
		if b, err := strconv.ParseFloat(m[1], 64); err == nil {
			return b / (1024 * 1024)
		}
	}
	return 0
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

func extractGitArchive(ctx context.Context, repoRoot, ref, dstDir string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", fmt.Sprintf("git -C %s archive %s | tar -x -C %s",
		core.ShellQuote(repoRoot), core.ShellQuote(ref), core.ShellQuote(dstDir)))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(out))
	}
	return nil
}

func initEmptyGit(ctx context.Context, dir string) {
	_ = os.MkdirAll(dir, 0o755)
	mustGit(ctx, dir, "init", "-b", "main")
	mustGit(ctx, dir, "config", "user.name", "Bench")
	mustGit(ctx, dir, "config", "user.email", "bench@example.com")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644)
	mustGit(ctx, dir, "add", ".")
	mustGit(ctx, dir, "commit", "-m", "init")
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func mustGit(ctx context.Context, dir string, args ...string) {
	if _, err := gitOut(ctx, dir, args...); err != nil {
		panic(err)
	}
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func renderMarkdown(r fullReport) string {
	var b strings.Builder
	b.WriteString("# Бенчмарк: Python (`main`) vs Go (`agent-flow`)\n\n")
	b.WriteString(fmt.Sprintf("- **Платформа:** %s, %s\n", r.Platform, r.GoVersion))
	b.WriteString(fmt.Sprintf("- **Сравнение:** Python `%s` vs Go `%s` (бинарник `%.1f MB`, 0 внешних зависимостей)\n\n", r.PythonRef, r.GoRef, r.BinaryMB))

	b.WriteString("## 1. Скорость выполнения (Wall-clock, медиана / p95)\n\n")
	b.WriteString("| Сценарий | Python median (p95) | Go median (p95) | Ускорение | Примечание |\n")
	b.WriteString("|---|---:|---:|---:|---|\n")
	for _, row := range r.Timings {
		b.WriteString(fmt.Sprintf("| %s | %.1f ms (%.1f ms) | %.1f ms (%.1f ms) | **%.2fx** | %s |\n",
			row.Name, row.Python.MedianMs, row.Python.P95Ms, row.Go.MedianMs, row.Go.P95Ms, row.Speedup, row.Note))
	}

	b.WriteString("\n## 2. Эффективность Prompt Cache (две разные фичи: `csv-export` vs `dark-mode`)\n\n")
	b.WriteString("| Роль | Python общий префикс | Go общий префикс | Прирост кэшируемого префикса |\n")
	b.WriteString("|---|---:|---:|---:|\n")
	for _, c := range r.PromptCache {
		b.WriteString(fmt.Sprintf("| `%s` | %d / %d B (**%.1f%%**) | %d / %d B (**%.1f%%**) | **+%.1f п.п.** |\n",
			c.Role, c.PythonCommonBytes, c.PythonPromptBytes, c.PythonCacheHitPct,
			c.GoCommonBytes, c.GoPromptBytes, c.GoCacheHitPct, c.GoCacheHitPct-c.PythonCacheHitPct))
	}

	b.WriteString("\n## 3. След в целевом репозитории (Footprint & Install)\n\n")
	b.WriteString("| Вариант установки | Всего файлов | Из них `.py` | Объём в репо | Время установки (median) |\n")
	b.WriteString("|---|---:|---:|---:|---:|\n")
	for _, f := range r.Footprint {
		b.WriteString(fmt.Sprintf("| %s | %d | **%d** | %.1f KB | %.1f ms |\n",
			f.Label, f.Files, f.PyFiles, f.TotalKB, f.InstallMs))
	}

	if len(r.MemoryRSS) > 0 {
		b.WriteString("\n## 4. Пиковое потребление памяти (Peak RSS)\n\n")
		b.WriteString("| Команда | Python Peak RSS | Go Peak RSS | Меньше в |\n")
		b.WriteString("|---|---:|---:|---:|\n")
		for _, m := range r.MemoryRSS {
			b.WriteString(fmt.Sprintf("| `%s` | %.2f MB | %.2f MB | **%.2fx** |\n",
				m.Command, m.PythonRSSMB, m.GoRSSMB, m.Ratio))
		}
	}
	if r.Context != nil {
		b.WriteString("\n## 5. Объём контекста и токенов (оценка ~3.5 символа/токен для RU+EN)\n\n")
		b.WriteString("### 5.1 Стартовый промпт по ролям (фича #2+: кэшированные vs некэшированные токены)\n\n")
		b.WriteString("| Роль | Python всего / uncached | Go всего (cached + uncached) | Снижение uncached-токенов |\n")
		b.WriteString("|---|---:|---:|---:|\n")
		for _, c := range r.Context.PerRole {
			b.WriteString(fmt.Sprintf("| `%s` | ~%d tok / **%d uncached** | ~%d tok (%d cached + **%d uncached**) | **%.1fx** |\n",
				c.Role, c.PythonEstTokens, c.PythonUncachedToks, c.GoEstTokens, c.GoCachedToks, c.GoUncachedToks, c.UncachedReduction))
		}

		b.WriteString("\n### 5.2 Рост активного окна Builder на 3 раундах правок (`fresh_builder_on_fix: auto`, +5k tok работы/раунд)\n\n")
		b.WriteString("| Этап | Python (накопленный чат) | Go (`agent-flow`) | Режим Go | Меньше контекст |\n")
		b.WriteString("|---|---:|---:|---|---:|\n")
		for _, f := range r.Context.FixLifecycle {
			mode := "reuse"
			if f.GoFresh {
				mode = "**fresh-context** (handoff)"
			}
			b.WriteString(fmt.Sprintf("| %s | ~%d tok | ~%d tok | %s | **%.2fx** |\n",
				f.Round, f.PythonActiveToks, f.GoActiveToks, mode, f.ReductionX))
		}

		b.WriteString(fmt.Sprintf("\n**Итог за серию из 5 фич** (Planner + Builder + Reviewer, скидка 90%% на prefix cache): Python **~%d** vs Go **~%d** эффективных входных токенов (**экономия %.1f%%**). Пиковое окно на 3-м раунде `FLOW fix`: **~%d → ~%d токенов** (**%.2fx меньше**).\n",
			r.Context.FiveFeaturePyEffToks, r.Context.FiveFeatureGoEffToks, r.Context.FiveFeatureSavingsPct,
			r.Context.FixPeakPyToks, r.Context.FixPeakGoToks, r.Context.FixPeakReductionX))
	}
	return b.String()
}
