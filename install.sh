#!/usr/bin/env bash
set -euo pipefail

usage() {
    printf 'Использование:\n'
    printf '  bash install.sh [путь-к-проекту] -i | --interactive   # интерактивный мастер настройки\n'
    printf '  bash install.sh [путь-к-проекту] [--profile minimal|standard|full] [--dry-run] [--with-hooks] [--workspace] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --register <путь-к-сервису> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --migrate-from <single-repo> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--keep-artifacts] [--dry-run]\n'
    printf '  bash install.sh [путь-к-workspace] --unregister <имя> [--remove-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --sync [--no-commit] | --list | --status\n'
    printf '  bash install.sh --build-only\n'
    printf '\nСобирает/обновляет единый бинарник agent-flow в %s и запускает agent-flow install.\n' "${AGENT_FLOW_BIN:-$HOME/.local/bin/agent-flow}"
    printf 'После установки бинарника команду можно вызывать напрямую: agent-flow install ...\n'
}

fail() {
    printf 'Установка прервана — %s\n' "$1" >&2
    exit 1
}

build_only=0
interactive=0
forward_args=()
for arg in "$@"; do
    case "$arg" in
        -h|--help)
            usage
            exit 0
            ;;
        --build-only)
            build_only=1
            ;;
        -i|--interactive)
            interactive=1
            ;;
        *)
            forward_args+=("$arg")
            ;;
    esac
done

repo_root=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
bin_path="${AGENT_FLOW_BIN:-$HOME/.local/bin/agent-flow}"
bin_dir=$(dirname -- "$bin_path")

command -v go >/dev/null 2>&1 || fail "Не найден Go (нужен для сборки agent-flow). Установи Go: https://go.dev/dl/"
mkdir -p -- "$bin_dir" || fail "Не удалось создать папку для бинарника: $bin_dir"

tmp_bin="${bin_path}.tmp.$$"
trap 'rm -f -- "$tmp_bin"' EXIT
(cd -- "$repo_root" && go build -o "$tmp_bin" ./cmd/agent-flow) || fail "Не удалось собрать agent-flow."
mv -f "$tmp_bin" "$bin_path"
chmod 755 "$bin_path"

case ":${PATH}:" in
    *":${bin_dir}:"*) ;;
    *)
        printf 'Подсказка: добавь %s в PATH, чтобы вызывать agent-flow из любого проекта:\n  export PATH="%s:$PATH"\n' "$bin_dir" "$bin_dir" >&2
        ;;
esac

if (( build_only == 1 )); then
    printf 'Собран бинарник: %s (%s)\n' "$bin_path" "$("$bin_path" version)"
    exit 0
fi

if (( interactive == 1 )); then
    exec "$bin_path" setup "${forward_args[@]}"
fi

exec "$bin_path" install "${forward_args[@]}"
