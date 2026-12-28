# Changelog

Все заметные изменения проекта документируются в этом файле.
Формат основан на [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/), проект следует [Semantic Versioning](https://semver.org/lang/ru/).

## [Unreleased]

## [0.1.0] - 2026-12-28

Первый публичный релиз **Yet Another Harness (`yah`)** с готовыми бинарниками для macOS, Linux и Windows.

### Добавлено

- **Кросс-платформенные релизы и установка:**
  - Готовые бинарники `yah` в GitHub Releases для `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`, `windows/amd64`, `windows/arm64` с проверкой SHA-256 (`checksums.txt`).
  - Однострочная установка через `install.sh` (macOS / Linux) и `install.ps1` (Windows PowerShell) без необходимости устанавливать Go.
  - Поддержка Windows в движке (файловые блокировки `LockFileEx`, управление процессами и shell-командами через `_unix.go` / `_windows.go`).
- **Обновление бинарника и синхронизация проектов:**
  - `yah update` — самообновление бинарника из GitHub Releases (`--check`, `--version TAG`, `--force`).
  - `yah sync` — синхронизация файлов харнесса (и установленных git-хуков) в существующем проекте или multi-repo workspace с установленной версией `yah`.
- **Единый Go-движок `yah` (0 внешних зависимостей, `//go:embed` шаблоны):**
  - 4 роли (`Researcher`, `Planner`, `Builder`, `Reviewer`) + режим Оркестратора на основной ветке.
  - Мультирантайм: `orca`, `opencode`, `codex`, `claude`, `manual`.
  - Single-repo и Multi-repo (`--workspace`, масштабирование на 100+ сервисов).
  - Внешние коннекторы `yah ext` (`http`, `exec`, `mcp`) с хранилищем секретов `yah secrets`, доверием и ролевой политикой.
  - Проектные shell-хуки в `.yah.json` и встроенные Go DI-плагины на `HookBus`.
  - GitFlow (`FLOW sync`, `FLOW finish`), role-aware bash git-гардрейлы, `EditGuard`, `FLOW dismiss`, `.worktreeinclude` и `yah dump` с маскированием секретов (`core.Redact`).
  - Интерактивный мастер `yah setup` и помощник по миграции `yah migrate`.

[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/avganka/yet-another-harness/releases/tag/v0.1.0
