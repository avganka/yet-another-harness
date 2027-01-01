package slop

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Finding describes one detected AI-slop match in a text file.
type Finding struct {
	Line       int
	Category   string
	Snippet    string
	Suggestion string
}

type lineMarker struct {
	category string
	rx       *regexp.Regexp
}

// Built-in line-level markers grounded in Wikipedia:Signs of AI writing (WP:AISIGNS)
// plus Russian/English anti-slop patterns tuned for low false positives.
var markers = []lineMarker{
	{
		"ai-artifact",
		regexp.MustCompile(`(?i)(?:utm_source=(?:chatgpt\.com|openai|copilot\.com)|referrer=grok\.com|(?:^|\P{L})(?:as an (?:ai|large) language model|как языковая модель|как ии-ассистент|up to my last (?:training|knowledge) update|as of my last knowledge update)(?:$|\P{L})|INSERT_[A-Z0-9_]*URL[A-Z0-9_]*|\[(?:insert|вставьте|добавьте)\s+[^\]]{2,40}\]|<!--\s*(?:editor note|drafting note|verify before publishing|check before submitting|примечание редактора))`),
	},
	{
		"chatbot-filler",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:вот вариант|отличный вопрос|давайте разбер[её]мся|хотите,\s*я\s+сделаю|надеюсь,\s*это\s+поможет|дайте\s+знать,\s*если|here(?:'s| is) a (?:draft|version|breakdown)|certainly!|great question!|of course!|i hope this helps|let me know if you(?:'d| would) like|would you like me to|you(?:'re| are) absolutely right!)`),
	},
	{
		"empty-intro",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:в современном мире|в эпоху|в условиях стремительно|в быстро меняющемся мире|в сегодняшнем динамичном|in today'?s (?:fast-paced|modern|rapidly evolving|ever-changing|digital) (?:world|landscape|era))(?:$|\P{L})`),
	},
	{
		"filler-phrase",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:стоит отметить,?\s+что|важно подчеркнуть,?\s+что|следует отметить,?\s+что|нельзя не отметить|в заключение стоит|подводя итоги?,?\s+можно сказать|вызовы и перспективы|несмотря на эти (?:сложности|вызовы),?\s+будущее|it(?:'s| is) worth noting that|it is important to note(?:\s+that)?|in conclusion,|to summarize,|challenges and (?:future )?outlook|despite these challenges)(?:$|\P{L})`),
	},
	{
		"significance-puff",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:является свидетельством|отражает более широкую тенденцию|зада[её]т новый стандарт|играет (?:ключевую|поворотную|критически важную) роль|подч[её]ркивает (?:важность|значимость)|stands as a testament|serves as a testament|is a testament to|reflects broader trends|underscores (?:its|the) (?:importance|significance)|plays a (?:pivotal|crucial|vital) role|setting the stage for|marks a (?:pivotal|significant) (?:moment|milestone|shift)|has shaped (?:conversations|discussions|debates) about)(?:$|\P{L})`),
	},
	{
		"superficial-tail",
		regexp.MustCompile(`(?i)(?:,\s*тем самым\s+(?:обеспечивая|подч[её]ркивая|способствуя|повышая|улучшая|упрощая|отражая|создавая|демонстрируя)\p{L}*|,\s*(?:обеспечивая|подч[её]ркивая|способствуя|повышая|отражая|демонстрируя|усиливая)\s+(?:более\s+)?(?:высок|над[её]жн|масштабируем|прозрачн|эффективн|бесшовн|устойчив|значимост|важност|ценност)\p{L}*|,\s*(?:thereby\s+)?(?:highlighting|underscoring|emphasizing|ensuring|fostering|cultivating|showcasing|reflecting|symbolizing)\s+(?:the|its|their|a|an|seamless|greater|broader|ongoing|lasting)\b)`),
	},
	{
		"copula-avoidance",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:выступа(?:ет|ют) в качестве|служит (?:мощным\s+)?инструментом для|может похвастаться|(?:serves|stands|functions|operates) as (?:a|an)|boasts (?:a|an))(?:$|\P{L})`),
	},
	{
		"bureaucratic",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:комплексн\p{L}+\s+подход\p{L}*|в рамках данн\p{L}+|осуществля\p{L}+\s+\p{L}+ие|является мощным инструментом|в целях обеспечения|направленн\p{L}+\s+на повышение)(?:$|\P{L})`),
	},
	{
		"neuro-trope",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:бесшовн\p{L}+|выводит\s+\S+\s+на новый уровень|раскрыва\p{L}+\s+потенциал|трансформиру\p{L}+\s+подход|синерги\p{L}+|delve(?:s|d|ing)? into|seamless(?:ly)?|game[- ]changer|unlock(?:ing|s)? the potential|tapestry of|intricate interplay|vibrant ecosystem|meticulously crafted|bolstered by|deep dive into)(?:$|\P{L})`),
	},
	{
		"contrast-cliche",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:не просто\s+[^.,;!?]{2,50},\s*а\s+(?:настоящ|цел|полноценн|жив|мощн|фундаментальн|принципиальн)|не только\s+[^.,;!?]{2,40},\s*но и\s+(?:настоящ|цел|фундаментальн)|(?:is|are|was|were|it'?s)\s+not (?:just|merely|simply|only)\s+[^.,;!?]{2,50}[,;—]\s*(?:but(?:\s+also)?|it'?s)\s+\S+)`),
	},
	{
		"canned-assurance",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:в соответствии с лучшими практиками|не затрагивая существующую функциональность|сохраняя существующее поведение|улучшая читаемость и поддерживаемость|in accordance with best practices|adheres? to (?:best practices|industry standards)|preserving existing (?:behavior|functionality)|without affecting existing (?:behavior|functionality)|enhancing (?:clarity|readability) and maintainability)(?:$|\P{L})`),
	},
	{
		"vague-attribution",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:на основе доступной информации|эксперты (?:отмечают|сходятся во мнении)|многие пользователи отмечают|based on available information|industry reports (?:suggest|indicate|show)|observers have (?:noted|cited)|some critics argue|while specific details are (?:limited|scarce))(?:$|\P{L})`),
	},
	{
		"marketing-cliche",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:откройте новые горизонты|вс[её],?\s+что нужно для успеха|начните сво[её] путешествие|мощный инструмент для вашего бизнеса|elevate your\s+\S+|supercharge your\s+\S+|all-in-one solution|start your journey today)(?:$|\P{L})`),
	},
	{
		"bot-bureaucracy",
		regexp.MustCompile(`(?i)(?:^|\P{L})(?:ваш запрос успешно обработан|произошла непредвиденная ошибка,?\s+пожалуйста,?\s+попробуйте позже|в ближайшее время с вами свяжется|благодарим за обращение|your request has been successfully processed|an unexpected error occurred,?\s+please try again later)(?:$|\P{L})`),
	},
}

