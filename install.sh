#!/usr/bin/env bash
set -euo pipefail
shopt -s nullglob

usage() {
    printf 'Использование: bash install.sh [путь-к-проекту] [--dry-run] [--with-hooks]\n'
    printf 'Без пути установка идёт в текущую папку.\n'
    printf '--with-hooks дополнительно ставит git-гардрейлы (запрет прямых коммитов в main и git push).\n'
}

fail() {
    printf 'Установка прервана — %s\n' "$1" >&2
    exit 1
}

project=""
dry_run=0
with_hooks=0
for argument in "$@"; do
    case "$argument" in
        --dry-run) dry_run=1 ;;
        --with-hooks) with_hooks=1 ;;
        -h|--help) usage; exit 0 ;;
        -*) fail "Неизвестный параметр: $argument" ;;
        *)
            [[ -z "$project" ]] || fail 'Укажи только одну папку проекта.'
            project="$argument"
            ;;
    esac
done

starter=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
template="$starter/project"
workflow='docs/agent-workflow'
target=$(cd -P -- "${project:-$PWD}" 2>/dev/null && pwd -P) || fail "Папка проекта недоступна: $project"

check_directory() {
    local directory="$1" physical
    if [[ -e "$directory" || -L "$directory" ]]; then
        physical=$(cd -P -- "$directory" 2>/dev/null && pwd -P) || fail "Ожидалась папка: $directory"
        case "$physical" in
            "$target"|"${target%/}/"*) ;;
            *) fail "Путь выходит за пределы проекта: $directory" ;;
        esac
    fi
}

