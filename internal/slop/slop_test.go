package slop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func hasCategory(findings []Finding, cat string) bool {
	for _, f := range findings {
		if f.Category == cat {
			return true
		}
	}
	return false
}

func TestScanTextCleanAndSlop(t *testing.T) {
	clean := strings.Join([]string{
		"Функция экспортирует таблицу заказов в CSV с экранированием кавычек.",
		"Кэш — это слой поверх PostgreSQL с TTL 60 секунд.",
		"Эта проверка играет роль страховки при деплое, и она критична только для billing.",
		"- **Таймаут:** 30 секунд.",
		"- **Повторы:** 3 попытки.",
		"Single crucial detail does not make a paragraph AI slop.",
	}, "\n") + "\n"
	if got := ScanText(clean); len(got) != 0 {
		t.Fatalf("expected clean text, got %+v", got)
	}

	slopText := "Привет! Вот вариант решения:\nВ современном мире стоит отметить, что это бесшовный подход.\nIt is worth noting that this is a game-changer.\n"
	got := ScanText(slopText)
	if len(got) < 4 {
		t.Fatalf("expected >=4 slop findings (including mid-line Cyrillic), got %+v", got)
	}
	if !hasCategory(got, "chatbot-filler") {
		t.Fatalf("expected mid-line Cyrillic chatbot-filler match, got %+v", got)
	}
}

func TestAISignsCategories(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "ai-artifact utm",
			text: "См. подробности https://example.com/post?utm_source=chatgpt.com\n",
			want: "ai-artifact",
		},
		{
			name: "ai-artifact placeholder",
			text: "Ссылка на документацию: [вставьте ссылку на RFC]\n",
			want: "ai-artifact",
		},
		{
			name: "significance-puff ru",
			text: "Этот релиз является свидетельством зрелости команды.\n",
			want: "significance-puff",
		},
		{
			name: "significance-puff en",
			text: "The redesign stands as a testament to engineering discipline.\n",
			want: "significance-puff",
		},
		{
			name: "superficial-tail ru",
			text: "Добавили индекс по user_id, тем самым обеспечивая высокую скорость поиска.\n",
			want: "superficial-tail",
		},
		{
			name: "superficial-tail en",
			text: "We added a Redis cache, highlighting its commitment to speed.\n",
			want: "superficial-tail",
		},
		{
			name: "copula-avoidance ru",
			text: "Сервис выступает в качестве шлюза авторизации.\n",
			want: "copula-avoidance",
		},
		{
			name: "copula-avoidance en",
			text: "The daemon serves as a lightweight job runner.\n",
			want: "copula-avoidance",
		},
		{
			name: "canned-assurance ticket ru",
			text: "Рефакторинг выполнен в соответствии с лучшими практиками и не затрагивая существующую функциональность.\n",
			want: "canned-assurance",
		},
		{
			name: "canned-assurance ticket en",
			text: "Updated the handler while preserving existing behavior and enhancing readability and maintainability.\n",
			want: "canned-assurance",
		},
		{
			name: "contrast-cliche en",
			text: "This tool is not just a linter, but also a workflow accelerator.\n",
			want: "contrast-cliche",
		},
		{
			name: "vague-attribution en",
			text: "Industry reports suggest that latency matters.\n",
			want: "vague-attribution",
		},
		{
			name: "marketing-cliche ru",
			text: "Откройте новые горизонты вместе с нашим сервисом.\n",
			want: "marketing-cliche",
		},
		{
			name: "marketing-cliche en",
			text: "Supercharge your workflow with an all-in-one solution.\n",
			want: "marketing-cliche",
		},
		{
			name: "bot-bureaucracy ru",
			text: "Ваш запрос успешно обработан. Благодарим за обращение.\n",
			want: "bot-bureaucracy",
		},
		{
			name: "bot-bureaucracy en",
			text: "An unexpected error occurred, please try again later.\n",
			want: "bot-bureaucracy",
		},
		{
			name: "filler-phrase en conclusion",
			text: "In conclusion, this architecture reduces retries.\n",
			want: "filler-phrase",
		},
		{
			name: "filler-phrase en summarize",
			text: "To summarize, we migrated two services.\n",
			want: "filler-phrase",
		},
		{
			name: "filler-phrase ru challenges",
			text: "## Вызовы и перспективы\nНесмотря на эти сложности, будущее проекта светлое.\n",
			want: "filler-phrase",
		},
		{
			name: "inline-bold-list loose and wrapped",
			text: "- **Скорость:** ответы стали быстрее\n  на 40 мс.\n\n- **Надёжность:** меньше сбоев.\n\n- **Удобство:** проще настраивать.\n",
			want: "inline-bold-list",
		},
		{
			name: "ai-vocab-density inside bullet",
			text: "- This robust platform helps teams foster collaboration across a crucial landscape.\n",
			want: "ai-vocab-density",
		},
		{
			name: "ai-vocab-density inside blockquote",
			text: "> This robust platform helps teams foster collaboration across a crucial landscape.\n",
			want: "ai-vocab-density",
		},
		{
			name: "inline-bold-list threshold",
			text: "- **Скорость:** ответы стали быстрее.\n- **Надёжность:** меньше сбоев.\n- **Удобство:** проще настраивать.\n",
			want: "inline-bold-list",
		},
		{
			name: "emoji-list threshold",
			text: "## 🚀 Цели\n- ⚡ Быстрый запуск\n- ✅ Простая проверка\n",
			want: "emoji-list",
		},
		{
			name: "ai-vocab-density en paragraph",
			text: "This robust platform helps teams foster collaboration across a crucial landscape.\n",
			want: "ai-vocab-density",
		},
		{
			name: "ai-vocab-density ru paragraph",
			text: "Наша инновационная экосистема предлагает комплексный и масштабируемый подход к задачам.\n",
			want: "ai-vocab-density",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScanText(tc.text)
			if !hasCategory(got, tc.want) {
				t.Fatalf("expected category %q for %q, got %+v", tc.want, tc.text, got)
			}
		})
	}
}

