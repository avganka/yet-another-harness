package slop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"yah/internal/core"
)

// DefaultRulesRelPath is the project-owned location for learned de-slop rules.
const DefaultRulesRelPath = ".yah/slop.json"

// BanRule defines a project-specific banned phrase or regex pattern.
type BanRule struct {
	Pattern  string `json:"pattern"`
	Regex    bool   `json:"regex,omitempty"`
	Category string `json:"category,omitempty"`
	Replace  string `json:"replace,omitempty"`
	Note     string `json:"note,omitempty"`
}

// StyleRule stores a learned project writing convention read by $de-slop.
type StyleRule struct {
	Type string `json:"type,omitempty"` // "all" | "article" | "ticket" | "docs" | "public"
	Text string `json:"text"`
}

// ExamplePair stores a concrete project-specific before/after rewrite example.
type ExamplePair struct {
	Type string `json:"type,omitempty"`
	Bad  string `json:"bad"`
	Good string `json:"good"`
}

// ProjectRules holds project-specific learned de-slop rules from .yah/slop.json.
type ProjectRules struct {
	Ban               []BanRule     `json:"ban,omitempty"`
	Allow             []string      `json:"allow,omitempty"`
	DisableCategories []string      `json:"disable_categories,omitempty"`
	Rules             []StyleRule   `json:"rules,omitempty"`
	Examples          []ExamplePair `json:"examples,omitempty"`
}

type compiledBan struct {
	category   string
	suggestion string
	rx         *regexp.Regexp
}

var explicitCaseFlagRe = regexp.MustCompile(`^\(\?[a-zA-Z-]*i[a-zA-Z-]*[:)]`)

func effectiveRuleType(raw string) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return "all"
	}
	return t
}

// NormalizeRuleType validates and normalizes a text type scope.
func NormalizeRuleType(raw string) (string, error) {
	t := effectiveRuleType(raw)
	switch t {
	case "all", "article", "ticket", "docs", "public":
		return t, nil
	default:
		return "", fmt.Errorf("неизвестный тип текста %q (допустимо: all, article, ticket, docs, public)", raw)
	}
}

// CompileBan compiles a BanRule into a case-insensitive Go regexp.
func CompileBan(b BanRule) (*regexp.Regexp, error) {
	pat := strings.TrimSpace(b.Pattern)
	if pat == "" {
		return nil, errors.New("пустой шаблон ban-правила")
	}
	if b.Regex {
		if !explicitCaseFlagRe.MatchString(pat) {
			pat = "(?i)" + pat
		}
		rx, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("некорректный regex %q: %w", b.Pattern, err)
		}
		return rx, nil
	}
	escaped := regexp.QuoteMeta(pat)
	return regexp.Compile(`(?i)(?:^|\P{L})` + escaped + `(?:$|\P{L})`)
}

// Validate checks that all regex ban rules compile and required fields are present.
func (r *ProjectRules) Validate() error {
	if r == nil {
		return nil
	}
	for _, b := range r.Ban {
		if _, err := CompileBan(b); err != nil {
			return err
		}
	}
	for _, sr := range r.Rules {
		if strings.TrimSpace(sr.Text) == "" {
			return errors.New("пустое текстовое правило в rules")
		}
		if _, err := NormalizeRuleType(sr.Type); err != nil {
			return err
		}
	}
	for _, ex := range r.Examples {
		if strings.TrimSpace(ex.Bad) == "" || strings.TrimSpace(ex.Good) == "" {
			return errors.New("пример в examples должен содержать и bad, и good")
		}
		if _, err := NormalizeRuleType(ex.Type); err != nil {
			return err
		}
	}
	return nil
}

