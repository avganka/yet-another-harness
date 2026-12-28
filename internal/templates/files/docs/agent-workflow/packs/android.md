# Пак: android

Применяй к Android-коду (Kotlin, Jetpack Compose, Views), Gradle-модулям и системным компонентам.

## Planner
- Уточни `minSdk` / `targetSdk`, UI-слой (Jetpack Compose vs XML Views) и модульные границы (feature/domain/data).
- Зафиксируй поведение при `configuration changes` (поворот, смена темы/языка) и `process death` (`SavedStateHandle`, `rememberSaveable`).
- Проверь платформенные требования: runtime permissions, `AndroidManifest.xml`, deep links, фоновые задачи (`WorkManager`) и поведение в offline.
- Уточни, затрагивает ли фича сериализацию/reflection и нужны ли правила ProGuard / R8.

## Builder
- Следуй structured concurrency (корутины в `viewModelScope` / `lifecycleScope`, без `GlobalScope`); не выполняй I/O и тяжёлые вычисления на `Dispatchers.Main`.
- В Jetpack Compose избегай сайд-эффектов в теле `@Composable`, используй стабильные модели/ключи в списках и корректные `LaunchedEffect`/`DisposableEffect`.
- Не храни ссылки на `Activity`/`View`/`Context` в долгоживущих объектах и `ViewModel`; учитывай `minSdk` без небезопасных вызовов новых API без проверок версии.
- Прогони применимые Gradle-задачи (`./gradlew test`, `lint`, `assembleDebug`) и добавь правила ProGuard/R8, если менялись модели для reflection/JSON.

## Reviewer
- Проверь корутины и потоки: `GlobalScope`, проглоченный `CancellationException`, main-thread I/O, утечки `Context`/`View`/`Activity`.
- Проверь Compose / UI-жизненный цикл: сайд-эффекты в рекомпозиции, нестабильные параметры и лишние рекомпозиции, потеря состояния при повороте или `process death`.
- Проверь платформу и сборку: совместимость с `minSdk`, отсутствующие runtime permissions, правила ProGuard/R8, хранение секретов без шифрования (EncryptedSharedPreferences/Keystore).

## Researcher
- Сверь `libs.versions.toml` / `build.gradle(.kts)`, `minSdk`/`targetSdk` и принятые паттерны DI/навигации в проекте.
- Внешние вопросы проверяй по Android Developers Documentation и официальным changelog Jetpack/Kotlin/Compose.
