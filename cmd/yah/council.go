package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"yah/internal/core"
	"yah/internal/council"
)

func cmdCouncil(ctx context.Context, args []string) error {
	return runCouncilCmd(ctx, args, os.Stdin, os.Stdout, os.Stderr, nil, nil)
}

func runCouncilCmd(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	execOverride council.ExecFunc,
	lookPathOverride council.LookPathFunc,
) error {
	const usage = `Использование:
  yah council [--slug <slug>] [--file <path>]... [--members <spec>] [--timeout <sec>] [--dir <path>] [--out <path>] [--json] [--dry-run] [текст брифа...]

Независимый read-only консилиум моделей с обезличенной подачей и разными линзами (critic, minimalist, architect).

Флаги:
  --slug <slug>       Подхватить docs/features/<slug>/{analysis,spec,review}.md в бриф
  --file <path>       Добавить файл в бриф (можно указывать несколько раз)
  --members <spec>    Участники: <agent>[:<model>[#<effort>]][@<lens>], через запятую
                      Пример: claude:sonnet@critic,codex@minimalist,antigravity:gemini-4-neon#high@architect
  --timeout <sec>     Таймаут на каждого участника в секундах (по умолчанию 180 или из .yah.json)
  --dir <path>        Рабочая директория репозитория для read-only проверки кода
  --out <path>        Сохранить итоговый отчёт в файл (по умолчанию вывод в stdout)
  --json              Вывести результат в JSON
  --dry-run           Собрать обезличенные промпты без запуска CLI (режим manual)

Примеры:
  yah council --slug auth-refactor
  yah council --file docs/rfc.md --members claude@critic,codex@minimalist
  yah council <<'EOF'
  Задача: ...
  Кандидат-решение: ...
  EOF`

	if hasHelpFlag(args) {
		fmt.Fprintln(stdout, usage)
		return nil
	}

	var (
		slug            string
		files           []string
		membersSpec     string
		membersProvided bool
		timeoutSec      int
		dir             string
		outPath         string
		asJSON          bool
		dryRun          bool
		positional      []string
	)

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		switch arg {
		case "--slug":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --slug требует имя фичи."}
			}
			i++
			slug = strings.TrimSpace(args[i])
		case "--file", "-f":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --file требует путь к файлу."}
			}
			i++
			files = append(files, args[i])
		case "--members":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --members требует список участников."}
			}
			i++
			membersSpec = args[i]
			membersProvided = true
		case "--timeout":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --timeout требует число секунд."}
			}
			i++
			v, err := strconv.Atoi(strings.TrimSpace(args[i]))
			if err != nil || v <= 0 {
				return exitCodeError{code: 2, msg: fmt.Sprintf("Некорректный --timeout: %q (ожидается положительное целое число секунд).", args[i])}
			}
			timeoutSec = v
		case "--dir":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --dir требует путь к директории."}
			}
			i++
			dir = strings.TrimSpace(args[i])
		case "--out", "-o":
			if i+1 >= len(args) {
				return exitCodeError{code: 2, msg: "Флаг --out требует путь к файлу."}
			}
			i++
			outPath = strings.TrimSpace(args[i])
		case "--json":
			asJSON = true
		case "--dry-run":
			dryRun = true
		default:
			if strings.HasPrefix(arg, "-") {
				return exitCodeError{code: 2, msg: fmt.Sprintf("Неизвестный флаг: %s\n\n%s", arg, usage)}
			}
			positional = append(positional, arg)
		}
	}

	workDir, err := resolveCouncilWorkDir(ctx, dir)
	if err != nil {
		return err
	}

	cfg, err := core.LoadGateConfig(workDir)
	if err != nil {
		return err
	}

	var explicitMembers []council.Member
	if membersProvided {
		if strings.TrimSpace(membersSpec) == "" {
			return exitCodeError{code: 2, msg: "список участников --members пуст"}
		}
		explicitMembers, err = council.ParseMemberSpecs(membersSpec)
		if err != nil {
			return exitCodeError{code: 2, msg: err.Error()}
		}
	}
	members, err := council.ResolveMembers(explicitMembers, cfg.Council, lookPathOverride)
	if err != nil {
		return err
	}

	if timeoutSec <= 0 {
		if cfg.Council != nil && cfg.Council.TimeoutSeconds > 0 {
			timeoutSec = cfg.Council.TimeoutSeconds
		} else {
			timeoutSec = council.DefaultTimeoutSeconds
		}
	}

	brief, sources, err := buildCouncilBrief(workDir, dir != "", slug, files, positional, stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(brief) == "" {
		return exitCodeError{code: 2, msg: "Не передан материал для консилиума.\n\n" + usage}
	}

	if !asJSON && !dryRun && stderr != nil {
		names := make([]string, 0, len(members))
		for _, m := range members {
			names = append(names, m.Name)
		}
		fmt.Fprintf(stderr, "Запускаю консилиум (%d): %s (таймаут %ds)...\n", len(members), strings.Join(names, ", "), timeoutSec)
	}

	report, runErr := council.Run(ctx, council.Options{
		Dir:            workDir,
		Brief:          brief,
		SourceLabels:   sources,
		Members:        members,
		TimeoutSeconds: timeoutSec,
		DryRun:         dryRun,
		Exec:           execOverride,
		LookPath:       lookPathOverride,
	})

	if report != nil {
		var rendered string
		if asJSON {
			encoded, merr := json.MarshalIndent(report, "", "  ")
			if merr != nil {
				return merr
			}
			rendered = string(encoded) + "\n"
		} else {
			rendered = council.FormatMarkdown(report)
		}

		if outPath != "" {
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return err
			}
			if err := core.WriteFileAtomic(outPath, []byte(rendered), 0o644); err != nil {
				return err
			}
			if stdout != nil {
				fmt.Fprintf(stdout, "Отчёт консилиума сохранён: %s\n", outPath)
			}
		} else if stdout != nil {
			fmt.Fprint(stdout, rendered)
		}
	}

	return runErr
}

