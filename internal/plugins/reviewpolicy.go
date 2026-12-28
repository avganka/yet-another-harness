package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

var (
	placeholderEndRe = regexp.MustCompile(`(?m) — (?:…|\.\.\.)\s*$`)
)

// ReviewPolicyPlugin validates review.md structure, acceptance criteria coverage,
// and detects repeated rejections across review rounds.
type ReviewPolicyPlugin struct{}

func NewReviewPolicyPlugin() *ReviewPolicyPlugin { return &ReviewPolicyPlugin{} }
func (p *ReviewPolicyPlugin) Name() string       { return "reviewpolicy" }

func (p *ReviewPolicyPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(25, p.validate)
	ctx.Hooks.OnPromptDynamic(45, p.injectDismissed)
	return nil
}

func (p *ReviewPolicyPlugin) injectDismissed(_ context.Context, _ *core.Context, ev *core.PromptEvent) error {
	if ev == nil || ev.State == nil || len(ev.State.DismissedReviewIssues) == 0 {
		return nil
	}
	var header string
	switch ev.Role {
	case "reviewer":
		header = "Отклонённые пользователем замечания прошлых раундов (dismissed) — не поднимай их повторно без новых критичных доказательств:"
	case "builder":
		if ev.State.EffectiveStage() != "fixing" {
			return nil
		}
		header = "Отклонённые пользователем замечания из review.md (dismissed) — их исправлять НЕ нужно:"
	default:
		return nil
	}
	var b strings.Builder
	b.WriteString(header)
	for _, item := range ev.State.DismissedReviewIssues {
		issue := strings.TrimSpace(item.Issue)
		if issue == "" {
			continue
		}
		b.WriteString("\n- ")
		b.WriteString(issue)
		if reason := strings.TrimSpace(item.Reason); reason != "" {
			b.WriteString(" (причина: ")
			b.WriteString(reason)
			b.WriteString(")")
		}
	}
	ev.AddDynamic("dismissed-review-issues", 45, b.String())
	return nil
}

func (p *ReviewPolicyPlugin) validate(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.FromStage != "reviewing" {
		return nil
	}
	folder := filepath.Join(hctx.Root, "docs", "features", ev.Slug)
	specPath := filepath.Join(folder, "spec.md")
	reportPath := filepath.Join(folder, "review.md")

	reportRev, err := core.Field(reportPath, "Ревизия spec.md")
	if err != nil {
		return err
	}
	reportBase, err := core.Field(reportPath, "Базовый SHA всей фичи")
	if err != nil {
		return err
	}
	rawReportEnd, err := core.Field(reportPath, "Итоговый SHA кода")
	if err != nil {
		return err
	}
	_, reportEnd, err := hctx.Scope.ResolveEnds(ctx, hctx.Git, rawReportEnd, ev.State)
	if err != nil {
		return err
	}
	if reportRev != ev.State.Rev || reportBase != ev.BaseSHA || reportEnd != ev.EndSHA {
		return fmt.Errorf("Отчёт не соответствует снимку.")
	}

	verdict, err := core.Field(reportPath, "Вердикт")
	if err != nil {
		return err
	}
	switch verdict {
	case "принято", "нужны правки", "проверка заблокирована":
	default:
		return fmt.Errorf("Неизвестный вердикт в review.md: %s.", verdict)
	}
	ev.Verdict = verdict

	if verdict != "проверка заблокирована" {
		if err := CheckReview(reportPath, specPath); err != nil {
			return err
		}
	}
	reportDigest, exists, err := core.FileDigest(reportPath)
	if err != nil || !exists {
		return fmt.Errorf("Не найден review.md.")
	}
	ev.State.Report = reportDigest

	if verdict == "нужны правки" {
		currIssues, err := ExtractReviewIssues(reportPath)
		if err != nil {
			return err
		}
		currIssues = filterDismissedIssues(currIssues, ev.State.DismissedReviewIssues)
		ev.State.RepeatedRejection = IsRepeatedRejection(ev.State.LastReviewIssues, currIssues)
		ev.State.LastReviewIssues = currIssues
	} else {
		ev.State.RepeatedRejection = false
		if verdict == "принято" {
			ev.State.LastReviewIssues = nil
		}
	}
	if verdict != "проверка заблокирована" {
		ev.State.ReviewedSpec = ev.State.Spec
	}
	return nil
}

