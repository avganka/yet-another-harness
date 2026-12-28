# agent-flow (AI Harness)

Харнесс для четырёх ролей (`Researcher`, `Planner`, `Builder`, `Reviewer`) с Go-движком `agent-flow` (только стандартная библиотека Go, 0 внешних зависимостей, `.md`-шаблоны встроены через `//go:embed`).

- **Мультирантайм:** работает одинаково в `orca`, `opencode`, `codex`, `claude` и `manual` ([подробнее](docs/runtimes.md)).
- **Single-repo и Multi-repo (`--workspace`):** единая стейт-машина `FLOW`, параллельные гейты и работа со 100+ сервисами ([подробнее](docs/multi-repo.md)).
- **Prefix Prompt Cache и Fresh-context:** статический префикс для кэширования промптов и чистая сессия Builder на повторных раундах `FLOW fix` ([архитектура](docs/architecture.md)).
- **Внешние коннекторы (`agent-flow ext`):** универсальный интерфейс для `http`, `exec` и `mcp` с изоляцией секретов и ролевой политикой ([подробнее](docs/connectors.md)).
- **Хуки и плагины:** проектные shell-хуки на любом языке в `.agent-flow.json` и Go DI-плагины на `HookBus` ([подробнее](docs/plugins-and-hooks.md)).
- **GitFlow и безопасность:** `FLOW sync`, `FLOW finish` (`local-merge` / `manual` / `pr`) и role-aware bash git-гардрейлы ([жизненный цикл](docs/lifecycle.md) · [GitFlow](docs/gitflow.md)).
- **Защита правок и диагностика:** `EditGuard` сохраняет ручные правки между этапами, `FLOW dismiss` фиксирует принятые замечания ревью, `.worktreeinclude` переносит локальные файлы в worktree, а `agent-flow dump` собирает диагностический `.tar.gz` архив с маскированием секретов (`core.Redact`).

## Установка

Для сборки бинарника `agent-flow` в `~/.local/bin/agent-flow` нужен Go 1.24+.

```bash
# Интерактивный мастер настройки (single/multi-repo, рантайм, модели, политики, git-хуки):
bash /путь/к/ai-harness/install.sh -i
# или после установки бинарника:
agent-flow setup [путь-к-проекту]

# Неинтерактивная установка (для скриптов/CI):
bash /путь/к/ai-harness/install.sh /путь/к/репозиторию [--profile minimal|standard|full] [--with-hooks] [--workspace] [--no-commit]

# Только собрать/обновить глобальный бинарник ~/.local/bin/agent-flow:
bash /путь/к/ai-harness/install.sh --build-only
```

Установщик добавляет `.agents/skills/` и `.md`-инструкции в `docs/agent-workflow/`, сохраняя существующий `AGENTS.md`, и автоматически коммитит только управляемые файлы харнесса (`--no-commit` отключает автокоммит).

Если в проекте уже есть правила Cursor / старый харнесс / собственные хуки, запустите помощника по миграции:

```bash
agent-flow migrate
```

Подробнее о миграции и автоматизации (`--plan` / `--apply`): [docs/migration.md](docs/migration.md).

## Быстрый старт

### Оркестратор на основной ветке (`main`)

При обычном диалоге в `main` без указания роли включается режим **Оркестратора** ([AGENTS.md](internal/templates/files/AGENTS.md), [role-orchestrator.md](internal/templates/files/docs/agent-workflow/role-orchestrator.md)): агент обсуждает архитектуру и читает код, не правит файлы в `main`, а перед запуском задачи открывает форму выбора режима (`Planner`, `Planner --quick`, `Researcher`, UI-аудит).

### Жизненный цикл одной фичи

1. Запустите `$planner Добавь экспорт результатов в CSV` (для мелкой задачи — `$planner --quick ...`; для исследования — `$researcher ...`).
2. Согласуйте спеку («Согласовать и запустить»), затем после отчёта Builder передайте работу на ревью (для UI-фич доступно превью через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix`).
4. После приёмки Planner показывает `FLOW finish-plan` и по вашему подтверждению выполняет `FLOW finish` (локальное слияние, команды или PR/MR).

Модели ролей и квотный фолбэк: [models.md](internal/templates/files/docs/agent-workflow/models.md).

## Основные команды CLI

```bash
agent-flow setup [target]                       # Интерактивная настройка проекта
agent-flow migrate                              # Миграция старого/чужого харнесса
agent-flow flow <slug> <action> [arg]           # Стейт-машина фичи (FLOW)
agent-flow role <role> <slug> [флаги]           # Запуск роли (researcher|planner|builder|reviewer)
agent-flow worktree <repo> <slug> [флаги]       # Создание/поиск worktree фичи
agent-flow ext list|actions|schema|call|doctor  # Внешние коннекторы (HTTP / exec / MCP)
agent-flow secrets set|unset|list               # Хранилище секретов коннекторов
agent-flow gates install-hooks | check          # Git-гардрейлы и ручной прогон гейтов
agent-flow dump <slug> [--with-artifacts]       # Диагностический .tar.gz архив (с маскированием секретов)
agent-flow workspace <subcommand>               # Управление multi-repo workspace
agent-flow runtime                              # Активный рантайм и Capabilities
```

Полный справочник CLI и рантаймов: [docs/runtimes.md](docs/runtimes.md).

## Документация

Оглавление всех файлов — [docs/README.md](docs/README.md):

| Раздел | Описание |
|---|---|
| [Рантаймы и CLI](docs/runtimes.md) | `orca`, `opencode`, `codex`, `claude`, `manual`, выбор рантайма и все подкоманды (`dump`, `ext`, `flow`) |
| [Жизненный цикл фичи](docs/lifecycle.md) | Оркестратор, 4 роли, `FLOW dismiss`, `.worktreeinclude`, `FLOW sync` и `FLOW finish` |
| [GitFlow, тикеты и Git-хуки](docs/gitflow.md) | Секция `git` в `.agent-flow.json`, шаблоны веток и коммитов, `pre-commit` / `pre-push` |
| [Multi-repo (`--workspace`)](docs/multi-repo.md) | `workspace.json`, регистрация сервисов, работа со 100+ репозиториями |
| [Миграция (`agent-flow migrate`)](docs/migration.md) | Перенос правил, конфигов и скриптов, режимы `--plan` и `--apply` |
| [Внешние коннекторы](docs/connectors.md) | Обзор `agent-flow ext`, секреты, доверие и публикация · [HTTP](docs/connectors/http.md) · [Exec](docs/connectors/exec.md) · [MCP](docs/connectors/mcp.md) |
| [Плагины и хуки](docs/plugins-and-hooks.md) | Проектные shell-хуки (`.agent-flow.json`) и встроенные Go DI-плагины (`HookBus`) |
| [Архитектура Go-движка](docs/architecture.md) | Структура пакетов, `RepoScope`, `EditGuard`, `core.Redact`, Prompt Cache и `architecture_test` |

## Разработка

План дальнейших улучшений — в [ROADMAP.md](ROADMAP.md). Запуск всех тестов с детектором гонок:

```bash
go vet ./...
go test -race ./...
```