check_parent_directories() {
    local relative="$1"
    while [[ "$relative" == */* ]]; do
        relative=${relative%/*}
        check_directory "$target/$relative"
    done
}

matches_previous_version() {
    local relative="$1" destination="$2" expected recorded digest
    if command -v shasum >/dev/null 2>&1; then
        digest=$(shasum -a 256 < "$destination") || return 1
    elif command -v sha256sum >/dev/null 2>&1; then
        digest=$(sha256sum < "$destination") || return 1
    else
        return 1
    fi
    while read -r expected recorded; do
        if [[ "$relative" == "$recorded" && "${digest%% *}" == "$expected" ]]; then
            return 0
        fi
    done < "$starter/previous-workflow.txt"
    return 1
}

[[ -f "$template/AGENTS.md" && -f "$template/.agents/skills/planner/SKILL.md" && -f "$starter/previous-workflow.txt" ]] ||
    fail "Шаблон неполный: $template"

files=("$template/AGENTS.md")
for source in "$template/$workflow/"*.{md,py,sh,txt}; do
    [[ -f "$source" ]] && files+=("$source")
done
for source in "$template/.agents/skills/"*/SKILL.md "$template/.agents/skills/"*/agents/openai.yaml; do
    [[ -f "$source" ]] && files+=("$source")
done

actions=()
for source in "${files[@]}"; do
    relative=${source#"$template/"}
    destination="$target/$relative"
    check_parent_directories "$relative"
    if [[ "$relative" == AGENTS.md && -f "$destination" ]]; then
        actions+=('Сохранить существующий')
    elif [[ -L "$destination" ]]; then
        fail "Ожидался обычный файл: $destination"
    elif [[ -e "$destination" ]]; then
        [[ -f "$destination" ]] || fail "Ожидался обычный файл: $destination"
        if cmp -s -- "$source" "$destination"; then
            actions+=('Уже на месте')
        elif matches_previous_version "$relative" "$destination"; then
            actions+=('Обновить')
        else
            fail "В проекте уже есть другая версия: $destination"
        fi
    else
        actions+=('Добавить')
    fi
done

staged=''
trap 'if [[ -n "$staged" ]]; then rm -f -- "$staged"; fi' EXIT
save_file() {
    local source="$1" relative="$2" action="$3" destination="$target/$2"
    local parent=${destination%/*}
    check_parent_directories "$relative"
    mkdir -p -- "$parent" || fail "Не удалось создать папку: $parent"
    check_parent_directories "$relative"
    staged=$(mktemp "$parent/.orca-install.XXXXXX") || fail "Не удалось создать временный файл в $parent"
    cat -- "$source" > "$staged" || fail "Не удалось подготовить файл: $destination"
    if [[ -d "$destination" || -L "$destination" ]]; then
        fail "Ожидался обычный файл: $destination"
    fi
    if [[ "$action" == 'Обновить' ]]; then
        [[ -f "$destination" ]] && matches_previous_version "$relative" "$destination" || fail "Файл изменился после проверки: $destination"
        mv -f -- "$staged" "$destination" || fail "Не удалось обновить файл: $destination"
    elif ! ln -- "$staged" "$destination" 2>/dev/null; then
        [[ -f "$destination" && ! -L "$destination" ]] && cmp -s -- "$staged" "$destination" || fail "Не удалось добавить файл: $destination"
    fi
    rm -f -- "$staged"
    staged=''
}

for index in "${!files[@]}"; do
    source=${files[$index]}
    relative=${source#"$template/"}
    action=${actions[$index]}
    if [[ "$dry_run" == 0 && ( "$action" == 'Добавить' || "$action" == 'Обновить' ) ]]; then
        save_file "$source" "$relative" "$action"
    fi
    printf '%s — %s\n' "$action" "$relative"
done

if [[ "$with_hooks" == 1 ]]; then
    if [[ "$dry_run" == 1 ]]; then
        printf 'Установить git-хуки — .git/hooks/{pre-commit,pre-push}\n'
    else
        (cd -- "$target" && python3 -B "$target/$workflow/gates.py" install-hooks)
    fi
elif [[ "$dry_run" == 0 ]]; then
    hooks_installed=0
    git_common=$(git -C "$target" rev-parse --git-common-dir 2>/dev/null || true)
    if [[ -n "$git_common" ]]; then
        [[ "$git_common" = /* ]] || git_common="$target/$git_common"
        if [[ -f "$git_common/hooks/pre-commit" ]] && grep -q '# orca-git-guardrail' "$git_common/hooks/pre-commit" 2>/dev/null; then
            hooks_installed=1
        elif [[ -t 0 && -t 1 ]]; then
            printf '\nУстановить git-гардрейлы (запрет прямых коммитов в main и git push)? [y/N]: '
            read -r answer || answer=''
            if [[ "$answer" =~ ^[yYдД]$ ]]; then
                (cd -- "$target" && python3 -B "$target/$workflow/gates.py" install-hooks)
                hooks_installed=1
            fi
        fi
    fi

    hints=()
    if [[ -n "$git_common" && "$hooks_installed" == 0 ]]; then
        hints+=("Git-гардрейлы: python3 -B $workflow/gates.py install-hooks (или перезапусти install.sh с --with-hooks)")
    fi
    if [[ ! -f "$target/ARCHITECTURE.md" ]]; then
        hints+=("Профиль проекта (экономит контекст): cp $workflow/ARCHITECTURE-TEMPLATE.md ARCHITECTURE.md и заполни ≤60 строк")
    fi
    if [[ ! -f "$target/.orca-gates.json" && ! -f "$target/$workflow/gates.json" ]]; then
        hints+=("Быстрые проверки до Reviewer: создай .orca-gates.json с {\"routine_checks\": [\"...\"]}")
    fi
    if [[ -f "$target/AGENTS.md" ]] && ! grep -q 'ARCHITECTURE.md' "$target/AGENTS.md" 2>/dev/null; then
        hints+=("В AGENTS.md можно добавить строку: «Если в корне есть ARCHITECTURE.md, прочитай его перед разведкой репозитория.»")
    fi
    if (( ${#hints[@]} > 0 )); then
        printf '\nОпциональные настройки для этого проекта:\n'
        for hint in "${hints[@]}"; do
            printf '  • %s\n' "$hint"
        done
    fi
fi
