# Orca Project Starter (`orca-flow`)

Четыре роли Orca поверх практик [Мэтта Покока](https://github.com/mattpocock/skills) с единым нативным Go-движком **`orca-flow`** (чистая стандартная библиотека Go, 0 внешних зависимостей, встроенные `.md`-шаблоны через `//go:embed`). В целевых проектах больше **нет ни одного `.py`-файла** и не требуется установленный Python.

- **Тонкое ядро + DI + плагины (`internal/core`, `internal/plugins`):** стейт-машина `internal/flow` работает поверх унифицированного `RepoScope` (single-repo и multi-repo без дублирования) и типизированной шины `HookBus` (`BeforeTransition`, `ValidateDone`, `AfterTransition`, `PrepareDispatch`, `PromptStatic`, `PromptDynamic`, `BeforeFinish`, `AfterFinish`, `AfterCleanup`).
- **Параллельные multi-repo проверки:** `secrets`, `writezones`, `routine_checks` и `git merge-tree` в `finish-plan` выполняются параллельно по затронутым репозиториям.
- **Prefix Prompt Cache:** сборка промптов разделена на неизменный `Static Prefix` (скиллы, `role-*.md` без подстановки `<slug>`, шаблоны `feature.md`, `ui-design/SKILL.md`) и `Dynamic Tail` (`slug`, ветка, `HEAD`, команды, multi-repo контекст, задача).
- **Fresh-context для Builder:** на 2-м и 3-м раунде `FLOW fix` по умолчанию запускается чистая сессия Builder (`Builder · <slug> (round-N)`) с прогретым static prefix и компактным handoff (`review.md` + `git diff --stat`). Переопределяется флагами `--fresh` / `--reuse` или полем `fresh_builder_on_fix` (`auto` | `always` | `never`) в `.orca-gates.json`.
- **Контроль `fs-observation`:** в multi-repo (или везде при `"fs_observation": "always"`) проверяет наличие и реальность путей в разделе `## Проверенные файлы и контракты` в `implementation.md`.
- **Language-agnostic проектные shell-хуки:** внешние скрипты на любом языке (bash, Go, Python, Node, Rust) подключаются в `.orca-gates.json` с JSON-событием в `stdin`, exit code и опциональным JSON в `stdout` (`{"warnings": [...], "prompt_append": "..."}`).
- **Role-aware git-гардрейлы:** чистый `bash` `pre-commit` (~5 мс) блокирует прямые коммиты в защищённые ветки (`main`/`master`/`default_branch`) **и** любые коммиты во время активного этапа `reviewing` (`ORCA_ALLOW_MAIN_COMMIT=1` / `ORCA_ALLOW_REVIEW_COMMIT=1` / `ORCA_ALLOW_PUSH=1`).

## Установка

Открой Git-проект в Orca и вызови установщик. Для сборки бинарника `orca-flow` в `~/.local/bin/orca-flow` нужен Go 1.24+.

```bash
# Интерактивный мастер настройки (single/multi-repo, рантайм, живой список моделей с поиском, политики, git-хуки):
bash /путь/к/ai-harness/install.sh -i
# или после установки бинарника:
orca-flow setup [путь-к-проекту]
orca-flow install [путь-к-проекту] -i

# Неинтерактивная установка (для скриптов/CI):
bash /путь/к/ai-harness/install.sh /путь/к/репозиторию [--profile minimal|standard|full] [--with-hooks] [--workspace] [--no-commit]

# Только собрать/обновить глобальный бинарник ~/.local/bin/orca-flow:
bash /путь/к/ai-harness/install.sh --build-only
```

Установщик добавит только `.agents/skills/` и `.md`-инструкции в `docs/agent-workflow/`, сохраняя существующий `AGENTS.md`, при обновлении со старой Python-версии аккуратно удалит нетронутые устаревшие `.py`-файлы (не трогая изменённые вручную) и автоматически закоммитит только управляемые файлы харнесса (`--no-commit` отключает автокоммит).

## Единый CLI `orca-flow`

| Подкоманда | Назначение |
|---|---|
| `orca-flow flow <slug> <action> [arg] [--fresh\|--reuse] [--runtime ...]` | Стейт-машина фичи (`status`, `proposal`, `build`, `approve`, `fix`, `recheck`, `sync`, `fallback`, `preview`, `preview-stop`, `done`, `blocked`, `cancel`, `finish-plan`, `finish`, `cleanup`) |
| `orca-flow role <role> <slug> [флаги] [--runtime ...]` | Запуск/продолжение чата роли (`researcher`, `planner`, `builder`, `reviewer`) в активном рантайме |
| `orca-flow worktree <repo> <slug> [флаги] [--runtime ...]` | Создание или поиск общего Git worktree фичи (через Orca или чистый `git worktree`) |
| `orca-flow runtime [--runtime ...]` | Показывает активный рантайм, установленные адаптеры и матрицу `Capabilities` |
| `orca-flow gates install-hooks [--only-current] \| check <base> [end]` | Установка bash git-гардрейлов и ручной прогон гейтов |
| `orca-flow workspace init \| register \| unregister \| sync \| list \| status \| migrate ...` | Управление multi-repo контейнером (`workspace.json`) |
| `orca-flow preview start \| stop \| status \| serve ...` | Локальный dev-сервер (плюс встроенный HTTP-сервер статики) и вкладка Orca Browser |
| `orca-flow ask [--confirm spec\|review\|sync\|finish] ...` | Системный диалог macOS при отсутствии встроенной формы |
| `orca-flow slop-check <files...>` | Локальный детектор текстового AI-slop (RU/EN) |
| `orca-flow install [target] [-i] [флаги]` | Установка/обновление встроенных `.md`-шаблонов по профилям (или интерактивный мастер с `-i`) |
| `orca-flow setup [target]` | Интерактивный мастер: single/multi-repo, профиль, рантайм, живой выбор моделей и `effort` по ролям, политики, `.orca-gates.json` |
| `orca-flow models [--runtime ...]` | Живой список доступных моделей на машине (`orca agent models` / `opencode models`) |

## Рантаймы (`--runtime`): Orca, OpenCode CLI, Codex CLI, Claude Code CLI и Manual

Базовое ядро (`flow`, `RepoScope`, все 11 DI-плагинов, Prompt Cache, `fresh-context`, `fs-observation`, гейты и `finish`) **не зависит от Orca**. Уникальные возможности каждой среды изолированы в её адаптере [internal/agentrt](internal/agentrt/resolve.go) через декларацию `Capabilities`:

| Рантайм | Worktree | Запуск ролей (`Builder`/`Reviewer`) | Превью | Уникальные плюсы (только в этом рантайме) |
|---|---|---|---|---|
| `orca` | `orca worktree` (UI-сайдбар) | Живые чаты (`agent launch`/`send`), авто-пуш Planner | Встроенный Orca Browser | Мультипровайдерные квоты (`orca account list`), авто-фолбэк моделей, живые вкладки чатов |
| `opencode` | Чистый `git worktree` | `opencode run --format json --title ... --file ... [--session] [--auto]` | Системный браузер / URL | Нативные сессии OpenCode (`--session`), `--auto`, `--model provider/model` |
| `codex` | Чистый `git worktree` | `codex exec --json -` / `codex exec resume <id> -` | Системный браузер / URL | Нативный headless sandbox Codex и `exec resume` |
| `claude` | Чистый `git worktree` | `claude -p --output-format json [--resume] [--permission-mode acceptEdits]` | Системный браузер / URL | Нативный `-p` headless и `--resume` Claude Code |
| `manual` | Чистый `git worktree` | Сохраняет готовый промпт в `.git/orca-<slug>-<role>-prompt.md` и отдаёт JSON | Системный браузер / URL | 0 внешних зависимостей — работает в любой IDE, субагенте (Cursor, Windsurf, OpenCode TUI) или CI |

Выбор рантайма (по приоритету): `--runtime <name>` → переменная `ORCA_FLOW_RUNTIME` → `"runtime"` в `.orca-gates.json` → автоопределение (`ORCA_TERMINAL_HANDLE` → `orca`, `OPENCODE` → `opencode`, `CLAUDECODE` → `claude`, `CODEX_THREAD_ID`/`CODEX_SANDBOX` → `codex`, иначе первый доступный CLI или `manual`). Для CLI-рантаймов можно задать модели ролей через `"runtime_models": {"builder": "...", "reviewer": "..."}` в `.orca-gates.json`.

Проверить активный рантайм и доступные возможности:

```bash
orca-flow runtime
orca-flow runtime --runtime opencode
```

## Оркестратор основной ветки (`main`)

Если начать обычный диалог в основной ветке (`main`) без вызова роли, правило в [AGENTS.md](internal/templates/files/AGENTS.md) включает режим **Оркестратора** ([role-orchestrator.md](internal/templates/files/docs/agent-workflow/role-orchestrator.md); также `$orchestrator`):

- на `main` агент **не правит код и не коммитит** — обсуждает идеи, читает код и архитектуру;
- сам распознаёт фронтенд (по `docs/workspace-services.md`, `DESIGN.md` или UI-стеку) и предлагает фронтовые варианты;
- перед запуском задачи **всегда открывает интерактивное окно подтверждения** с выбором режима (`Planner`, `Planner --quick`, `Researcher`, UI-аудит) и переносит сжатый бриф принятых решений.

## Одна фича и модели ролей

1. Вызови `$planner Добавь экспорт результатов в CSV` (для мелкой задачи — `$planner --quick ...`; для отдельного исследования — `$researcher ...`).
2. В форме Planner выбери «Согласовать и запустить» для спеки, затем после отчёта Builder — «Передать на ревью» (для UI-фич доступна кнопка «Открыть превью в браузере» через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix` на 2-м и 3-м раунде автоматически открывает чистую сессию Builder с компактным handoff).
4. После приёмки Planner показывает план слияния (`FLOW finish-plan`), при конфликте с `main` предлагает `FLOW sync` без повторного ревью, и только после явного подтверждения вливает в `main` (`FLOW finish`) и удаляет worktree (`FLOW cleanup`).

У каждой роли задана цепочка моделей и квотный фолбэк (`orca account list`) — подробнее в [models.md](internal/templates/files/docs/agent-workflow/models.md) и [role-planner.md](internal/templates/files/docs/agent-workflow/role-planner.md).

## Конфигурация `.orca-gates.json` и внешние shell-хуки

Создай `.orca-gates.json` в корне проекта (или сервиса в multi-repo):

```json
{
  "routine_checks": ["go test ./...", "npm run typecheck"],
  "timeout_seconds": 120,
  "fresh_builder_on_fix": "auto",
  "fs_observation": "workspace",
  "hooks": {
    "validate_done": [
      {
        "matcher": "builder",
        "command": "./scripts/check-migrations.sh",
        "timeout": 30
      }
    ],
    "after_transition": [
      {
        "matcher": "accepted|merged",
        "command": "./scripts/notify.sh",
        "on_error": "warn"
      }
    ],
    "prompt_dynamic": [
      {
        "matcher": "builder|reviewer",
        "command": "./scripts/inject-context.sh"
      }
    ]
  }
}
```

- **Контракт внешних хуков (на любом языке):** событие приходит JSON-ом в `stdin` (`event`, `slug`, `action`, `stage`, `next_stage`, `role`, `root`, `repos`, `base_sha`, `end_sha`, `fixes`, `verdict`).
- `exit 0` — ок; опциональный JSON в `stdout` `{"warnings": [...], "prompt_append": "..."}` позволяет передавать предупреждения и динамический контекст в промпт.
- `exit != 0` — блокирует переход (если не указано `"on_error": "warn"`), хвост `stderr` возвращается агенту.

## Multi-repo режим (`--workspace`)

```bash
# 1. Инициализировать пустой контейнер workspace (автоматически ставит профиль full):
mkdir -p agent-harness && git -C agent-harness init -b main
orca-flow install ./agent-harness --workspace --with-hooks

# 2. Зарегистрировать сервисы:
orca-flow install ./agent-harness --register ./movie-api --with-hooks
orca-flow install ./agent-harness --register ./movie-web --default-branch main --with-hooks

# 3. Синхронизировать профили/скиллы сервисов и docs/workspace-services.md:
orca-flow install ./agent-harness --sync

# 4. Отвязать сервис:
orca-flow install ./agent-harness --unregister movie-api

# 5. Миграция из single-repo харнесса:
orca-flow install ./agent-harness --migrate-from ./movie-api --dry-run
orca-flow install ./agent-harness --migrate-from ./movie-api --with-hooks
```

## Архитектура Go-движка и разработка

```text
cmd/orca-flow/          # CLI-роутер и Composition Root
internal/
├── core/               # DI-контейнер (Context), Runtime/Capabilities, HookBus, Plugin, RepoScope, GitRunner, OrcaClient, StateStore, GateConfig
├── agentrt/            # Адаптеры рантаймов (orca, opencode, codex, claude, manual) и автодетектор Resolve
├── flow/               # Тонкая стейт-машина переходов (только через RepoScope и HookBus)
├── role/               # Выбор моделей/квот/фолбэка, snapshot, 2-фазная сборка промпта и запуск чатов
├── workspace/          # workspace.json, WorkspaceRepoScope, автоопределение фронта, register/sync/unregister/migrate
├── worktree/           # Подготовка Orca worktree и очистка disposable gitignored-кэшей
├── finish/             # Параллельный git merge-tree (finish-plan), merge и cleanup
├── preview/            # Dev-сервер, встроенный HTTP-сервер статики и Orca browser
├── guardrails/         # Чистый bash pre-commit (protected branches + reviewing) и pre-push
├── ask/                # Интерактивные диалоги macOS (osascript с argv)
├── slop/               # Детектор текстового AI-slop
├── templates/          # //go:embed шаблонов .md/.yaml и previous-workflow.txt
├── installer/          # Установка/обновление по профилям, уборка legacy .py, автокоммит
└── plugins/            # Встроенные DI-плагины (writezones, secrets, projectgates, reviewpolicy, fsobservation, previewlifecycle, telemetry, promptcore, frontendui, workspacectx, freshcontext)
```

Запуск всех тестов с детектором гонок:

```bash
go test -race ./...
```
