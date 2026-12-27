package core

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	criterionItemRe = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+\S`)
	h2HeadingRe     = regexp.MustCompile(`(?m)^## (.+)$`)
)

// Field reads a single "- <key> — <value>" metadata field from a markdown artifact.
func Field(path, key string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return FieldFromText(filepath.Base(path), string(data), key)
}

// FieldFromText extracts a single "- <key> — <value>" field from markdown text.
func FieldFromText(filename, text, key string) (string, error) {
	prefix := "- " + key + " — "
	var values []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, prefix) {
			val := strings.TrimSpace(line[len(prefix):])
			val = strings.Trim(val, "`")
			values = append(values, val)
		}
	}
	if len(values) != 1 || values[0] == "" {
		return "", fmt.Errorf("%s — нужно одно поле «%s» по шаблону feature.md.", filename, key)
	}
	return values[0], nil
}

// CriterionLines returns 1-based line numbers of list items inside "## Критерии приёмки".
func CriterionLines(text string) []int {
	active := false
	var lines []int
	for idx, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		number := idx + 1
		if strings.HasPrefix(line, "## ") {
			active = strings.TrimSpace(line) == "## Критерии приёмки"
		} else if active && criterionItemRe.MatchString(line) {
			lines = append(lines, number)
		}
	}
	return lines
}

// H2Section represents a "## Title" heading and its body.
type H2Section struct {
	Title string
	Body  string
}

// SplitH2Sections splits markdown text into top-level "## " sections.
func SplitH2Sections(text string) []H2Section {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	locs := h2HeadingRe.FindAllStringSubmatchIndex(normalized, -1)
	if len(locs) == 0 {
		return nil
	}
	out := make([]H2Section, 0, len(locs))
	for i, loc := range locs {
		title := strings.TrimSpace(normalized[loc[2]:loc[3]])
		bodyStart := loc[1]
		bodyEnd := len(normalized)
		if i+1 < len(locs) {
			bodyEnd = locs[i+1][0]
		}
		out = append(out, H2Section{
			Title: title,
			Body:  normalized[bodyStart:bodyEnd],
		})
	}
	return out
}