// CheckReview validates that review.md contains filled Spec and Standards sections
// covering every criterion line from spec.md.
func CheckReview(reportPath, specPath string) error {
	reportData, err := os.ReadFile(reportPath)
	if err != nil {
		return err
	}
	specData, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	sections := core.SplitH2Sections(string(reportData))
	for _, axis := range []string{"Spec", "Standards"} {
		var bodies []string
		for _, sec := range sections {
			if sec.Title == axis {
				bodies = append(bodies, sec.Body)
			}
		}
		if len(bodies) != 1 {
			return fmt.Errorf("Нужен один раздел %s в review.md.", axis)
		}
		body := bodies[0]
		if !hasNonPlaceholderSummary(body, axis) || placeholderEndRe.MatchString(body) {
			return fmt.Errorf("Заполни раздел %s и поле «Итог %s» в review.md.", axis, axis)
		}
		if axis == "Spec" {
			criteria := core.CriterionLines(string(specData))
			if len(criteria) == 0 {
				return fmt.Errorf("В spec.md нужен список в разделе «Критерии приёмки».")
			}
			for _, num := range criteria {
				rx := regexp.MustCompile(fmt.Sprintf(`(?m)^- spec\.md:%d — \S`, num))
				if !rx.MatchString(body) {
					return fmt.Errorf("Нет результата для критерия spec.md:%d в разделе Spec.", num)
				}
			}
		}
	}
	return nil
}

func hasNonPlaceholderSummary(body, axis string) bool {
	prefix := fmt.Sprintf("- Итог %s — ", axis)
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, prefix) {
			val := strings.TrimSpace(line[len(prefix):])
			if val == "" {
				continue
			}
			trimmed := strings.Trim(val, ".…")
			if trimmed != "" {
				return true
			}
		}
	}
	return false
}

func filterDismissedIssues(issues []string, dismissed []core.DismissedIssue) []string {
	if len(issues) == 0 || len(dismissed) == 0 {
		return issues
	}
	dismissedKeys := make([]string, 0, len(dismissed))
	for _, d := range dismissed {
		if k := core.NormalizeReviewIssue(d.Issue); k != "" {
			dismissedKeys = append(dismissedKeys, k)
		}
	}
	if len(dismissedKeys) == 0 {
		return issues
	}
	out := make([]string, 0, len(issues))
	for _, issue := range issues {
		matched := false
		for _, dk := range dismissedKeys {
			if core.ReviewIssueMatches(issue, dk) {
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, issue)
		}
	}
	return out
}

// ExtractReviewIssues extracts normalized issue fingerprints from review.md.
func ExtractReviewIssues(reportPath string) ([]string, error) {
	data, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, err
	}
	sections := core.SplitH2Sections(string(data))
	okMarkers := []string{"→ выполнено", "→ ok", "→ ок", "→ соответствует", "→ принято", "замечаний нет", "нарушений нет"}
	seen := map[string]bool{}
	var issues []string
	for _, sec := range sections {
		if sec.Title != "Spec" && sec.Title != "Standards" {
			continue
		}
		summaryPrefix := "- итог " + strings.ToLower(sec.Title) + " —"
		for _, raw := range strings.Split(strings.ReplaceAll(sec.Body, "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(raw)
			if !strings.HasPrefix(line, "- ") {
				continue
			}
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, summaryPrefix) {
				continue
			}
			skip := false
			for _, marker := range okMarkers {
				if strings.Contains(lower, marker) {
					skip = true
					break
				}
			}
			if skip {
				continue
			}
			norm := core.NormalizeReviewIssue(lower)
			if len([]rune(norm)) >= 12 && !seen[norm] {
				seen[norm] = true
				issues = append(issues, norm)
			}
		}
	}
	return issues, nil
}

// IsRepeatedRejection returns true if two consecutive rejections share substantially the same core issues.
func IsRepeatedRejection(prevIssues, currIssues []string) bool {
	if len(prevIssues) == 0 || len(currIssues) == 0 {
		return false
	}
	prev := make(map[string]bool, len(prevIssues))
	for _, s := range prevIssues {
		prev[s] = true
	}
	curr := make(map[string]bool, len(currIssues))
	for _, s := range currIssues {
		curr[s] = true
	}
	overlap := 0
	for s := range prev {
		if curr[s] {
			overlap++
		}
	}
	maxLen := len(prev)
	if len(curr) > maxLen {
		maxLen = len(curr)
	}
	if overlap == len(prev) && len(prev) == len(curr) {
		return true
	}
	if float64(overlap)/float64(maxLen) >= 0.6 {
		return true
	}

	prevTokens := map[string]bool{}
	for item := range prev {
		for _, tok := range strings.Fields(item) {
			if len([]rune(tok)) > 3 {
				prevTokens[tok] = true
			}
		}
	}
	currTokens := map[string]bool{}
	for item := range curr {
		for _, tok := range strings.Fields(item) {
			if len([]rune(tok)) > 3 {
				currTokens[tok] = true
			}
		}
	}
	if len(prevTokens) == 0 || len(currTokens) == 0 {
		return false
	}
	union := map[string]bool{}
	inter := 0
	for tok := range prevTokens {
		union[tok] = true
		if currTokens[tok] {
			inter++
		}
	}
	for tok := range currTokens {
		union[tok] = true
	}
	return float64(inter)/float64(len(union)) >= 0.65
}
