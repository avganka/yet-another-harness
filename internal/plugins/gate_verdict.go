package plugins

import (
	"fmt"
	"regexp"
	"strings"
)

const maxFailureSummaryLines = 20

var (
	ansiCSISequenceRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCSequenceRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	fileLineErrorRe   = regexp.MustCompile(`^\S+\.(?:go|rs|py|ts|tsx|js|jsx|mjs|cjs|c|cc|cpp|h|hpp|java|kt|rb|sh):\d+(?::\d+)?:`)
	failureMarkerRe   = regexp.MustCompile(`(?i)(?:^---\s+FAIL:|^FAIL(?:\s|$|:)|^panic:|^fatal error:|\berror(?:\[[^\]]+\])?:|\bfailed\b|\bfailure\b|assertionerror|\btimed out\b|таймаут|гейт проекта:|гейт проекта не прошёл|выполнено 0 тестов|no tests to run|no test files|collected 0 items|no tests ran|\b0 passed\b|\bexit status\b|command not found|permission denied|no such file or directory|^make:\s+\*\*\*)`)
)

// GateFailureError represents a structured failure from one or more project gate checks.
type GateFailureError struct {
	Header       string
	Failed       []string
	SummaryLines []string
	Overflow     int
	RawOutput    string
}

func (e *GateFailureError) Error() string {
	verdict := FormatGateVerdict(false, e.Failed, e.SummaryLines, e.Overflow)
	if strings.TrimSpace(e.Header) == "" {
		return verdict
	}
	return e.Header + "\n" + verdict
}

// StripANSI removes ANSI CSI and OSC escape sequences and normalizes CRLF to LF.
func StripANSI(s string) string {
	cleaned := ansiOSCSequenceRe.ReplaceAllString(s, "")
	cleaned = ansiCSISequenceRe.ReplaceAllString(cleaned, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	return cleaned
}

func isFailureLine(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	return fileLineErrorRe.MatchString(trimmed) || failureMarkerRe.MatchString(trimmed)
}

func dedupPreserveOrder(lines []string) []string {
	seen := make(map[string]struct{}, len(lines))
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if _, ok := seen[line]; ok {
			continue
		}
		seen[line] = struct{}{}
		out = append(out, line)
	}
	return out
}

// ExtractFailureSummary strips ANSI codes, extracts meaningful error lines
// (falling back to the tail of non-empty lines when no error markers match),
// deduplicates while preserving order of first appearance, and caps at 20 lines.
func ExtractFailureSummary(raw string) ([]string, int) {
	cleaned := StripANSI(raw)
	rawLines := strings.Split(cleaned, "\n")

	var matched []string
	var nonEmpty []string
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		nonEmpty = append(nonEmpty, trimmed)
		if isFailureLine(trimmed) {
			matched = append(matched, trimmed)
		}
	}

	candidates := matched
	if len(candidates) == 0 {
		// Safe fallback: tail of non-empty lines when output has no standard error markers.
		const fallbackTail = 20
		if len(nonEmpty) > fallbackTail {
			candidates = nonEmpty[len(nonEmpty)-fallbackTail:]
		} else {
			candidates = nonEmpty
		}
	}

	unique := dedupPreserveOrder(candidates)
	if len(unique) > maxFailureSummaryLines {
		return unique[:maxFailureSummaryLines], len(unique) - maxFailureSummaryLines
	}
	return unique, 0
}

// FormatGateVerdict formats a standardized agent-readable gate verdict.
func FormatGateVerdict(passed bool, failed []string, summaryLines []string, overflow int) string {
	if passed {
		return "RESULT: PASS"
	}
	var b strings.Builder
	if len(summaryLines) > 0 {
		b.WriteString("Failures:\n")
		for _, line := range summaryLines {
			b.WriteString("  ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		if overflow > 0 {
			fmt.Fprintf(&b, "…and %d more\n", overflow)
		}
	}
	label := "unknown"
	if len(failed) > 0 {
		label = strings.Join(dedupPreserveOrder(failed), ", ")
	}
	fmt.Fprintf(&b, "RESULT: FAIL (%s)", label)
	return b.String()
}

// EnsureResultFail ensures err ends with a machine-readable RESULT: FAIL (<step>) line.
func EnsureResultFail(err error, step string) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(err.Error())
	lines := strings.Split(msg, "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if strings.HasPrefix(last, "RESULT: FAIL (") {
		return err
	}
	return fmt.Errorf("%s\nRESULT: FAIL (%s)", msg, step)
}