func resolveCouncilWorkDir(ctx context.Context, explicit string) (string, error) {
	base := strings.TrimSpace(explicit)
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		base = wd
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("Рабочая директория недоступна: %s", base)
	}
	if explicit == "" {
		git := core.NewExecGitRunner()
		if top, err := git.Run(ctx, abs, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
			if r, err := filepath.EvalSymlinks(strings.TrimSpace(top)); err == nil {
				return r, nil
			}
			return strings.TrimSpace(top), nil
		}
	}
	return abs, nil
}

func buildCouncilBrief(workDir string, dirExplicit bool, slug string, files, positional []string, stdin io.Reader) (string, []string, error) {
	var sections []string
	var sources []string

	if slug != "" {
		if !core.ValidSlug(slug) {
			return "", nil, exitCodeError{code: 2, msg: fmt.Sprintf("Некорректный slug %q (ожидаются строчные латинские буквы, цифры и дефисы).", slug)}
		}
		featDir := filepath.Join(workDir, "docs", "features", slug)
		foundAny := false
		for _, name := range []string{"analysis.md", "spec.md", "review.md"} {
			p := filepath.Join(featDir, name)
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			text := strings.TrimSpace(string(data))
			if text == "" {
				continue
			}
			foundAny = true
			rel := filepath.ToSlash(filepath.Join("docs", "features", slug, name))
			sources = append(sources, rel)
			sections = append(sections, fmt.Sprintf("### Артефакт: %s\n\n%s", rel, text))
		}
		if !foundAny {
			return "", nil, fmt.Errorf("В %s не найдено непустых файлов (analysis.md, spec.md, review.md).", featDir)
		}
	}

	for _, f := range files {
		p := f
		if !filepath.IsAbs(p) {
			if dirExplicit {
				cand := filepath.Join(workDir, p)
				if _, cerr := os.Stat(cand); cerr == nil {
					p = cand
				}
			} else if _, err := os.Stat(p); err != nil {
				cand := filepath.Join(workDir, p)
				if _, cerr := os.Stat(cand); cerr == nil {
					p = cand
				}
			}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return "", nil, fmt.Errorf("Не удалось прочитать файл %s: %w", f, err)
		}
		text := strings.TrimSpace(string(data))
		if text == "" {
			continue
		}
		sources = append(sources, f)
		sections = append(sections, fmt.Sprintf("### Файл: %s\n\n%s", f, text))
	}

	if len(positional) > 0 {
		text := strings.TrimSpace(strings.Join(positional, " "))
		if text != "" {
			sources = append(sources, "args")
			sections = append(sections, text)
		}
	}

	if stdin != nil && shouldReadStdin(stdin) {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return "", nil, fmt.Errorf("Ошибка чтения stdin: %w", err)
		}
		text := strings.TrimSpace(string(data))
		if text != "" {
			sources = append(sources, "stdin")
			sections = append(sections, text)
		}
	}

	return strings.Join(sections, "\n\n---\n\n"), sources, nil
}

func shouldReadStdin(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return true
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) == 0
}
