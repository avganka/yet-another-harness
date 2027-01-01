# Рантаймы и CLI `yah`

Базовое ядро (`flow`, `RepoScope`, все DI-плагины, Prompt Cache, `fresh-context`, `fs-observation`, `editguard`, гейты и `finish`) **не зависит от Orca**. Специфика каждой среды вынесена в адаптер [internal/agentrt](../internal/agentrt/resolve.go) через декларацию `Capabilities`.

## Поддерживаемые рантаймы (`--runtime`)

| Рантайм | Worktree | Запуск ролей (`Builder`/`Reviewer`) | Превью | Особенности |
|---|---|---|---|---|
| `orca` | `orca worktree` (UI-сайдбар) | Живые чаты (`agent launch`/`send`), авто-пуш Planner | Встроенный Orca Browser | Мультипровайдерные квоты (`orca account list`), авто-фолбэк моделей, живые вкладки чатов |
| `opencode` | Чистый `git worktree` | `opencode run --format json --title ... --file ... [--session] [--auto]` | Системный браузер / URL | Нативные сессии OpenCode (`--session`), `--auto`, `--model provider/model` |
| `codex` | Чистый `git worktree` | `codex exec --json -` / `codex exec resume <id> -` | Системный браузер / URL | Нативный headless sandbox Codex и `exec resume` |
| `claude` | Чистый `git worktree` | `claude -p --output-format json [--resume] [--permission-mode acceptEdits]` | Системный браузер / URL | Нативный `-p` headless и `--resume` Claude Code |
| `manual` | Чистый `git worktree` | Сохраняет готовый промпт в `.git/orca-<slug>-<role>-prompt.md` и отдаёт JSON | Системный браузер / URL | 0 внешних зависимостей — работает в любой IDE, субагенте (Cursor, Windsurf, OpenCode TUI) или CI |

### Порядок выбора рантайма

1. Флаг `--runtime <name>`
2. Переменная окружения `YAH_RUNTIME`
3. Поле `"runtime"` в `.yah.json`
4. Автоопределение (`ORCA_TERMINAL_HANDLE` → `orca`, `OPENCODE` → `opencode`, `CLAUDECODE` → `claude`, `CODEX_THREAD_ID`/`CODEX_SANDBOX` → `codex`, иначе первый доступный CLI или `manual`)

Для CLI-рантаймов можно задать модели (и опциональный `effort`) по ролям через `"runtime_models": {"builder": {"model": "...", "effort": "high"}, "reviewer": "..."}` в `.yah.json`.

Терминология:
- `runtime` — среда исполнения workflow `yah` (`auto`, `orca`, `opencode`, `codex`, `claude`, `manual`). `antigravity` не является отдельным `runtime`.
- `agent` — канонический идентификатор агентного бэкенда в `role_models` и `council.members` (`antigravity`, `claude`, `codex`, `opencode`, `manual`; в объектах `council.members` также задаются `model`, `effort`, `lens` (`critic`/`minimalist`/`architect`) и `name`).
- `agy` — имя CLI-бинарника (и env `YAH_AGY_BIN`) для агента `antigravity`; в конфиге и `--members` принимается как legacy-алиас совместимости.
- `Gemini` — семейство моделей (Google), доступное через `antigravity` (и `google/gemini-*` в `opencode`).

Проверить активный рантайм и доступные возможности:

```bash
yah info runtime
yah info runtime --runtime opencode
```

## Справочник CLI `yah`

