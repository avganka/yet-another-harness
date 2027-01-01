package bench

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/plugins"
	"yah/internal/role"
	"yah/internal/slop"
	"yah/internal/templates"
)

//go:embed bench_baseline.json
var defaultBaselineJSON []byte

// Baseline holds ratchet thresholds for Layer 1 checks (S1–S8).
type Baseline struct {
	MaxPromptStaticBytes         map[string]int `json:"max_prompt_static_bytes"`
	MaxPromptStaticTokens        map[string]int `json:"max_prompt_static_tokens"`
	MaxPromptStaticWithPackBytes int            `json:"max_prompt_static_with_pack_bytes"`
	MaxRoleFileBytes             int            `json:"max_role_file_bytes"`
	MaxSkillFileBytes            int            `json:"max_skill_file_bytes"`
	SkillAllowlist               []string       `json:"skill_allowlist"`
	MaxReferenceFileBytes        int            `json:"max_reference_file_bytes"`
	SlopAllowFiles               []string       `json:"slop_allow_files"`
	BaselineVersion              string         `json:"baseline_version"`
	MaxRegressionPct             float64        `json:"max_regression_pct"`
}

// CheckOptions configures Layer 1 static checks (S1–S8).
type CheckOptions struct {
	TemplatesDir string
	BaselinePath string
	MetricsPath  string
	Strict       bool
}

// CheckFinding represents one diagnostic from Layer 1 checks.
type CheckFinding struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"` // "error" | "warn"
	Target   string `json:"target"`
	Message  string `json:"message"`
}

// CheckResult summarizes Layer 1 check outcomes.
type CheckResult struct {
	Passed   bool           `json:"passed"`
	Strict   bool           `json:"strict"`
	Errors   int            `json:"errors"`
	Warnings int            `json:"warnings"`
	Metrics  map[string]int `json:"metrics,omitempty"`
	Findings []CheckFinding `json:"findings,omitempty"`
}

// LoadBaseline loads Baseline from path, or returns the embedded default when path is empty.
func LoadBaseline(path string) (Baseline, error) {
	data := defaultBaselineJSON
	if strings.TrimSpace(path) != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return Baseline{}, err
		}
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return Baseline{}, fmt.Errorf("parse baseline: %w", err)
	}
	return b, nil
}

