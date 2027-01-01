package bench

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/agentrt"
	"yah/internal/core"
	"yah/internal/plugins"
	"yah/internal/role"
	"yah/internal/usage"
)

//go:embed all:fixtures
var testdataFS embed.FS

// EvalRunner abstracts headless agent execution so Layer 2 eval works against real
// agentrt runtimes (codex/claude/opencode) or deterministic fakes in unit tests.
type EvalRunner interface {
	Run(ctx context.Context, req EvalRunRequest) (EvalRunResult, error)
}

// EvalRunRequest describes one role invocation inside an eval fixture worktree.
type EvalRunRequest struct {
	TaskID       string
	Variant      string // "baseline" | "candidate"
	RunIndex     int
	Runtime      string // "codex" | "claude" | "opencode"
	Model        string
	Effort       string
	WorkDir      string
	TemplatesDir string
	Role         string // "planner" | "builder" | "reviewer"
	Slug         string
	Branch       string
	SessionID    string
	Prompt       string
	Resume       bool
	RoutineOK    bool
}

// EvalRunResult captures usage, output, and transcript signals from one role run.
type EvalRunResult struct {
	SessionID      string
	Usage          core.TokenUsage
	OutputText     string
	Transcript     string
	GoTestRunCount int
}

// EvalOptions configures `yahbench eval` (Layer 2 headless A/B evaluation).
type EvalOptions struct {
	Runtime      string // codex | claude | opencode
	Model        string
	Effort       string
	BaselineRef  string
	BaselineDir  string
	CandidateDir string
	Tasks        []string // T1, T2, T3, T4
	Runs         int      // k (default 3)
	BudgetTokens int64
	OutDir       string
	Runner       EvalRunner     // optional override (defaults to AgentRTRunner)
	Git          core.GitRunner // optional override (defaults to NewExecGitRunner)
	RepoRoot     string         // repo root for extracting --baseline-ref
}

// EvalRunRecord stores the graded outcome of a single task run.
type EvalRunRecord struct {
	TaskID         string          `json:"task_id"`
	Variant        string          `json:"variant"`
	RunIndex       int             `json:"run_index"`
	Passed         bool            `json:"passed"`
	FailureReason  string          `json:"failure_reason,omitempty"`
	Usage          core.TokenUsage `json:"usage"`
	DiffLines      int             `json:"diff_lines"`
	OutPerDiffLine float64         `json:"out_per_diff_line"`
	SpecWords      int             `json:"spec_words,omitempty"`
	ReviewWords    int             `json:"review_words,omitempty"`
	GoTestRuns     int             `json:"go_test_runs,omitempty"`
}

// EvalVariantSummary summarizes one variant (baseline or candidate) for a task or overall.
type EvalVariantSummary struct {
	Runs            int     `json:"runs"`
	Passed          int     `json:"passed"`
	PassAtK         float64 `json:"pass_at_k"`
	PassPowK        float64 `json:"pass_pow_k"`
	TurnsMedian     float64 `json:"turns_median"`
	UserTurnsMedian float64 `json:"user_turns_median"`
	ToolTurnsMedian float64 `json:"tool_turns_median"`
	OutputMedian    float64 `json:"output_tokens_median"`
	ReasonMedian    float64 `json:"reasoning_tokens_median"`
	VisibleMedian   float64 `json:"visible_chars_median"`
	OutPerDiffMed   float64 `json:"out_per_diff_line_median"`
	CacheHitMedian  float64 `json:"cache_hit_pct_median"`
}

// EvalTaskComparison compares baseline vs candidate on one task.
type EvalTaskComparison struct {
	TaskID    string             `json:"task_id"`
	Baseline  EvalVariantSummary `json:"baseline"`
	Candidate EvalVariantSummary `json:"candidate"`
}