| Подкоманда | Назначение |
|---|---|
| `yah install [target] [флаги]` | Установка и настройка харнесса: компактный мастер в TTY (карточка автодетекта → 1 Enter или выборочная настройка опций; `--no-commit`/`--workspace` преднастраивают мастер) или скриптовая установка с `-y/--yes`, `--dry-run`, `--with-hooks`, `--with-claude-hook` (опциональный `SessionStart` хук в `.claude/settings.json`) и вне TTY |
| `yah sync [target] [--dry-run] [--no-commit]` | Синхронизация файлов и установленных хуков харнесса в проекте (или workspace) с установленной версией `yah` |
| `yah update [--check] [--version TAG] [--force]` | Самообновление бинарника `yah` из GitHub Releases (macOS / Linux / Windows) |
| `yah migrate` | Открыть чат с помощником по миграции — см. [migration.md](migration.md) |
| `yah workspace init \| register \| unregister \| sync \| list \| status \| find \| info \| grep \| read \| ls \| fetch \| mount \| migrate ...` | Управление multi-repo контейнером (`workspace.json`) и чтение/разведка — см. [multi-repo.md](multi-repo.md) |
| `yah gates install-hooks [--only-current] \| check [base] [end] \| slop (<files...> \| learn \| rules)` | Установка bash git-гардрейлов, ручной прогон гейтов, детектор текстового AI-slop (RU/EN) и проектные правила `.yah/slop.json` |
| `yah ext list\|actions\|schema\|call\|doctor\|trust\|secrets ...` | Внешние коннекторы (HTTP, exec, MCP) и их секреты в `~/.yah/env.local` — см. [connectors.md](connectors.md) |
| `yah info [runtime \| models \| config \| git]` | Сводка окружения, матрица рантаймов (`Capabilities`), живой список моделей, выборочное чтение и JSON-схема `.yah.json` (`yah info config [--schema] [--json] [ключ...]`) и граф веток (`--json`) |
| `yah doc <name>` | Чтение встроенных инструкций ролей и процессов из бинарника (`orchestrator`, `roles`, `planner`, `critical-thinking` и др.) |
| `yah usage [<slug>] [--all] [--worktree <path>] [--json]` | Подсчёт токенов и cache hit % по задаче (Antigravity, Codex, Claude, OpenCode и история `yah-metrics.jsonl`) |
| `yah dump <slug> [--with-artifacts] [-o path]` | Сбор диагностического `.tar.gz` архива фичи с маскированием секретов (`core.Redact`) |
| `yah council [--slug <slug>] [--file <path>]... [--members <spec>] [--timeout <sec>] [--out <path>] [--json] [--dry-run]` | Независимый read-only консилиум моделей (параллельный запуск `claude`/`codex`/`antigravity` через CLI `agy`/`opencode` с обезличенной подачей и линзами `critic`/`minimalist`/`architect`) |
| `yah flow [<slug>] <action> [arg] [--reorient] [--auto] [--until ...] [--max-wall-time ...] [--step-timeout ...] [--max-steps ...] [--draft] [--fresh\|--reuse] [--reason ...] [--clear] [--runtime ...]` | Стейт-машина фичи (`status`, `status --reorient` с автодетектом `<slug>`, `proposal`, `build`, `approve`, `fix`, `recheck`, `dismiss`, `sync`, `fallback`, `preview`, `preview-stop`, `done`, `blocked`, `cancel`, `auto off`, `resume`, `finish-plan`, `finish`, `cleanup`). Коды выхода: `0` ok, `1` error, `2` `needs_human`, `3` `blocked`/`limit`, `4` `session_occupied`, `5` `budget_exceeded` |
| `yah role <role> <slug> [флаги] [--runtime ...]` | Запуск/продолжение чата роли (`researcher`, `planner`, `builder`, `reviewer`) в активном рантайме |
| `yah worktree <repo> <slug> [флаги] [--runtime ...]` | Создание или поиск общего Git worktree фичи (через Orca или чистый `git worktree`, с автокопированием по `.worktreeinclude`) |
| `yah preview start \| stop \| status \| serve ...` | Локальный dev-сервер (плюс встроенный HTTP-сервер статики) и вкладка Orca Browser |
| `yah ask [--confirm spec\|review\|sync\|finish] ...` | Системный диалог macOS при отсутствии встроенной формы |