var (
	fenceRe          = regexp.MustCompile("^\\s*(`{3,}|~{3,})(.*)$")
	inlineBoldListRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+\.)\s+(?:\*\*[^*]{2,60}[:—–-]\*\*|\*\*[^*]{2,60}\*\*\s*[:—–-])\s+\S`)
	emojiLeadRe      = regexp.MustCompile(`^\s*(?:#{1,6}|[-*+]|\d+\.)\s+(?:🚀|✨|⚡|🎯|🔥|💡|✅|📌|🔍|🛠️|🛠|📊|🎉|💪|🌟|⚠️|⚠|📝|🔧|🧩|📈|🔒|🔑|🤖|👉)`)
	headingOrTableRe = regexp.MustCompile(`^\s*(?:#{1,6}\s|\|)`)
	listItemPrefixRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+\.)\s+`)
	blockquoteRe     = regexp.MustCompile(`^\s*>\s*`)
	listContIndentRe = regexp.MustCompile(`^(?:  +|\t)\S`)
)

// Soft AI vocabulary words: harmless alone, strong signal when 3+ distinct
// words cluster in a single prose paragraph (WP:AISIGNS density principle).
var softAIVocab = []struct {
	label string
	rx    *regexp.Regexp
}{
	{"crucial", regexp.MustCompile(`(?i)(?:^|\P{L})crucial(?:$|\P{L})`)},
	{"pivotal", regexp.MustCompile(`(?i)(?:^|\P{L})pivotal(?:$|\P{L})`)},
	{"foster", regexp.MustCompile(`(?i)(?:^|\P{L})foster(?:s|ed|ing)?(?:$|\P{L})`)},
	{"underscore", regexp.MustCompile(`(?i)(?:^|\P{L})underscore(?:s|d|ing)?(?:$|\P{L})`)},
	{"showcase", regexp.MustCompile(`(?i)(?:^|\P{L})showcase(?:s|d|ing)?(?:$|\P{L})`)},
	{"landscape", regexp.MustCompile(`(?i)(?:^|\P{L})landscape(?:$|\P{L})`)},
	{"enhance", regexp.MustCompile(`(?i)(?:^|\P{L})enhance(?:s|d|ing)?(?:$|\P{L})`)},
	{"enduring", regexp.MustCompile(`(?i)(?:^|\P{L})enduring(?:$|\P{L})`)},
	{"multifaceted", regexp.MustCompile(`(?i)(?:^|\P{L})multifaceted(?:$|\P{L})`)},
	{"leverage", regexp.MustCompile(`(?i)(?:^|\P{L})leverage(?:s|d|ing)?(?:$|\P{L})`)},
	{"align with", regexp.MustCompile(`(?i)(?:^|\P{L})aligns?\s+with(?:$|\P{L})`)},
	{"additionally", regexp.MustCompile(`(?i)(?:^|\P{L})additionally(?:$|\P{L})`)},
	{"notably", regexp.MustCompile(`(?i)(?:^|\P{L})notably(?:$|\P{L})`)},
	{"robust", regexp.MustCompile(`(?i)(?:^|\P{L})robust(?:$|\P{L})`)},
	{"holistic", regexp.MustCompile(`(?i)(?:^|\P{L})holistic(?:$|\P{L})`)},
	{"streamline", regexp.MustCompile(`(?i)(?:^|\P{L})streamline(?:s|d|ing)?(?:$|\P{L})`)},
	{"ключевой", regexp.MustCompile(`(?i)(?:^|\P{L})ключев\p{L}+(?:$|\P{L})`)},
	{"критически важный", regexp.MustCompile(`(?i)(?:^|\P{L})критически\s+важн\p{L}+(?:$|\P{L})`)},
	{"способствовать", regexp.MustCompile(`(?i)(?:^|\P{L})способству\p{L}+(?:$|\P{L})`)},
	{"подчёркивать", regexp.MustCompile(`(?i)(?:^|\P{L})подч[её]ркива\p{L}+(?:$|\P{L})`)},
	{"комплексный", regexp.MustCompile(`(?i)(?:^|\P{L})комплексн\p{L}+(?:$|\P{L})`)},
	{"масштабируемый", regexp.MustCompile(`(?i)(?:^|\P{L})масштабируем\p{L}+(?:$|\P{L})`)},
	{"инновационный", regexp.MustCompile(`(?i)(?:^|\P{L})инновационн\p{L}+(?:$|\P{L})`)},
	{"экосистема", regexp.MustCompile(`(?i)(?:^|\P{L})экосистем\p{L}+(?:$|\P{L})`)},
	{"трансформация", regexp.MustCompile(`(?i)(?:^|\P{L})трансформац\p{L}+(?:$|\P{L})`)},
}

// BuiltinCategories returns the sorted list of built-in detector categories.
func BuiltinCategories() []string {
	seen := map[string]bool{
		"inline-bold-list": true,
		"emoji-list":       true,
		"ai-vocab-density": true,
	}
	for _, m := range markers {
		seen[m.category] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// IsBuiltinCategory reports whether cat matches a built-in detector category (case-insensitively).
func IsBuiltinCategory(cat string) bool {
	target := strings.ToLower(strings.TrimSpace(cat))
	if target == "" {
		return false
	}
	for _, c := range BuiltinCategories() {
		if c == target {
			return true
		}
	}
	for _, c := range BuiltinCodeCategories() {
		if c == target {
			return true
		}
	}
	return false
}

func parseFenceLine(line string) (char byte, count int, isClose bool, ok bool) {
	m := fenceRe.FindStringSubmatch(line)
	if len(m) < 3 {
		return 0, 0, false, false
	}
	marker, rest := m[1], m[2]
	// Per CommonMark, a backtick code fence info string cannot contain backticks
	// (so inline code like ```foo``` on one line does not open a fenced block).
	if marker[0] == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, false, false
	}
	return marker[0], len(marker), strings.TrimSpace(rest) == "", true
}

func findFirstUnallowedMatch(text string, rx *regexp.Regexp, allow *compiledAllow, allowSpans [][2]int) string {
	offset := 0
	for offset < len(text) {
		loc := rx.FindStringIndex(text[offset:])
		if loc == nil {
			return ""
		}
		if offset > 0 && loc[0] == 0 {
			// Verify the match did not rely on a false start-of-string ^ anchor at offset.
			vloc := rx.FindStringIndex("a" + text[offset:])
			if vloc == nil || vloc[0] != 1 {
				_, sz := utf8.DecodeRuneInString(text[offset:])
				offset += sz
				continue
			}
		}
		absStart, absEnd := offset+loc[0], offset+loc[1]
		cStart, cEnd := trimMatchSpan(text, absStart, absEnd)
		rawTrimStart, rawTrimEnd := absStart, absEnd
		for rawTrimStart < rawTrimEnd && (text[rawTrimStart] == ' ' || text[rawTrimStart] == '\t') {
			rawTrimStart++
		}
		for rawTrimEnd > rawTrimStart && (text[rawTrimEnd-1] == ' ' || text[rawTrimEnd-1] == '\t') {
			rawTrimEnd--
		}
		isAllowed := allow != nil && (allow.isSpanAllowed(text, cStart, cEnd, allowSpans) ||
			allow.isSpanAllowed(text, rawTrimStart, rawTrimEnd, allowSpans))
		if !isAllowed {
			return strings.TrimSpace(text[absStart:absEnd])
		}
		next := cEnd
		if next <= absStart {
			next = absEnd
		}
		if next <= offset {
			_, sz := utf8.DecodeRuneInString(text[offset:])
			next = offset + sz
		}
		offset = next
	}
	return ""
}

// ScanText scans text with built-in Russian and English AI-slop markers.
func ScanText(text string) []Finding {
	findings, _ := ScanTextWithRules(text, nil)
	return findings
}

// ScanTextWithRules scans text using built-in markers plus optional project rules.
func ScanTextWithRules(text string, rules *ProjectRules) ([]Finding, error) {
	customBans, err := rules.compileBans()
	if err != nil {
		return nil, err
	}
	allows := rules.compileAllows()

	var findings []Finding
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	// Track fenced code blocks so code examples and logs are skipped.
	inFence := false
	var fenceChar byte
	fenceLen := 0

	// Structural accumulators.
	boldRunStart := 0
	boldRunCount := 0
	flushBoldRun := func() {
		if boldRunCount >= 3 && !rules.isCategoryDisabled("inline-bold-list") {
			findings = append(findings, Finding{
				Line:     boldRunStart,
				Category: "inline-bold-list",
				Snippet:  fmt.Sprintf("список из %d пунктов формата «- **Заголовок:** текст»", boldRunCount),
			})
		}
		boldRunStart = 0
		boldRunCount = 0
	}

	emojiFirstLine := 0
	emojiCount := 0

	// Paragraph accumulator for ai-vocab-density.
	paraStart := 0
	var paraLines []string
	flushParagraph := func() {
		if len(paraLines) == 0 {
			return
		}
		if !rules.isCategoryDisabled("ai-vocab-density") {
			paraText := strings.Join(paraLines, " ")
			paraAllowSpans := allows.findSpans(paraText)
			var matched []string
			for _, w := range softAIVocab {
				if allows.isExact(w.label) {
					continue
				}
				if snip := findFirstUnallowedMatch(paraText, w.rx, allows, paraAllowSpans); snip != "" {
					matched = append(matched, w.label)
				}
			}
			if len(matched) >= 3 {
				findings = append(findings, Finding{
					Line:     paraStart,
					Category: "ai-vocab-density",
					Snippet:  fmt.Sprintf("скопление AI-лексики в абзаце (%d): %s", len(matched), strings.Join(matched, ", ")),
				})
			}
		}
		paraStart = 0
		paraLines = nil
	}

	for i, line := range lines {
		lineNum := i + 1

		if ch, count, isClose, ok := parseFenceLine(line); ok {
			if !inFence {
				flushBoldRun()
				flushParagraph()
				inFence = true
				fenceChar = ch
				fenceLen = count
				continue
			}
			if ch == fenceChar && count >= fenceLen && isClose {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if inFence {
			continue
		}

		lineAllowSpans := allows.findSpans(line)

		// Line-level built-in markers.
		for _, m := range markers {
			if rules.isCategoryDisabled(m.category) {
				continue
			}
			if snip := findFirstUnallowedMatch(line, m.rx, allows, lineAllowSpans); snip != "" {
				findings = append(findings, Finding{
					Line:     lineNum,
					Category: m.category,
					Snippet:  snip,
				})
			}
		}

		// Project-specific ban rules.
		for _, b := range customBans {
			if rules.isCategoryDisabled(b.category) {
				continue
			}
			if snip := findFirstUnallowedMatch(line, b.rx, allows, lineAllowSpans); snip != "" {
				findings = append(findings, Finding{
					Line:       lineNum,
					Category:   b.category,
					Snippet:    snip,
					Suggestion: b.suggestion,
				})
			}
		}

		// Structural check: consecutive inline-header bold list items
		// (tolerates loose-list blank lines and indented wrapped continuations).
		if inlineBoldListRe.MatchString(line) {
			if boldRunCount == 0 {
				boldRunStart = lineNum
			}
			boldRunCount++
		} else if boldRunCount > 0 {
			trimmedForBold := strings.TrimSpace(line)
			if trimmedForBold != "" && !listContIndentRe.MatchString(line) {
				flushBoldRun()
			}
		}

		// Structural check: decorative emojis on headings / list items.
		if emojiLeadRe.MatchString(line) {
			if emojiFirstLine == 0 {
				emojiFirstLine = lineNum
			}
			emojiCount++
		}

		// Prose paragraph accumulation for ai-vocab-density (also covers list items and blockquotes).
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || headingOrTableRe.MatchString(line):
			flushParagraph()
		case listItemPrefixRe.MatchString(line):
			flushParagraph()
			itemText := strings.TrimSpace(listItemPrefixRe.ReplaceAllString(line, ""))
			if itemText != "" {
				paraStart = lineNum
				paraLines = append(paraLines, itemText)
			}
		case blockquoteRe.MatchString(line):
			quoteText := strings.TrimSpace(blockquoteRe.ReplaceAllString(line, ""))
			if quoteText == "" {
				flushParagraph()
			} else {
				if paraStart == 0 {
					paraStart = lineNum
				}
				paraLines = append(paraLines, quoteText)
			}
		default:
			if paraStart == 0 {
				paraStart = lineNum
			}
			paraLines = append(paraLines, trimmed)
		}
	}

	flushBoldRun()
	flushParagraph()

	if emojiCount >= 3 && !rules.isCategoryDisabled("emoji-list") {
		findings = append(findings, Finding{
			Line:     emojiFirstLine,
			Category: "emoji-list",
			Snippet:  fmt.Sprintf("%d заголовков/пунктов с декоративными эмодзи", emojiCount),
		})
	}

	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Category < findings[j].Category
	})

	return findings, nil
}

// ScanFile reads path and returns all AI-slop findings using built-in rules plus
// auto-discovered .yah/slop.json if present.
func ScanFile(path string) ([]Finding, error) {
	var rules *ProjectRules
	if rulesPath := FindRulesPath(filepath.Dir(path)); rulesPath != "" {
		loaded, err := LoadRules(rulesPath)
		if err != nil {
			return nil, err
		}
		rules = loaded
	}
	return ScanFileWithRules(path, rules)
}

// ScanFileWithRules reads path and scans it with the provided ProjectRules (may be nil).
func ScanFileWithRules(path string, rules *ProjectRules) ([]Finding, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ScanTextWithRules(string(data), rules)
}