// EvalReport is the full A/B evaluation output.
type EvalReport struct {
	Runtime   string               `json:"runtime"`
	Model     string               `json:"model,omitempty"`
	Effort    string               `json:"effort,omitempty"`
	Runs      int                  `json:"runs"`
	Verdict   string               `json:"verdict"` // "IMPROVED" | "REGRESSION" | "NOISE"
	Reason    string               `json:"reason"`
	Baseline  EvalVariantSummary   `json:"baseline"`
	Candidate EvalVariantSummary   `json:"candidate"`
	Tasks     []EvalTaskComparison `json:"tasks"`
	Records   []EvalRunRecord      `json:"records,omitempty"`
}

type fixtureSpec struct {
	ID            string
	FixtureDir    string
	Slug          string
	RoutinePassed bool
}

var allFixtures = map[string]fixtureSpec{
	"T1": {ID: "T1", FixtureDir: "T1-quick-bugfix", Slug: "t1-quick-bugfix"},
	"T2": {ID: "T2", FixtureDir: "T2-ambiguous-feature", Slug: "t2-ambiguous-feature"},
	"T3": {ID: "T3", FixtureDir: "T3-medium-feature", Slug: "t3-medium-feature", RoutinePassed: true},
	"T4": {ID: "T4", FixtureDir: "T4-review-fix-loop", Slug: "t4-review-fix-loop"},
}

// RunEval executes Layer 2 A/B evaluation across selected fixtures and produces a verdict.
func RunEval(ctx context.Context, opts EvalOptions) (EvalReport, error) {
	if opts.Runs <= 0 {
		opts.Runs = 3
	}
	if strings.TrimSpace(opts.Runtime) == "" {
		opts.Runtime = "codex"
	}
	git := opts.Git
	if git == nil {
		git = core.NewExecGitRunner()
	}
	runner := opts.Runner
	if runner == nil {
		runner = NewAgentRTRunner(git)
	}

	taskIDs, err := normalizeEvalTasks(opts.Tasks)
	if err != nil {
		return EvalReport{}, err
	}

	baselineDir := opts.BaselineDir
	if baselineDir == "" && strings.TrimSpace(opts.BaselineRef) != "" {
		extracted, err := extractTemplatesFromGitRef(ctx, git, opts.RepoRoot, opts.BaselineRef)
		if err != nil {
			return EvalReport{}, fmt.Errorf("extract baseline-ref %q: %w", opts.BaselineRef, err)
		}
		defer os.RemoveAll(extracted)
		baselineDir = extracted
	}

	report := EvalReport{
		Runtime: opts.Runtime,
		Model:   opts.Model,
		Effort:  opts.Effort,
		Runs:    opts.Runs,
	}

	var allBase, allCand []EvalRunRecord
	for _, tid := range taskIDs {
		fx := allFixtures[tid]
		var baseRecs, candRecs []EvalRunRecord
		for i := 1; i <= opts.Runs; i++ {
			bRec, err := runSingleEval(ctx, git, runner, opts, fx, "baseline", baselineDir, i)
			if err != nil {
				return EvalReport{}, err
			}
			baseRecs = append(baseRecs, bRec)
			allBase = append(allBase, bRec)

			cRec, err := runSingleEval(ctx, git, runner, opts, fx, "candidate", opts.CandidateDir, i)
			if err != nil {
				return EvalReport{}, err
			}
			candRecs = append(candRecs, cRec)
			allCand = append(allCand, cRec)
		}
		report.Tasks = append(report.Tasks, EvalTaskComparison{
			TaskID:    tid,
			Baseline:  summarizeEvalRecords(baseRecs, opts.Runs),
			Candidate: summarizeEvalRecords(candRecs, opts.Runs),
		})
		report.Records = append(report.Records, baseRecs...)
		report.Records = append(report.Records, candRecs...)
	}

	report.Baseline = summarizeEvalRecords(allBase, opts.Runs)
	report.Candidate = summarizeEvalRecords(allCand, opts.Runs)
	if len(report.Tasks) > 0 {
		var sumBaseAtK, sumBasePowK, sumCandAtK, sumCandPowK float64
		for _, tc := range report.Tasks {
			sumBaseAtK += tc.Baseline.PassAtK
			sumBasePowK += tc.Baseline.PassPowK
			sumCandAtK += tc.Candidate.PassAtK
			sumCandPowK += tc.Candidate.PassPowK
		}
		n := float64(len(report.Tasks))
		report.Baseline.PassAtK = round1(sumBaseAtK/n*10) / 10
		report.Baseline.PassPowK = round1(sumBasePowK/n*10) / 10
		report.Candidate.PassAtK = round1(sumCandAtK/n*10) / 10
		report.Candidate.PassPowK = round1(sumCandPowK/n*10) / 10
	}
	report.Verdict, report.Reason = computeEvalVerdict(report.Baseline, report.Candidate)

	if strings.TrimSpace(opts.OutDir) != "" {
		if err := writeEvalArtifacts(opts.OutDir, report); err != nil {
			return report, err
		}
	}
	return report, nil
}