// Check runs deterministic Layer 1 template and prompt checks (S1–S7, plus S8 when MetricsPath is set).
func Check(ctx context.Context, opts CheckOptions) (CheckResult, error) {
	baseline, err := LoadBaseline(opts.BaselinePath)
	if err != nil {
		return CheckResult{}, err
	}
	files, readDoc, err := loadTemplateFiles(opts.TemplatesDir)
	if err != nil {
		return CheckResult{}, err
	}

	res := CheckResult{
		Strict:  opts.Strict,
		Metrics: map[string]int{},
	}
	addFinding := func(rule, sev, target, msg string) {
		res.Findings = append(res.Findings, CheckFinding{
			Rule:     rule,
			Severity: sev,
			Target:   target,
			Message:  msg,
		})
		switch sev {
		case "error":
			res.Errors++
		case "warn":
			res.Warnings++
		}
	}

	// S1, S3, S4: Assemble real PromptStatic/PromptDynamic per role and with built-in packs.
	const sampleSlug = "bench-sample-slug"
	const sampleWT = "/tmp/bench-wt-path"
	const sampleSHA = "0123456789abcdef0123456789abcdef01234567"

	// Collect reference snippets for S4 leak check.
	var refSnippets []struct {
		path    string
		snippet string
	}
	for rel, content := range files {
		if strings.Contains(rel, ".agents/skills/") && strings.Contains(rel, "/references/") && strings.HasSuffix(rel, ".md") {
			if snip := extractReferenceSnippet(string(content)); snip != "" {
				refSnippets = append(refSnippets, struct {
					path    string
					snippet string
				}{path: rel, snippet: snip})
			}
		}
	}

	roles := []string{"planner", "builder", "reviewer", "researcher"}
	for _, r := range roles {
		staticPrefix, dynamicTail, err := assembleRolePromptForCheck(ctx, readDoc, r, nil, sampleSlug, sampleWT, sampleSHA)
		if err != nil {
			addFinding("S1", "error", r, fmt.Sprintf("assemble prompt failed: %v", err))
			continue
		}
		bytesCount := len(staticPrefix)
		tokensEst := estimateTokens(staticPrefix)
		res.Metrics["prompt_static_bytes_"+r] = bytesCount
		res.Metrics["prompt_static_tokens_"+r] = tokensEst

		if maxB := baseline.MaxPromptStaticBytes[r]; maxB > 0 && bytesCount > maxB {
			addFinding("S1", "error", r, fmt.Sprintf("PromptStatic %d bytes > budget %d", bytesCount, maxB))
		}
		if maxT := baseline.MaxPromptStaticTokens[r]; maxT > 0 && tokensEst > maxT {
			addFinding("S1", "error", r, fmt.Sprintf("PromptStatic ~%d tokens > budget %d", tokensEst, maxT))
		}

		// S3: Cache-hygiene of PromptStatic.
		for _, forbidden := range []struct {
			label string
			val   string
		}{
			{"slug", sampleSlug},
			{"worktree path", sampleWT},
			{"SHA", sampleSHA},
		} {
			if strings.Contains(staticPrefix, forbidden.val) {
				addFinding("S3", "error", r, fmt.Sprintf("PromptStatic leaks interpolated %s (%q)", forbidden.label, forbidden.val))
			}
		}

		// S4: No inline leakage of references/*.md into PromptStatic or PromptDynamic.
		combined := staticPrefix + "\n" + dynamicTail
		for _, ref := range refSnippets {
			if strings.Contains(combined, ref.snippet) {
				addFinding("S4", "error", r, fmt.Sprintf("reference %s leaked inline into prompt", ref.path))
			}
		}

		// S1 with each built-in domain pack.
		for _, pack := range core.BuiltinPacks {
			sp, _, perr := assembleRolePromptForCheck(ctx, readDoc, r, []string{pack}, sampleSlug, sampleWT, sampleSHA)
			if perr != nil {
				addFinding("S1", "error", r+"+"+pack, fmt.Sprintf("assemble prompt with pack failed: %v", perr))
				continue
			}
			res.Metrics["prompt_static_bytes_"+r+"_"+pack] = len(sp)
			if baseline.MaxPromptStaticWithPackBytes > 0 && len(sp) > baseline.MaxPromptStaticWithPackBytes {
				addFinding("S1", "error", r+"+"+pack, fmt.Sprintf("PromptStatic with pack %d bytes > budget %d", len(sp), baseline.MaxPromptStaticWithPackBytes))
			}
		}
	}

	// S2 & S7: Per-file size budgets and de-slop scan across **/*.md.
	allowSkills := map[string]bool{}
	for _, s := range baseline.SkillAllowlist {
		allowSkills[s] = true
	}
	slopRules := &slop.ProjectRules{
		DisableCategories: []string{"inline-bold-list"},
	}

	sortedPaths := make([]string, 0, len(files))
	for rel := range files {
		sortedPaths = append(sortedPaths, rel)
	}
	sort.Strings(sortedPaths)

	for _, rel := range sortedPaths {
		if !strings.HasSuffix(rel, ".md") {
			continue
		}
		data := files[rel]
		size := len(data)

		// S2: size budgets.
		switch {
		case strings.HasPrefix(rel, "docs/agent-workflow/role-"):
			if baseline.MaxRoleFileBytes > 0 && size > baseline.MaxRoleFileBytes {
				addFinding("S2", "error", rel, fmt.Sprintf("role file %d bytes > budget %d", size, baseline.MaxRoleFileBytes))
			}
		case strings.Contains(rel, ".agents/skills/") && strings.HasSuffix(rel, "/SKILL.md"):
			skillName := extractSkillName(rel)
			if !allowSkills[skillName] && baseline.MaxSkillFileBytes > 0 && size > baseline.MaxSkillFileBytes {
				addFinding("S2", "error", rel, fmt.Sprintf("skill file %d bytes > budget %d", size, baseline.MaxSkillFileBytes))
			}
		case strings.Contains(rel, ".agents/skills/") && strings.Contains(rel, "/references/"):
			if baseline.MaxReferenceFileBytes > 0 && size > baseline.MaxReferenceFileBytes {
				addFinding("S2", "error", rel, fmt.Sprintf("reference file %d bytes > budget %d", size, baseline.MaxReferenceFileBytes))
			}
		}

		// S7: slop scan (excluding files documenting cliché examples, e.g. de-slop/SKILL.md).
		slopSkipped := false
		for _, allow := range baseline.SlopAllowFiles {
			if allow != "" && strings.HasSuffix(rel, allow) {
				slopSkipped = true
				break
			}
		}
		if !slopSkipped {
			findings, serr := slop.ScanTextWithRules(string(data), slopRules)
			if serr != nil {
				addFinding("S7", "error", rel, fmt.Sprintf("slop scan failed: %v", serr))
			} else if len(findings) > 0 {
				addFinding("S7", "error", rel, fmt.Sprintf("%d slop finding(s): %s (%s)", len(findings), findings[0].Snippet, findings[0].Category))
			}
		}
	}

	// S5: Anti-conflict instruction checks (warn, error in --strict).
	checkS5Conflicts(files, addFinding)

	// S6: Anti-verbose contract in role-planner.md, role-builder.md, role-reviewer.md (warn, error in --strict).
	checkS6AntiVerbose(files, addFinding)

	// S8: Optional regression check against yah-metrics.jsonl.
	if strings.TrimSpace(opts.MetricsPath) != "" {
		if err := checkS8MetricsRegression(opts.MetricsPath, baseline, addFinding); err != nil {
			addFinding("S8", "error", opts.MetricsPath, fmt.Sprintf("metrics check failed: %v", err))
		}
	}

	res.Passed = res.Errors == 0 && (!opts.Strict || res.Warnings == 0)
	return res, nil
}