func TestSkipsFencedCodeBlocks(t *testing.T) {
	doc := strings.Join([]string{
		"Обычное описание тикета.",
		"```markdown",
		"Вот вариант: в современном мире это бесшовный game-changer.",
		"https://example.com?utm_source=chatgpt.com",
		"```",
		"~~~text",
		"It is worth noting that this serves as a testament.",
		"~~~",
		"После блока кода всё чисто.",
	}, "\n") + "\n"
	if got := ScanText(doc); len(got) != 0 {
		t.Fatalf("expected fenced code blocks to be ignored, got %+v", got)
	}
}

func TestProjectRulesLearnAndAutoDiscover(t *testing.T) {
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, ".yah", "slop.json")

	rules := &ProjectRules{}
	changed, err := rules.AddBan(BanRule{
		Pattern: "оптимизировать воронку",
		Replace: "поднять конверсию шага",
	})
	if err != nil || !changed {
		t.Fatalf("AddBan failed: changed=%v err=%v", changed, err)
	}
	if changed2, err := rules.AddBan(BanRule{
		Pattern: "оптимизировать воронку",
		Replace: "поднять конверсию шага",
	}); err != nil || changed2 {
		t.Fatalf("expected deduplicated AddBan, got changed=%v err=%v", changed2, err)
	}
	if !rules.AddAllow("SeamlessAuth") || !rules.AddAllow("seamless") {
		t.Fatal("expected AddAllow to record terms")
	}
	if _, err := rules.AddStyleRule("ticket", "Структура: Проблема → Факты → Критерии приёмки."); err != nil {
		t.Fatalf("AddStyleRule: %v", err)
	}
	if _, err := rules.AddStyleRule("public", "Сообщения бота не длиннее 3 строк."); err != nil {
		t.Fatalf("AddStyleRule public: %v", err)
	}
	if _, err := rules.AddStyleRule("interface", "Неподдерживаемый тип."); err == nil {
		t.Fatal("expected error for unsupported type interface")
	}
	if _, err := rules.AddExample("article", "выступает в качестве шлюза", "работает как шлюз"); err != nil {
		t.Fatalf("AddExample: %v", err)
	}
	rules.DisableCategory("emoji-list")

	if err := SaveRules(rulesPath, rules); err != nil {
		t.Fatalf("SaveRules: %v", err)
	}

	subDir := filepath.Join(dir, "docs", "tickets")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ticketPath := filepath.Join(subDir, "PAY-42.md")
	content := strings.Join([]string{
		"## 🚀 PAY-42",
		"- ⚡ Используем SeamlessAuth для seamless входа.",
		"- ✅ Нужно оптимизировать воронку оплаты.",
	}, "\n") + "\n"
	if err := os.WriteFile(ticketPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	findings, err := ScanFile(ticketPath)
	if err != nil {
		t.Fatalf("ScanFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding (project-ban only; allow & disable_categories applied), got %+v", findings)
	}
	if findings[0].Category != "project-ban" || findings[0].Suggestion != "поднять конверсию шага" {
		t.Fatalf("unexpected finding: %+v", findings[0])
	}

	formatted := FormatRules(rulesPath, rules)
	if !strings.Contains(formatted, "оптимизировать воронку") || !strings.Contains(formatted, "Критерии приёмки") {
		t.Fatalf("unexpected FormatRules output:\n%s", formatted)
	}
}

