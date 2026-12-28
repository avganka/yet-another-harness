#!/usr/bin/env bash
set -euo pipefail

REPO="${YAH_REPO:-avganka/yet-another-harness}"
BIN_PATH="${YAH_BIN:-$HOME/.local/bin/yah}"

usage() {
    printf 'Использование:\n'
    printf '  bash install.sh --build-only | --bin-only [--version TAG] [--from-source]\n'
    printf '  bash install.sh [путь-к-проекту] -i | --interactive [--version TAG] [--from-source]\n'
    printf '  bash install.sh [путь-к-проекту] [--profile minimal|standard|full] [--dry-run] [--with-hooks] [--workspace] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --register <путь-к-сервису> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --migrate-from <single-repo> [--name NAME] [--default-branch BRANCH] [--kind frontend|backend|auto] [--with-hooks] [--keep-artifacts] [--dry-run]\n'
    printf '  bash install.sh [путь-к-workspace] --unregister <имя> [--remove-hooks] [--no-commit]\n'
    printf '  bash install.sh [путь-к-workspace] --sync [--no-commit] | --list | --status\n'
    printf '\nУстанавливает бинарник yah в %s (из GitHub Releases или из локального клона через --from-source).\n' "$BIN_PATH"
    printf 'Опционально использует YAH_GITHUB_TOKEN / GH_TOKEN / GITHUB_TOKEN или `gh auth token`.\n'
    printf 'После установки бинарника используй:\n'
    printf '  yah update          # обновить сам бинарник yah\n'
    printf '  yah sync [проект]   # синхронизировать файлы харнесса в проекте\n'
    printf '  yah setup [проект]  # интерактивная настройка нового проекта\n'
}

fail() {
    printf 'Установка прервана — %s\n' "$1" >&2
    exit 1
}

bin_only=0
interactive=0
from_source=0
target_version=""
forward_args=()

while (($# > 0)); do
    case "$1" in
        -h|--help)
            usage
            exit 0
            ;;
        --build-only|--bin-only)
            bin_only=1
            shift
            ;;
        -i|--interactive)
            interactive=1
            shift
            ;;
        --from-source)
            from_source=1
            shift
            ;;
        --version)
            [[ $# -ge 2 ]] || fail "Флаг --version требует значение (например, v0.1.0)."
            target_version="$2"
            shift 2
            ;;
        *)
            forward_args+=("$1")
            shift
            ;;
    esac
done

bin_dir=$(dirname -- "$BIN_PATH")
mkdir -p -- "$bin_dir" || fail "Не удалось создать папку для бинарника: $bin_dir"

script_dir=""
if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    script_dir=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
fi
has_local_source=0
if [[ -n "$script_dir" && -f "${script_dir}/go.mod" && -d "${script_dir}/cmd/yah" ]]; then
    has_local_source=1
fi

resolve_token() {
    if [[ -n "${YAH_GITHUB_TOKEN:-}" ]]; then
        printf '%s' "$YAH_GITHUB_TOKEN"
        return
    fi
    if [[ -n "${GH_TOKEN:-}" ]]; then
        printf '%s' "$GH_TOKEN"
        return
    fi
    if [[ -n "${GITHUB_TOKEN:-}" ]]; then
        printf '%s' "$GITHUB_TOKEN"
        return
    fi
    if command -v gh >/dev/null 2>&1; then
        gh auth token 2>/dev/null || true
    fi
}

detect_os() {
    case "$(uname -s)" in
        Darwin) printf 'darwin' ;;
        Linux)  printf 'linux' ;;
        MINGW*|MSYS*|CYGWIN*) printf 'windows' ;;
        *) fail "Неподдерживаемая ОС: $(uname -s)" ;;
    esac
}

detect_arch() {
    case "$(uname -m)" in
        x86_64|amd64) printf 'amd64' ;;
        arm64|aarch64) printf 'arm64' ;;
        *) fail "Неподдерживаемая архитектура: $(uname -m)" ;;
    esac
}

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        fail "Не найден sha256sum или shasum для проверки контрольной суммы."
    fi
}

