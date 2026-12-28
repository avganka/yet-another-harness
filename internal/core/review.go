package core

import (
	"regexp"
	"strings"
)

var (
	reviewSHANormRe     = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	reviewLineNumNormRe = regexp.MustCompile(`:\d+\b`)
	reviewNonWordNormRe = regexp.MustCompile(`[^a-zа-яё0-9]+`)
)

// NormalizeReviewIssue canonicalizes a review finding line for deduplication and matching
// across reviewpolicy and flow dismiss commands.
func NormalizeReviewIssue(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	norm := reviewSHANormRe.ReplaceAllString(lower, "<sha>")
	norm = reviewLineNumNormRe.ReplaceAllString(norm, ":<n>")
	return strings.TrimSpace(reviewNonWordNormRe.ReplaceAllString(norm, " "))
}

// ReviewIssueMatches reports whether two normalized review issue keys refer to the same finding.
func ReviewIssueMatches(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	// Substring matching is only allowed when both sides are substantial enough to avoid accidental collisions.
	if len([]rune(a)) >= 12 && len([]rune(b)) >= 12 {
		return strings.Contains(a, b) || strings.Contains(b, a)
	}
	return false
}
