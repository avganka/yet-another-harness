package core

import (
	"os"
	"strings"
)

const (
	// ResearchDirRel is the gitignored directory for Researcher reports.
	ResearchDirRel = ".yah/research"
	// ResearchGitignoreEntry is the ignore pattern for ResearchDirRel.
	ResearchGitignoreEntry = ".yah/research/"
	// LegacyResearchDirRel is the previous tracked directory for Researcher reports.
	LegacyResearchDirRel = "docs/research"
)

func normalizeIgnoreEntry(entry string) string {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	return strings.Trim(trimmed, "/")
}

func readIgnoreLines(path string) (lines []string, seen map[string]bool, err error) {
	seen = map[string]bool{}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, seen, nil
		}
		return nil, nil, err
	}
	raw := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	for _, line := range raw {
		lines = append(lines, line)
		if norm := normalizeIgnoreEntry(line); norm != "" {
			seen[norm] = true
		}
	}
	return lines, seen, nil
}

// MissingIgnoreLines returns entries not yet covered by path (treating leading/trailing '/' as equivalent).
func MissingIgnoreLines(path string, entries ...string) ([]string, error) {
	_, seen, err := readIgnoreLines(path)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, entry := range entries {
		norm := normalizeIgnoreEntry(entry)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		missing = append(missing, strings.TrimSpace(entry))
	}
	return missing, nil
}

// EnsureIgnoreLines idempotently appends missing entries to an ignore file, creating parent dirs if needed.
func EnsureIgnoreLines(path string, entries ...string) ([]string, error) {
	existing, seen, err := readIgnoreLines(path)
	if err != nil {
		return nil, err
	}
	var added []string
	for _, entry := range entries {
		norm := normalizeIgnoreEntry(entry)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		added = append(added, strings.TrimSpace(entry))
	}
	if len(added) == 0 {
		return nil, nil
	}
	all := append(existing, added...)
	body := strings.Join(all, "\n") + "\n"
	if err := WriteFileAtomic(path, []byte(body), 0o644); err != nil {
		return nil, err
	}
	return added, nil
}
