package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"yah/internal/core"
	"yah/internal/slop"
)

func loadExplicitRulesFile(path string) (*slop.ProjectRules, error) {
	if strings.TrimSpace(path) == "" {
		return nil, exitCodeError{code: 2, msg: "Путь к файлу правил не может быть пустым."}
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, exitCodeError{code: 1, msg: fmt.Sprintf("Файл правил недоступен: %v", err)}
	}
	if info.IsDir() {
		return nil, exitCodeError{code: 1, msg: fmt.Sprintf("Ожидался файл правил, а не папка: %s", path)}
	}
	loaded, err := slop.LoadRules(path)
	if err != nil {
		return nil, exitCodeError{code: 1, msg: err.Error()}
	}
	return loaded, nil
}

func runGatesSlop(args []string) error {
	const usage = `Использование:
  yah gates slop [--rules <path> | --no-project-rules] <files...>
  yah gates slop --code [--base <ref>] [--rules <path> | --no-project-rules] [paths...]
  yah gates slop rules [--file <path>]
  yah gates slop learn [--file <path>] [--ban <шаблон> [--regex] [--replace <замена>] [--category <категория>] [--note <пояснение>]] [--allow <термин>] [--rule <правило> [--type all|article|ticket|docs|public]] [--example-bad <было> --example-good <стало>] [--disable <категория>] [--enable <категория>]`
	if len(args) == 0 {
		return exitCodeError{code: 2, msg: usage}
	}
	switch args[0] {
	case "learn":
		return runGatesSlopLearn(args[1:])
	case "rules":
		return runGatesSlopRules(args[1:])
	}
	if hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}

	var explicitRulesPath string
	hasExplicitRules := false
	noProjectRules := false
	codeMode := false
	var baseRef string
	var files []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--code":
			codeMode = true
		case "--base":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --base требует ref или SHA."}
			}
			i++
			baseRef = args[i]
		case "--rules":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --rules требует путь к файлу."}
			}
			i++
			explicitRulesPath = args[i]
			hasExplicitRules = true
		case "--no-project-rules":
			noProjectRules = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return exitCodeError{code: 2, msg: fmt.Sprintf("Неизвестный флаг: %s\n%s", args[i], usage)}
			}
			files = append(files, args[i])
		}
	}
	if hasExplicitRules && noProjectRules {
		return exitCodeError{code: 2, msg: "Флаги --rules и --no-project-rules несовместимы."}
	}
	if baseRef != "" && !codeMode {
		return exitCodeError{code: 2, msg: "Флаг --base используется только вместе с --code."}
	}
	if !codeMode && len(files) == 0 {
		return exitCodeError{code: 2, msg: usage}
	}

	var explicitRules *slop.ProjectRules
	if hasExplicitRules {
		loaded, err := loadExplicitRulesFile(explicitRulesPath)
		if err != nil {
			return err
		}
		explicitRules = loaded
	}

	if codeMode {
		cwd, err := os.Getwd()
		if err != nil {
			return exitCodeError{code: 1, msg: err.Error()}
		}
		res, err := slop.CheckCodeRatchet(context.Background(), core.NewExecGitRunner(), slop.CodeRatchetOptions{
			Root:           cwd,
			BaseRef:        baseRef,
			Paths:          files,
			ExplicitRules:  explicitRules,
			NoProjectRules: noProjectRules,
		})
		if err != nil {
			return exitCodeError{code: 1, msg: err.Error()}
		}
		if res.Passed {
			fmt.Println("CLEAN")
			return nil
		}
		for _, v := range res.Violations {
			fmt.Printf("ratchet [%s]: %d -> %d\n", v.Category, v.BaseCount, v.CurrentCount)
		}
		for _, f := range res.Findings {
			fmt.Printf("%s:%d: [%s] %s\n", f.File, f.Line, f.Category, f.Snippet)
		}
		return exitCodeError{code: 1}
	}

	total := 0
	for _, p := range files {
		var (
			findings []slop.Finding
			err      error
		)
		switch {
		case noProjectRules:
			findings, err = slop.ScanFileWithRules(p, nil)
		case explicitRules != nil:
			findings, err = slop.ScanFileWithRules(p, explicitRules)
		default:
			findings, err = slop.ScanFile(p)
		}
		if err != nil {
			return exitCodeError{code: 1, msg: fmt.Sprintf("%s: %v", p, err)}
		}
		for _, f := range findings {
			if f.Suggestion != "" {
				fmt.Printf("%s:%d: [%s] %s (замена: %s)\n", p, f.Line, f.Category, f.Snippet, f.Suggestion)
			} else {
				fmt.Printf("%s:%d: [%s] %s\n", p, f.Line, f.Category, f.Snippet)
			}
			total++
		}
	}
	if total == 0 {
		fmt.Println("CLEAN")
		return nil
	}
	return exitCodeError{code: 1}
}

