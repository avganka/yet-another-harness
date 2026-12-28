# Exec-коннекторы (`kind: "exec"`)

Exec-драйвер запускает локальный CLI или скрипт-обёртку (Bash, Python, Go, Node и т.д.). Это основной способ подключать корпоративные утилиты (`tsh`, `glab`, `psql`, `kubectl`), сложные API с пагинацией и OAuth-мосты.

Один файл `<name>.json` в `~/.agent-flow/connectors/` (личный) или `.agent-flow/connectors/` (проектный) описывает один коннектор.

## Параметры коннектора

### Общие поля

| Параметр | Тип | Обязателен | По умолчанию | Описание |
|---|---|---|---|---|
| `kind` | `string` | Да | — | Должен быть `"exec"`. |
| `description` | `string` | Нет | `""` | Однострочное описание для каталога в промпте. |
| `roles` | `[]string` | Нет | `[]` | Разрешённые роли: `"researcher"`, `"planner"`, `"builder"`, `"reviewer"`. |
| `permissions` | `object` | Нет | `{"read":true,"write":false}` | `read` и `write` (`bool`). Записывающие действия из `write_actions` требуют `write: true` и блокируются на стадии `reviewing`. |
| `allow_actions` | `[]string` | Да* | `[]` | Белый список имён действий (glob-шаблоны `path.Match`). |
| `deny_actions` | `[]string` | Нет | `[]` | Чёрный список glob-шаблонов; имеет приоритет над `allow_actions`. |
| `write_actions` | `[]string` | Нет | `[]` | Glob-шаблоны действий, изменяющих данные (например, `["create_*", "delete_*"]`). Harness не может угадать это по коду скрипта. |
| `secrets` | `[]string` | Нет | `[]` | Имена ключей из `~/.agent-flow/env.local`, передаваемых в окружение процесса. Зарезервированные имена (`PATH`, `HOME`, `BASH_ENV`, `ENV`, `LD_*`, `DYLD_*`) запрещены. |
| `timeout_seconds` | `int` | Нет | `30` | Таймаут выполнения команды в секундах (`1..3600`). |
| `max_output_bytes` | `int` | Нет | `12288` | Размер превью; большие ответы сохраняются в `.git/agent-flow-ext-out/`. Жёсткий предел — 64 МиБ. |
| `skill` | `string` | Нет | `""` | Относительный путь к файлу инструкции/скилла внутри проекта. |

### Специфичные поля Exec

| Параметр | Тип | Обязателен | Описание |
|---|---|---|---|
| `command` | `[]string` | Да | Массив argv (`[executable, arg1, ...]`), запускаемый напрямую без shell. Рабочий каталог — корень worktree. |
| `describe_command` | `[]string` | Нет | Команда для динамического списка действий (`ext actions`). Должна вернуть JSON-массив объектов `{"name","description","inputSchema"}`. |
| `health_command` | `[]string` | Нет | Команда диагностики для `ext doctor`. Если не задана, `doctor` проверяет только доступность исполняемого файла `command[0]`. |
| `actions` | `map[string]object` | Нет | Статический каталог действий (поля `description` и `input_schema`), если не используется `describe_command`. |
| `trust_files` | `[]string` | Нет | Дополнительные файлы (импортируемые модули, конфиги скрипта), хеш которых включается в проверку доверия `ext trust`. |

Поле `auth` для `kind: "exec"` не используется — передавайте токены через `secrets`.

## Контракт запуска скрипта

1. **Окружение (`env`):** процессу передаются **только** `PATH` и явно объявленные ключи из `secrets`. Остальные переменные окружения агента и ОС отфильтрованы.
2. **Вход (`stdin`):** одна строка JSON с описанием вызова:
   ```json
   {
     "action": "get_status",
     "args": {"env": "staging"},
     "role": "planner",
     "slug": "csv-export",
     "root": "/abs/path/to/worktree"
   }
   ```
   Для `describe_command` передаётся `"action": "describe"`, для `health_command` — `"action": "health"`.
3. **Выход (`stdout`):** произвольный текст, Markdown или JSON. Значения всех переданных `secrets` автоматически маскируются перед возвратом агенту.
4. **Стандартные коды ошибок:** при ненулевом коде возврата первая строка `stdout` или `stderr` может начинаться с:
   - `AUTH_EXPIRED` — агент не должен ретраить, вход выполняет пользователь;
   - `MISSING_SECRET` — не задан нужный секрет;
   - `FORBIDDEN` — операция запрещена.
5. **Завершение по таймауту:** процесс запускается в отдельной группе (`Setpgid: true`), при отмене или таймауте завершается вся группа процессов (`SIGKILL`).

## Доверие и безопасность

Любой проектный `exec`-коннектор (из `.agent-flow/connectors/`) требует явного подтверждения через `agent-flow ext trust <name>`. В SHA-256 отпечаток входят конфиг, исполняемый файл, файлы-аргументы из `command`/`describe_command`/`health_command` и все пути из `trust_files`. При изменении любого из них требуется новое подтверждение.

## Примеры

### 1. Локальный read-only коннектор без секретов

Файл `.agent-flow/connectors/local_status.json`:

```json
{
  "kind": "exec",
  "description": "Состояние рабочего дерева Git",
  "roles": ["researcher", "planner"],
  "allow_actions": ["get_status"],
  "command": ["git", "status", "--short"]
}
```

```sh
agent-flow ext trust local_status
agent-flow ext call local_status get_status
```

### 2. Обёртка над CLI с проверкой сессии (`AUTH_EXPIRED`)

Готовый шаблон для Teleport — [teleport.json](../../examples/connectors/teleport.json) и [teleport-status.sh](../../examples/connectors/teleport-status.sh).

### 3. Скрипт с `secrets`, `actions`, `write_actions` и `trust_files`

Файл `.agent-flow/connectors/db_readonly.json`:

```json
{
  "kind": "exec",
  "description": "Безопасные выборки из аналитической БД",
  "roles": ["researcher", "planner"],
  "permissions": {"read": true, "write": false},
  "allow_actions": ["list_tables", "describe_table", "run_named_query"],
  "write_actions": ["mutate_*"],
  "secrets": ["ANALYTICS_DSN"],
  "command": ["python3", "scripts/ext/db_adapter.py"],
  "health_command": ["python3", "scripts/ext/db_adapter.py", "--health"],
  "trust_files": ["scripts/ext/db_queries.sql"],
  "timeout_seconds": 20,
  "actions": {
    "list_tables": {
      "description": "Список таблиц схемы public",
      "input_schema": {"type": "object", "additionalProperties": false}
    },
    "describe_table": {
      "description": "Колонки и типы таблицы",
      "input_schema": {
        "type": "object",
        "properties": {"table": {"type": "string"}},
        "required": ["table"],
        "additionalProperties": false
      }
    }
  }
}
```

```sh
agent-flow secrets set ANALYTICS_DSN
agent-flow ext trust db_readonly
agent-flow ext doctor
agent-flow ext call db_readonly describe_table '{"table":"orders"}'
```