func TestInlineTripleBacktickDoesNotSwallowRemainder(t *testing.T) {
	doc := strings.Join([]string{
		"```code``` — пример inline-кода с тройными бэктиками.",
		"В современном мире это бесшовный подход.",
	}, "\n") + "\n"
	got := ScanText(doc)
	if !hasCategory(got, "empty-intro") || !hasCategory(got, "neuro-trope") {
		t.Fatalf("inline triple-backtick code must not open an unclosed fence; got %+v", got)
	}
}

func TestCompileBanRegexCaseSensitivity(t *testing.T) {
	rx, err := CompileBan(BanRule{Pattern: `(?:foo|bar)\s+widget`, Regex: true})
	if err != nil {
		t.Fatalf("CompileBan non-capturing group: %v", err)
	}
	if !rx.MatchString("FOO widget") {
		t.Fatal("expected non-capturing group regex ban to be case-insensitive by default")
	}

	rxExact, err := CompileBan(BanRule{Pattern: `(?-i)ExactBrand`, Regex: true})
	if err != nil {
		t.Fatalf("CompileBan explicit (?-i): %v", err)
	}
	if rxExact.MatchString("exactbrand") || !rxExact.MatchString("ExactBrand") {
		t.Fatal("expected explicit (?-i) flag to remain case-sensitive")
	}
}

func TestAllowBoundariesAndMultipleMatchesOnSameLine(t *testing.T) {
	rules := &ProjectRules{
		Allow: []string{"ai", "Seamless-Auth"},
	}

	// Short allow term "ai" must NOT suppress "as an ai language model" or "maintainability".
	text := strings.Join([]string{
		"As an AI language model I cannot do that.",
		"Updated handler while enhancing readability and maintainability.",
		// Allowed "Seamless-Auth" at start of line must NOT hide a separate "seamless" later on the same line.
		"Используем Seamless-Auth для seamless входа.",
		// Standalone allowed term should be suppressed.
		"Используем Seamless-Auth для входа.",
	}, "\n") + "\n"

	got, err := ScanTextWithRules(text, rules)
	if err != nil {
		t.Fatalf("ScanTextWithRules: %v", err)
	}
	if !hasCategory(got, "ai-artifact") {
		t.Fatalf("allow 'ai' must not suppress ai-artifact, got %+v", got)
	}
	if !hasCategory(got, "canned-assurance") {
		t.Fatalf("allow 'ai' must not suppress canned-assurance ('maintainability'), got %+v", got)
	}
	neuroLines := []int{}
	for _, f := range got {
		if f.Category == "neuro-trope" {
			neuroLines = append(neuroLines, f.Line)
		}
	}
	if len(neuroLines) != 1 || neuroLines[0] != 3 {
		t.Fatalf("expected neuro-trope only on line 3 (unallowed second 'seamless'), got lines=%v findings=%+v", neuroLines, got)
	}
}

