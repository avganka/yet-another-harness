package ask

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// Keep all agent-provided strings in argv, never interpolated into AppleScript source.
const dialogScript = `
on run argv
    set promptText to item 1 of argv
    set choices to items 2 thru -1 of argv
    set end of choices to "Свой ответ…"
    set picked to choose from list choices with title "Planner" with prompt promptText OK button name "Ответить" cancel button name "Пропустить"
    if picked is false then return ""
    if item 1 of picked is not last item of choices then return item 1 of picked
    try
        return text returned of (display dialog promptText with title "Planner" default answer "" buttons {"Пропустить", "Ответить"} default button 2 cancel button 1)
    on error number -128
        return ""
    end try
end run
`

const confirmScript = `
on run argv
    set promptText to item 1 of argv
    set positive to item 2 of argv
    try
        set picked to button returned of (display dialog promptText with title "Planner" buttons {"Позже", "Нужны правки", positive} cancel button 1)
        if picked is positive then return "confirm"
        return "changes"
    on error number -128
        return "later"
    end try
end run
`

// Runner executes osascript (injectable in tests).
type Runner func(ctx context.Context, script string, argv ...string) (string, error)

// DefaultRunner executes /usr/bin/osascript on macOS.
func DefaultRunner(ctx context.Context, script string, argv ...string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("Системный диалог доступен только на macOS.")
	}
	args := append([]string{"-e", script, "--"}, argv...)
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errBuf.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("Диалог Planner недоступен: %s", detail)
	}
	return strings.TrimSpace(outBuf.String()), nil
}

// Question asks a single multiple-choice question with 2-3 options (first marked recommended).
func Question(ctx context.Context, runner Runner, question string, options []string) (string, error) {
	if len(options) < 2 || len(options) > 3 {
		return "", errors.New("Нужно два или три варианта.")
	}
	if runner == nil {
		runner = DefaultRunner
	}
	choices := make([]string, len(options))
	for i, v := range options {
		choices[i] = fmt.Sprintf("%d. %s", i+1, v)
	}
	choices[0] += " (рекомендую)"
	argv := append([]string{question}, choices...)
	return runner(ctx, dialogScript, argv...)
}

// Confirm displays a macOS confirmation dialog for spec, review, sync, or finish stages.
func Confirm(ctx context.Context, runner Runner, stage, slug, version string) (string, error) {
	if runner == nil {
		runner = DefaultRunner
	}
	var question, positive string
	switch stage {
	case "finish":
		question = fmt.Sprintf("%s — выполнить показанный план завершения %s со всеми перечисленными действиями?", slug, version)
		positive = "Выполнить план"
	case "sync":
		question = fmt.Sprintf("%s — синхронизировать ветку с базой %s, разрешить конфликты и прогнать проверки? После rebase потребуется новое ревью.", slug, version)
		positive = "Синхронизировать"
	case "spec":
		question = fmt.Sprintf("%s — согласовать ревизию %s и запустить Builder с локальными коммитами в ветке фичи?", slug, version)
		positive = "Согласовать и запустить"
	case "review":
		question = fmt.Sprintf("%s — передать на ревью код %s? Включает до трёх раундов исправлений.", slug, version)
		positive = "Передать на ревью"
	default:
		return "", fmt.Errorf("Неизвестный этап подтверждения: %s.", stage)
	}
	choice, err := runner(ctx, confirmScript, question, positive)
	if err != nil {
		return "", err
	}
	if choice == "confirm" || choice == "changes" {
		return choice, nil
	}
	return "later", nil
}