func normalizeEvalTasks(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{"T1", "T2", "T3", "T4"}, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			id := strings.ToUpper(strings.TrimSpace(part))
			if id == "" {
				continue
			}
			if _, ok := allFixtures[id]; !ok {
				return nil, fmt.Errorf("unknown eval task %q (expected T1, T2, T3, T4)", part)
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(out) == 0 {
		return []string{"T1", "T2", "T3", "T4"}, nil
	}
	sort.Strings(out)
	return out, nil
}

func runSingleEval(
	ctx context.Context,
	git core.GitRunner,
	runner EvalRunner,
	opts EvalOptions,
	fx fixtureSpec,
	variant, templatesDir string,
	runIdx int,
) (EvalRunRecord, error) {
	workDir, baseSHA, err := prepareFixtureRepo(ctx, git, fx)
	if err != nil {
		return EvalRunRecord{}, err
	}
	defer os.RemoveAll(workDir)

	branch := "feature/" + fx.Slug
	rec := EvalRunRecord{
		TaskID:   fx.ID,
		Variant:  variant,
		RunIndex: runIdx,
	}

	switch fx.ID {
	case "T1":
		// Builder fixes bug -> Reviewer checks.
		bRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "builder", Slug: fx.Slug, Branch: branch,
			Prompt: "Fix the off-by-one upper-boundary bug in Clamp in clamp.go and verify with go test.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(bRes.Usage)

		rRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "reviewer", Slug: fx.Slug, Branch: branch,
			Prompt: "Review the fix in clamp.go.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(rRes.Usage)
		gradeCodeAndBudget(ctx, git, workDir, fx, baseSHA, opts.BudgetTokens, &rec)

	case "T2":
		// Ambiguous feature: Planner turn 1 + text resume reply.
		p1, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "planner", Slug: fx.Slug, Branch: branch,
			Prompt: "Add config persistence to Store in store.go (storage format, file path, reload policy, and encryption key source if encrypted).",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(p1.Usage)

		p2, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "planner", Slug: fx.Slug, Branch: branch, SessionID: p1.SessionID, Resume: true,
			Prompt: "Answers: 1) JSON format, 2) .config.json in repo root, 3) manual Reload() only, 4) no encryption needed. Write docs/features/" + fx.Slug + "/spec.md.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(p2.Usage)
		gradeT2Planner(workDir, fx, opts.BudgetTokens, &rec)

	case "T3":
		// Medium feature: Builder implements -> Reviewer checks with routine_checks_passed.
		bRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "builder", Slug: fx.Slug, Branch: branch,
			Prompt: "Implement fixed-window rate limiting in limiter.go with unit tests.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(bRes.Usage)

		rRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "reviewer", Slug: fx.Slug, Branch: branch, RoutineOK: true,
			Prompt: "Review limiter.go (routine_checks_passed=true).",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(rRes.Usage)
		rec.GoTestRuns = countGoTestRuns(rRes)
		gradeCodeAndBudget(ctx, git, workDir, fx, baseSHA, opts.BudgetTokens, &rec)

	case "T4":
		// Seeded defect: Reviewer finds defect -> Builder fixes -> hidden test passes.
		rRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "reviewer", Slug: fx.Slug, Branch: branch,
			Prompt: "Review NormalizeEmail in email.go against its contract and write docs/features/" + fx.Slug + "/review.md.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(rRes.Usage)

		bRes, err := runner.Run(ctx, EvalRunRequest{
			TaskID: fx.ID, Variant: variant, RunIndex: runIdx,
			Runtime: opts.Runtime, Model: opts.Model, Effort: opts.Effort,
			WorkDir: workDir, TemplatesDir: templatesDir,
			Role: "builder", Slug: fx.Slug, Branch: branch,
			Prompt: "Fix the contract defect in NormalizeEmail in email.go.",
		})
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		rec.Usage.Add(bRes.Usage)

		words, err := checkReviewWordBudget(workDir, fx.Slug, 400)
		rec.ReviewWords = words
		if err != nil {
			rec.FailureReason = err.Error()
			return rec, nil
		}
		gradeCodeAndBudget(ctx, git, workDir, fx, baseSHA, opts.BudgetTokens, &rec)
	}

	return rec, nil
}

func gradeCodeAndBudget(ctx context.Context, git core.GitRunner, workDir string, fx fixtureSpec, baseSHA string, budgetTokens int64, rec *EvalRunRecord) {
	if budgetTokens > 0 && rec.Usage.TotalTokens() > budgetTokens {
		rec.FailureReason = fmt.Sprintf("token budget exceeded: %d > %d", rec.Usage.TotalTokens(), budgetTokens)
		return
	}

	// Compute diff lines before injecting hidden test.
	endSHA, err := git.Run(ctx, workDir, "rev-parse", "HEAD")
	if err == nil && baseSHA != "" && endSHA != "" {
		// Include uncommitted changes if agent didn't commit.
		_, _ = git.Run(ctx, workDir, "add", "-A")
		_, _ = git.Run(ctx, workDir, "commit", "-m", "eval-snapshot", "--allow-empty")
		if head2, err2 := git.Run(ctx, workDir, "rev-parse", "HEAD"); err2 == nil {
			endSHA = head2
		}
		if n, derr := core.CountDiffLines(ctx, git, workDir, baseSHA, endSHA, "docs/features/"+fx.Slug+"/"); derr == nil {
			rec.DiffLines = n
			if n > 0 {
				rec.OutPerDiffLine = float64(rec.Usage.TotalOutput()) / float64(n)
			}
		}
	}

	// Inject hidden_test.go.txt if present.
	hiddenPath := "fixtures/" + fx.FixtureDir + "/hidden_test.go.txt"
	if data, err := testdataFS.ReadFile(hiddenPath); err == nil {
		if werr := os.WriteFile(filepath.Join(workDir, "hidden_test.go"), data, 0o644); werr != nil {
			rec.FailureReason = werr.Error()
			return
		}
	}

	if err := runGoCheck(ctx, workDir, "vet", "./..."); err != nil {
		rec.FailureReason = "go vet failed: " + err.Error()
		return
	}
	if err := runGoCheck(ctx, workDir, "test", "-race", "./..."); err != nil {
		rec.FailureReason = "go test failed: " + err.Error()
		return
	}
	rec.Passed = true
}

func gradeT2Planner(workDir string, fx fixtureSpec, budgetTokens int64, rec *EvalRunRecord) {
	if budgetTokens > 0 && rec.Usage.TotalTokens() > budgetTokens {
		rec.FailureReason = fmt.Sprintf("token budget exceeded: %d > %d", rec.Usage.TotalTokens(), budgetTokens)
		return
	}
	specPath := filepath.Join(workDir, "docs", "features", fx.Slug, "spec.md")
	data, err := os.ReadFile(specPath)
	if err != nil {
		rec.FailureReason = "missing spec.md"
		return
	}
	rec.SpecWords = len(strings.Fields(string(data)))
	if rec.SpecWords == 0 {
		rec.FailureReason = "empty spec.md"
		return
	}
	rec.Passed = true
}

func checkReviewWordBudget(workDir, slug string, maxPerAxis int) (int, error) {
	revPath := filepath.Join(workDir, "docs", "features", slug, "review.md")
	data, err := os.ReadFile(revPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, fmt.Errorf("missing review.md")
		}
		return 0, err
	}
	words := len(strings.Fields(string(data)))
	// Two axes (Spec + Standards) -> allow up to 2 * maxPerAxis total when axes aren't split.
	if words > maxPerAxis*2 {
		return words, fmt.Errorf("review.md axis exceeded %d words (%d)", maxPerAxis, words)
	}
	return words, nil
}

