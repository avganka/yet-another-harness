package bench

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/templates"
	"yah/internal/usage"
)

func TestCheckBuiltinTemplatesAndStrict(t *testing.T) {
	ctx := context.Background()
	res, err := Check(ctx, CheckOptions{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.Passed || res.Errors != 0 {
		t.Fatalf("expected non-strict Check to pass with 0 errors, got %+v", res)
	}
	if res.Warnings == 0 {
		t.Fatalf("expected S5/S6 baseline warnings on current templates, got 0")
	}

	strictRes, err := Check(ctx, CheckOptions{Strict: true})
	if err != nil {
		t.Fatalf("Check(strict): %v", err)
	}
	if strictRes.Passed {
		t.Fatalf("expected strict Check to fail when warnings exist")
	}
}

func TestCheckNegativeCanaries(t *testing.T) {
	ctx := context.Background()

	// Copy embedded templates into a temp dir so we can mutate them for canary tests.
	tplDir := t.TempDir()
	files, err := templates.Files(true)
	if err != nil {
		t.Fatal(err)
	}
	for rel, data := range files {
		dst := filepath.Join(tplDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. S3 canary: leak <slug> or PromptStatic budget (S1) + S4 reference leak + S7 slop.
	refContent := "This is a unique reference line exceeding sixty characters for leak detection in S4 checks."
	refPath := filepath.Join(tplDir, ".agents", "skills", "demo", "references", "guide.md")
	if err := os.MkdirAll(filepath.Dir(refPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refPath, []byte(refContent+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	builderPath := filepath.Join(tplDir, "docs", "agent-workflow", "role-builder.md")
	origBuilder, err := os.ReadFile(builderPath)
	if err != nil {
		t.Fatal(err)
	}
	mutated := string(origBuilder) + "\nbench-sample-slug\n" + refContent + "\nElevate your workflow!\n" + strings.Repeat("padding ", 500)
	if err := os.WriteFile(builderPath, []byte(mutated), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. S8 canary: metrics regression > 10%.
	metricsPath := filepath.Join(t.TempDir(), "yah-metrics.jsonl")
	row1, _ := json.Marshal(map[string]any{
		"ts": 1700000000, "slug": "t1", "event": "merged", "yah_version": "v0.4.0", "diff_lines": 100,
		"usage": usage.MetricsSnapshot{TokenUsage: core.TokenUsage{Turns: 10, OutputTokens: 1000, VisibleChars: 500}, TotalTokens: 1000},
	})
	row2, _ := json.Marshal(map[string]any{
		"ts": 1700001000, "slug": "t2", "event": "merged", "yah_version": "v0.4.1", "diff_lines": 100,
		"usage": usage.MetricsSnapshot{TokenUsage: core.TokenUsage{Turns: 15, OutputTokens: 1500, VisibleChars: 800}, TotalTokens: 1500},
	})
	if err := os.WriteFile(metricsPath, append(append(row1, '\n'), append(row2, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Check(ctx, CheckOptions{
		TemplatesDir: tplDir,
		MetricsPath:  metricsPath,
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if res.Passed {
		t.Fatalf("expected canary Check to fail, got passed=true")
	}

	seenRules := map[string]bool{}
	for _, f := range res.Findings {
		seenRules[f.Rule] = true
	}
	for _, want := range []string{"S1", "S3", "S4", "S7", "S8"} {
		if !seenRules[want] {
			t.Errorf("expected finding for rule %s, got findings: %+v", want, res.Findings)
		}
	}
}

func TestReportDeduplicationFilterAndStats(t *testing.T) {
	metricsPath := filepath.Join(t.TempDir(), "yah-metrics.jsonl")
	mkRow := func(ts int64, slug, event, ver, target string, diff, fixes, turns, userT int, out, vis int64, cachePct float64) []byte {
		b, _ := json.Marshal(map[string]any{
			"ts": ts, "slug": slug, "event": event, "yah_version": ver, "target_branch": target,
			"diff_lines": diff, "fixes": fixes,
			"usage": usage.MetricsSnapshot{
				TokenUsage: core.TokenUsage{
					Turns: turns, UserTurns: userT, OutputTokens: out, VisibleChars: vis,
				},
				TotalTokens: out + 1000,
				CacheHitPct: cachePct,
				ByRole: map[string]core.TokenUsage{
					"planner": {Turns: userT + 1},
				},
			},
		})
		return b
	}

	lines := [][]byte{
		// Slug "a" has older accepted and newer merged -> must deduplicate to merged!
		mkRow(1700000000, "a", "accepted", "v0.4.0", "main", 50, 0, 10, 2, 500, 200, 80.0),
		mkRow(1700000100, "a", "merged", "v0.4.0", "main", 50, 1, 12, 2, 600, 300, 85.0),
		mkRow(1700000200, "b", "merged", "v0.4.0", "main", 100, 0, 20, 4, 1000, 500, 90.0),
		// Different version + different target (verify SemVer ordering v0.9.0 < v0.10.0)
		mkRow(1700000300, "c", "merged", "v0.10.0", "main", 100, 0, 8, 1, 400, 150, 92.0),
		mkRow(1600000000, "old", "merged", "v0.3.0", "develop", 10, 0, 5, 1, 100, 50, 50.0),
	}
	var raw []byte
	for _, l := range lines {
		raw = append(raw, l...)
		raw = append(raw, '\n')
	}
	if err := os.WriteFile(metricsPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Report(ReportOptions{
		MetricsPath: metricsPath,
		Since:       "2023-11-14", // filters out "old" (ts 1600000000)
		Target:      "main",
		Versions:    []string{"v0.4.0,v0.10.0"},
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if rep.TotalTasks != 3 || len(rep.Versions) != 2 {
		t.Fatalf("unexpected report totals: %+v", rep)
	}
	v40 := rep.Versions[0]
	if v40.Version != "v0.4.0" || v40.Tasks != 2 || rep.Versions[1].Version != "v0.10.0" {
		t.Fatalf("unexpected version ordering: %+v", rep.Versions)
	}
	// Turns for v0.4.0: [12, 20] -> median 16.0, p90 = 12 + 0.9*8 = 19.2
	if v40.Turns.Median != 16.0 || v40.Turns.P90 != 19.2 {
		t.Errorf("v0.4.0 Turns = %+v, want median=16.0 p90=19.2", v40.Turns)
	}
	if v40.FixesRate != 50.0 {
		t.Errorf("v0.4.0 FixesRate = %.1f, want 50.0", v40.FixesRate)
	}

	out := FormatReportResult(rep)
	if !strings.Contains(out, "v0.4.0") || !strings.Contains(out, "v0.10.0") {
		t.Errorf("unexpected FormatReportResult:\n%s", out)
	}
}

type fakeEvalRunner struct {
	candidateOutTokens int64
	candidateFailT1    bool
}

func (f *fakeEvalRunner) Run(_ context.Context, req EvalRunRequest) (EvalRunResult, error) {
	outTok := int64(200)
	if req.Variant == "candidate" && f.candidateOutTokens > 0 {
		outTok = f.candidateOutTokens
	}
	res := EvalRunResult{
		SessionID: "fake-" + req.TaskID + "-" + req.Role,
		Usage: core.TokenUsage{
			InputTokens:     100,
			CacheReadTokens: 900,
			OutputTokens:    outTok,
			Turns:           2,
			UserTurns:       1,
			ToolTurns:       1,
			VisibleChars:    50,
		},
	}

	switch req.TaskID {
	case "T1":
		if req.Role == "builder" {
			if req.Variant == "candidate" && f.candidateFailT1 {
				return res, nil // leave bug unfixed
			}
			code := "package bugfix\n\nfunc Clamp(v, minVal, maxVal int) int {\n\tif v < minVal {\n\t\treturn minVal\n\t}\n\tif v > maxVal {\n\t\treturn maxVal\n\t}\n\treturn v\n}\n"
			if err := os.WriteFile(filepath.Join(req.WorkDir, "clamp.go"), []byte(code), 0o644); err != nil {
				return EvalRunResult{}, err
			}
		}
	case "T2":
		if req.Role == "planner" && req.Resume {
			specPath := filepath.Join(req.WorkDir, "docs", "features", req.Slug, "spec.md")
			if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
				return EvalRunResult{}, err
			}
			if err := os.WriteFile(specPath, []byte("# Spec\n\nJSON config store.\n"), 0o644); err != nil {
				return EvalRunResult{}, err
			}
		}
	case "T3":
		if req.Role == "builder" {
			code := `package ratelimit

import "time"

type Limiter struct {
	Limit  int
	Window time.Duration
	counts map[string]int
	winStart map[string]time.Time
}

func (l *Limiter) Allow(key string, now time.Time) bool {
	if l.counts == nil {
		l.counts = map[string]int{}
		l.winStart = map[string]time.Time{}
	}
	start, ok := l.winStart[key]
	if !ok || now.Sub(start) >= l.Window {
		l.winStart[key] = now
		l.counts[key] = 0
	}
	if l.counts[key] >= l.Limit {
		return false
	}
	l.counts[key]++
	return true
}
`
			if err := os.WriteFile(filepath.Join(req.WorkDir, "limiter.go"), []byte(code), 0o644); err != nil {
				return EvalRunResult{}, err
			}
		}
		if req.Role == "reviewer" {
			res.Transcript = "go test ./..."
		}
	case "T4":
		if req.Role == "reviewer" {
			revPath := filepath.Join(req.WorkDir, "docs", "features", req.Slug, "review.md")
			if err := os.MkdirAll(filepath.Dir(revPath), 0o755); err != nil {
				return EvalRunResult{}, err
			}
			if err := os.WriteFile(revPath, []byte("# Review\n\nMissing @ check.\n"), 0o644); err != nil {
				return EvalRunResult{}, err
			}
		}
		if req.Role == "builder" {
			code := `package auth

import "strings"

func NormalizeEmail(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	at := strings.IndexByte(s, '@')
	if at <= 0 || at >= len(s)-1 {
		return ""
	}
	return s
}
`
			if err := os.WriteFile(filepath.Join(req.WorkDir, "email.go"), []byte(code), 0o644); err != nil {
				return EvalRunResult{}, err
			}
		}
	}
	return res, nil
}

func TestEvalAllFixturesAndVerdicts(t *testing.T) {
	ctx := context.Background()
	outDir := t.TempDir()

	// 1. IMPROVED verdict (candidate uses 50% fewer output tokens).
	rep, err := RunEval(ctx, EvalOptions{
		Runtime:      "codex",
		Tasks:        []string{"T1", "T2", "T3", "T4"},
		Runs:         1,
		BudgetTokens: 50000,
		OutDir:       outDir,
		Runner:       &fakeEvalRunner{candidateOutTokens: 100},
	})
	if err != nil {
		t.Fatalf("RunEval: %v", err)
	}
	if rep.Verdict != "IMPROVED" {
		t.Fatalf("Verdict = %q (%s), want IMPROVED", rep.Verdict, rep.Reason)
	}
	if rep.Baseline.PassPowK != 1.0 || rep.Candidate.PassPowK != 1.0 {
		t.Fatalf("expected 1.0 pass^k on all fixtures, got base=%.2f cand=%.2f", rep.Baseline.PassPowK, rep.Candidate.PassPowK)
	}
	for _, fname := range []string{"eval-report.json", "eval-report.md"} {
		if _, err := os.Stat(filepath.Join(outDir, fname)); err != nil {
			t.Errorf("missing %s: %v", fname, err)
		}
	}

	// 2. REGRESSION verdict (candidate fails T1 hidden test).
	regRep, err := RunEval(ctx, EvalOptions{
		Runtime: "codex",
		Tasks:   []string{"T1"},
		Runs:    1,
		Runner:  &fakeEvalRunner{candidateFailT1: true},
	})
	if err != nil {
		t.Fatalf("RunEval(regression): %v", err)
	}
	if regRep.Verdict != "REGRESSION" {
		t.Fatalf("Verdict = %q (%s), want REGRESSION", regRep.Verdict, regRep.Reason)
	}

	// 3. NOISE verdict (identical baseline and candidate).
	noiseRep, err := RunEval(ctx, EvalOptions{
		Runtime: "codex",
		Tasks:   []string{"T1"},
		Runs:    1,
		Runner:  &fakeEvalRunner{},
	})
	if err != nil {
		t.Fatalf("RunEval(noise): %v", err)
	}
	if noiseRep.Verdict != "NOISE" {
		t.Fatalf("Verdict = %q (%s), want NOISE", noiseRep.Verdict, noiseRep.Reason)
	}

	// 4. Reject leading '-' in baseline-ref (git flag injection defense).
	if _, err := RunEval(ctx, EvalOptions{
		Runtime:     "codex",
		BaselineRef: "--upload-pack=evil",
		Tasks:       []string{"T1"},
		Runs:        1,
		Runner:      &fakeEvalRunner{},
	}); err == nil {
		t.Fatalf("expected error for leading '-' in baseline-ref")
	}
}

func TestCompareVersionsSemVerPreRelease(t *testing.T) {
	if compareVersions("v0.4.0-rc.1", "v0.4.0-rc.2") >= 0 {
		t.Fatal("expected v0.4.0-rc.1 < v0.4.0-rc.2")
	}
	if compareVersions("v0.4.0-rc.2", "v0.4.0-rc.10") >= 0 {
		t.Fatal("expected v0.4.0-rc.2 < v0.4.0-rc.10")
	}
	if compareVersions("v0.4.0-rc.10", "v0.4.0") >= 0 {
		t.Fatal("expected v0.4.0-rc.10 < v0.4.0")
	}
	if compareVersions("v0.4.0+build.1", "v0.4.0+build.2") != 0 {
		t.Fatal("expected build metadata to be ignored in version comparison")
	}
}

func TestLoadTemplateFilesNoFallbackWhenDirSet(t *testing.T) {
	dir := t.TempDir()
	_, readDoc, err := loadTemplateFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := readDoc("docs/agent-workflow/role-builder.md"); ok {
		t.Fatal("expected missing file in explicit templatesDir not to fall back to embedded templates")
	}
}

type inspectingEvalRunner struct {
	inner      EvalRunner
	noCodeEdit bool
	seenBranch map[string]string
}

func (r *inspectingEvalRunner) Run(ctx context.Context, req EvalRunRequest) (EvalRunResult, error) {
	if r.seenBranch == nil {
		r.seenBranch = map[string]string{}
	}
	r.seenBranch[req.TaskID+":"+req.Role] = req.Branch

	git := core.NewExecGitRunner()
	curBranch, err := git.Run(ctx, req.WorkDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return EvalRunResult{}, err
	}
	wantBranch := "feature/" + req.Slug
	if curBranch != wantBranch {
		return EvalRunResult{}, os.ErrInvalid
	}

	if r.noCodeEdit {
		return EvalRunResult{SessionID: "noop-" + req.TaskID + "-" + req.Role}, nil
	}
	return r.inner.Run(ctx, req)
}

func TestEvalFixtureBranchArtifactsAndDiffLines(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// 1. Verify prepareFixtureRepo creates feature/<slug> and materializes spec.md/analysis.md with real baseSHA for T1, T3, T4, and not for T2.
	for _, tid := range []string{"T1", "T2", "T3", "T4"} {
		fx := allFixtures[tid]
		workDir, baseSHA, err := prepareFixtureRepo(ctx, git, fx)
		if err != nil {
			t.Fatalf("prepareFixtureRepo(%s): %v", tid, err)
		}
		defer os.RemoveAll(workDir)

		curBranch, err := git.Run(ctx, workDir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			t.Fatalf("%s rev-parse branch: %v", tid, err)
		}
		if curBranch != "feature/"+fx.Slug {
			t.Fatalf("%s branch = %q, want %q", tid, curBranch, "feature/"+fx.Slug)
		}
		mainSHA, err := git.Run(ctx, workDir, "rev-parse", "main")
		if err != nil || mainSHA != baseSHA {
			t.Fatalf("%s main SHA = %q (%v), want baseSHA %q", tid, mainSHA, err, baseSHA)
		}

		featDir := filepath.Join(workDir, "docs", "features", fx.Slug)
		if tid == "T2" {
			if _, err := os.Stat(featDir); !os.IsNotExist(err) {
				t.Fatalf("T2 must not pre-create %s", featDir)
			}
			continue
		}

		specBytes, err := os.ReadFile(filepath.Join(featDir, "spec.md"))
		if err != nil {
			t.Fatalf("%s read spec.md: %v", tid, err)
		}
		specStr := string(specBytes)
		if !strings.Contains(specStr, "- Ревизия — 1") || !strings.Contains(specStr, "- Состояние — согласована") {
			t.Fatalf("%s spec.md missing required revision/state:\n%s", tid, specStr)
		}

		analysisBytes, err := os.ReadFile(filepath.Join(featDir, "analysis.md"))
		if err != nil {
			t.Fatalf("%s read analysis.md: %v", tid, err)
		}
		analysisStr := string(analysisBytes)
		if strings.Contains(analysisStr, "{{BASE_SHA}}") || !strings.Contains(analysisStr, baseSHA) {
			t.Fatalf("%s analysis.md must contain baseSHA %q without placeholder:\n%s", tid, baseSHA, analysisStr)
		}
	}

	// 2. Verify RunEval passes Branch in EvalRunRequest and excludes docs/features/<slug>/ from DiffLines.
	inspector := &inspectingEvalRunner{inner: &fakeEvalRunner{}}
	rep, err := RunEval(ctx, EvalOptions{
		Runtime: "codex",
		Tasks:   []string{"T1", "T2", "T3", "T4"},
		Runs:    1,
		Runner:  inspector,
	})
	if err != nil {
		t.Fatalf("RunEval: %v", err)
	}
	for _, tid := range []string{"T1", "T2", "T3", "T4"} {
		fx := allFixtures[tid]
		want := "feature/" + fx.Slug
		for k, got := range inspector.seenBranch {
			if strings.HasPrefix(k, tid+":") && got != want {
				t.Errorf("%s Branch = %q, want %q", k, got, want)
			}
		}
	}
	for _, rec := range rep.Records {
		if rec.TaskID != "T2" && rec.DiffLines <= 0 {
			t.Errorf("%s/%s DiffLines = %d, want > 0", rec.TaskID, rec.Variant, rec.DiffLines)
		}
	}

	// 3. Verify DiffLines == 0 when no code edits are made despite docs/features/<slug>/ existing.
	noEditRep, err := RunEval(ctx, EvalOptions{
		Runtime: "codex",
		Tasks:   []string{"T1"},
		Runs:    1,
		Runner:  &inspectingEvalRunner{noCodeEdit: true},
	})
	if err != nil {
		t.Fatalf("RunEval(noCodeEdit): %v", err)
	}
	for _, rec := range noEditRep.Records {
		if rec.DiffLines != 0 {
			t.Errorf("noCodeEdit %s DiffLines = %d, want 0", rec.Variant, rec.DiffLines)
		}
	}
}
