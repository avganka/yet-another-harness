# Внешние коннекторы agent-flow

`agent-flow ext` работает из Git worktree. Команды одинаковы в Orca, OpenCode, Codex, Claude и ручном режиме. В статический промпт попадает короткий каталог для текущей роли. Список инструментов и схемы загружаются по запросу.

Подробные справочники параметров и примеры по каждому драйверу:

- [HTTP-коннекторы (`kind: "http"`)](connectors/http.md)
- [Exec-коннекторы (`kind: "exec"`)](connectors/exec.md)
- [MCP-коннекторы (`kind: "mcp"`)](connectors/mcp.md)
- [Плагины и хуки (`agent-flow`)](plugins-and-hooks.md)

```sh
agent-flow ext list --role researcher
agent-flow ext actions wiki search
agent-flow ext schema wiki search_pages
agent-flow ext call wiki search_pages '{"query":"architecture"}'
agent-flow ext call wiki search_pages '{"query":"architecture"}' --out result.json
agent-flow ext doctor
```

## Где лежат конфиги

Один файл содержит один JSON-объект коннектора. Имя файла без `.json` становится именем для `ext call` и `git.pr.connector`.

| Область | Файл |
|---|---|
| Личный, для всех проектов | `~/.agent-flow/connectors/<name>.json` |
| Общий, в корне worktree проекта | `.agent-flow/connectors/<name>.json` |

`AGENT_FLOW_HOME` переопределяет `~/.agent-flow`. При совпадении имени проектный файл целиком заменяет личный. Общий `connectors.json` и секция `connectors` в `.agent-flow.json` больше не загружаются. Для переноса сохраните значение каждой записи в отдельный файл с именем записи. Секреты остаются в прежнем хранилище.

## Готовые конфиги GitHub и GitLab

[github.json](../examples/connectors/github.json) и [gitlab.json](../examples/connectors/gitlab.json) читают метаданные репозитория, задачи и запуски CI, а также создают PR/MR и теги. В обоих конфигах чтение и запись включены явно. Для личной настройки скопируйте нужный файл из корня репозитория ai-harness:

```sh
connector_dir="${AGENT_FLOW_HOME:-$HOME/.agent-flow}/connectors"
mkdir -p "$connector_dir"
cp -n examples/connectors/github.json "$connector_dir/"
cp -n examples/connectors/gitlab.json "$connector_dir/"
```

Затем из любого Git worktree сохраните токен нужного сервиса и проверьте коннектор. Для командной настройки положите файл в `.agent-flow/connectors/` проекта и подтвердите доверие через `agent-flow ext trust github` или `agent-flow ext trust gitlab`.

```sh
agent-flow secrets set GITHUB_TOKEN
agent-flow secrets set GITLAB_TOKEN
agent-flow ext doctor

agent-flow ext call github get_repository '{"owner":"acme","repo":"demo"}'
agent-flow ext call github list_pull_requests '{"owner":"acme","repo":"demo","page":"1"}'
agent-flow ext call gitlab get_issue '{"project":"acme/demo","number":"17"}'
agent-flow ext call gitlab list_merge_requests '{"project":"145","page":"1"}'
```

