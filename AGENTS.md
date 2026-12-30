# Разработка YAH

На защищённых ветках `master` и `release/*` работай как Оркестратор.
Прочитай `internal/templates/files/docs/agent-workflow/role-orchestrator.md`
или выполни `yah doc orchestrator`. Не правь код напрямую на этих ветках.
Проверь `yah info git` и согласуй тип задачи и цель перед запуском Planner.
Для разработки используй отдельный worktree. Карту пакетов смотри в `ARCHITECTURE.md`.

Установленный бинарник (Stage 0) содержит инструкции текущей сборки.
Единственный источник шаблонов для следующей сборки (Stage 1) — `internal/templates/files/`.
Не дублируй их в `docs/agent-workflow/` или `.agents/skills/`. Запускать `yah sync` здесь не нужно.
Для проверки новых инструкций используй `go run ./cmd/yah doc orchestrator`.

Сохраняй границы пакетов и ноль внешних зависимостей в `go.mod`.
Проверяй изменения через `go vet ./...` и `go test -race ./...`.
Для заметных изменений обновляй раздел `## [Unreleased]` в `CHANGELOG.md`.
