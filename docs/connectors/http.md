# HTTP-коннекторы (`kind: "http"`)

HTTP-драйвер подключает REST API декларативно, без написания скриптов. Один файл `<name>.json` в `~/.agent-flow/connectors/` (личный) или `.agent-flow/connectors/` (проектный) описывает один коннектор.

> Для сложной пагинации, многошаговых запросов или трансформации HTML используйте [`exec`-коннектор](exec.md).

## Параметры коннектора

### Общие поля

| Параметр | Тип | Обязателен | По умолчанию | Описание |
|---|---|---|---|---|
| `kind` | `string` | Да | — | Должен быть `"http"`. |
| `description` | `string` | Нет | `""` | Однострочное описание для каталога в промпте (без переносов строк). |
| `roles` | `[]string` | Нет | `[]` | Разрешённые роли: `"researcher"`, `"planner"`, `"builder"`, `"reviewer"`. |
| `permissions` | `object` | Нет | `{"read":true,"write":false}` | `read` и `write` (`bool`). Запись всегда блокируется на стадии `reviewing`. |
| `allow_actions` | `[]string` | Да* | `[]` | Белый список имён действий (glob-шаблоны `path.Match`). Без совпадения вызов запрещён. |
| `deny_actions` | `[]string` | Нет | `[]` | Чёрный список glob-шаблонов; имеет приоритет над `allow_actions`. |
| `secrets` | `[]string` | Нет | `[]` | Дополнительные имена ключей из `~/.agent-flow/env.local` (ключи из `auth` подтягиваются автоматически). |
| `timeout_seconds` | `int` | Нет | `30` | Общий таймаут вызова в секундах (`1..3600`). |
| `max_output_bytes` | `int` | Нет | `12288` | Размер превью в терминале; более крупные ответы сохраняются в `.git/agent-flow-ext-out/`. Жёсткий предел — 64 МиБ. |
| `skill` | `string` | Нет | `""` | Относительный путь к файлу инструкции/скилла внутри проекта (без `..`). |

### Специфичные поля HTTP

| Параметр | Тип | Обязателен | Описание |
|---|---|---|---|
| `base_url` | `string` | Да | Базовый URL (`https://...` или `http://` для loopback при наличии `auth`). Без userinfo, query и fragment. |
| `allowed_hosts` | `[]string` | Нет | Разрешённые `host[:port]` для `base_url`. Если задан, `base_url` обязан входить в этот список. |
| `auth` | `object` | Нет | Схема аутентификации (см. ниже). |
| `health_path` | `string` | Нет | Статический путь относительно `base_url` для `GET` в `ext doctor` (без `{param}`). Если не задан, `doctor` делает `HEAD` к `base_url`. |
| `publication` | `string` | Нет | `"github"` или `"gitlab"`. Включает встроенные действия `find_change_request`, `create_change_request`, `create_tag` и интеграцию с `FLOW finish` (требует `auth`). |
| `actions` | `map[string]object` | Нет | Карта декларативных REST-действий. |

### Объект `auth`

| `type` | Обязательные поля | Как передаётся |
|---|---|---|
| `"bearer"` | `secret` | `Authorization: Bearer <secret>` |
| `"basic"` | `username_secret`, `secret` | `Authorization: Basic base64(user:pass)` |
| `"header"` | `header`, `secret` | `<header>: <secret>` (запрещены `Host` и `Proxy-Authorization`) |

Секреты передаются только по `https://` либо по `http://` на loopback (`localhost`, `127.0.0.1`, `::1`). Редиректы запрещены.

### Объект `actions.<name>`