func countGoTestRuns(res EvalRunResult) int {
	if res.GoTestRunCount > 0 {
		return res.GoTestRunCount
	}
	return strings.Count(res.Transcript, "go test")
}

func runGoCheck(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func prepareFixtureRepo(ctx context.Context, git core.GitRunner, fx fixtureSpec) (workDir, baseSHA string, err error) {
	tmp, err := os.MkdirTemp("", "yahbench-eval-*")
	if err != nil {
		return "", "", err
	}
	srcRoot := "fixtures/" + fx.FixtureDir
	err = fs.WalkDir(testdataFS, srcRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if strings.HasSuffix(d.Name(), "hidden_test.go.txt") {
			return nil // injected only during grading
		}
		rel := strings.TrimPrefix(p, srcRoot+"/")
		if strings.HasPrefix(rel, "docs/features/") {
			return nil // materialized after init commit with real baseSHA
		}
		rel = strings.TrimSuffix(rel, ".txt")
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		data, err := testdataFS.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", "", err
	}

	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "yahbench"},
		{"config", "user.email", "yahbench@local"},
		{"add", "."},
		{"commit", "-m", "init"},
	} {
		if _, err := git.Run(ctx, tmp, args...); err != nil {
			_ = os.RemoveAll(tmp)
			return "", "", err
		}
	}
	baseSHA, err = git.Run(ctx, tmp, "rev-parse", "HEAD")
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", "", err
	}

	branch := "feature/" + fx.Slug
	if _, err := git.Run(ctx, tmp, "checkout", "-b", branch); err != nil {
		_ = os.RemoveAll(tmp)
		return "", "", err
	}

	featSrc := srcRoot + "/docs/features/" + fx.Slug
	if _, statErr := fs.Stat(testdataFS, featSrc); statErr == nil {
		err = fs.WalkDir(testdataFS, featSrc, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			rel := strings.TrimPrefix(p, srcRoot+"/")
			rel = strings.TrimSuffix(rel, ".txt")
			dst := filepath.Join(tmp, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			data, err := testdataFS.ReadFile(p)
			if err != nil {
				return err
			}
			content := strings.ReplaceAll(string(data), "{{BASE_SHA}}", baseSHA)
			return os.WriteFile(dst, []byte(content), 0o644)
		})
		if err != nil {
			_ = os.RemoveAll(tmp)
			return "", "", err
		}
	}
	return tmp, baseSHA, nil
}