func TestAllowHandlesMarkdownHyphensAndLineAnchors(t *testing.T) {
	rules := &ProjectRules{
		Allow: []string{"seamless", "foo-bar"},
		Ban: []BanRule{
			{Pattern: `^foo`, Regex: true, Category: "start-only"},
		},
	}

	// Markdown wrappers and hyphenated compounds must be allowed.
	clean := "Используем `seamless`, **seamless** и seamless-режим.\n"
	got, err := ScanTextWithRules(clean, rules)
	if err != nil {
		t.Fatalf("ScanTextWithRules: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected allowed markdown/hyphen variants to be clean, got %+v", got)
	}

	// Start-of-line ^ regex must NOT falsely match mid-line after an allowed prefix.
	anchored := "foo-bar ещё foo в середине\n"
	got, err = ScanTextWithRules(anchored, rules)
	if err != nil {
		t.Fatalf("ScanTextWithRules anchored: %v", err)
	}
	if hasCategory(got, "start-only") {
		t.Fatalf("expected ^foo not to match mid-line after allowed foo-bar, got %+v", got)
	}

	// Zero-width regex on Cyrillic text must remain UTF-8 safe and terminate cleanly.
	zwRules := &ProjectRules{
		Allow: []string{"тест"},
		Ban:   []BanRule{{Pattern: `^`, Regex: true, Category: "zw"}},
	}
	if _, err := ScanTextWithRules("тест и ещё текст\n", zwRules); err != nil {
		t.Fatalf("zero-width regex scan failed: %v", err)
	}
}