func checkS5Conflicts(files map[string][]byte, addFinding func(rule, sev, target, msg string)) {
	if pg, ok := files["docs/agent-workflow/planner-grilling.md"]; ok {
		if strings.Contains(strings.ToLower(string(pg)), "ровно один вопрос за раз") {
			addFinding("S5", "warn", "docs/agent-workflow/planner-grilling.md", "rigid 'ровно один вопрос за раз' forces extra user_turns on independent questions")
		}
	}
	if rr, ok := files["docs/agent-workflow/role-reviewer.md"]; ok {
		lower := strings.ToLower(string(rr))
		if strings.Contains(lower, "сам перепроверь команды проверок") && !strings.Contains(lower, "routine_checks") {
			addFinding("S5", "warn", "docs/agent-workflow/role-reviewer.md", "unconditional 'сам перепроверь команды проверок' without routine_checks_passed exception")
		}
	}
	if gr, ok := files["docs/agent-workflow/grilling.md"]; ok {
		hasYesAccepts := strings.Contains(strings.ToLower(string(gr)), `so "yes" accepts`)
		hasNoNudge := false
		for _, cand := range []string{"docs/agent-workflow/interview.md", "docs/agent-workflow/planner-grilling.md"} {
			if txt, ok := files[cand]; ok {
				l := strings.ToLower(string(txt))
				if strings.Contains(l, "без подталкивания к «да»") || strings.Contains(l, "без подталкивания к формальному согласию") {
					hasNoNudge = true
					break
				}
			}
		}
		if hasYesAccepts && hasNoNudge {
			addFinding("S5", "warn", "docs/agent-workflow/grilling.md", `conflicting guidance: grilling.md says 'so "yes" accepts' while planner-grilling/interview forbids nudging toward 'yes'`)
		}
	}
}

func checkS6AntiVerbose(files map[string][]byte, addFinding func(rule, sev, target, msg string)) {
	for _, rel := range []string{
		"docs/agent-workflow/role-planner.md",
		"docs/agent-workflow/role-builder.md",
		"docs/agent-workflow/role-reviewer.md",
	} {
		data, ok := files[rel]
		if !ok {
			addFinding("S6", "warn", rel, "role template file missing")
			continue
		}
		lower := strings.ToLower(string(data))
		if !strings.Contains(lower, "не пересказывай") &&
			!strings.Contains(lower, "одной короткой строкой") &&
			!strings.Contains(lower, "анти-verbose") {
			addFinding("S6", "warn", rel, "missing explicit anti-verbose chat output contract")
		}
	}
}

