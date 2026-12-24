"""Ask one Planner question on macOS when the chat lacks interactive input."""
import argparse
import json
import subprocess
import sys

# Keep all agent-provided strings in argv, never in AppleScript source.
DIALOG = '''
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
'''


def ask(question, options):
    choices = [f"{i}. {value}" for i, value in enumerate(options, 1)]
    choices[0] += " (рекомендую)"
    result = subprocess.run(["/usr/bin/osascript", "-e", DIALOG, "--", question, *choices],
                            text=True, capture_output=True, check=True)
    return result.stdout.strip() or None


CONFIRM_DIALOG = '''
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
'''


def confirm(stage, slug, version):
    if stage == "finish":
        question = f"{slug} — влить {version} в локальную main и удалить worktree, его чаты и локальную ветку?"
        positive = "Влить и удалить worktree"
    elif stage == "sync":
        question = f"{slug} — подтянуть локальную main ({version}) в ветку фичи, разрешить конфликты и прогнать проверки без повторного ревью?"
        positive = "Подтянуть main"
    elif stage == "spec":
        question = f"{slug} — согласовать ревизию {version} и запустить Builder с локальными коммитами в ветке фичи?"
        positive = "Согласовать и запустить"
    else:
        question = f"{slug} — передать на ревью код {version}? Включает до трёх раундов исправлений."
        positive = "Передать на ревью"
    result = subprocess.run(["/usr/bin/osascript", "-e", CONFIRM_DIALOG, "--", question, positive],
                            text=True, capture_output=True, check=True)
    choice = result.stdout.strip()
    return choice if choice in ("confirm", "changes") else "later"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--confirm", choices=("spec", "review", "sync", "finish"))
    parser.add_argument("question")
    parser.add_argument("options", nargs="+")
    args = parser.parse_args()
    if args.confirm and len(args.options) != 1:
        parser.error("Для подтверждения нужны slug и ревизия или SHA.")
    if not args.confirm and not 2 <= len(args.options) <= 3:
        parser.error("Нужно два или три варианта.")
    if sys.platform != "darwin":
        parser.error("Системный диалог доступен только на macOS.")
    try:
        answer = (confirm(args.confirm, args.question, args.options[0]) if args.confirm
                  else ask(args.question, args.options))
        print(json.dumps({"answer": answer}, ensure_ascii=False))
    except (OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"Диалог Planner недоступен: {error}")
