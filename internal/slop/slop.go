package slop

import (
	"os"
	"regexp"
	"strings"
)

// Finding describes one detected AI-slop match in a text file.
type Finding struct {
	Line     int
	Category string
	Snippet  string
}

var markers = []struct {
	category string
	rx       *regexp.Regexp
}{
	{"chatbot-filler", regexp.MustCompile(`(?i)(?:^|\P{L})(?:вот вариант|отличный вопрос|давайте разбер[её]мся|хотите,\s*я\s+сделаю|here(?:'s| is) a (?:draft|version)|certainly!|great question!)`)},
	{"empty-intro", regexp.MustCompile(`(?i)(?:^|\P{L})(?:в современном мире|в эпоху|в условиях стремительно|in today'?s (?:fast-paced|modern) world)(?:$|\P{L})`)},
	{"filler-phrase", regexp.MustCompile(`(?i)(?:^|\P{L})(?:стоит отметить,?\s+что|важно подчеркнуть,?\s+что|следует отметить,?\s+что|нельзя не отметить|it(?:'s| is) worth noting that|it is important to note)(?:$|\P{L})`)},
	{"bureaucratic", regexp.MustCompile(`(?i)(?:^|\P{L})(?:играет ключевую роль|комплексн\p{L}+\s+подход\p{L}*|в рамках данн\p{L}+|осуществля\p{L}+\s+\p{L}+ие|является мощным инструментом)(?:$|\P{L})`)},
	{"neuro-trope", regexp.MustCompile(`(?i)(?:^|\P{L})(?:бесшовн\p{L}+|выводит\s+\S+\s+на новый уровень|раскрыва\p{L}+\s+потенциал|трансформиру\p{L}+\s+подход|delve into|seamless(?:ly)?|game[- ]changer|unlock(?:ing)? the potential)(?:$|\P{L})`)},
	{"contrast-cliche", regexp.MustCompile(`(?i)(?:^|\P{L})не просто\s+[^.,;!?]{2,40},\s*а\s+(?:настоящ|цел|полноценн)`)},
}

// ScanText scans text line by line for Russian and English AI-slop markers.
func ScanText(text string) []Finding {
	var findings []Finding
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		for _, m := range markers {
			if loc := m.rx.FindString(line); loc != "" {
				findings = append(findings, Finding{
					Line:     i + 1,
					Category: m.category,
					Snippet:  strings.TrimSpace(loc),
				})
			}
		}
	}
	return findings
}

// ScanFile reads path and returns all AI-slop findings.
func ScanFile(path string) ([]Finding, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ScanText(string(data)), nil
}
