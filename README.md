# Yet Another Harness (YAH)

Харнесс для четырёх ролей (`Researcher`, `Planner`, `Builder`, `Reviewer`) с Go-движком `yah` (только стандартная библиотека Go, 0 внешних зависимостей, `.md`-шаблоны встроены через `//go:embed`).

- **Мультирантайм:** работает одинаково в `orca`, `opencode`, `codex`, `claude` и `manual` ([подробнее](docs/runtimes.md)).
- **Single-repo и Multi-repo (`--workspace`):** единая стейт-машина `FLOW`, параллельные гейты и работа со 100+ сервисами ([подробнее](docs/multi-repo.md)).
- **Доменные паки (`--pack` / `.yah.json` → `"packs"`):** встроенные линзы `backend`, `frontend`, `ios`, `android`, `devops` (в `//go:embed`, без лишних файлов в проектах; локальное переопределение и свои паки через `docs/agent-workflow/packs/<name>.md`; при пустом списке `[]` работает чистое базовое ядро).
- **Prefix Prompt Cache и Fresh-context:** статический префикс для кэширования промптов (включая активные паки) и чистая сессия Builder на повторных раундах `FLOW fix` ([архитектура](docs/architecture.md)).
- **Внешние коннекторы (`yah ext`):** универсальный интерфейс для `http`, `exec` и `mcp` с изоляцией секретов и ролевой политикой ([подробнее](docs/connectors.md)).
- **Хуки и плагины:** проектные shell-хуки на любом языке в `.yah.json` и Go DI-плагины на `HookBus` ([подробнее](docs/plugins-and-hooks.md)).
- **GitFlow и безопасность:** `FLOW sync`, `FLOW finish` (`local-merge` / `manual` / `pr`) и role-aware bash git-гардрейлы ([жизненный цикл](docs/lifecycle.md) · [GitFlow](docs/gitflow.md)).
- **Защита правок и диагностика:** `EditGuard` сохраняет ручные правки между этапами, `FLOW dismiss` фиксирует принятые замечания ревью, `.worktreeinclude` переносит локальные файлы в worktree, а `yah dump` собирает диагностический `.tar.gz` архив с маскированием секретов (`core.Redact`).
- **Анти-поддакивание и консилиум моделей:** постоянный протокол критического разбора (`critical-thinking.md` в `Orchestrator` и `Planner`, правило гипотез в `Researcher`) + независимый read-only консилиум `yah council` / `$council` с обезличенной подачей и параллельным запуском `claude`, `codex`, `antigravity` (CLI `agy`), `opencode` под разными линзами (`critic`, `minimalist`, `architect`).

## Установка и обновление

Готовые бинарники `yah` собираются в GitHub Releases для **macOS** (`arm64`/`amd64`), **Linux** (`amd64`/`arm64`) и **Windows** (`amd64`/`arm64`) — локальный Go не требуется.

### 1. Установка бинарника `yah`

**macOS / Linux:**

```bash
# Установка последней версии из GitHub Releases в ~/.local/bin/yah:
curl -fsSL https://raw.githubusercontent.com/avganka/yet-another-harness/master/install.sh | bash -s -- --bin-only

# Сборка локально из исходников (нужен Go 1.24+):
bash /путь/к/yet-another-harness/install.sh --from-source --bin-only
```

**Windows (PowerShell):**

```powershell
# Установка последней версии из GitHub Releases в %LOCALAPPDATA%\yah\bin\yah.exe (+ User PATH):
irm https://raw.githubusercontent.com/avganka/yet-another-harness/master/install.ps1 | iex

# Сборка локально из исходников (нужен Go 1.24+):
.\install.ps1 -FromSource
```

> При использовании приватного форка или при лимитах GitHub API установщик и `yah update` автоматически подхватят `GH_TOKEN` / `GITHUB_TOKEN` (или `gh auth token`).

На ветке `release/v0.3.0` сборка из исходников получает версию вида `v0.3.0-rc.12+gabc1234`. RC остаются локальными. На теге используется сам тег, на других ветках — `<тег>+dev.<N>.g<SHA>`. Команда `yah update --check` показывает стабильный релиз, а `yah update --force` переключает на него.

### 2. Настройка проекта и обновления

```bash
# Установка и интерактивная настройка проекта (карточка автодетекта → 1 Enter или выборочная настройка):
yah install [путь-к-проекту]

# Неинтерактивная установка (для скриптов/CI — с --yes, --dry-run, --with-hooks или вне TTY):
yah install [путь-к-проекту] --yes [--with-hooks] [--workspace] [--no-commit] [--dry-run]

# Обновить сам бинарник yah из GitHub Releases:
yah update                  # или yah update --check / yah update --version v0.1.0

# Синхронизировать файлы харнесса в проекте с текущей версией бинарника yah:
yah sync [путь-к-проекту]   # автоопределяет multi-repo workspace и хуки
```

Схему веток (`trunk`, `release`, `gitflow` или `env`) можно выбрать в интерактивном `yah install` / `yah sync` или задать в `.yah.json` (`git.branches`). Проверить [схему веток](docs/gitflow.md) можно командой `yah info git`.

В исходниках YAH и проектах с `"embedded_docs": true` инструкции доступны из бинарника через `yah doc orchestrator`, `yah doc roles` и `yah doc planner`. Установка и синхронизация пропускают копирование шаблонов.

