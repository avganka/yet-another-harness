### Добавлено

- **Ленивый референс для лендингов и публичных страниц (`internal/templates`, `cmd/yah/doc_test.go`):**
  - Добавлен `.agents/skills/ui-design/references/landing.md` (`yah doc ui-design/landing`) с батч-intake для Planner, 4 типами лэйаута (`classic hero`, `long-form story`, `minimal conversion`, `comparison`), порядком секций (`Hero → Benefits → How it works → Proof → FAQ → Final CTA`) и ship-чеклистом публичной страницы; добавлен тест-кейс `"ui-design/landing"` в `TestEmbeddedDoc`.

### Изменено

- **Точечное усиление шаблонов `ui-design` и `project-init` (`internal/templates`):**
  - В `.agents/skills/ui-design/SKILL.md` добавлены явные плейсхолдеры (`{{price}}`, `{{testimonial}}`, `{{metric}}`), учёт `prefers-reduced-motion` и ссылка на `ui-design/landing`.
  - В `.agents/skills/ui-design/references/signs.md` добавлены антипаттерны для `layout` (`window.alert()`, голый спиннер вместо skeleton), `details` (односторонние бордеры `border-l-4`, мёртвые ссылки `href="#"`) и `motion` (unthrottled `scroll`-листенер, игнорирование `prefers-reduced-motion`).
  - В `.agents/skills/ui-design/references/tokens.md` уточнён порог вложенного радиуса (`padding`/`gap < 32px` и результат `> 2px`), добавлены `text-wrap: balance`/`pretty`, состояния `hover`/`active`/`focus-visible` и `prefers-reduced-motion`.
  - В `.agents/skills/project-init/SKILL.md` (шаг 5) добавлено разделение базовой палитры и семантических токенов (`Surface`/`Text`/`Border`/`Action` для Light/Dark) в `DESIGN.md`, а предыдущие SHA-256 хеши обновлённых шаблонов зафиксированы в `internal/templates/previous-workflow.txt`.