func walkUpProject(startDir string, match func(dir string) (string, bool)) string {
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return ""
	}
	if info, err := os.Stat(abs); err == nil && !info.IsDir() {
		abs = filepath.Dir(abs)
	}
	home, _ := os.UserHomeDir()
	homeClean := ""
	if home != "" {
		homeClean = filepath.Clean(home)
	}
	startClean := filepath.Clean(abs)

	dir := startClean
	for {
		if homeClean != "" && dir == homeClean && startClean != homeClean {
			return ""
		}
		if found, ok := match(dir); ok {
			return found
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// FindRulesPath searches upward from startDir for .yah/slop.json without
// ascending into the user's home directory's ~/.yah.
func FindRulesPath(startDir string) string {
	return walkUpProject(startDir, func(dir string) (string, bool) {
		candidate := filepath.Join(dir, ".yah", "slop.json")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
		return "", false
	})
}

// DefaultSavePath determines where `yah gates slop learn` should write .yah/slop.json.
func DefaultSavePath(cwd string) string {
	if existing := FindRulesPath(cwd); existing != "" {
		return existing
	}
	if found := walkUpProject(cwd, func(dir string) (string, bool) {
		if _, err := os.Stat(filepath.Join(dir, ".yah.json")); err == nil {
			return filepath.Join(dir, ".yah", "slop.json"), true
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return filepath.Join(dir, ".yah", "slop.json"), true
		}
		return "", false
	}); found != "" {
		return found
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return DefaultRulesRelPath
	}
	return filepath.Join(abs, ".yah", "slop.json")
}

// LoadRules reads and validates a .yah/slop.json file.
// If the file does not exist, it returns an empty ProjectRules and nil error.
func LoadRules(path string) (*ProjectRules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ProjectRules{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return &ProjectRules{}, nil
	}
	var rules ProjectRules
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, fmt.Errorf("неверный JSON в %s: %w", path, err)
	}
	if err := rules.Validate(); err != nil {
		return nil, fmt.Errorf("ошибка правил в %s: %w", path, err)
	}
	return &rules, nil
}

// SaveRules writes ProjectRules cleanly to path, creating parent directories if needed.
func SaveRules(path string, rules *ProjectRules) error {
	if rules == nil {
		rules = &ProjectRules{}
	}
	if err := rules.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rules, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return core.WriteFileAtomic(path, data, 0o644)
}

// AddBan adds or updates a ban rule (deduplicating case-insensitively by pattern+regex).
// Returns true if rules were modified.
func (r *ProjectRules) AddBan(b BanRule) (bool, error) {
	b.Pattern = strings.TrimSpace(b.Pattern)
	b.Category = strings.TrimSpace(b.Category)
	b.Replace = strings.TrimSpace(b.Replace)
	b.Note = strings.TrimSpace(b.Note)
	if b.Category == "" {
		b.Category = "project-ban"
	}
	if _, err := CompileBan(b); err != nil {
		return false, err
	}
	for i, existing := range r.Ban {
		if strings.EqualFold(existing.Pattern, b.Pattern) && existing.Regex == b.Regex {
			if existing == b {
				return false, nil
			}
			r.Ban[i] = b
			return true, nil
		}
	}
	r.Ban = append(r.Ban, b)
	return true, nil
}

// AddAllow adds a legitimate project term to suppress false positives.
func (r *ProjectRules) AddAllow(term string) bool {
	term = strings.TrimSpace(term)
	if term == "" {
		return false
	}
	for _, existing := range r.Allow {
		if strings.EqualFold(existing, term) {
			return false
		}
	}
	r.Allow = append(r.Allow, term)
	sort.Strings(r.Allow)
	return true
}

// AddStyleRule adds a project writing convention for $de-slop.
func (r *ProjectRules) AddStyleRule(ruleType, text string) (bool, error) {
	normType, err := NormalizeRuleType(ruleType)
	if err != nil {
		return false, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return false, errors.New("текст правила не может быть пустым")
	}
	for _, existing := range r.Rules {
		if effectiveRuleType(existing.Type) == normType && strings.EqualFold(strings.TrimSpace(existing.Text), text) {
			return false, nil
		}
	}
	r.Rules = append(r.Rules, StyleRule{Type: normType, Text: text})
	return true, nil
}

// AddExample adds a before/after rewrite example for $de-slop.
func (r *ProjectRules) AddExample(ruleType, bad, good string) (bool, error) {
	normType, err := NormalizeRuleType(ruleType)
	if err != nil {
		return false, err
	}
	bad = strings.TrimSpace(bad)
	good = strings.TrimSpace(good)
	if bad == "" || good == "" {
		return false, errors.New("для примера нужны оба значения: --example-bad и --example-good")
	}
	for _, existing := range r.Examples {
		if effectiveRuleType(existing.Type) == normType && strings.EqualFold(existing.Bad, bad) && strings.EqualFold(existing.Good, good) {
			return false, nil
		}
	}
	r.Examples = append(r.Examples, ExamplePair{Type: normType, Bad: bad, Good: good})
	return true, nil
}

// DisableCategory disables a built-in detector category for this project.
func (r *ProjectRules) DisableCategory(cat string) bool {
	cat = strings.ToLower(strings.TrimSpace(cat))
	if cat == "" {
		return false
	}
	for _, existing := range r.DisableCategories {
		if strings.EqualFold(existing, cat) {
			return false
		}
	}
	r.DisableCategories = append(r.DisableCategories, cat)
	sort.Strings(r.DisableCategories)
	return true
}

// EnableCategory re-enables a previously disabled category.
func (r *ProjectRules) EnableCategory(cat string) bool {
	cat = strings.ToLower(strings.TrimSpace(cat))
	if cat == "" {
		return false
	}
	out := r.DisableCategories[:0]
	removed := false
	for _, existing := range r.DisableCategories {
		if strings.EqualFold(existing, cat) {
			removed = true
			continue
		}
		out = append(out, existing)
	}
	r.DisableCategories = out
	return removed
}

func (r *ProjectRules) isCategoryDisabled(cat string) bool {
	if r == nil {
		return false
	}
	for _, d := range r.DisableCategories {
		if strings.EqualFold(d, cat) {
			return true
		}
	}
	return false
}

type compiledAllow struct {
	exact map[string]bool
	rxs   []*regexp.Regexp
}

func (r *ProjectRules) compileAllows() *compiledAllow {
	if r == nil || len(r.Allow) == 0 {
		return nil
	}
	ca := &compiledAllow{
		exact: make(map[string]bool, len(r.Allow)),
		rxs:   make([]*regexp.Regexp, 0, len(r.Allow)),
	}
	for _, raw := range r.Allow {
		term := strings.TrimSpace(raw)
		if term == "" {
			continue
		}
		ca.exact[strings.ToLower(term)] = true
		if rx, err := regexp.Compile(`(?i)(?:^|\P{L})(` + regexp.QuoteMeta(term) + `)(?:$|\P{L})`); err == nil {
			ca.rxs = append(ca.rxs, rx)
		}
	}
	return ca
}

func (ca *compiledAllow) findSpans(text string) [][2]int {
	if ca == nil || len(ca.rxs) == 0 || text == "" {
		return nil
	}
	var spans [][2]int
	for _, rx := range ca.rxs {
		offset := 0
		for offset < len(text) {
			loc := rx.FindStringSubmatchIndex(text[offset:])
			if len(loc) < 4 || loc[2] < 0 || loc[3] <= loc[2] {
				break
			}
			if offset > 0 && loc[0] == 0 {
				vloc := rx.FindStringSubmatchIndex("a" + text[offset:])
				if len(vloc) < 4 || vloc[0] != 1 {
					_, sz := utf8.DecodeRuneInString(text[offset:])
					offset += sz
					continue
				}
			}
			spans = append(spans, [2]int{offset + loc[2], offset + loc[3]})
			offset += loc[3]
		}
	}
	return spans
}

func (ca *compiledAllow) isExact(snippet string) bool {
	if ca == nil || len(ca.exact) == 0 {
		return false
	}
	return ca.exact[strings.ToLower(strings.TrimSpace(snippet))]
}

func (ca *compiledAllow) isSpanAllowed(text string, start, end int, spans [][2]int) bool {
	if ca == nil {
		return false
	}
	if start >= 0 && end > start && end <= len(text) {
		if ca.isExact(text[start:end]) {
			return true
		}
		for _, sp := range spans {
			if sp[0] <= start && end <= sp[1] {
				return true
			}
		}
	}
	return false
}

func isTrimmedOuterRune(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func trimMatchSpan(s string, start, end int) (int, int) {
	origStart, origEnd := start, end
	for start < end {
		r, size := utf8.DecodeRuneInString(s[start:end])
		if !isTrimmedOuterRune(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(s[start:end])
		if !isTrimmedOuterRune(r) {
			break
		}
		end -= size
	}
	if start >= end {
		return origStart, origEnd
	}
	return start, end
}

func (r *ProjectRules) compileBans() ([]compiledBan, error) {
	if r == nil || len(r.Ban) == 0 {
		return nil, nil
	}
	out := make([]compiledBan, 0, len(r.Ban))
	for _, b := range r.Ban {
		rx, err := CompileBan(b)
		if err != nil {
			return nil, err
		}
		cat := strings.TrimSpace(b.Category)
		if cat == "" {
			cat = "project-ban"
		}
		sug := strings.TrimSpace(b.Replace)
		if sug == "" {
			sug = strings.TrimSpace(b.Note)
		}
		out = append(out, compiledBan{
			category:   cat,
			suggestion: sug,
			rx:         rx,
		})
	}
	return out, nil
}

// FormatRules renders a human-readable summary of learned project rules.
func FormatRules(path string, r *ProjectRules) string {
	if r == nil || (len(r.Ban) == 0 && len(r.Allow) == 0 && len(r.DisableCategories) == 0 && len(r.Rules) == 0 && len(r.Examples) == 0) {
		return "Проектные правила de-slop не настроены (добавить: yah gates slop learn --help)."
	}
	var b strings.Builder
	if path != "" {
		fmt.Fprintf(&b, "Файл правил: %s\n", path)
	}
	if len(r.Ban) > 0 {
		b.WriteString("\nЗапрещённые шаблоны (ban):\n")
		for _, item := range r.Ban {
			cat := item.Category
			if cat == "" {
				cat = "project-ban"
			}
			kind := ""
			if item.Regex {
				kind = " [regex]"
			}
			fmt.Fprintf(&b, "  - [%s]%s %q", cat, kind, item.Pattern)
			if item.Replace != "" {
				fmt.Fprintf(&b, " → %s", item.Replace)
			}
			if item.Note != "" {
				fmt.Fprintf(&b, " (%s)", item.Note)
			}
			b.WriteByte('\n')
		}
	}
	if len(r.Allow) > 0 {
		fmt.Fprintf(&b, "\nИсключения (allow): %s\n", strings.Join(r.Allow, ", "))
	}
	if len(r.DisableCategories) > 0 {
		fmt.Fprintf(&b, "\nОтключённые категории: %s\n", strings.Join(r.DisableCategories, ", "))
	}
	if len(r.Rules) > 0 {
		b.WriteString("\nПравила стиля проекта:\n")
		for _, sr := range r.Rules {
			fmt.Fprintf(&b, "  - [%s] %s\n", effectiveRuleType(sr.Type), sr.Text)
		}
	}
	if len(r.Examples) > 0 {
		b.WriteString("\nПримеры правок (было → стало):\n")
		for _, ex := range r.Examples {
			fmt.Fprintf(&b, "  - [%s] %q → %q\n", effectiveRuleType(ex.Type), ex.Bad, ex.Good)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