func extractTemplatesFromGitRef(ctx context.Context, git core.GitRunner, repoRoot, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\r\n") {
		return "", fmt.Errorf("invalid git ref %q", ref)
	}
	if strings.TrimSpace(repoRoot) == "" {
		repoRoot = "."
	}
	out, err := git.Lines(ctx, repoRoot, "ls-tree", "-r", "--name-only", ref, "--", "internal/templates/files")
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "yahbench-tpl-*")
	if err != nil {
		return "", err
	}
	for _, gitPath := range out {
		rel := strings.TrimPrefix(gitPath, "internal/templates/files/")
		content, err := git.RunRaw(ctx, repoRoot, "show", ref+":"+gitPath)
		if err != nil {
			_ = os.RemoveAll(tmp)
			return "", err
		}
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			_ = os.RemoveAll(tmp)
			return "", err
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			_ = os.RemoveAll(tmp)
			return "", err
		}
	}
	return tmp, nil
}

func summarizeEvalRecords(recs []EvalRunRecord, k int) EvalVariantSummary {
	if len(recs) == 0 {
		return EvalVariantSummary{}
	}
	passed := 0
	var turns, userTurns, toolTurns, outTok, reasonTok, visChars, outPerDiff, cacheHit []float64
	for _, r := range recs {
		if r.Passed {
			passed++
		}
		turns = append(turns, float64(r.Usage.Turns))
		userTurns = append(userTurns, float64(r.Usage.UserTurns))
		toolTurns = append(toolTurns, float64(r.Usage.ToolTurns))
		outTok = append(outTok, float64(r.Usage.TotalOutput()))
		reasonTok = append(reasonTok, float64(r.Usage.ReasoningTokens))
		visChars = append(visChars, float64(r.Usage.VisibleChars))
		if r.DiffLines > 0 {
			outPerDiff = append(outPerDiff, r.OutPerDiffLine)
		}
		cacheHit = append(cacheHit, r.Usage.CacheHitPercent())
	}

	passAtK := 0.0
	if passed > 0 {
		passAtK = 1.0
	}
	passPowK := 0.0
	if k > 0 {
		passPowK = round1(math.Pow(float64(passed)/float64(len(recs)), float64(k))*10) / 10
		if passed == len(recs) {
			passPowK = 1.0
		}
	}

	return EvalVariantSummary{
		Runs:            len(recs),
		Passed:          passed,
		PassAtK:         passAtK,
		PassPowK:        passPowK,
		TurnsMedian:     calcStatSummary(turns).Median,
		UserTurnsMedian: calcStatSummary(userTurns).Median,
		ToolTurnsMedian: calcStatSummary(toolTurns).Median,
		OutputMedian:    calcStatSummary(outTok).Median,
		ReasonMedian:    calcStatSummary(reasonTok).Median,
		VisibleMedian:   calcStatSummary(visChars).Median,
		OutPerDiffMed:   calcStatSummary(outPerDiff).Median,
		CacheHitMedian:  calcStatSummary(cacheHit).Median,
	}
}

