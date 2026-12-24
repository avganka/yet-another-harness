---
name: researcher
description: "Открыть исследование или обсуждение с проверкой кода и первоисточников в Orca без запуска фичи."
---

# Researcher

Выбери короткий английский slug из вопроса или возьми указанный пользователем. Для продолжения сохрани slug. Сохрани в запросе ограничения пользователя на источники и доступ к сети.

- **Обсудить / решить без отдельного worktree (быстро, по умолчанию для вопросов):** добавь `--no-worktree`.
- **Изолированный worktree (`research/<slug>`):** запусти без `--no-worktree` (добавляй `--base` только по явной просьбе).
- **Удалить ненужный worktree исследования:** `python3 -B docs/agent-workflow/feature_role.py researcher SLUG --cleanup`.

```bash
python3 -B docs/agent-workflow/feature_role.py researcher SLUG --no-worktree <<'ORCA_RESEARCH_END'
Вопрос пользователя
ORCA_RESEARCH_END
```

Сообщи имя чата и slug. Не запускай Planner автоматически. Для продолжения пиши в Researcher. При ошибке не повторяй отправку вслепую.