| Параметр | Тип | По умолчанию | Описание |
|---|---|---|---|
| `method` | `string` | `"GET"` | `"GET"`, `"HEAD"`, `"POST"`, `"PUT"`, `"PATCH"`, `"DELETE"`. Записывающие методы требуют `permissions.write: true`. |
| `path` | `string` | `""` | Путь относительно `base_url`. Поддерживает подстановку `{param}` (URL-кодируется по сегментам). |
| `query` | `map[string]string` | `{}` | Query-параметры. Значения поддерживают `{param}`. |
| `body_template` | `string` | `""` | JSON-шаблон тела запроса для методов записи. Строковые параметры размещайте внутри кавычек: `{"title":"{title}"}`. |
| `description` | `string` | `""` | Однострочное описание действия для `ext actions`. |
| `input_schema` | `object` | авто | JSON Schema параметров. Если не задана, строится автоматически по `{param}` из `path`, `query` и `body_template`. |

## Поведение и безопасность

- **Ретраи:** для `GET`/`HEAD` выполняется до 3 попыток при сетевых ошибках и ответах `5xx` в пределах `timeout_seconds`. Запросы записи (`POST`/`PUT`/`PATCH`/`DELETE`) **не повторяются**.
- **Маскирование:** значения всех секретов (включая `Basic`-пару в base64) маскируются в выводе и ошибках.
- **Доверие:** проектный HTTP-коннектор в `.agent-flow/connectors/` требует `agent-flow ext trust <name>`, если он использует секреты или `permissions.write: true`.

## Примеры

### 1. Read-only корпоративная вики (Bearer-токен)

Файл `~/.agent-flow/connectors/wiki.json`:

```json
{
  "kind": "http",
  "description": "Поиск и чтение страниц внутренней вики",
  "roles": ["researcher", "planner", "builder"],
  "permissions": {"read": true, "write": false},
  "allow_actions": ["search_pages", "get_page"],
  "base_url": "https://wiki.example.internal/api/v1",
  "allowed_hosts": ["wiki.example.internal"],
  "health_path": "/health",
  "auth": {"type": "bearer", "secret": "WIKI_TOKEN"},
  "actions": {
    "search_pages": {
      "description": "Поиск страниц по ключевым словам",
      "path": "/pages",
      "query": {"q": "{query}", "limit": "20"}
    },
    "get_page": {
      "description": "Получить страницу по ID",
      "path": "/pages/{id}"
    }
  }
}
```

```sh
agent-flow secrets set WIKI_TOKEN
agent-flow ext doctor
agent-flow ext call wiki search_pages '{"query":"payments"}'
```

### 2. Трекер задач с Basic Auth и записью (`body_template`)

Файл `.agent-flow/connectors/tracker.json`:

```json
{
  "kind": "http",
  "description": "Задачи команды в трекере",
  "roles": ["researcher", "planner", "builder"],
  "permissions": {"read": true, "write": true},
  "allow_actions": ["get_issue", "add_comment"],
  "base_url": "https://tracker.example.internal/rest/api/2",
  "allowed_hosts": ["tracker.example.internal"],
  "auth": {
    "type": "basic",
    "username_secret": "TRACKER_USER",
    "secret": "TRACKER_API_TOKEN"
  },
  "actions": {
    "get_issue": {
      "description": "Прочитать задачу по ключу",
      "path": "/issue/{key}"
    },
    "add_comment": {
      "description": "Добавить комментарий к задаче",
      "method": "POST",
      "path": "/issue/{key}/comment",
      "body_template": "{\"body\":\"{text}\"}"
    }
  }
}
```

```sh
agent-flow secrets set TRACKER_USER
agent-flow secrets set TRACKER_API_TOKEN
agent-flow ext trust tracker
agent-flow ext call tracker get_issue '{"key":"APP-42"}'
```

### 3. Готовые шаблоны GitHub и GitLab (чтение, CI, теги, публикация `FLOW finish`)

Используйте готовые примеры [github.json](../../examples/connectors/github.json) и [gitlab.json](../../examples/connectors/gitlab.json). Подробнее о публикации и self-hosted настройке см. в [connectors.md](../connectors.md#готовые-конфиги-github-и-gitlab).