func checkS8MetricsRegression(metricsPath string, baseline Baseline, addFinding func(rule, sev, target, msg string)) error {
	rep, err := Report(ReportOptions{MetricsPath: metricsPath})
	if err != nil {
		return err
	}
	if len(rep.Versions) < 2 {
		return nil
	}
	var baseVM, candVM *VersionMetrics
	if baseline.BaselineVersion != "" {
		for i := range rep.Versions {
			if rep.Versions[i].Version == baseline.BaselineVersion {
				baseVM = &rep.Versions[i]
				break
			}
		}
		candVM = &rep.Versions[len(rep.Versions)-1]
	} else {
		baseVM = &rep.Versions[len(rep.Versions)-2]
		candVM = &rep.Versions[len(rep.Versions)-1]
	}
	if baseVM == nil || candVM == nil || baseVM.Version == candVM.Version {
		return nil
	}
	maxPct := baseline.MaxRegressionPct
	if maxPct <= 0 {
		maxPct = 10
	}
	checkMetric := func(name string, baseVal, candVal float64) {
		if baseVal <= 0 {
			return
		}
		deltaPct := (candVal - baseVal) * 100.0 / baseVal
		if deltaPct > maxPct {
			addFinding("S8", "warn", name, fmt.Sprintf("%s -> %s regressed by +%.1f%% (%.1f -> %.1f, limit %.1f%%)",
				baseVM.Version, candVM.Version, deltaPct, baseVal, candVal, maxPct))
		}
	}
	checkMetric("turns", baseVM.Turns.Median, candVM.Turns.Median)
	checkMetric("output_tokens", baseVM.OutputTokens.Median, candVM.OutputTokens.Median)
	checkMetric("visible_chars", baseVM.VisibleChars.Median, candVM.VisibleChars.Median)
	checkMetric("out/diff_line", baseVM.OutPerDiffLine.Median, candVM.OutPerDiffLine.Median)
	return nil
}

func assembleRolePromptForCheck(ctx context.Context, readDoc func(string) (string, bool), roleName string, packs []string, slug, wtPath, baseSHA string) (string, string, error) {
	cfg := core.DefaultGateConfig()
	cfg.Packs = packs
	hctx := core.NewContext(wtPath, nil, nil, core.NewSingleRepoScope(wtPath, "main"), nil, cfg)
	if err := hctx.Register(
		plugins.NewPromptCorePlugin(readDoc),
		plugins.NewDomainPacksPlugin(readDoc),
	); err != nil {
		return "", "", err
	}
	ev := &core.PromptEvent{
		Role:   roleName,
		Slug:   slug,
		Root:   wtPath,
		Packs:  packs,
		Branch: "feature/" + slug,
		Task:   "Benchmark prompt assembly check.",
		State: &core.FlowState{
			ReviewBase: baseSHA,
			Packs:      packs,
		},
	}
	staticPrefix, dynamicTail, _, err := role.AssemblePrompt(ctx, hctx, ev, false)
	return staticPrefix, dynamicTail, err
}

func loadTemplateFiles(templatesDir string) (map[string][]byte, func(string) (string, bool), error) {
	if strings.TrimSpace(templatesDir) == "" {
		files, err := templates.Files(true)
		if err != nil {
			return nil, nil, err
		}
		// Also include built-in packs if present via ReadDoc? templates.Files(true) skips docs/agent-workflow/packs/,
		// which is fine because DomainPacksPlugin falls back to ReadDoc.
		return files, templates.ReadDoc, nil
	}

	absDir, err := filepath.Abs(templatesDir)
	if err != nil {
		return nil, nil, err
	}
	files := map[string][]byte{}
	err = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(absDir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	readDoc := func(rel string) (string, bool) {
		clean := filepath.FromSlash(strings.TrimLeft(rel, "/"))
		cand := filepath.Clean(filepath.Join(absDir, clean))
		if cand == absDir || strings.HasPrefix(cand, absDir+string(os.PathSeparator)) {
			if data, err := os.ReadFile(cand); err == nil {
				return string(data), true
			}
		}
		return templates.ReadDoc(rel)
	}
	return files, readDoc, nil
}

func extractReferenceSnippet(content string) string {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 60 && !strings.HasPrefix(trimmed, "#") {
			return trimmed
		}
	}
	return ""
}

func extractSkillName(rel string) string {
	idx := strings.Index(rel, ".agents/skills/")
	if idx < 0 {
		return ""
	}
	rest := rel[idx+len(".agents/skills/"):]
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) > 0 {
		return parts[0]
	}
	return ""
}

func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	return (len(s) + 3) / 4
}

// FormatCheckResult renders a human-readable summary of Layer 1 checks.
func FormatCheckResult(res CheckResult) string {
	var b strings.Builder
	status := "PASS"
	if !res.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "yahbench check: %s (errors: %d, warnings: %d, strict: %v)\n", status, res.Errors, res.Warnings, res.Strict)
	if len(res.Findings) > 0 {
		b.WriteByte('\n')
		for _, f := range res.Findings {
			fmt.Fprintf(&b, "  [%s] %s (%s): %s\n", strings.ToUpper(f.Severity), f.Rule, f.Target, f.Message)
		}
	}
	return b.String()
}