func TestSlopCanaries(t *testing.T) {
	// 1. Every built-in text category must have a working negative canary fixture.
	textCanaries := map[string]string{
		"ai-artifact":       "См. https://example.com?utm_source=chatgpt.com\n",
		"ai-vocab-density":  "Эта инновационная платформа формирует устойчивую экосистему и ускоряет трансформацию процессов.\n",
		"bot-bureaucracy":   "Ваш запрос успешно обработан, благодарим за обращение.\n",
		"bureaucratic":      "Применим комплексный подход в целях обеспечения надёжности.\n",
		"canned-assurance":  "Реализовано в соответствии с лучшими практиками, сохраняя существующее поведение.\n",
		"chatbot-filler":    "Отличный вопрос! Вот вариант решения:\n",
		"contrast-cliche":   "Это не просто обновление, а целая революция.\n",
		"copula-avoidance":  "Сервис выступает в качестве шлюза.\n",
		"emoji-list":        "- 🚀 Быстрый запуск\n- ✨ Чистый код\n- 🔥 Высокая скорость\n",
		"empty-intro":       "В современном мире технологии развиваются стремительно.\n",
		"filler-phrase":     "Стоит отметить, что система работает стабильно.\n",
		"inline-bold-list":  "- **Скорость:** высокая производительность.\n- **Надёжность:** строгие проверки.\n- **Простота:** минимум настроек.\n",
		"marketing-cliche":  "Откройте новые горизонты с нашим решением!\n",
		"neuro-trope":       "Это решение обеспечивает бесшовную интеграцию.\n",
		"significance-puff": "Этот релиз является свидетельством зрелости команды.\n",
		"superficial-tail":  "Добавили кэш, тем самым обеспечивая высокую скорость.\n",
		"vague-attribution": "На основе доступной информации, эксперты отмечают рост.\n",
	}

	builtinText := BuiltinCategories()
	for _, cat := range builtinText {
		sample, ok := textCanaries[cat]
		if !ok {
			t.Fatalf("missing negative canary fixture for BuiltinCategories() entry %q", cat)
		}
		findings := ScanText(sample)
		if !hasCategory(findings, cat) {
			t.Fatalf("canary for %q did not trigger; findings=%+v", cat, findings)
		}
	}

	// 2. Every built-in code-slop category (#9) must have a working negative canary fixture.
	codeCanaries := map[string]map[string][]byte{
		"duplicate-test-bodies": {
			"dup_test.go": []byte(`package sample
import "testing"
func helperCheck(t *testing.T, v int) {
	if v <= 0 { t.Fatal("bad") }
}
func TestOne(t *testing.T) {
	x := 1 + 2
	y := x * 3
	if y != 9 { t.Fatalf("got %d", y) }
	helperCheck(t, y)
}
func TestTwo(t *testing.T) {
	x := 1 + 2
	y := x * 3
	if y != 9 { t.Fatalf("got %d", y) }
	helperCheck(t, y)
}
`),
		},
		"forwarding-functions": {
			"fwd.go": []byte(`package sample
func target(a, b int) int { return a + b }
func wrapper(a, b int) int { return target(a, b) }
`),
		},
		"identical-functions": {
			"ident.go": []byte(`package sample
func calcA(x int) int {
	res := x * 2
	res += 5
	if res > 10 { return res }
	return 10
}
func calcB(x int) int {
	res := x * 2
	res += 5
	if res > 10 { return res }
	return 10
}
`),
		},
		"mock-only-tests": {
			"mock_test.go": []byte(`package sample
import "testing"
type fakeRepo struct{ val string }
func (f *fakeRepo) Get() string { return f.val }
func TestMockOnly(t *testing.T) {
	repo := &fakeRepo{val: "ok"}
	if repo.Get() != "ok" {
		t.Fatal("fail")
	}
}
`),
		},
		"skipped-tests": {
			"skip_test.go": []byte(`package sample
import "testing"
func TestSkipped(t *testing.T) {
	t.Skip("not implemented")
}
`),
		},
	}

	builtinCode := BuiltinCodeCategories()
	for _, cat := range builtinCode {
		files, ok := codeCanaries[cat]
		if !ok {
			t.Fatalf("missing negative canary fixture for BuiltinCodeCategories() entry %q", cat)
		}
		findings, err := ScanGoFiles(files, nil)
		if err != nil {
			t.Fatalf("ScanGoFiles(%s): %v", cat, err)
		}
		found := false
		for _, f := range findings {
			if f.Category == cat {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("code-slop canary for %q did not trigger; findings=%+v", cat, findings)
		}
	}

	// 3. Canary: disabling a rule in .yah/slop.json relative to base commit is blocked by CheckCodeRatchet.
	ctx := context.Background()
	git := core.NewExecGitRunner()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(repo, ".yah"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, ".yah", "slop.json"), []byte(`{"disable_categories":[]}`), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n"), 0o644)
	_, _ = git.Run(ctx, repo, "add", ".")
	_, _ = git.Run(ctx, repo, "commit", "-m", "base")
	baseSHA, _ := git.Run(ctx, repo, "rev-parse", "HEAD")

	_ = os.WriteFile(filepath.Join(repo, ".yah", "slop.json"), []byte(`{"disable_categories":["skipped-tests"]}`), 0o644)
	_, _ = git.Run(ctx, repo, "add", ".yah/slop.json")
	_, _ = git.Run(ctx, repo, "commit", "-m", "weaken slop")

	if _, err := CheckCodeRatchet(ctx, git, CodeRatchetOptions{
		Root:    repo,
		BaseRef: baseSHA,
	}); err == nil {
		t.Fatal("canary failed: disabling a rule in .yah/slop.json relative to base was not blocked")
	}
}