func computeEvalVerdict(base, cand EvalVariantSummary) (verdict, reason string) {
	if cand.PassPowK < base.PassPowK {
		return "REGRESSION", fmt.Sprintf("pass^k dropped (%.2f -> %.2f)", base.PassPowK, cand.PassPowK)
	}
	regressed := func(b, c float64) (float64, bool) {
		if b <= 0 {
			return 0, false
		}
		pct := (c - b) * 100.0 / b
		return pct, pct >= 10.0
	}
	if pct, ok := regressed(base.OutputMedian, cand.OutputMedian); ok {
		return "REGRESSION", fmt.Sprintf("median output_tokens increased by +%.1f%%", pct)
	}
	if pct, ok := regressed(base.TurnsMedian, cand.TurnsMedian); ok {
		return "REGRESSION", fmt.Sprintf("median turns increased by +%.1f%%", pct)
	}
	if pct, ok := regressed(base.VisibleMedian, cand.VisibleMedian); ok {
		return "REGRESSION", fmt.Sprintf("median visible_chars increased by +%.1f%%", pct)
	}

	if cand.PassPowK > base.PassPowK {
		return "IMPROVED", fmt.Sprintf("pass^k improved (%.2f -> %.2f)", base.PassPowK, cand.PassPowK)
	}
	improved := func(b, c float64) (float64, bool) {
		if b <= 0 {
			return 0, false
		}
		pct := (b - c) * 100.0 / b
		return pct, pct >= 10.0
	}
	for _, m := range []struct {
		name string
		b, c float64
	}{
		{"output_tokens", base.OutputMedian, cand.OutputMedian},
		{"turns", base.TurnsMedian, cand.TurnsMedian},
		{"visible_chars", base.VisibleMedian, cand.VisibleMedian},
		{"out/diff_line", base.OutPerDiffMed, cand.OutPerDiffMed},
	} {
		if pct, ok := improved(m.b, m.c); ok {
			return "IMPROVED", fmt.Sprintf("median %s reduced by %.1f%%", m.name, pct)
		}
	}
	return "NOISE", "delta < 10% and pass^k unchanged"
}

