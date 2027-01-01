package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	unreleasedDirRel = ".changes/unreleased"
	changelogName    = "CHANGELOG.md"
)

var canonicalCategories = []string{
	"Добавлено",
	"Изменено",
	"Удалено",
	"Исправлено",
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now))
}

func run(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	if now == nil {
		now = time.Now
	}
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	sub := args[0]
	if sub == "-h" || sub == "--help" || sub == "help" {
		printUsage(stdout)
		return 0
	}

	rest := args[1:]
	switch sub {
	case "build":
		return runBuild(rest, stdout, stderr, now)
	case "validate":
		return runValidate(rest, stdout, stderr)
	case "verify":
		return runVerify(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "неизвестная подкоманда: %s\n", sub)
		printUsage(stderr)
		return 1
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Использование:
  go run ./cmd/changelog <команда> [опции]

Команды:
  build <ver> [--date YYYY-MM-DD] [--dir <path>]  Собрать фрагменты из .changes/unreleased/ в CHANGELOG.md
  validate [--dir <path>]                         Проверить фрагменты и пустоту ## [Unreleased]
  verify <tag> [--dir <path>]                     Проверить наличие секции версии и отсутствие несобранных фрагментов

Опции:
  --dir <path>         Корень репозитория (по умолчанию .)
  --date YYYY-MM-DD    Дата релиза для build (по умолчанию текущая дата UTC)
  -h, --help           Показать эту справку`)
}

type parsedFlags struct {
	dir  string
	date string
	help bool
	pos  []string
}

func parseArgs(args []string, allowDate bool) (parsedFlags, error) {
	res := parsedFlags{dir: "."}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			res.help = true
			return res, nil
		case a == "--dir":
			if i+1 >= len(args) {
				return res, errors.New("флаг --dir требует значение")
			}
			i++
			res.dir = args[i]
		case strings.HasPrefix(a, "--dir="):
			res.dir = strings.TrimPrefix(a, "--dir=")
		case allowDate && a == "--date":
			if i+1 >= len(args) {
				return res, errors.New("флаг --date требует значение")
			}
			i++
			res.date = args[i]
		case allowDate && strings.HasPrefix(a, "--date="):
			res.date = strings.TrimPrefix(a, "--date=")
		case strings.HasPrefix(a, "-"):
			return res, fmt.Errorf("неизвестный флаг: %s", a)
		default:
			res.pos = append(res.pos, a)
		}
	}
	return res, nil
}

func runValidate(args []string, stdout, stderr io.Writer) int {
	flags, err := parseArgs(args, false)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if flags.help {
		printUsage(stdout)
		return 0
	}
	if len(flags.pos) > 0 {
		fmt.Fprintf(stderr, "неожиданный аргумент: %s\n", flags.pos[0])
		return 1
	}

	changelogPath := filepath.Join(flags.dir, changelogName)
	cl, err := readAndParseChangelog(changelogPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := checkUnreleasedEmpty(cl); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := loadFragments(filepath.Join(flags.dir, unreleasedDirRel)); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "OK")
	return 0
}

func runBuild(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	flags, err := parseArgs(args, true)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if flags.help {
		printUsage(stdout)
		return 0
	}
	if len(flags.pos) != 1 {
		fmt.Fprintln(stderr, "build требует ровно один аргумент: <ver>")
		return 1
	}

	ver, err := normalizeSemVer(flags.pos[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	dateStr := flags.date
	if dateStr == "" {
		dateStr = now().UTC().Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", dateStr); err != nil {
		fmt.Fprintf(stderr, "невалидная дата --date %q (ожидается YYYY-MM-DD): %v\n", dateStr, err)
		return 1
	}

	unreleasedDir := filepath.Join(flags.dir, unreleasedDirRel)
	frags, err := loadFragments(unreleasedDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(frags) == 0 {
		fmt.Fprintf(stderr, "в %s нет ни одного .md-фрагмента для сборки\n", unreleasedDirRel)
		return 1
	}

	changelogPath := filepath.Join(flags.dir, changelogName)
	cl, err := readAndParseChangelog(changelogPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := checkUnreleasedEmpty(cl); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, _, ok := findVersionSection(cl.lines, ver); ok {
		fmt.Fprintf(stderr, "секция версии %s уже существует в %s\n", ver, changelogName)
		return 1
	}
	repoURL, prevTag, unreleasedLinkIdx, err := findUnreleasedCompareLink(cl.lines)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	mergedSection := buildVersionSection(ver, dateStr, frags)
	updatedContent := renderUpdatedChangelog(cl, mergedSection, ver, repoURL, prevTag, unreleasedLinkIdx)

	if err := writeFileAtomic(changelogPath, []byte(updatedContent), cl.mode); err != nil {
		fmt.Fprintf(stderr, "ошибка записи %s: %v\n", changelogName, err)
		return 1
	}

	for _, f := range frags {
		if err := os.Remove(f.path); err != nil {
			fmt.Fprintf(stderr, "предупреждение: не удалось удалить фрагмент %s: %v\n", f.name, err)
			return 1
		}
	}

	fmt.Fprintf(stdout, "Собрана версия %s (%d фрагм.)\n", ver, len(frags))
	return 0
}

func runVerify(args []string, stdout, stderr io.Writer) int {
	flags, err := parseArgs(args, false)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if flags.help {
		printUsage(stdout)
		return 0
	}
	if len(flags.pos) != 1 {
		fmt.Fprintln(stderr, "verify требует ровно один аргумент: <tag>")
		return 1
	}

	ver, err := normalizeSemVer(flags.pos[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	changelogPath := filepath.Join(flags.dir, changelogName)
	cl, err := readAndParseChangelog(changelogPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := checkUnreleasedEmpty(cl); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	startBody, endBody, ok := findVersionSection(cl.lines, ver)
	if !ok {
		fmt.Fprintf(stderr, "в %s отсутствует секция ## [%s]\n", changelogName, ver)
		return 1
	}
	if strings.TrimSpace(stripHTMLComments(strings.Join(cl.lines[startBody:endBody], "\n"))) == "" {
		fmt.Fprintf(stderr, "секция ## [%s] в %s пуста\n", ver, changelogName)
		return 1
	}

	unreleasedDir := filepath.Join(flags.dir, unreleasedDirRel)
	entries, err := os.ReadDir(unreleasedDir)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(stderr, "ошибка чтения %s: %v\n", unreleasedDirRel, err)
			return 1
		}
	} else {
		for _, e := range entries {
			if e.Name() == ".gitkeep" {
				continue
			}
			fmt.Fprintf(stderr, "в %s остались несобранные или лишние файлы (например, %s)\n", unreleasedDirRel, e.Name())
			return 1
		}
	}

	fmt.Fprintf(stdout, "OK (%s)\n", ver)
	return 0
}

func normalizeSemVer(raw string) (string, error) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("невалидная версия %q (ожидается X.Y.Z или vX.Y.Z)", raw)
	}
	for _, p := range parts {
		if p == "" {
			return "", fmt.Errorf("невалидная версия %q (ожидается X.Y.Z или vX.Y.Z)", raw)
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", fmt.Errorf("невалидная версия %q (ожидаются 3 неотрицательных целых числа)", raw)
			}
		}
		if len(p) > 1 && p[0] == '0' {
			return "", fmt.Errorf("невалидная версия %q (ведущий ноль не допускается)", raw)
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return "", fmt.Errorf("невалидная версия %q (ожидаются 3 неотрицательных целых числа)", raw)
		}
	}
	return s, nil
}

type fragment struct {
	name       string
	path       string
	categories map[string][]string
}

func loadFragments(dir string) ([]fragment, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("ошибка чтения %s: %w", unreleasedDirRel, err)
	}

	var names []string
	for _, e := range entries {
		name := e.Name()
		if name == ".gitkeep" {
			continue
		}
		if e.IsDir() {
			return nil, fmt.Errorf("в %s запрещены поддиректории: %s", unreleasedDirRel, name)
		}
		if !strings.HasSuffix(name, ".md") {
			return nil, fmt.Errorf("в %s допустимы только .md-файлы и .gitkeep, найден: %s", unreleasedDirRel, name)
		}
		if strings.Contains(name, " ") {
			return nil, fmt.Errorf("имя фрагмента не должно содержать пробелы: %s", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)

	frags := make([]fragment, 0, len(names))
	for _, name := range names {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("ошибка чтения фрагмента %s: %w", name, err)
		}
		cats, err := parseFragment(name, string(data))
		if err != nil {
			return nil, err
		}
		frags = append(frags, fragment{
			name:       name,
			path:       p,
			categories: cats,
		})
	}
	return frags, nil
}

func isCanonicalCategory(cat string) bool {
	for _, c := range canonicalCategories {
		if c == cat {
			return true
		}
	}
	return false
}

func parseFragment(name, content string) (map[string][]string, error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	cats := make(map[string][]string)

	currentCat := ""
	hasItem := false
	inComment := false

	finishCat := func() error {
		if currentCat != "" && !hasItem {
			return fmt.Errorf("%s: категория %q пуста (нужен минимум один пункт '- ')", name, currentCat)
		}
		return nil
	}

	for i, rawLine := range lines {
		lineNum := i + 1
		cleaned, nextInComment := stripCommentFromLine(rawLine, inComment)
		inComment = nextInComment
		trimmed := strings.TrimSpace(cleaned)

		if trimmed == "" {
			if currentCat != "" && len(cats[currentCat]) > 0 {
				cats[currentCat] = append(cats[currentCat], "")
			}
			continue
		}

		if currentCat != "" && (strings.HasPrefix(rawLine, "  ") || strings.HasPrefix(rawLine, "\t")) && hasItem {
			cats[currentCat] = append(cats[currentCat], rawLine)
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			if strings.HasPrefix(trimmed, "### ") {
				if err := finishCat(); err != nil {
					return nil, err
				}
				cat := strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
				if !isCanonicalCategory(cat) {
					return nil, fmt.Errorf("%s:%d: неизвестная категория %q (допустимы: %s)", name, lineNum, cat, strings.Join(canonicalCategories, ", "))
				}
				if _, exists := cats[cat]; exists {
					return nil, fmt.Errorf("%s:%d: повтор категории %q в одном фрагменте запрещён", name, lineNum, cat)
				}
				currentCat = cat
				hasItem = false
				cats[currentCat] = nil
				continue
			}
			return nil, fmt.Errorf("%s:%d: недопустимый заголовок %q (разрешены только ### Категория)", name, lineNum, trimmed)
		}

		if currentCat == "" {
			return nil, fmt.Errorf("%s:%d: текст вне категории: %q", name, lineNum, trimmed)
		}

		if strings.HasPrefix(rawLine, "- ") {
			hasItem = true
			cats[currentCat] = append(cats[currentCat], rawLine)
			continue
		}

		return nil, fmt.Errorf("%s:%d: ожидается пункт списка '- ', получено: %q", name, lineNum, trimmed)
	}

	if inComment {
		return nil, fmt.Errorf("%s: незакрытый HTML-комментарий <!--", name)
	}

	if err := finishCat(); err != nil {
		return nil, err
	}
	if len(cats) == 0 {
		return nil, fmt.Errorf("%s: фрагмент не содержит ни одной категории", name)
	}

	for cat, catLines := range cats {
		for len(catLines) > 0 && strings.TrimSpace(catLines[len(catLines)-1]) == "" {
			catLines = catLines[:len(catLines)-1]
		}
		cats[cat] = catLines
	}
	return cats, nil
}

func stripCommentFromLine(line string, inComment bool) (string, bool) {
	var out strings.Builder
	i := 0
	for i < len(line) {
		if inComment {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				return out.String(), true
			}
			i += end + 3
			inComment = false
			continue
		}
		start := strings.Index(line[i:], "<!--")
		if start < 0 {
			out.WriteString(line[i:])
			break
		}
		out.WriteString(line[i : i+start])
		i += start + 4
		inComment = true
	}
	return out.String(), inComment
}

func stripHTMLComments(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	inComment := false
	for _, l := range lines {
		cleaned, next := stripCommentFromLine(l, inComment)
		inComment = next
		out = append(out, cleaned)
	}
	return strings.Join(out, "\n")
}

type changelogDoc struct {
	lines           []string
	mode            os.FileMode
	unreleasedStart int
	unreleasedEnd   int
	trailingNewline bool
}

func readAndParseChangelog(path string) (changelogDoc, error) {
	info, err := os.Stat(path)
	if err != nil {
		return changelogDoc{}, fmt.Errorf("ошибка доступа к %s: %w", changelogName, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return changelogDoc{}, fmt.Errorf("ошибка чтения %s: %w", changelogName, err)
	}
	raw := strings.ReplaceAll(string(data), "\r\n", "\n")
	trailing := strings.HasSuffix(raw, "\n")
	if trailing {
		raw = strings.TrimSuffix(raw, "\n")
	}
	lines := strings.Split(raw, "\n")

	uStart := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == "## [Unreleased]" {
			uStart = i
			break
		}
	}
	if uStart < 0 {
		return changelogDoc{}, fmt.Errorf("в %s не найдена секция ## [Unreleased]", changelogName)
	}

	uEnd := len(lines)
	for i := uStart + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "## [") || isCompareLinkLine(trimmed) {
			uEnd = i
			break
		}
	}

	return changelogDoc{
		lines:           lines,
		mode:            info.Mode().Perm(),
		unreleasedStart: uStart,
		unreleasedEnd:   uEnd,
		trailingNewline: trailing,
	}, nil
}

func isCompareLinkLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "[") {
		return false
	}
	idx := strings.Index(trimmed, "]:")
	return idx > 1
}

func checkUnreleasedEmpty(cl changelogDoc) error {
	body := strings.Join(cl.lines[cl.unreleasedStart+1:cl.unreleasedEnd], "\n")
	if strings.TrimSpace(stripHTMLComments(body)) != "" {
		return fmt.Errorf("в секции ## [Unreleased] файла %s есть ручные записи; перенесите их в %s/<slug>.md", changelogName, unreleasedDirRel)
	}
	return nil
}

func findVersionSection(lines []string, ver string) (int, int, bool) {
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		if !strings.HasPrefix(trimmed, "## [") {
			continue
		}
		endBracket := strings.Index(trimmed[4:], "]")
		if endBracket < 0 {
			continue
		}
		secVer := strings.TrimPrefix(trimmed[4:4+endBracket], "v")
		if secVer != ver {
			continue
		}
		startBody := i + 1
		endBody := len(lines)
		for j := startBody; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if strings.HasPrefix(t, "## [") || isCompareLinkLine(t) {
				endBody = j
				break
			}
		}
		return startBody, endBody, true
	}
	return 0, 0, false
}

func findUnreleasedCompareLink(lines []string) (repoURL, prevTag string, lineIdx int, err error) {
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		if !strings.HasPrefix(trimmed, "[Unreleased]:") {
			continue
		}
		urlPart := strings.TrimSpace(strings.TrimPrefix(trimmed, "[Unreleased]:"))
		const marker = "/compare/"
		cIdx := strings.Index(urlPart, marker)
		if cIdx <= 0 || !strings.HasSuffix(urlPart, "...HEAD") {
			return "", "", -1, fmt.Errorf("некорректная compare-ссылка [Unreleased] в %s: %q", changelogName, trimmed)
		}
		repoURL = urlPart[:cIdx]
		prevTag = strings.TrimSuffix(urlPart[cIdx+len(marker):], "...HEAD")
		if prevTag == "" {
			return "", "", -1, fmt.Errorf("пустой предыдущий тег в compare-ссылке [Unreleased] в %s", changelogName)
		}
		return repoURL, prevTag, i, nil
	}
	return "", "", -1, fmt.Errorf("в %s не найдена compare-ссылка [Unreleased]: <repoURL>/compare/<prevTag>...HEAD", changelogName)
}

func buildVersionSection(ver, dateStr string, frags []fragment) []string {
	out := []string{fmt.Sprintf("## [%s] - %s", ver, dateStr)}
	for _, cat := range canonicalCategories {
		var merged []string
		for _, f := range frags {
			items, ok := f.categories[cat]
			if !ok || len(items) == 0 {
				continue
			}
			merged = append(merged, items...)
		}
		if len(merged) == 0 {
			continue
		}
		out = append(out, "", "### "+cat, "")
		out = append(out, merged...)
	}
	return out
}

func renderUpdatedChangelog(cl changelogDoc, section []string, ver, repoURL, prevTag string, unreleasedLinkIdx int) string {
	var out []string
	// Preserve everything up to unreleasedEnd, trimming trailing blank lines right before insertion.
	prefixEnd := cl.unreleasedEnd
	for prefixEnd > cl.unreleasedStart+1 && strings.TrimSpace(cl.lines[prefixEnd-1]) == "" {
		prefixEnd--
	}
	out = append(out, cl.lines[:prefixEnd]...)
	out = append(out, "")
	out = append(out, section...)

	// Append remaining lines after unreleasedEnd (if any), updating the [Unreleased] compare link.
	restStart := cl.unreleasedEnd
	for restStart < len(cl.lines) && strings.TrimSpace(cl.lines[restStart]) == "" {
		restStart++
	}
	if restStart < len(cl.lines) {
		out = append(out, "")
		for i := restStart; i < len(cl.lines); i++ {
			if i == unreleasedLinkIdx {
				out = append(out,
					fmt.Sprintf("[Unreleased]: %s/compare/v%s...HEAD", repoURL, ver),
					fmt.Sprintf("[%s]: %s/compare/%s...v%s", ver, repoURL, prevTag, ver),
				)
				continue
			}
			out = append(out, cl.lines[i])
		}
	}

	res := strings.Join(out, "\n")
	if cl.trailingNewline {
		res += "\n"
	}
	return res
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".CHANGELOG.md.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
