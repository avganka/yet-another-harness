# Пак: ios

Применяй к iOS-коду (Swift, SwiftUI, UIKit), конфигурации Xcode/SPM и нативным модулям.

## Planner
- Уточни минимальный iOS Deployment Target, выбор UI-слоя (SwiftUI vs UIKit) и интеграцию с существующей навигацией/DI.
- Зафиксируй модель конкурентности (`async/await`, `@MainActor`, `actor`, `Sendable`) и поведение при смене жизненного цикла (background/foreground, offline, восстановление состояния).
- Проверь системные требования: разрешения (`Info.plist` usage descriptions), entitlements, Privacy Manifest (`PrivacyInfo.xcprivacy`), deep links / push.
- Уточни требования к адаптивности: Dynamic Type, Dark Mode, Safe Area, VoiceOver и ориентация экрана.

## Builder
- Держи все UI-обновления на `@MainActor`; избегай retain cycles (`[weak self]` в escaping-замыканиях и `Task`), не используй force-unwrap (`!`) и `try!` в продакшн-путях.
- Корректно отменяй фоновые `Task` / `Combine` подписки при исчезновении экрана (`onDisappear` / `deinit`).
- Не ломай проект Xcode / `Package.swift` / `Podfile`: проверяй добавленные файлы в нужных таргетах, корректные доступы и отсутствие лишних зависимостей.
- Прогони сборку под симулятор и тесты (`xcodebuild test` / `swift test`) и линтер (`swiftlint`), если настроены в окружении; при недоступности Xcode зафиксируй причину.

## Reviewer
- Проверь память и конкурентность: retain cycles, data races, нарушения `Sendable`/`@MainActor`, блокировки главного потока тяжёлой работой или синхронным I/O.
- Проверь безопасность и стабильность: force-unwrap (`!`), `try!`, необработанные ошибки сети/декодирования, хранение секретов вне Keychain.
- Проверь iOS UX и платформу: Safe Area, Dynamic Type, Dark Mode, VoiceOver, корректность `Info.plist`/Privacy Manifest и совместимость с минимальной версией iOS.

## Researcher
- Сверь Deployment Target, `Package.resolved` / `Podfile.lock` и принятую архитектуру (SwiftUI/UIKit, concurrency) в репозитории.
- Внешние вопросы проверяй по Apple Developer Documentation, Swift Evolution и Xcode/iOS release notes.
