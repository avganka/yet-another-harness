### Добавлено

- **Фрагменты changelog в `.changes/unreleased/` и stdlib-утилита `cmd/changelog` (`cmd/changelog`, `.changes/unreleased/`, `.github/workflows/release.yml`, `AGENTS.md`, `ARCHITECTURE.md`):**
  - Добавлена CLI-утилита `cmd/changelog` (0 внешних зависимостей, без импортов `internal/*`, вызовов `git` и чтения env) с подкомандами `build <ver> [--date YYYY-MM-DD]`, `validate` и `verify <tag>` для детерминированной сборки `.changes/unreleased/<slug>.md` в `CHANGELOG.md`, обновления compare-ссылок и атомарного удаления собранных фрагментов.
  - Текущие записи `## [Unreleased]` перенесены в `.changes/unreleased/000-v0.4.0-pre-fragments.md`, добавлен тест валидации реального репозитория в `cmd/changelog/main_test.go` и защита границ пакета в `internal/architecture_test.go`.
  - В `.github/workflows/release.yml` добавлена проверка `go run ./cmd/changelog verify "${RELEASE_TAG}"` до сборки архивов и убран тихий откат release notes на `git log` при пустой секции версии.
  - Обновлены `AGENTS.md` (правило фрагментов и политика hotfix-бэкпортов), `ARCHITECTURE.md` и `docs/architecture.md`.
