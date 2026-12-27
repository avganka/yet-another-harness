#!/usr/bin/env bash
set -euo pipefail
shopt -s nullglob

usage() {
    printf 'Использование:\n'
    printf '  bash install.sh [путь-к-проекту] [--dry-run] [--with-hooks] [--workspace] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --register <путь-к-сервису> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --migrate-from <single-repo> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--keep-artifacts] [--dry-run]\n'
    printf '  bash install.sh [путь-к-workspace] --unregister <имя> [--remove-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --sync [--no-commit] | --list | --status\n'
    printf '\nБез пути работа идёт с текущей папкой.\n'
    printf -- '--with-hooks дополнительно ставит git-гардрейлы (запрет прямых коммитов в основную ветку и git push).\n'
    printf -- '--workspace инициализирует пустой multi-repo контейнер (workspace.json + .gitignore).\n'
    printf -- '--migrate-from переносит существующий single-repo харнесс в multi-repo workspace.\n'
    printf -- '--no-commit не коммитит автоматически обновлённые файлы харнесса в Git.\n'
}

fail() {
    printf 'Установка прервана — %s\n' "$1" >&2
    exit 1
}

project=""
dry_run=0
with_hooks=0
workspace_mode=0
auto_commit=1
ws_action=""
register_path=""
register_name=""
register_branch=""
register_kind=""
unregister_name=""
remove_hooks=0
keep_artifacts=0

require_value() {
    local flag="$1" remaining="$2"
    (( remaining >= 2 )) || fail "Флаг $flag требует значение."
}

set_ws_action() {
    [[ -z "$ws_action" ]] || fail "Нельзя совмещать $ws_action и $1."
    ws_action="$1"
}

while (( $# > 0 )); do
    argument="$1"
    case "$argument" in
        --dry-run) dry_run=1; shift ;;
        --with-hooks) with_hooks=1; shift ;;
        --workspace) workspace_mode=1; shift ;;
        --no-commit) auto_commit=0; shift ;;
        --register)
            require_value "$argument" "$#"
            set_ws_action "register"
            register_path="$2"
            shift 2
            ;;
        --migrate-from)
            require_value "$argument" "$#"
            set_ws_action "migrate"
            register_path="$2"
            shift 2
            ;;
        --name)
            require_value "$argument" "$#"
            register_name="$2"
            shift 2
            ;;
        --default-branch)
            require_value "$argument" "$#"
            register_branch="$2"
            shift 2
            ;;
        --kind)
            require_value "$argument" "$#"
            register_kind="$2"
            shift 2
            ;;
        --unregister)
            require_value "$argument" "$#"
            set_ws_action "unregister"
            unregister_name="$2"
            shift 2
            ;;
        --remove-hooks) remove_hooks=1; shift ;;
        --keep-artifacts) keep_artifacts=1; shift ;;
        --sync) set_ws_action "sync"; shift ;;
        --list) set_ws_action "list"; shift ;;
        --status) set_ws_action "status"; shift ;;
        -h|--help) usage; exit 0 ;;
        -*) fail "Неизвестный параметр: $argument" ;;
        *)
            [[ -z "$project" ]] || fail 'Укажи только одну папку проекта.'
            project="$argument"
            shift
            ;;
    esac
done

starter=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
template="$starter/project"
workflow='docs/agent-workflow'
target=$(cd -P -- "${project:-$PWD}" 2>/dev/null && pwd -P) || fail "Папка проекта недоступна: $project"