В остальных проектах установщик и `yah sync` добавляют/обновляют `.agents/skills/` и `.md`-инструкции в `docs/agent-workflow/`, сохраняя существующий `AGENTS.md`, и автоматически коммитят только управляемые файлы харнесса (`--no-commit` отключает автокоммит).

Если в проекте уже есть правила Cursor / старый харнесс / собственные хуки, запустите помощника по миграции:

```bash
yah migrate
```

Подробнее о миграции и автоматизации (`--plan` / `--apply`): [docs/migration.md](docs/migration.md).

## Быстрый старт

### Оркестратор на основной ветке (`main`)

При обычном диалоге в `main` без указания роли включается режим **Оркестратора** ([AGENTS.md](internal/templates/files/AGENTS.md), [role-orchestrator.md](internal/templates/files/docs/agent-workflow/role-orchestrator.md)): агент ведёт быстрые обсуждения и читает код без правок в `main`, определяет подходящие доменные паки (`--pack`), а перед запуском задачи открывает одно окно выбора режима (`Planner`, `Planner --quick`, `Researcher`). Глубокие исследования и спайки выносятся в `Researcher`, который всегда фиксирует проверенный отчёт в `docs/research/<slug>.md`.

### Жизненный цикл одной фичи

1. Запустите `$planner Добавь экспорт результатов в CSV` (для мелкой задачи — `$planner --quick ...`; для исследования — `$researcher ...`).
2. Согласуйте спеку («Согласовать и запустить»), затем после отчёта Builder передайте работу на ревью (для UI-фич доступно превью через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix`).
4. После приёмки Planner показывает `FLOW finish-plan` и по вашему подтверждению выполняет `FLOW finish` (локальное слияние, команды или PR/MR).

Модели ролей и квотный фолбэк: [models.md](internal/templates/files/docs/agent-workflow/models.md).

## Основные команды CLI

```bash
# Проект и обновления
yah install [target]                     # Установка и настройка проекта (интерактивно в TTY или --yes)
yah sync [target] [--dry-run]            # Синхронизация файлов и хуков проекта с текущим yah
yah update [--check] [--version TAG]     # Обновление самого бинарника yah из GitHub Releases
yah migrate                              # Миграция старого/чужого харнесса (через агента)
yah workspace <subcommand>               # Управление multi-repo workspace

# Инструменты и диагностика
yah gates install-hooks | check | slop   # Git-гардрейлы, гейты и детектор AI-slop
yah ext list|actions|schema|call|doctor|secrets
                                         # Внешние коннекторы (HTTP / exec / MCP) и их секреты
yah info [runtime|models|config|git]     # Окружение, рантайм, модели, выборочное чтение/схема .yah.json и граф веток
yah doc <name>                           # Чтение встроенных инструкций (orchestrator, roles, critical-thinking)
yah council [флаги]                      # Независимый read-only консилиум моделей (claude, codex, antigravity/agy, opencode)
yah usage [<slug>] [--all]               # Статистика токенов и cache hit
yah dump <slug> [--with-artifacts]       # Диагностический .tar.gz архив (с маскированием секретов)

# Движок (для агентов и скриптов)
yah flow <slug> <action> [arg]           # Стейт-машина фичи (FLOW)
yah role <role> <slug> [флаги]           # Запуск роли (researcher|planner|builder|reviewer), в т.ч. --pack backend,frontend
yah worktree <repo> <slug> [флаги]       # Создание/поиск worktree фичи
```

Полный справочник CLI и рантаймов: [docs/runtimes.md](docs/runtimes.md).

## Документация

Оглавление всех файлов — [docs/README.md](docs/README.md):

| Раздел | Описание |
|---|---|
| [Рантаймы и CLI](docs/runtimes.md) | `orca`, `opencode`, `codex`, `claude`, `manual`, выбор рантайма и все подкоманды (`dump`, `ext`, `flow`) |
| [Жизненный цикл фичи](docs/lifecycle.md) | Оркестратор, 4 роли, `FLOW dismiss`, `.worktreeinclude`, `FLOW sync` и `FLOW finish` |
| [GitFlow, тикеты и Git-хуки](docs/gitflow.md) | Секция `git` в `.yah.json`, шаблоны веток и коммитов, `pre-commit` / `pre-push` |
| [Multi-repo (`--workspace`)](docs/multi-repo.md) | `workspace.json`, регистрация сервисов, работа со 100+ репозиториями |
| [Миграция (`yah migrate`)](docs/migration.md) | Перенос правил, конфигов и скриптов, режимы `--plan` и `--apply` |
| [Внешние коннекторы](docs/connectors.md) | Обзор `yah ext`, секреты, доверие и публикация · [HTTP](docs/connectors/http.md) · [Exec](docs/connectors/exec.md) · [MCP](docs/connectors/mcp.md) |
| [Плагины и хуки](docs/plugins-and-hooks.md) | Проектные shell-хуки (`.yah.json`) и встроенные Go DI-плагины (`HookBus`) |
| [Архитектура Go-движка](docs/architecture.md) | Структура пакетов, `RepoScope`, `EditGuard`, `core.Redact`, Prompt Cache и `architecture_test` |

## Разработка

План дальнейших улучшений — в [ROADMAP.md](ROADMAP.md). Запуск всех тестов с детектором гонок:

```bash
go vet ./...
go test -race ./...
```