build_from_source() {
    (( has_local_source == 1 )) || fail "Флаг --from-source требует запуска из локального клона репозитория."
    command -v go >/dev/null 2>&1 || fail "Не найден Go (нужен для сборки из исходников). Установи Go: https://go.dev/dl/"
    local tmp_bin="${BIN_PATH}.tmp.$$"
    trap 'rm -f -- "$tmp_bin"' EXIT
    local ver="dev"
    local commit="none"
    local date_utc
    date_utc="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    if command -v git >/dev/null 2>&1; then
        ver="$(git -C "$script_dir" describe --tags --always --dirty 2>/dev/null || printf 'dev')"
        commit="$(git -C "$script_dir" rev-parse --short HEAD 2>/dev/null || printf 'none')"
    fi
    (cd -- "$script_dir" && go build -trimpath \
        -ldflags "-s -w -X main.version=${ver} -X main.commit=${commit} -X main.date=${date_utc}" \
        -o "$tmp_bin" ./cmd/yah) || fail "Не удалось собрать yah."
    mv -f "$tmp_bin" "$BIN_PATH"
    chmod 755 "$BIN_PATH"
    trap - EXIT
}

install_from_release() {
    command -v curl >/dev/null 2>&1 || fail "Не найден curl."
    command -v tar >/dev/null 2>&1 || fail "Не найден tar."

    local os arch token api_url tag ver ext archive_name tmp_dir release_json
    os="$(detect_os)"
    arch="$(detect_arch)"
    if [[ "$os" == "windows" && "$BIN_PATH" != *.exe ]]; then
        BIN_PATH="${BIN_PATH}.exe"
    fi
    token="$(resolve_token)"

    if [[ -z "$target_version" || "$target_version" == "latest" ]]; then
        api_url="https://api.github.com/repos/${REPO}/releases/latest"
    else
        local normalized_tag="$target_version"
        [[ "$normalized_tag" == v* ]] || normalized_tag="v${normalized_tag}"
        api_url="https://api.github.com/repos/${REPO}/releases/tags/${normalized_tag}"
    fi

    local auth_args=()
    if [[ -n "$token" ]]; then
        auth_args=(-H "Authorization: Bearer ${token}")
    fi

    tmp_dir="$(mktemp -d)"
    trap 'rm -rf -- "$tmp_dir"' EXIT

    local http_code
    http_code=$(curl -sSL -w '%{http_code}' -o "${tmp_dir}/release.json" \
        -H "Accept: application/vnd.github+json" \
        -H "X-GitHub-Api-Version: 2022-11-28" \
        ${auth_args[@]+"${auth_args[@]}"} \
        "$api_url")

    if [[ "$http_code" != "200" ]]; then
        if [[ -z "$token" ]]; then
            fail "GitHub вернул HTTP ${http_code} для ${REPO}. Если репозиторий приватный или превышен лимит API, выполни 'gh auth login' или задай GH_TOKEN / GITHUB_TOKEN (или запусти --from-source из локального клона)."
        fi
        fail "Не удалось получить релиз из ${REPO} (HTTP ${http_code}). Проверь доступ токена и наличие релиза."
    fi

    release_json="${tmp_dir}/release.json"
    tag=$(awk '
        {
            n = split($0, parts, "[{},]")
            for (i = 1; i <= n; i++) {
                if (parts[i] ~ /"tag_name"[ \t]*:/) {
                    val = parts[i]
                    sub(/.*"tag_name"[ \t]*:[ \t]*"/, "", val)
                    sub(/".*/, "", val)
                    print val
                    exit
                }
            }
        }
    ' "$release_json")
    [[ -n "$tag" ]] || fail "Не удалось определить tag_name релиза."
    ver="${tag#v}"
    ext="tar.gz"
    if [[ "$os" == "windows" ]]; then
        ext="zip"
    fi
    archive_name="yah_${ver}_${os}_${arch}.${ext}"

    # Extract asset API URL paired with its name (works for both pretty and minified JSON).
    extract_asset_url() {
        local wanted="$1"
        awk -v wanted="$wanted" '
            {
                n = split($0, parts, "[{},]")
                for (i = 1; i <= n; i++) {
                    part = parts[i]
                    if (part ~ /"url"[ \t]*:[ \t]*"https:\/\/api\.github\.com\/repos\/.*\/releases\/assets\//) {
                        url = part
                        sub(/.*"url"[ \t]*:[ \t]*"/, "", url)
                        sub(/".*/, "", url)
                        last_url = url
                    }
                    if (part ~ /"name"[ \t]*:/) {
                        name = part
                        sub(/.*"name"[ \t]*:[ \t]*"/, "", name)
                        sub(/".*/, "", name)
                        if (name == wanted && last_url != "") {
                            print last_url
                            exit
                        }
                    }
                }
            }
        ' "$release_json"
    }

    local archive_url checksums_url
    archive_url="$(extract_asset_url "$archive_name")"
    checksums_url="$(extract_asset_url "checksums.txt")"
    [[ -n "$archive_url" ]] || fail "В релизе ${tag} не найден архив ${archive_name}."
    [[ -n "$checksums_url" ]] || fail "В релизе ${tag} отсутствует checksums.txt."

    curl -fsSL \
        -H "Accept: application/octet-stream" \
        ${auth_args[@]+"${auth_args[@]}"} \
        -o "${tmp_dir}/checksums.txt" \
        "$checksums_url" || fail "Не удалось скачать checksums.txt."

    curl -fsSL \
        -H "Accept: application/octet-stream" \
        ${auth_args[@]+"${auth_args[@]}"} \
        -o "${tmp_dir}/${archive_name}" \
        "$archive_url" || fail "Не удалось скачать ${archive_name}."

    local expected_hash actual_hash
    expected_hash=$(awk -v f="$archive_name" '{gsub(/^\*/, "", $2); if ($2 == f) { print $1; exit }}' "${tmp_dir}/checksums.txt")
    [[ -n "$expected_hash" ]] || fail "В checksums.txt нет записи для ${archive_name}."
    actual_hash="$(sha256_file "${tmp_dir}/${archive_name}")"
    [[ "$actual_hash" == "$expected_hash" ]] || fail "Не совпала SHA-256 сумма для ${archive_name}."

    if [[ "$ext" == "zip" ]]; then
        command -v unzip >/dev/null 2>&1 || fail "Не найден unzip для распаковки ${archive_name}."
        unzip -q "${tmp_dir}/${archive_name}" -d "${tmp_dir}/out"
        mv -f "${tmp_dir}/out/yah.exe" "${BIN_PATH}"
    else
        mkdir -p "${tmp_dir}/out"
        tar -xzf "${tmp_dir}/${archive_name}" -C "${tmp_dir}/out"
        mv -f "${tmp_dir}/out/yah" "${BIN_PATH}"
        chmod 755 "${BIN_PATH}"
    fi

    trap - EXIT
    rm -rf -- "$tmp_dir"
}

if (( from_source == 1 )); then
    build_from_source
else
    install_from_release
fi

case ":${PATH}:" in
    *":${bin_dir}:"*) ;;
    *)
        printf 'Подсказка: добавь %s в PATH, чтобы вызывать yah из любого проекта:\n  export PATH="%s:$PATH"\n' "$bin_dir" "$bin_dir" >&2
        ;;
esac

if (( bin_only == 1 )); then
    printf 'Установлен бинарник: %s (%s)\n' "$BIN_PATH" "$("$BIN_PATH" version)"
    exit 0
fi

if (( interactive == 1 )); then
    exec "$BIN_PATH" setup ${forward_args[@]+"${forward_args[@]}"}
fi

if (( ${#forward_args[@]} == 0 )); then
    printf 'Установлен бинарник: %s (%s)\n' "$BIN_PATH" "$("$BIN_PATH" version)"
    printf 'Дальнейшие шаги:\n'
    printf '  yah setup [путь-к-проекту]   # настроить харнесс в проекте\n'
    printf '  yah sync [путь-к-проекту]    # синхронизировать харнесс в существующем проекте\n'
    printf '  yah update                   # обновить сам бинарник yah\n'
    exit 0
fi

exec "$BIN_PATH" install "${forward_args[@]}"
