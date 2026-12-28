# Рантаймы и CLI `agent-flow`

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
2. Переменная окружения `AGENT_FLOW_RUNTIME`
3. Поле `"runtime"` в `.agent-flow.json`
4. Автоопределение (`ORCA_TERMINAL_HANDLE` → `orca`, `OPENCODE` → `opencode`, `CLAUDECODE` → `claude`, `CODEX_THREAD_ID`/`CODEX_SANDBOX` → `codex`, иначе первый доступный CLI или `manual`)

Для CLI-рантаймов можно задать модели ролей через `"runtime_models": {"builder": "...", "reviewer": "..."}` в `.agent-flow.json`.

Проверить активный рантайм и доступные возможности:

```bash
agent-flow runtime
agent-flow runtime --runtime opencode
```

## Справочник CLI `agent-flow`

| Подкоманда | Назначение |
|---|---|
| `agent-flow flow <slug> <action> [arg] [--fresh\|--reuse] [--reason ...] [--clear] [--runtime ...]` | Стейт-машина фичи (`status`, `proposal`, `build`, `approve`, `fix`, `recheck`, `dismiss`, `sync`, `fallback`, `preview`, `preview-stop`, `done`, `blocked`, `cancel`, `finish-plan`, `finish`, `cleanup`) |
| `agent-flow role <role> <slug> [флаги] [--runtime ...]` | Запуск/продолжение чата роли (`researcher`, `planner`, `builder`, `reviewer`) в активном рантайме |
| `agent-flow worktree <repo> <slug> [флаги] [--runtime ...]` | Создание или поиск общего Git worktree фичи (через Orca или чистый `git worktree`, с автокопированием по `.worktreeinclude`) |
| `agent-flow ext list\|actions\|schema\|call\|doctor\|trust ...` | Внешние коннекторы (HTTP, exec, MCP) — см. [connectors.md](connectors.md) |
| `agent-flow secrets set\|unset\|list ...` | Управление секретами коннекторов в `~/.agent-flow/env.local` |
| `agent-flow runtime [--runtime ...]` | Показывает активный рантайм, установленные адаптеры и матрицу `Capabilities` |
| `agent-flow gates install-hooks [--only-current] \| check <base> [end]` | Установка bash git-гардрейлов и ручной прогон гейтов |
| `agent-flow workspace init \| register \| unregister \| sync \| list \| status \| find \| info \| grep \| read \| ls \| fetch \| mount \| migrate ...` | Управление multi-repo контейнером (`workspace.json`) и чтение/разведка — см. [multi-repo.md](multi-repo.md) |
| `agent-flow preview start \| stop \| status \| serve ...` | Локальный dev-сервер (плюс встроенный HTTP-сервер статики) и вкладка Orca Browser |
| `agent-flow ask [--confirm spec\|review\|sync\|finish] ...` | Системный диалог macOS при отсутствии встроенной формы |
| `agent-flow slop-check <files...>` | Локальный детектор текстового AI-slop (RU/EN) |
| `agent-flow dump <slug> [--with-artifacts] [-o path]` | Сбор диагностического `.tar.gz` архива фичи с маскированием секретов (`core.Redact`) |
| `agent-flow install [target] [-i] [флаги]` | Установка/обновление встроенных `.md`-шаблонов по профилям (или интерактивный мастер с `-i`) |
| `agent-flow migrate` | Открыть чат с помощником по миграции — см. [migration.md](migration.md) |
| `agent-flow setup [target]` | Интерактивный мастер: single/multi-repo, профиль, рантайм, живой выбор моделей и `effort` по ролям, политики, `.agent-flow.json` |
| `agent-flow models [--runtime ...]` | Живой список доступных моделей на машине (`orca agent models` / `opencode models`) |