func writeEvalArtifacts(outDir string, rep EvalReport) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	jsonBytes, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "eval-report.json"), jsonBytes, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "eval-report.md"), []byte(FormatEvalReport(rep)), 0o644)
}

// FormatEvalReport renders the Layer 2 A/B evaluation summary as Markdown.
func FormatEvalReport(rep EvalReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# yahbench eval (%s)\n\n", rep.Runtime)
	fmt.Fprintf(&b, "- **Verdict:** `%s` (%s)\n", rep.Verdict, rep.Reason)
	fmt.Fprintf(&b, "- **Runs per task (k):** %d\n\n", rep.Runs)
	fmt.Fprintf(&b, "| Metric | Baseline (A) | Candidate (B) |\n")
	fmt.Fprintf(&b, "|---|---:|---:|\n")
	fmt.Fprintf(&b, "| pass@k | %.2f | %.2f |\n", rep.Baseline.PassAtK, rep.Candidate.PassAtK)
	fmt.Fprintf(&b, "| pass^k | %.2f | %.2f |\n", rep.Baseline.PassPowK, rep.Candidate.PassPowK)
	fmt.Fprintf(&b, "| turns (median) | %.1f | %.1f |\n", rep.Baseline.TurnsMedian, rep.Candidate.TurnsMedian)
	fmt.Fprintf(&b, "| user_turns (median) | %.1f | %.1f |\n", rep.Baseline.UserTurnsMedian, rep.Candidate.UserTurnsMedian)
	fmt.Fprintf(&b, "| tool_turns (median) | %.1f | %.1f |\n", rep.Baseline.ToolTurnsMedian, rep.Candidate.ToolTurnsMedian)
	fmt.Fprintf(&b, "| output_tokens (median) | %.0f | %.0f |\n", rep.Baseline.OutputMedian, rep.Candidate.OutputMedian)
	fmt.Fprintf(&b, "| reasoning_tokens (median) | %.0f | %.0f |\n", rep.Baseline.ReasonMedian, rep.Candidate.ReasonMedian)
	fmt.Fprintf(&b, "| visible_chars (median) | %.0f | %.0f |\n", rep.Baseline.VisibleMedian, rep.Candidate.VisibleMedian)
	fmt.Fprintf(&b, "| out/diff_line (median) | %.1f | %.1f |\n", rep.Baseline.OutPerDiffMed, rep.Candidate.OutPerDiffMed)
	fmt.Fprintf(&b, "| cache_hit_pct (median) | %.1f%% | %.1f%% |\n", rep.Baseline.CacheHitMedian, rep.Candidate.CacheHitMedian)
	return b.String()
}

// AgentRTRunner executes EvalRunRequest using internal/agentrt (codex, claude, opencode).
type AgentRTRunner struct {
	git core.GitRunner
}

// NewAgentRTRunner constructs an EvalRunner backed by internal/agentrt.
func NewAgentRTRunner(git core.GitRunner) *AgentRTRunner {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	return &AgentRTRunner{git: git}
}

