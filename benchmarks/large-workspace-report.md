# Бенчмарк большого multi-repo (115 сервисов: 15 frontend + 100 backend, 5 affected)

- **Платформа:** darwin/arm64 (12 CPUs), go1.26.5

## 1. Prompt Cache и стартовые токены (`full` vs `compact`, 2 разные фичи)

| Роль | `full` всего (cached / **uncached**, hit%) | `compact` всего (cached / **uncached**, hit%) | Снижение uncached |
|---|---:|---:|---:|
| `planner` | ~7499 (4029 / **3470**, 58.7%) | ~4821 (4677 / **144**, **97.4%**) | **24.1x** |
| `builder` | ~4565 (3114 / **1451**, 73.3%) | ~3882 (3348 / **534**, **87.7%**) | **2.7x** |
| `reviewer` | ~4146 (3426 / **720**, 83.9%) | ~4177 (3697 / **480**, **90.3%**) | **1.5x** |
| `researcher` | ~5192 (1967 / **3225**, 42.0%) | ~2517 (2416 / **101**, **96.3%**) | **31.9x** |

## 2. Честный бюджет контекста с реалтайм-разведкой (15 прочитанных сервисов)

- `full` стартовый uncached `Planner`: **~3470 tok** (плюс `docs/workspace-services.md`: **~8879 tok**)
- `compact` стартовый uncached `Planner`: **~144 tok** (плюс компактная таблица `docs/workspace-services.md`: **~4026 tok**)
- Реалтайм-разведка по запросу: `workspace find` (**~387 tok**) + `workspace grep --count` по 115 репо (**~281 tok**) + `workspace info` по 15 сервисам (**~1764 tok**)
- **Итого uncached (`compact` + вся разведка по 15 сервисам):** **~2576 tok** vs **~3470 tok** одного только старта `full` (**экономия 25.8%**)

## 3. Скорость операций (Wall-clock на 115 репозиториях)

| Операция | До (`eager`+`full`) | После (`lazy`+`compact`) | Ускорение | Примечание |
|---|---:|---:|---:|---|
| Feature start: PrepareReadonly (115 repos) | 929.0 ms | **0.9 ms** | **1046.2x** | 115 detached worktrees → 0 eager worktrees (lazy) |
| WriteZones check (5 affected + readonly) | 308.0 ms | **0.0 ms** | **3080.0x** | 110 readonly git checks → 0 unmounted readonly checks |
| FLOW cleanup: RemoveMountedWorktrees | 1075.0 ms | **66.0 ms** | **16.3x** | 115 worktrees removed → 5 affected worktrees removed |
| Prompt assembly (4 roles × 2 features) | 37.0 ms | **37.3 ms** | **1.0x** | full prompt → compact + cached index |
| Realtime discovery: workspace find (115 repos) | — | **0.0 ms** | — | 12 matches, ~387 tok |
| Realtime discovery: workspace grep --count (115 repos) | — | **308.0 ms** | — | 15/115 repos matched, ~281 tok |
| Realtime discovery: workspace info (15 services) | — | **0.2 ms** | — | ~1764 tok |
| workspace sync (115 repos, parallel pool) | — | **142.0 ms** | — | index + compact services doc |