func runGatesSlopRules(args []string) error {
	const usage = "Использование: yah gates slop rules [--file <path>]"
	if hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}
	var rulesPath string
	explicitFile := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--file":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --file требует путь к файлу."}
			}
			i++
			rulesPath = args[i]
			explicitFile = true
		default:
			return exitCodeError{code: 2, msg: usage}
		}
	}
	var (
		rules *slop.ProjectRules
		err   error
	)
	if explicitFile {
		rules, err = loadExplicitRulesFile(rulesPath)
		if err != nil {
			return err
		}
	} else {
		cwd, _ := os.Getwd()
		rulesPath = slop.FindRulesPath(cwd)
		if rulesPath == "" {
			fmt.Println(slop.FormatRules("", nil))
			return nil
		}
		rules, err = slop.LoadRules(rulesPath)
		if err != nil {
			return exitCodeError{code: 1, msg: err.Error()}
		}
	}
	fmt.Println(slop.FormatRules(rulesPath, rules))
	return nil
}

func runGatesSlopLearn(args []string) error {
	const usage = `Использование: yah gates slop learn [параметры]
  --ban <шаблон>          Добавить запрещённый штамп/фразу проекта
  --regex                 Трактовать --ban как Go regex
  --replace <замена>      Рекомендуемая замена для --ban
  --category <имя>        Категория для --ban (по умолчанию project-ban)
  --note <пояснение>      Короткое пояснение для --ban
  --allow <термин>        Добавить легитимный термин проекта (можно повторять)
  --rule <правило>        Записать правило стиля проекта для $de-slop (можно повторять)
  --type <тип>            Область для --rule / --example: all|article|ticket|docs|public
  --example-bad <было>    Плохой пример (используется вместе с --example-good)
  --example-good <стало>  Хороший пример (используется вместе с --example-bad)
  --disable <категория>   Отключить встроенную категорию детектора (можно повторять)
  --enable <категория>    Вернуть ранее отключённую категорию (можно повторять)
  --file <path>           Путь к файлу правил (по умолчанию .yah/slop.json в корне проекта)`
	if hasHelpFlag(args) {
		fmt.Println(usage)
		return nil
	}

	var (
		rulesPath   string
		banPat      string
		banRegex    bool
		banReplace  string
		banCategory string
		banNote     string
		allowTerms  []string
		styleRules  []string
		ruleType    string
		exampleBad  string
		exampleGood string
		disableCats []string
		enableCats  []string
	)
	setOnce := func(flagName string, dst *string, val string) error {
		if *dst != "" {
			return exitCodeError{code: 2, msg: fmt.Sprintf("Флаг %s нельзя указывать повторно в одном вызове.", flagName)}
		}
		*dst = val
		return nil
	}
	for i := 0; i < len(args); i++ {
		nextVal := func(flagName string) (string, error) {
			if i+1 >= len(args) {
				return "", exitCodeError{code: 2, msg: fmt.Sprintf("Флаг %s требует значение.", flagName)}
			}
			i++
			return args[i], nil
		}
		var (
			val string
			err error
		)
		switch args[i] {
		case "--file":
			if val, err = nextVal("--file"); err == nil {
				err = setOnce("--file", &rulesPath, val)
			}
		case "--ban":
			if val, err = nextVal("--ban"); err == nil {
				err = setOnce("--ban", &banPat, val)
			}
		case "--regex":
			banRegex = true
		case "--replace":
			if val, err = nextVal("--replace"); err == nil {
				err = setOnce("--replace", &banReplace, val)
			}
		case "--category":
			if val, err = nextVal("--category"); err == nil {
				err = setOnce("--category", &banCategory, val)
			}
		case "--note":
			if val, err = nextVal("--note"); err == nil {
				err = setOnce("--note", &banNote, val)
			}
		case "--allow":
			if val, err = nextVal("--allow"); err == nil {
				allowTerms = append(allowTerms, val)
			}
		case "--rule":
			if val, err = nextVal("--rule"); err == nil {
				styleRules = append(styleRules, val)
			}
		case "--type":
			if val, err = nextVal("--type"); err == nil {
				err = setOnce("--type", &ruleType, val)
			}
		case "--example-bad":
			if val, err = nextVal("--example-bad"); err == nil {
				err = setOnce("--example-bad", &exampleBad, val)
			}
		case "--example-good":
			if val, err = nextVal("--example-good"); err == nil {
				err = setOnce("--example-good", &exampleGood, val)
			}
		case "--disable":
			if val, err = nextVal("--disable"); err == nil {
				disableCats = append(disableCats, val)
			}
		case "--enable":
			if val, err = nextVal("--enable"); err == nil {
				enableCats = append(enableCats, val)
			}
		default:
			return exitCodeError{code: 2, msg: fmt.Sprintf("Неизвестный параметр: %s\n%s", args[i], usage)}
		}
		if err != nil {
			return err
		}
	}

	if banPat == "" && len(allowTerms) == 0 && len(styleRules) == 0 && exampleBad == "" && exampleGood == "" && len(disableCats) == 0 && len(enableCats) == 0 {
		return exitCodeError{code: 2, msg: usage}
	}
	if banPat == "" && (banRegex || banReplace != "" || banCategory != "" || banNote != "") {
		return exitCodeError{code: 2, msg: "Флаги --regex, --replace, --category и --note используются только вместе с --ban."}
	}
	if ruleType != "" && len(styleRules) == 0 && exampleBad == "" && exampleGood == "" {
		return exitCodeError{code: 2, msg: "Флаг --type используется только вместе с --rule или --example-bad/--example-good."}
	}
	if (exampleBad == "") != (exampleGood == "") {
		return exitCodeError{code: 2, msg: "Для примера передайте оба флага: --example-bad и --example-good."}
	}

	allCats := append(slop.BuiltinCategories(), slop.BuiltinCodeCategories()...)
	for _, cat := range disableCats {
		if !slop.IsBuiltinCategory(cat) {
			return exitCodeError{code: 2, msg: fmt.Sprintf("Неизвестная категория %q для --disable (доступны: %s).", cat, strings.Join(allCats, ", "))}
		}
	}

	if rulesPath == "" {
		cwd, _ := os.Getwd()
		rulesPath = slop.DefaultSavePath(cwd)
	}
	rules, err := slop.LoadRules(rulesPath)
	if err != nil {
		return exitCodeError{code: 1, msg: err.Error()}
	}

	for _, cat := range enableCats {
		if !slop.IsBuiltinCategory(cat) {
			foundDisabled := false
			for _, existing := range rules.DisableCategories {
				if strings.EqualFold(existing, strings.TrimSpace(cat)) {
					foundDisabled = true
					break
				}
			}
			if !foundDisabled {
				return exitCodeError{code: 2, msg: fmt.Sprintf("Неизвестная категория %q для --enable (доступны: %s).", cat, strings.Join(allCats, ", "))}
			}
		}
	}

	var changes []string
	if banPat != "" {
		changed, err := rules.AddBan(slop.BanRule{
			Pattern:  banPat,
			Regex:    banRegex,
			Category: banCategory,
			Replace:  banReplace,
			Note:     banNote,
		})
		if err != nil {
			return exitCodeError{code: 2, msg: err.Error()}
		}
		if changed {
			changes = append(changes, fmt.Sprintf("ban %q", banPat))
		}
	}
	for _, term := range allowTerms {
		if rules.AddAllow(term) {
			changes = append(changes, fmt.Sprintf("allow %q", term))
		}
	}
	for _, sr := range styleRules {
		changed, err := rules.AddStyleRule(ruleType, sr)
		if err != nil {
			return exitCodeError{code: 2, msg: err.Error()}
		}
		if changed {
			changes = append(changes, "rule")
		}
	}
	if exampleBad != "" {
		changed, err := rules.AddExample(ruleType, exampleBad, exampleGood)
		if err != nil {
			return exitCodeError{code: 2, msg: err.Error()}
		}
		if changed {
			changes = append(changes, "example")
		}
	}
	for _, cat := range disableCats {
		if rules.DisableCategory(cat) {
			changes = append(changes, fmt.Sprintf("disable %s", strings.ToLower(strings.TrimSpace(cat))))
		}
	}
	for _, cat := range enableCats {
		if rules.EnableCategory(cat) {
			changes = append(changes, fmt.Sprintf("enable %s", strings.ToLower(strings.TrimSpace(cat))))
		}
	}

	if len(changes) == 0 {
		fmt.Printf("Без изменений (%s)\n", rulesPath)
		return nil
	}
	if err := slop.SaveRules(rulesPath, rules); err != nil {
		return exitCodeError{code: 1, msg: err.Error()}
	}
	fmt.Printf("Обновлено %s: %s\n", rulesPath, strings.Join(changes, ", "))
	return nil
}
