# Плагины и хуки `agent-flow`

Расширять поведение `agent-flow` можно на двух уровнях:

1. **Проектные shell-хуки в `.agent-flow.json`** — не требуют пересборки `agent-flow`, пишутся на любом языке (Bash, Python, Node, Go, Rust) и версионируются прямо в репозитории проекта.
2. **Встроенные Go DI-плагины (`core.Plugin` + `core.HookBus`)** — для расширения самого бинарника `agent-flow` с полным доступом к `core.Context`, `RepoScope`, `PromptStatic` и `HookBus`.

---

## 1. Проектные shell-хуки (`.agent-flow.json`)

Секция `"hooks"` в `.agent-flow.json` (в корне проекта или сервиса) подписывает внешние команды на события жизненного цикла фичи. Команда выполняется через `sh -c` в корне worktree.

### Параметры одного хука

| Параметр | Тип | Обязателен | По умолчанию | Описание |
|---|---|---|---|---|
| `command` | `string` | Да | — | Команда для `sh -c` (например, `./scripts/check-api.sh`). |
| `matcher` | `string` | Нет | `""` (все) | Регулярное выражение Go (`regexp`). Хук срабатывает, если совпало хотя бы одно поле события (см. таблицу ниже). |
| `timeout` | `int` | Нет | `60` | Таймаут в секундах. По истечении завершается вся группа процессов (`SIGKILL`). |
| `on_error` | `string` | Нет | `"block"` | `"warn"` — не прерывать переход, записать предупреждение в `warnings`/`stderr`; любое другое значение — блокировать переход и вернуть хвост `stderr` (до 8 строк) агенту. |

### Точки подключения (события)

| Ключ в `"hooks"` | Когда вызывается | Поля, проверяемые `matcher` |
|---|---|---|
| `before_transition` | До перехода стадии в `FLOW` | `role`, `stage`, `next_stage`, `action`, `event`, `"<role>:<stage>"` |
| `validate_done` | При сдаче этапа (`FLOW done`), после встроенных гейтов (приоритет `80`) | `role`, `stage`, `next_stage`, `action`, `event`, `"<role>:<stage>"` |
| `after_transition` | После успешного сохранения нового состояния | `role`, `stage`, `next_stage`, `action`, `event`, `"<role>:<stage>"` |
| `prepare_dispatch` | Перед отправкой задачи следующему агенту | `role`, `stage`, `next_stage`, `action`, `event`, `"<role>:<stage>"` |
| `prompt_dynamic` | При сборке динамического хвоста промпта роли | `role`, `event` |
| `before_finish` | Перед `finish-plan` / `finish` / `cleanup` | `action`, `event` |
| `after_finish` | После завершения `finish-plan` / `finish` | `action`, `event` |
| `after_cleanup` | После `FLOW cleanup` | `action`, `event` |

> Для `PromptStatic` внешние shell-хуки намеренно не вызываются, чтобы не ломать Prefix Prompt Cache. Статические секции добавляются только через Go-плагины.

### Контракт `stdin` / `stdout` / exit code

**Вход (`stdin`)** — JSON-объект в зависимости от группы события:

- **Transition-события** (`before_transition`, `validate_done`, `after_transition`, `prepare_dispatch`):
  ```json
  {
    "event": "validate_done",
    "slug": "csv-export",
    "action": "done",
    "stage": "building",
    "next_stage": "ready",
    "role": "builder",
    "root": "/abs/path/to/worktree",
    "repos": [
      {"name": "repo", "path": "/abs/path/to/worktree", "base": "...", "end": "...", "default_branch": "main"}
    ],
    "base_sha": "...",
    "end_sha": "...",
    "fixes": 0,
    "verdict": ""
  }
  ```
- **Prompt-событие** (`prompt_dynamic`):
  ```json
  {
    "event": "prompt_dynamic",
    "slug": "csv-export",
    "role": "builder",
    "branch": "feature/csv-export",
    "root": "/abs/path/to/worktree",
    "quick": false,
    "no_worktree": false,
    "fallback": false,
    "fresh": false
  }
  ```
- **Finish-события** (`before_finish`, `after_finish`, `after_cleanup`):
  ```json
  {
    "event": "after_finish",
    "slug": "csv-export",
    "action": "merge",
    "root": "/abs/path/to/worktree",
    "result": {}
  }
  ```

**Выход (`stdout`)** при `exit 0` (опциональный JSON):

```json
{
  "warnings": ["Миграция затронула таблицу orders — проверьте индекс"],
  "prompt_append": "Дополнительный контекст для динамической части промпта"
}
```

- `warnings` добавляются в `ev.Warnings` (для transition-событий).
- `prompt_append` добавляется в динамический хвост промпта (`prompt_dynamic`) или в `ev.PromptAppends` (transition-события).
- Ненулевой код возврата блокирует операцию (если не указано `"on_error": "warn"`), а последние 8 строк `stderr` (или `stdout`, если `stderr` пуст) передаются агенту.

### Пример конфигурации `.agent-flow.json`

```json
{
  "routine_checks": ["go test ./..."],
  "hooks": {
    "validate_done": [
      {
        "matcher": "builder",
        "command": "./scripts/hooks/check-openapi.sh",
        "timeout": 45
      }
    ],
    "prompt_dynamic": [
      {
        "matcher": "builder|reviewer",
        "command": "./scripts/hooks/inject-env-notes.sh",
        "on_error": "warn"
      }
    ],
    "after_transition": [
      {
        "matcher": "accepted|pr_open",
        "command": "./scripts/hooks/notify-team.sh",
        "on_error": "warn"
      }
    ]
  }
}
```

