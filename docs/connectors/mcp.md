# MCP-коннекторы (`kind: "mcp"`)

MCP-драйвер — встроенный JSON-RPC 2.0 клиент на стандартной библиотеке Go. Он подключает готовые MCP-серверы по трём транспортам (`stdio`, `http` Streamable HTTP и `sse`) с фильтрацией инструментов через `allow_actions` / `deny_actions`, маскированием секретов и кэшированием каталога инструментов.

Один файл `<name>.json` в `~/.agent-flow/connectors/` (личный) или `.agent-flow/connectors/` (проектный) описывает один коннектор.

## Параметры коннектора

### Общие поля

| Параметр | Тип | Обязателен | По умолчанию | Описание |
|---|---|---|---|---|
| `kind` | `string` | Да | — | Должен быть `"mcp"`. |
| `description` | `string` | Нет | `""` | Однострочное описание для каталога в промпте. |
| `roles` | `[]string` | Нет | `[]` | Разрешённые роли: `"researcher"`, `"planner"`, `"builder"`, `"reviewer"`. |
| `permissions` | `object` | Нет | `{"read":true,"write":false}` | `read` и `write` (`bool`). Для `ext actions` и `ext doctor` требуется `read: true`. Инструменты из `write_actions` требуют `write: true` и блокируются на стадии `reviewing`. |
| `allow_actions` | `[]string` | Да* | `[]` | Белый список имён MCP-инструментов (glob-шаблоны `path.Match`). Непопавшие инструменты скрываются даже в `ext actions`. |
| `deny_actions` | `[]string` | Нет | `[]` | Чёрный список glob-шаблонов; имеет приоритет над `allow_actions`. |
| `write_actions` | `[]string` | Нет | `[]` | Glob-шаблоны изменяющих инструментов (например, `["create_*", "update_*", "delete_*"]`). |
| `secrets` | `[]string` | Нет | `[]` | Ключи из `~/.agent-flow/env.local` (для `stdio` передаются в `env`; для `http`/`sse` ключи из `auth` подтягиваются автоматически). |
| `timeout_seconds` | `int` | Нет | `30` | Таймаут инициализации и вызова (`1..3600`). |
| `max_output_bytes` | `int` | Нет | `12288` | Размер превью; большие ответы сохраняются в `.git/agent-flow-ext-out/`. Жёсткий предел — 64 МиБ. |
| `skill` | `string` | Нет | `""` | Относительный путь к файлу инструкции/скилла внутри проекта. |

### Специфичные поля MCP

| Параметр | Тип | Транспорт | Обязателен | Описание |
|---|---|---|---|---|
| `transport` | `string` | все | Нет (`"stdio"`) | `"stdio"` (по умолчанию), `"http"` (Streamable HTTP) или `"sse"` (legacy SSE). |
| `command` | `[]string` | `stdio` | Да | Массив argv запуска MCP-сервера. Поле `auth` при `stdio` запрещено (используйте `secrets`). |
| `trust_files` | `[]string` | `stdio` | Нет | Дополнительные файлы для SHA-256 проверки `ext trust`. |
| `base_url` | `string` | `http`, `sse` | Да | URL эндпоинта MCP-сервера (`https://...` или loopback `http://...` при наличии `auth`). |
| `allowed_hosts` | `[]string` | `http`, `sse` | Нет | Разрешённые `host[:port]` для `base_url`. |
| `auth` | `object` | `http`, `sse` | Нет | `bearer`, `basic` или `header` (аналогично [HTTP-коннекторам](http.md#объект-auth)). |

## Особенности протокола

- **Поддерживаемые версии MCP:** `2024-11-05`, `2025-03-26`, `2025-06-18`, `2025-11-25`.
- **Ping и batch-сообщения:** клиент автоматически отвечает на серверные `ping` во всех транспортах и поддерживает пакетные JSON-RPC ответы (batch).
- **Кэш `tools/list`:** каталог инструментов кэшируется в `~/.agent-flow/mcp-tools/` на 5 минут (ключ включает корень, имя, отпечаток конфига и секреты; значения секретов маскируются до записи). `agent-flow ext doctor` всегда обходит кэш.
- **Жизненный цикл сессии:** каждый вызов `ext call` открывает новую MCP-сессию (для Streamable HTTP при закрытии отправляется `DELETE` с `Mcp-Session-Id`). Для инструментов с браузерным OAuth или долгим состоянием между вызовами используйте нативный MCP-клиент либо [`exec`-обёртку](exec.md) над внешним мостом (например, `mcporter`).
- **Безопасность SSE:** для `transport: "sse"` адрес из события `endpoint` обязан совпадать по origin (`scheme`, `host`, `port`) с `base_url`.

## Примеры

### 1. Streamable HTTP MCP-сервер с Bearer-токеном

Готовый шаблон — [wiki.json](../../examples/connectors/wiki.json):

```json
{
  "kind": "mcp",
  "transport": "http",
  "description": "Поиск и чтение корпоративной вики через MCP",
  "roles": ["researcher", "planner", "builder"],
  "permissions": {"read": true, "write": false},
  "allow_actions": ["search_*", "get_*", "list_*"],
  "deny_actions": ["*delete*", "*update*", "*create*", "*write*"],
  "base_url": "https://wiki.example.internal/mcp",
  "allowed_hosts": ["wiki.example.internal"],
  "auth": {"type": "bearer", "secret": "WIKI_TOKEN"},
  "timeout_seconds": 30
}
```

```sh
agent-flow secrets set WIKI_TOKEN
agent-flow ext doctor
agent-flow ext actions wiki
agent-flow ext schema wiki get_page
agent-flow ext call wiki get_page '{"id":"arch-overview"}'
```

### 2. Локальный `stdio` MCP-сервер

Файл `~/.agent-flow/connectors/postgres_mcp.json`:

```json
{
  "kind": "mcp",
  "transport": "stdio",
  "description": "Схема и read-only запросы к локальной PostgreSQL",
  "roles": ["researcher", "planner"],
  "permissions": {"read": true, "write": false},
  "allow_actions": ["list_tables", "describe_table", "query"],
  "deny_actions": ["*drop*", "*delete*", "*alter*"],
  "secrets": ["DATABASE_URL"],
  "command": ["npx", "-y", "@modelcontextprotocol/server-postgres"],
  "timeout_seconds": 30
}
```

### 3. Legacy SSE MCP-сервер с разделением на чтение и запись

Файл `.agent-flow/connectors/linear.json`:

```json
{
  "kind": "mcp",
  "transport": "sse",
  "description": "Задачи команды в Linear через MCP",
  "roles": ["researcher", "planner", "builder"],
  "permissions": {"read": true, "write": true},
  "allow_actions": ["list_issues", "get_issue", "create_comment"],
  "write_actions": ["create_*"],
  "base_url": "https://mcp.linear.example.internal/sse",
  "allowed_hosts": ["mcp.linear.example.internal"],
  "auth": {"type": "bearer", "secret": "LINEAR_TOKEN"}
}
```

```sh
agent-flow secrets set LINEAR_TOKEN
agent-flow ext trust linear
agent-flow ext call linear get_issue '{"id":"ENG-101"}'
```
