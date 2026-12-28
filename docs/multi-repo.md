# Multi-repo режим (`--workspace`)

Workspace объединяет несколько репозиториев в один контейнер с общим файлом `workspace.json`, единой стейт-машиной `FLOW`, параллельными гейтами (`secrets`, `writezones`, `routine_checks`, `git merge-tree`) и чтением сервисов по чистому `origin/main` без зависимости от локального грязного checkout.

## Инициализация и управление сервисами

```bash
# 1. Инициализировать пустой контейнер workspace (автоматически ставит профиль full):
mkdir -p agent-harness && git -C agent-harness init -b main
agent-flow install ./agent-harness --workspace --with-hooks

# 2. Зарегистрировать сервисы:
agent-flow install ./agent-harness --register ./movie-api --with-hooks
agent-flow install ./agent-harness --register ./movie-web --default-branch main --with-hooks

# 3. Синхронизировать профили/скиллы сервисов и docs/workspace-services.md:
agent-flow install ./agent-harness --sync

# 4. Отвязать сервис:
agent-flow install ./agent-harness --unregister movie-api

# 5. Миграция из single-repo харнесса:
agent-flow install ./agent-harness --migrate-from ./movie-api --dry-run
agent-flow install ./agent-harness --migrate-from ./movie-api --with-hooks
```

## Разведка и работа с крупными workspace (100+ репозиториев)

При `≤15` репозиториях используется eager mount; при `>15` — автоматический lazy + compact режим. Чтение и поиск всегда выполняются по чистому `origin/main`:

```bash
agent-flow workspace register --from-dir ../services --domain checkout --with-hooks
agent-flow workspace fetch --domain checkout
agent-flow workspace find --domain checkout --kind backend
agent-flow workspace grep "/api/v2/orders/cancel" --count
agent-flow workspace info svc-orders web-checkout --with-deps
agent-flow workspace read svc-orders:api/openapi.yaml
agent-flow workspace ls svc-orders api
agent-flow workspace mount svc-billing --fetch   # опциональное read-only монтирование свежего detached worktree
```

## Внешние коннекторы в multi-repo

При вызове `agent-flow ext` из примонтированного worktree сервиса конфигурация и доверие (`ext trust`) привязаны к репозиторию сервиса, а стадия `FLOW` (например, запрет записи во время `reviewing`) берётся из управляющего workspace. Подробнее в [connectors.md](connectors.md#секреты-и-доверие).