commit_managed_files() {
    local message="$1" output_stream="$2"
    shift 2
    (( auto_commit == 1 && dry_run == 0 )) || return 0
    (( $# > 0 )) || return 0
    git -C "$target" rev-parse --is-inside-work-tree >/dev/null 2>&1 || return 0

    local git_dir op
    git_dir=$(git -C "$target" rev-parse --absolute-git-dir 2>/dev/null || true)
    if [[ -n "$git_dir" ]]; then
        for op in MERGE_HEAD CHERRY_PICK_HEAD REVERT_HEAD rebase-merge rebase-apply sequencer; do
            if [[ -e "$git_dir/$op" ]]; then
                printf 'Предупреждение: автокоммит пропущен (не завершена операция Git: %s).\n' "$op" >&2
                return 0
            fi
        done
    fi

    local dirty_paths=() p status_out
    for p in "$@"; do
        status_out=$(git -C "$target" status --porcelain --untracked-files=all -- "$p" 2>/dev/null || true)
        if [[ -n "$status_out" ]]; then
            dirty_paths+=("$p")
        fi
    done
    (( ${#dirty_paths[@]} > 0 )) || return 0

    if ! git -C "$target" add -A -- "${dirty_paths[@]}" >/dev/null 2>&1; then
        printf 'Предупреждение: не удалось подготовить файлы харнесса к коммиту.\n' >&2
        return 0
    fi

    local commit_out sha
    if git -C "$target" rev-parse --verify HEAD >/dev/null 2>&1; then
        commit_out=$(ORCA_ALLOW_MAIN_COMMIT=1 git -C "$target" commit --only -m "$message" -- "${dirty_paths[@]}" 2>&1) || {
            printf 'Предупреждение: не удалось автоматически закоммитить изменения харнесса: %s\n' "$commit_out" >&2
            return 0
        }
    else
        commit_out=$(ORCA_ALLOW_MAIN_COMMIT=1 git -C "$target" commit -m "$message" -- "${dirty_paths[@]}" 2>&1) || {
            printf 'Предупреждение: не удалось автоматически закоммитить изменения харнесса: %s\n' "$commit_out" >&2
            return 0
        }
    fi
    sha=$(git -C "$target" rev-parse --short HEAD 2>/dev/null || true)
    if [[ "$output_stream" == "stderr" ]]; then
        printf 'Автокоммит — %s (%s)\n' "$sha" "$message" >&2
    else
        printf 'Автокоммит — %s (%s)\n' "$sha" "$message"
    fi
}

if [[ -n "$ws_action" ]]; then
    [[ "$workspace_mode" == 0 ]] || fail "Не совмещай --workspace с --$ws_action."
    if [[ "$ws_action" == "migrate" ]]; then
        resolved_repo=$(cd -P -- "$register_path" 2>/dev/null && pwd -P) || fail "Папка сервиса недоступна: $register_path"
        if [[ "$dry_run" == 1 ]]; then
            ws_script="$template/$workflow/workspace.py"
        else
            if [[ ! -f "$target/$workflow/workspace.py" || ! -f "$target/workspace.json" ]]; then
                pre_cmd=(python3 -B "$template/$workflow/workspace.py" migrate "$resolved_repo" --workspace-root "$target" --template-root "$starter" --dry-run)
                [[ -z "$register_name" ]] || pre_cmd+=(--name "$register_name")
                [[ -z "$register_branch" ]] || pre_cmd+=(--default-branch "$register_branch")
                [[ -z "$register_kind" ]] || pre_cmd+=(--kind "$register_kind")
                [[ "$keep_artifacts" == 0 ]] || pre_cmd+=(--keep-artifacts)
                (cd -- "$target" && "${pre_cmd[@]}" >/dev/null)
                init_cmd=(bash "${BASH_SOURCE[0]}" "$target" --workspace --no-commit)
                [[ "$with_hooks" == 0 ]] || init_cmd+=(--with-hooks)
                "${init_cmd[@]}" >&2
            fi
            ws_script="$target/$workflow/workspace.py"
        fi
        cmd=(python3 -B "$ws_script" migrate "$resolved_repo" --workspace-root "$target" --template-root "$starter")
        [[ -z "$register_name" ]] || cmd+=(--name "$register_name")
        [[ -z "$register_branch" ]] || cmd+=(--default-branch "$register_branch")
        [[ -z "$register_kind" ]] || cmd+=(--kind "$register_kind")
        [[ "$with_hooks" == 0 ]] || cmd+=(--with-hooks)
        [[ "$keep_artifacts" == 0 ]] || cmd+=(--keep-artifacts)
        [[ "$dry_run" == 0 ]] || cmd+=(--dry-run)
        (cd -- "$target" && "${cmd[@]}")
        exit 0
    fi
    ws_script="$target/$workflow/workspace.py"
    [[ -f "$ws_script" && -f "$target/workspace.json" ]] ||
        fail "Папка $target не инициализирована как workspace. Сначала выполни: bash install.sh $target --workspace"
    case "$ws_action" in
        register)
            resolved_repo=$(cd -P -- "$register_path" 2>/dev/null && pwd -P) || fail "Папка сервиса недоступна: $register_path"
            cmd=(python3 -B "$ws_script" register "$resolved_repo")
            [[ -z "$register_name" ]] || cmd+=(--name "$register_name")
            [[ -z "$register_branch" ]] || cmd+=(--default-branch "$register_branch")
            [[ -z "$register_kind" ]] || cmd+=(--kind "$register_kind")
            [[ "$with_hooks" == 0 ]] || cmd+=(--with-hooks)
            (cd -- "$target" && "${cmd[@]}")
            svc_label="${register_name:-$(basename -- "$resolved_repo")}"
            commit_managed_files "chore(harness): register $svc_label" "stderr" workspace.json docs/workspace-services.md .agents/skills
            ;;
        unregister)
            cmd=(python3 -B "$ws_script" unregister "$unregister_name")
            [[ "$remove_hooks" == 0 ]] || cmd+=(--remove-hooks)
            (cd -- "$target" && "${cmd[@]}")
            commit_managed_files "chore(harness): unregister $unregister_name" "stderr" workspace.json docs/workspace-services.md .agents/skills
            ;;
        sync)
            (cd -- "$target" && python3 -B "$ws_script" sync)
            commit_managed_files "chore(harness): sync workspace services" "stderr" docs/workspace-services.md .agents/skills
            ;;
        list|status)
            (cd -- "$target" && python3 -B "$ws_script" "$ws_action")
            ;;
    esac
    exit 0
fi

[[ -z "$register_name" && -z "$register_branch" && -z "$register_kind" && "$remove_hooks" == 0 && "$keep_artifacts" == 0 ]] ||
    fail "Флаги --name, --default-branch, --kind, --remove-hooks и --keep-artifacts используются только с командами workspace."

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

touched_files=()
had_updates=0
for index in "${!files[@]}"; do
    source=${files[$index]}
    relative=${source#"$template/"}
    action=${actions[$index]}
    if [[ "$dry_run" == 0 && ( "$action" == 'Добавить' || "$action" == 'Обновить' ) ]]; then
        save_file "$source" "$relative" "$action"
        touched_files+=("$relative")
        [[ "$action" == 'Обновить' ]] && had_updates=1
    fi
    printf '%s — %s\n' "$action" "$relative"
done

workspace_existed=0
[[ -f "$target/workspace.json" ]] && workspace_existed=1
if [[ "$workspace_mode" == 1 ]]; then
    if [[ "$dry_run" == 1 ]]; then
        if [[ "$workspace_existed" == 1 ]]; then
            printf 'Сохранить существующий — workspace.json\n'
        else
            printf 'Добавить — workspace.json (пустой контейнер multi-repo)\n'
        fi
        printf 'Обновить — .gitignore (repos/, workspace.local.json)\n'
    else
        (cd -- "$target" && python3 -B "$target/$workflow/workspace.py" init "$target" >/dev/null)
        touched_files+=(workspace.json .gitignore)
        printf 'Готов — workspace.json и .gitignore (multi-repo контейнер)\n'
    fi
fi

if [[ "$dry_run" == 0 && ${#touched_files[@]} -gt 0 ]]; then
    if [[ "$workspace_mode" == 1 ]]; then
        if [[ "$workspace_existed" == 1 ]]; then
            commit_msg="chore(harness): update multi-repo workspace"
        else
            commit_msg="chore(harness): initialize multi-repo workspace"
        fi
    elif [[ "$had_updates" == 1 ]]; then
        commit_msg="chore(harness): update workflow files"
    else
        commit_msg="chore(harness): install workflow files"
    fi
    commit_managed_files "$commit_msg" "stdout" "${touched_files[@]}"
fi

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
    if [[ "$workspace_mode" == 1 ]]; then
        hints+=("Зарегистрировать сервис: bash $starter/install.sh $target --register <путь-к-сервису> [--default-branch main] [--with-hooks]")
        hints+=("Обновить подтянутые профили и скиллы сервисов: bash $starter/install.sh $target --sync")
        hints+=("Отвязать сервис: bash $starter/install.sh $target --unregister <имя>")
    fi
    if [[ -n "$git_common" && "$hooks_installed" == 0 ]]; then
        hints+=("Git-гардрейлы: python3 -B $workflow/gates.py install-hooks (или перезапусти install.sh с --with-hooks)")
    fi
    if [[ ! -f "$target/ARCHITECTURE.md" ]]; then
        hints+=("Профиль проекта (экономит контекст): cp $workflow/ARCHITECTURE-TEMPLATE.md ARCHITECTURE.md и заполни ≤60 строк")
    fi
    if [[ "$workspace_mode" == 0 && "$workspace_existed" == 0 && ! -f "$target/.orca-gates.json" && ! -f "$target/$workflow/gates.json" ]]; then
        hints+=("Быстрые проверки до Reviewer: создай .orca-gates.json с {\"routine_checks\": [\"...\"]}")
    fi
    if [[ -f "$target/AGENTS.md" ]] && ! grep -q 'ARCHITECTURE.md' "$target/AGENTS.md" 2>/dev/null; then
        hints+=("В AGENTS.md можно добавить строку: «Если в корне есть ARCHITECTURE.md, прочитай его перед разведкой репозитория.»")
    fi
    if [[ -f "$target/AGENTS.md" ]] && ! grep -q 'role-orchestrator.md' "$target/AGENTS.md" 2>/dev/null; then
        hints+=("Для защиты main от прямых правок добавь в AGENTS.md правило Оркестратора: «На основной ветке без роли фичи не правь код — работай как Оркестратор по docs/agent-workflow/role-orchestrator.md.»")
    fi
    if (( ${#hints[@]} > 0 )); then
        printf '\nОпциональные настройки для этого проекта:\n'
        for hint in "${hints[@]}"; do
            printf '  • %s\n' "$hint"
        done
    fi
fi
