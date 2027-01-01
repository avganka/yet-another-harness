# Модели ролей и резерв

В `yah` нет зашитых дефолтных моделей: провайдеров и моделей много, поэтому агенты и модели для ролей (`researcher`, `planner`, `builder`, `reviewer`) выбираются под проект при инициализации (`yah install`) или миграции (`yah migrate`) и хранятся явно в `.yah.json`.

Посмотреть живой список доступных агентов и моделей в вашей среде:

```bash
yah info models --runtime orca
```

## Настройка в `.yah.json`

### Для `runtime: "orca"` — секция `role_models`

Для каждой роли задаётся упорядоченный список кандидатов `{agent, model, effort?}` (первый — основной, остальные — резервный фолбэк при исчерпании квоты или ошибке запуска; пустой `effort` — без уровня усилий):

```json
{
  "runtime": "orca",
  "role_models": {
    "researcher": [
      { "agent": "<agent>", "model": "<model-id>", "effort": "high" }
    ],
    "planner": [
      { "agent": "<agent>", "model": "<model-id>", "effort": "medium" },
      { "agent": "<fallback-agent>", "model": "<fallback-model-id>" }
    ],
    "planner_quick": [
      { "agent": "<agent>", "model": "<quick-model-id>", "effort": "medium" }
    ],
    "builder": [
      { "agent": "<agent>", "model": "<model-id>", "effort": "medium" }
    ],
    "reviewer": [
      { "agent": "<agent>", "model": "<model-id>" }
    ]
  }
}
```

### Для CLI-рантаймов (`codex`, `claude`, `opencode`) — секция `runtime_models`

Опциональное переопределение модели (и опционального уровня усилий `effort`) по ролям — поддерживаются как компактная строка `"<model>"`, так и объект `{"model": "...", "effort": "..."}` (если роль не указана, используется настройка по умолчанию самого CLI):

```json
{
  "runtime": "codex",
  "runtime_models": {
    "planner": { "model": "<model-id>", "effort": "high" },
    "planner_quick": { "model": "<quick-model-id>", "effort": "medium" },
    "builder": "<model-id>",
    "reviewer": "<model-id>",
    "researcher": "<model-id>"
  }
}
```

Ключ `planner_quick` (в `role_models` и `runtime_models`) опционален: он используется при запуске `yah role planner <slug> --quick`, а если не задан — автоматически выполняется фолбэк на профиль `planner`.

## Единые идентификаторы (`runtime`, `agent`, `agy`, `Gemini`)

- `runtime` — среда исполнения workflow `yah` (`auto`, `orca`, `opencode`, `codex`, `claude`, `manual`). `antigravity` не является отдельным `runtime`.
- `agent` — канонический идентификатор агентного бэкенда в `role_models` и `council.members` (`antigravity`, `claude`, `codex`, `opencode`, `manual`).
- `agy` — имя CLI-бинарника (и env `YAH_AGY_BIN`) для агента `antigravity`; в конфиге и `--members` принимается только как legacy-алиас совместимости.
- `Gemini` — семейство моделей (Google), доступное, в частности, через агент `antigravity` (наряду с `claude-*` в Antigravity и `google/gemini-*` в OpenCode).
- `model` и `effort` всегда задаются раздельно; преобразование в формат конкретного CLI (`--effort` для `codex`/`claude`/`agy`, `#variant` для `opencode`) выполняется на границе запуска.

## Выбор перед запуском (Orca)

Перед созданием чата `yah` читает `orca agent installed` и лимиты из `orca account list` (`rateLimits`) и перебирает кандидатов из `role_models[<role>]` по порядку:

- агент не установлен, провайдер не авторизован или окно лимита заполнено на 100% — модель пропускается;
- лимит от 98% — модель уходит в конец очереди;
- окно, у которого `resetsAt` уже прошёл, не учитывается;
- у Antigravity квоты считаются раздельно: модели Gemini по корзинам `gemini-*`, Claude и GPT по корзинам `3p-*`;
- для провайдеров без данных о лимитах (например, свои прокси в OpenCode) модель считается доступной.

Если `orca agent launch` вернул ошибку и новый чат не появился, `yah` пробует следующую модель из `role_models`. Выбранная модель запоминается по ID сессии в Git-каталоге worktree (`yah-sessions.json`).

## Открытые чаты

Перед отправкой в существующий чат роли `yah` проверяет лимит его модели. При 98% и выше он переименовывает чат в `<Роль> · <slug> (fallback-N)` и создаёт новый чат на следующей доступной модели из `role_models`. Новый чат получает полный стартовый промпт и продолжает по артефактам фичи. Если лимит закончился посреди этапа, Planner выполняет `FLOW fallback`.

Агента и модель любой роли можно сменить вручную в Orca. Сохрани имя чата и worktree, следующее задание придёт в ту же сессию.