Пример скрипта `./scripts/hooks/check-openapi.sh`:

```sh
#!/bin/sh
set -eu
payload="$(cat)"
base_sha="$(printf '%s' "$payload" | jq -r '.base_sha')"
end_sha="$(printf '%s' "$payload" | jq -r '.end_sha')"

if git diff --name-only "$base_sha..$end_sha" | grep -q '^api/openapi.yaml$'; then
  if ! npm run lint:openapi >&2; then
    echo "OpenAPI spec failed validation" >&2
    exit 1
  fi
fi
printf '{"warnings":["OpenAPI проверен автоматически"]}\n'
```

### Совместимость с Git-хуками

`agent-flow gates install-hooks` устанавливает bash-гардрейлы `pre-commit` (блокировка коммитов в защищённые ветки и на стадии `reviewing`) и `pre-push` (политика `push_policy`), сохраняя существующие пользовательские Git-хуки. Для одноразового обхода предусмотрены переменные `AGENT_FLOW_ALLOW_MAIN_COMMIT=1`, `AGENT_FLOW_ALLOW_REVIEW_COMMIT=1` и `AGENT_FLOW_ALLOW_PUSH=1`.

---

## 2. Встроенные Go DI-плагины (`core.Plugin`)

Для новой политики, статической секции промпта (с сохранением Prefix Prompt Cache) или доступа к `RepoScope` и `StateStore` напишите Go-плагин в `internal/plugins/`.

### Контракт `core.Plugin`

Определён в [internal/core/plugin.go](../internal/core/plugin.go):

```go
type Plugin interface {
    Name() string
    Apply(ctx *Context) error
}
```

### Шина событий `core.HookBus`

Внутри `Apply(ctx *core.Context)` плагин подписывается на нужные методы `ctx.Hooks` ([internal/core/hooks.go](../internal/core/hooks.go)). Обработчики выполняются в порядке возрастания `priority` (при равном приоритете — в порядке регистрации):

| Метод подписки | Тип события | Назначение |
|---|---|---|
| `OnBeforeTransition(priority, fn)` | `*core.TransitionEvent` | Проверки и подготовка до смены стадии |
| `OnValidateDone(priority, fn)` | `*core.TransitionEvent` | Гейты качества при `FLOW done` |
| `OnAfterTransition(priority, fn)` | `*core.TransitionEvent` | Побочные эффекты после смены стадии (телеметрия, уведомления) |
| `OnPrepareDispatch(priority, fn)` | `*core.TransitionEvent` | Настройка запуска следующей роли (fresh/reuse, задача) |
| `OnPromptStatic(priority, fn)` | `*core.PromptEvent` | **Кэшируемый** префикс промпта (`ev.AddStatic(id, priority, content)`) — должен зависеть только от роли/проекта, но не от `slug` |
| `OnPromptDynamic(priority, fn)` | `*core.PromptEvent` | Динамический хвост промпта (`ev.AddDynamic(id, priority, content)`) — ветка, `slug`, задача, контекст фичи |
| `OnBeforeFinish(priority, fn)` | `*core.FinishEvent` | Проверки перед `finish-plan` / `finish` / `cleanup` |
| `OnAfterFinish(priority, fn)` | `*core.FinishEvent` | Действия после `finish-plan` / `finish` |
| `OnAfterCleanup(priority, fn)` | `*core.FinishEvent` | Очистка после `FLOW cleanup` |

### Пример своего Go-плагина

1. Создайте файл `internal/plugins/myplugin.go`:

```go
package plugins

import (
	"context"
	"fmt"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

type MyPolicyPlugin struct{}

func NewMyPolicyPlugin() *MyPolicyPlugin { return &MyPolicyPlugin{} }
func (p *MyPolicyPlugin) Name() string   { return "mypolicy" }

func (p *MyPolicyPlugin) Apply(ctx *core.Context) error {
	// Статическая инструкция для роли (не зависит от slug → сохраняет Prompt Cache).
	ctx.Hooks.OnPromptStatic(40, func(_ context.Context, _ *core.Context, ev *core.PromptEvent) error {
		if ev.Role == "builder" {
			ev.AddStatic("mypolicy", 40, "## Политика команды\nВсе публичные эндпоинты требуют записи в CHANGELOG.md.")
		}
		return nil
	})

	// Проверка при сдаче этапа Builder (приоритет 35 — сразу после routine_checks).
	ctx.Hooks.OnValidateDone(35, func(_ context.Context, _ *core.Context, ev *core.TransitionEvent) error {
		if ev.FromStage == "reviewing" {
			return nil
		}
		if ev.EndSHA == "" {
			return fmt.Errorf("mypolicy: отсутствует end_sha")
		}
		return nil
	})
	return nil
}
```

2. Зарегистрируйте плагин в [internal/plugins/registry.go](../internal/plugins/registry.go):

```go
func RegisterAll(ctx *core.Context, fallbackReadDoc func(rel string) (string, bool)) error {
	return ctx.Register(
		// ... существующие плагины ...
		NewMyPolicyPlugin(),
	)
}
```

3. Добавьте модульный тест в `internal/plugins/myplugin_test.go` (см. эталон [extctx_test.go](../internal/plugins/extctx_test.go)) и пересоберите бинарник:

```sh
go test -race ./internal/plugins
bash install.sh --build-only
```