- **GitHub.** Используйте fine-grained PAT для нужных репозиториев. Для чтения нужны `Metadata`, `Issues` и `Pull requests` с правами чтения. Для публикации нужно право записи `Pull requests`. В ответе `list_issues` GitHub также возвращает pull requests. Их можно отличить по полю `pull_request`. [Разрешения GitHub](https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens) · [API задач GitHub](https://docs.github.com/en/rest/issues/issues#list-repository-issues)
- **GitLab.** Для чтения достаточно `read_api` и доступа к нужному проекту. Для публикации используйте токен с разрешением на создание MR. Параметр `project` принимает числовой ID или путь проекта без предварительного URL-кодирования. Параметр `number` принимает номер задачи или MR внутри проекта (IID). Для собственного сервера измените `base_url` и `allowed_hosts` и используйте отдельное имя секрета для его токена. [Области доступа GitLab](https://docs.gitlab.com/security/tokens/access_token_scopes/) · [API проектов GitLab](https://docs.gitlab.com/api/projects/)

Задайте секреты для тех коннекторов, которые подключили. Списки возвращают открытые записи по 20 за запрос. Номера страниц и записей можно передавать JSON-строками или целыми числами. Нумерация страниц начинается с 1. `ext doctor` проверяет токен запросом `GET` к `/user` относительно API, а конкретные разрешения проверяются при вызове действий.

Локальные тесты используют эти же конфиги и HTTP-заглушки. Бенчмарк измеряет вызов целиком, включая проверки, чтение токена, обработку HTTP-ответа и маскирование.

```sh
go test ./internal/ext -run 'TestForgePresets|TestHTTPHealthPathValidation'
go test ./internal/ext -run '^$' -bench '^BenchmarkForgePresets$' -benchmem
```

## Чтение CI и создание тегов

В обоих коннекторах `list_pipelines` возвращает страницу запусков, а `get_pipeline` — детали одного запуска. В GitHub это запуски GitHub Actions с параметром `run_id`. В GitLab параметр `pipeline_id` принимает глобальный ID запуска. Ответ сохраняет формат API провайдера. [GitHub Actions API](https://docs.github.com/en/rest/actions/workflow-runs) · [GitLab Pipelines API](https://docs.gitlab.com/api/pipelines/)

```sh
agent-flow ext call github list_pipelines '{"owner":"acme","repo":"demo","page":1}'
agent-flow ext call github get_pipeline '{"owner":"acme","repo":"demo","run_id":42}'
agent-flow ext call gitlab list_pipelines '{"project":"acme/demo","page":1}'
agent-flow ext call gitlab get_pipeline '{"project":145,"pipeline_id":287}'
```

`create_tag` принимает путь репозитория без хоста, имя тега без `refs/tags/` и полный 40-символьный SHA коммита, уже доступного на сервере. Действию нужны `permissions.read` и `permissions.write`, чтобы проверить существование тега и коммита перед записью. Действие создаёт лёгкий тег на сервере и оставляет локальные Git-ссылки прежними. Повторный вызов для тега на том же коммите возвращает его имя и SHA. Тег на другом коммите не перемещается. После неоднозначного ответа на создание коннектор проверяет результат чтением без повторного `POST`. Создание тега может запустить настроенный CI.

```sh
agent-flow ext call github create_tag '{"repository":"acme/demo","tag":"v1.2.3","sha":"1234567890123456789012345678901234567890"}'
agent-flow ext call gitlab create_tag '{"repository":"acme/demo","tag":"v1.2.3","sha":"1234567890123456789012345678901234567890"}'
```

Для GitHub токену нужны права `Actions: read` для CI и `Contents: write` для тега. Для GitLab токену нужен доступ на чтение пайплайнов и право создать тег в проекте. Ограничения на защищённые теги действуют на стороне сервиса. [GitHub Git References API](https://docs.github.com/en/rest/git/refs#create-a-reference) · [GitLab Tags API](https://docs.gitlab.com/api/tags/)

Бенчмарк измеряет чтение страницы из 20 запусков, чтение одного запуска и создание нового тега для обоих коннекторов. Сценарий тега включает локальную проверку имени, запросы существующего тега и коммита, создание тега и обработку ответа. Запросы идут к локальным HTTP-заглушкам.

```sh
go test ./internal/ext -run '^$' -bench '^BenchmarkForgeCIAndTags$' -benchmem -count=3
```


## Разрешения на чтение и запись

```json
{
  "permissions": {"read": true, "write": false},
  "allow_actions": ["get_issue", "list_issues"]
}
```

Если поле `permissions` отсутствует, действует `read: true, write: false`. Если поле задано, каждое разрешение включается отдельно. `allow_actions` по-прежнему обязателен, а `deny_actions` имеет приоритет. Запись недоступна на стадии `reviewing`, даже при разрешённой роли `reviewer`. Проектному коннектору с включённой записью нужно явное доверие, в том числе когда он не запрашивает секреты.

HTTP-драйвер определяет вид операции по методу. В `exec` и MCP назначение действий задаёт автор конфигурации. Перечислите изменяющие действия в `write_actions`, например `["create_*", "delete_*"]`. Harness не может определить по имени или содержимому скрипта, меняет ли внешняя команда данные. Используйте отдельные коннекторы и токены для чтения и записи.

## Публикация через FLOW finish

Используйте тот же коннектор `github` или `gitlab` из [готовых конфигов GitHub и GitLab](#готовые-конфиги-github-и-gitlab). Для публикации токен из `GITHUB_TOKEN` или `GITLAB_TOKEN` должен иметь право создать PR/MR. Для проектной записи подтвердите доверие через `agent-flow ext trust github` или `agent-flow ext trust gitlab`.

Выберите коннектор в настройках проекта:

```json
{
  "git": {
    "finish_mode": "pr",
    "push_policy": "feature-only",
    "pr": {"connector": "github"}
  }
}
```

`FLOW finish` сверяет хост API с адресом Git remote, ищет открытый PR/MR по веткам, публикует проверенный SHA и создаёт PR/MR, если его ещё нет. Снимок плана учитывает конфигурацию коннектора. После ошибки записи harness проверяет результат чтением. Эти же действия доступны через CLI для уже опубликованной ветки:

```sh
agent-flow ext call github find_change_request '{"repository":"acme/demo","head":"feature/demo","base":"main"}'
agent-flow ext call gitlab create_change_request '{"repository":"acme/demo","head":"feature/demo","base":"main","title":"Add CSV export","draft":true}'
```

`create_change_request` переиспользует открытый запрос по тем же веткам и возвращает его URL. Прямой вызов `ext` оставляет Git-ссылки и стадию фичи прежними. Чтобы оставить только чтение, установите `permissions.write: false`.

Для self-hosted GitHub используйте URL API с окончанием `/api/v3`, для GitLab — `/api/v4`. Обновите `allowed_hosts` и используйте отдельный токен своего сервера. Для workspace запись должна быть доступна в личном конфиге или в конфиге worktree репозитория, который публикуется.

При заданном `git.pr.connector` поддерживаются `draft`, `labels`, `reviewers`, `auto_merge`, `squash` и `delete_branch` (для GitHub удаление ветки при `auto_merge` настраивается на уровне репозитория). Для self-hosted серверов SSH remote сопоставляется по имени хоста, даже если HTTPS API использует нестандартный порт. Режим `pr` требует `git.pr.connector`. Режимы `local-merge` и `manual` работают без коннектора.

## Свой коннектор

Например, для внутренней вики создайте `~/.agent-flow/connectors/wiki.json`:

```json
{
  "kind": "http",
  "description": "Поиск страниц команды",
  "roles": ["researcher", "planner"],
  "allow_actions": ["search_pages"],
  "base_url": "https://wiki.example.invalid/api",
  "allowed_hosts": ["wiki.example.invalid"],
  "auth": {"type": "bearer", "secret": "WIKI_TOKEN"},
  "actions": {
    "search_pages": {"path": "/pages", "query": {"q": "{query}"}}
  }
}
```

Замените адрес и путь данными API вашей вики. Если сервис требует токен, сохраните его командой `agent-flow secrets set WIKI_TOKEN`. В JSON остаётся только имя секрета. Проверьте конфиг через `agent-flow ext list`, изучите действия через `agent-flow ext actions wiki` и вызовите `agent-flow ext call wiki search_pages '{"query":"architecture"}'`.

## Teleport через exec и вики через MCP

### Teleport

Скопируйте [teleport.json](../examples/connectors/teleport.json) и [teleport-status.sh](../examples/connectors/teleport-status.sh) в личный каталог коннекторов. В массивах `command` и `health_command` укажите абсолютный путь к скрипту и к каталогу профиля Teleport, обычно `~/.tsh`. Убедитесь, что `tsh` доступен в `PATH`. Вход выполните в своём терминале через `tsh login`. [Команды Teleport CLI](https://goteleport.com/docs/reference/cli/tsh/#tsh-status)

```sh
agent-flow ext actions teleport
agent-flow ext call teleport get_status
```

Коннектор проверяет локальный профиль и сертификат через `tsh status --client --format=json`. Он возвращает `AUTH_EXPIRED`, если профиль отсутствует или истёк. Через этот пример доступны только сведения о статусе, а вход, удалённые команды и SSH остаются вне коннектора.

### Вики

Скопируйте [wiki.json](../examples/connectors/wiki.json) в каталог коннекторов. Укажите адрес **MCP-сервера вики**, его хост в `allowed_hosts` и фактические имена инструментов чтения в `allow_actions`. Пример использует Streamable HTTP и Bearer-токен из `WIKI_TOKEN`. Если у вики есть только REST API, используйте HTTP-пример выше.

```sh
agent-flow secrets set WIKI_TOKEN
agent-flow ext actions wiki
agent-flow ext schema wiki get_page
```

Если эти файлы лежат в проекте, перед вызовом подтвердите доверие через `agent-flow ext trust teleport` и `agent-flow ext trust wiki`.

## Параметры драйверов

- **exec.** Команды задаются массивом argv с рабочим каталогом в корне worktree. В stdin передаётся JSON с `action`, `args`, `role`, `slug` и `root`. В окружении доступны `PATH` и ключи из `secrets`. Обёртка может запускать `glab`, `tsh`, `psql` или MCP-мост с OAuth, если нужная утилита установлена отдельно. Обёртка должна проверять действие и аргументы и сама задавать нужные параметры клиента. `describe_command` возвращает массив объектов `{"name":"get_status","description":"...","inputSchema":{"type":"object"}}`. Для простых адаптеров можно задать `actions`, используя `description` и `input_schema`. Команда с ненулевым кодом выхода может напечатать `AUTH_EXPIRED`, `MISSING_SECRET` или `FORBIDDEN` первой строкой stdout или stderr. После `AUTH_EXPIRED` вход восстанавливает пользователь.
- **http.** Для диагностики можно задать статический `health_path` относительно `base_url`. Тогда `ext doctor` выполнит `GET` по этому пути, иначе использует `HEAD` по `base_url`. Для чтения поддерживаются `GET` и `HEAD`. Методы `POST`, `PUT`, `PATCH` и `DELETE` допускаются при `permissions.write: true`. Запросы записи выполняются без автоматических повторов. Поддерживаются подстановка скалярных аргументов `{param}` в пути и значения query, а также опциональный JSON `body_template`. В JSON-шаблоне строковые параметры размещают внутри кавычек. Схема параметров строится по шаблонам. Для точных типов укажите `input_schema`. Basic auth задаётся как `{"type":"basic","username_secret":"API_USER","secret":"API_PASSWORD"}`. `allowed_hosts` при задании сравнивается с хостом и портом из `base_url`. Секреты передаются на исходный адрес по HTTPS или HTTP на loopback. Редиректы не выполняются. Для сбоев сети и ответов 5xx предусмотрено до трёх попыток в пределах общего таймаута.
- **mcp.** `transport: "stdio"` принимает `command` и `secrets`. `transport: "http"` использует Streamable HTTP с JSON или SSE в ответе. `transport: "sse"` использует отдельный SSE-поток и POST по адресу из события `endpoint` того же origin. `tools/list` кэшируется на пять минут. Каждый вызов открывает отдельную MCP-сессию. Для браузерного OAuth и инструментов, которым нужна сессия между вызовами, используйте нативный клиент или отдельный мост. [Спецификация транспорта MCP](https://modelcontextprotocol.io/specification/2025-03-26/basic/transports)

По умолчанию вызов ограничен 30 секундами, превью — 12 КиБ. При превышении размера превью полный ответ сохраняется в `agent-flow-ext-out/` внутри Git-каталога текущего worktree. Жёсткий предел чтения ответа составляет 64 МиБ. `--out` создаёт новый файл в существующем каталоге внутри worktree с правами `0600`. Путь отсчитывается от корня worktree. Существующие файлы, симлинки в пути и запись в Git-метаданные, `.agent-flow.json` или каталог `.agent-flow/` запрещены. Если указать `--out`, вывод в терминале содержит путь и размер. Ответ CLI обрамлён маркерами недоверенных данных. Файл вывода также следует читать как недоверенные данные.

## Локальная проверка exec

Для проверки CLI можно создать файл `.agent-flow/connectors/local_status.json`, который вызывает установленный Git без сетевого доступа и секретов:

```json
{
  "kind": "exec",
  "description": "Состояние рабочего дерева",
  "roles": ["researcher", "planner"],
  "allow_actions": ["get_status"],
  "command": ["git", "status", "--short"]
}
```

```sh
agent-flow ext trust local_status
agent-flow ext actions local_status
agent-flow ext call local_status get_status
```

## Секреты и доверие

```sh
agent-flow secrets set WIKI_TOKEN
agent-flow secrets list
agent-flow ext trust wiki
agent-flow secrets unset WIKI_TOKEN
```

`set` читает значение из терминала с отключённым эхом. Файл `env.local` хранит записи `KEY="value"` по одной на строку, сохраняет комментарии `#` при обновлении и имеет права `0600`. `list` показывает только имена. Перед вызовом проверяются все объявленные ключи. В выводе маскируются переданные значения, их кодированные формы и известные шаблоны секретов (`core.Redact`). Для дополнительной привязки секрета к конкретным хостам или именам коннекторов можно создать файл `~/.agent-flow/secrets-policy.json` с правами `0600` (`{"TOKEN": {"hosts": ["api.example.com"], "connectors": ["myconn"]}}`).

Для проектных коннекторов с командами, секретами или разрешением на запись нужно подтверждение в терминале. Проверьте конфиг, команды, адреса и связанные файлы перед `agent-flow ext trust [name]`. Доверие привязано к Git-репозиторию, записи конфигурации, исполняемым файлам и файлам, указанным напрямую в аргументах. Для модулей, подключаемых скриптов и других зависимостей добавьте пути в `trust_files`. При изменении любого из этих файлов требуется новое подтверждение. Процессы работают с правами пользователя ОС. Используйте доверенные скрипты, отдельные токены с минимальными правами и read-only доступ на стороне сервисов.

`allow_actions` задаёт обязательный белый список, `deny_actions` имеет приоритет. На этапе `reviewing` доступны только коннекторы с ролью `reviewer`. На этапах `building`, `fixing` и `syncing` используется `builder`, на остальных активных этапах — `planner`. Вне активной фичи разрешены коннекторы для `researcher` или `planner`. `--role` фильтрует каталог в `ext list`. Политика читает состояние текущего Git worktree. В примонтированных сервисах она также учитывает состояние управляющего workspace. Если одновременно найдены несколько активных состояний, вызов блокируется. Конфигурация и подтверждение доверия остаются привязанными к репозиторию коннектора.
