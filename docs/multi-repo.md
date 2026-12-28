# Multi-repo режим (`--workspace`)

Workspace объединяет несколько репозиториев в один контейнер с общим файлом `workspace.json`, единой стейт-машиной `FLOW`, параллельными гейтами (`secrets`, `writezones`, `routine_checks`, `git merge-tree`) и чтением сервисов по чистому `origin/main` без зависимости от локального грязного checkout.

## Инициализация и управление сервисами

```bash
# 1. Инициализировать пустой контейнер workspace (автоматически ставит профиль full):
mkdir -p agent-harness && git -C agent-harness init -b main
yah install ./agent-harness --workspace --with-hooks

# 2. Зарегистрировать сервисы:
yah install ./agent-harness --register ./movie-api --with-hooks
yah install ./agent-harness --register ./movie-web --default-branch main --with-hooks

# 3. Синхронизировать профили/скиллы сервисов и docs/workspace-services.md:
yah install ./agent-harness --sync

# 4. Отвязать сервис:
yah install ./agent-harness --unregister movie-api

# 5. Миграция из single-repo харнесса:
yah install ./agent-harness --migrate-from ./movie-api --dry-run
yah install ./agent-harness --migrate-from ./movie-api --with-hooks
```

## Разведка и работа с крупными workspace (100+ репозиториев)

При `≤15` репозиториях используется eager mount; при `>15` — автоматический lazy + compact режим. Чтение и поиск всегда выполняются по чистому `origin/main`:

```bash
yah workspace register --from-dir ../services --domain checkout --with-hooks
yah workspace fetch --domain checkout
yah workspace find --domain checkout --kind backend
yah workspace grep "/api/v2/orders/cancel" --count
yah workspace info svc-orders web-checkout --with-deps
yah workspace read svc-orders:api/openapi.yaml
yah workspace ls svc-orders api
yah workspace mount svc-billing --fetch   # опциональное read-only монтирование свежего detached worktree
```

## Внешние коннекторы в multi-repo

При вызове `yah ext` из примонтированного worktree сервиса конфигурация и доверие (`ext trust`) привязаны к репозиторию сервиса, а стадия `FLOW` (например, запрет записи во время `reviewing`) берётся из управляющего workspace. Подробнее в [connectors.md](connectors.md#секреты-и-доверие).