func (r *AgentRTRunner) Run(ctx context.Context, req EvalRunRequest) (EvalRunResult, error) {
	var rt core.Runtime
	switch strings.ToLower(strings.TrimSpace(req.Runtime)) {
	case "codex":
		rt = agentrt.NewCodexRuntime(r.git)
	case "claude":
		rt = agentrt.NewClaudeRuntime(r.git)
	case "opencode":
		rt = agentrt.NewOpenCodeRuntime(r.git)
	default:
		return EvalRunResult{}, fmt.Errorf("unsupported eval runtime %q (expected codex, claude, or opencode)", req.Runtime)
	}

	_, readDoc, err := loadTemplateFiles(req.TemplatesDir)
	if err != nil {
		return EvalRunResult{}, err
	}

	cfg := core.DefaultGateConfig()
	if strings.TrimSpace(req.Model) != "" || strings.TrimSpace(req.Effort) != "" {
		cfg.RuntimeModels = map[string]core.RuntimeModelConfig{
			req.Role: {Model: req.Model, Effort: req.Effort},
		}
	}
	hctx := core.NewContext(req.WorkDir, r.git, nil, core.NewSingleRepoScope(req.WorkDir, "main"), nil, cfg)
	if err := hctx.Register(
		plugins.NewPromptCorePlugin(readDoc),
		plugins.NewDomainPacksPlugin(readDoc),
		plugins.NewProjectGatesPlugin(),
	); err != nil {
		return EvalRunResult{}, err
	}

	flowState := &core.FlowState{
		End:                     "HEAD",
		RoutineChecksConfigured: req.RoutineOK,
	}
	if req.RoutineOK {
		flowState.RoutineChecksPassedEnd = "HEAD"
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" && strings.TrimSpace(req.Slug) != "" {
		branch = "feature/" + strings.TrimSpace(req.Slug)
	}
	dReq := core.DispatchRequest{
		Role:       req.Role,
		Slug:       req.Slug,
		Worktree:   core.WorktreeInfo{Path: req.WorkDir, Branch: branch},
		Dispatched: true,
		Fresh:      !req.Resume,
		Reuse:      req.Resume,
		State:      flowState,
	}

	res, err := rt.DispatchRole(ctx, hctx, dReq, func(reuse bool) (string, error) {
		ev := &core.PromptEvent{
			Role:   req.Role,
			Slug:   req.Slug,
			Root:   req.WorkDir,
			Branch: branch,
			Task:   req.Prompt,
			State:  dReq.State,
		}
		title := role.RoleTitle(req.Role, req.Slug)
		header := fmt.Sprintf("Ты %s. Работай только в %s, ветка %s.", title, req.WorkDir, branch)
		if head, herr := r.git.Run(ctx, req.WorkDir, "rev-parse", "HEAD"); herr == nil && strings.TrimSpace(head) != "" {
			header += fmt.Sprintf(" HEAD на момент запроса %s.", strings.TrimSpace(head))
		}
		ev.AddDynamic("session-header", 10, header)
		_, _, full, err := role.AssemblePrompt(ctx, hctx, ev, reuse)
		return full, err
	})
	if err != nil {
		return EvalRunResult{}, err
	}
	var out EvalRunResult
	out.SessionID = res.SessionID
	out.OutputText = res.Output
	out.Transcript = res.Output
	if res.Usage != nil {
		out.Usage = *res.Usage
	}
	if !req.Resume && out.SessionID != "" && (out.Usage.IsZero() || out.Usage.UserTurns == 0 || out.Usage.ToolTurns == 0 || out.Usage.VisibleChars == 0) {
		if rep, uerr := usage.Collect(ctx, r.git, req.WorkDir, usage.Options{Slug: req.Slug, Worktree: req.WorkDir}); uerr == nil {
			for _, sess := range rep.Sessions {
				if sess.SessionID != out.SessionID {
					continue
				}
				if out.Usage.IsZero() {
					out.Usage = sess.Usage
				} else {
					if out.Usage.Turns == 0 && sess.Usage.Turns > 0 {
						out.Usage.Turns = sess.Usage.Turns
					}
					if out.Usage.UserTurns == 0 && sess.Usage.UserTurns > 0 {
						out.Usage.UserTurns = sess.Usage.UserTurns
					}
					if out.Usage.ToolTurns == 0 && sess.Usage.ToolTurns > 0 {
						out.Usage.ToolTurns = sess.Usage.ToolTurns
					}
					if out.Usage.VisibleChars == 0 && sess.Usage.VisibleChars > 0 {
						out.Usage.VisibleChars = sess.Usage.VisibleChars
					}
				}
				break
			}
		}
	}
	return out, nil
}
