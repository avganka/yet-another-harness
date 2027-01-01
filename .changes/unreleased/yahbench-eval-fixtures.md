### Исправлено

- **Подготовка фикстур и ветки в `yahbench eval` (`internal/bench`):**
  - `prepareFixtureRepo` после начального коммита `init` на `main` переключает репозиторий на ветку `feature/<slug>` и материализует `docs/features/<slug>/{spec.md,analysis.md}` с реальным `baseSHA` для фикстур `T1`, `T3` и `T4` (без предварительного создания для `T2`).
  - В `EvalRunRequest` добавлено поле `Branch`: `runSingleEval` передаёт `feature/<slug>`, а `AgentRTRunner.Run` использует его для `core.WorktreeInfo.Branch`, `core.PromptEvent.Branch` и динамического заголовка `session-header`, сохраняя `defaultBranch = "main"` в `core.NewSingleRepoScope`.
