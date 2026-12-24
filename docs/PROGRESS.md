# Развитие Орбиты после 1.8: контрольный список

Задание: `PROMPT-CLAUDE-ORBITA.md`. Исключено по условию: приватная сеть между приложениями хостинга.
Правила работы: изолированные стенды; рабочий кластер, ключи и `*.env` не затрагиваются.

Состояния: `[ ]` не начато, `[~]` в работе, `[x]` готово и проверено.

**Состояние:** все этапы реализованы, последняя проверка — см. «Приёмка». Интерфейс, CLI (`runcli.go`, `pack.go`) и SDK готовы.

## Как проверять

`go vet . && go test ./...` из `native`; `python -B -m unittest discover -s sdk`; `node --check web/*.js`.

## Этап 1. Задачи

- [x] сервер: расписание повторяет всю серию (`schedule.go`, `Job.Series/Variant`) — `TestScheduleRepeatsWholeSeries`
- [x] сервер: атомарные задача и расписание, `RequestID` против дублей — `TestSubmitWithScheduleIsAtomic`, `TestSubmitIsIdempotent`
- [x] сервер: исходный код для редактора (`sources.go`) с проверкой прав — `TestTaskSource`
- [x] сервер: до 20 зависимостей, причины, защита от удаления — `TestManyDependencies`
- [x] сервер: `POST /plan`, общие правила с планировщиком (`plan.go`) — `TestPlan`
- [x] интерфейс: редактор, зависимости, черновики, серверный план

## Этап 2. Создание задач

- [x] сервер: описание YAML/JSON (`spec.go`), параметры и комбинации (`params.go`), запуск, проверка, проба (`launch.go`, `work.go`), API `POST /work`
- [x] сервер: шаблоны с версиями, правами, утверждением (`templates.go`), 9 встроенных (`templates/*.yaml`)
- [x] сервер: секреты (`secrets.go`), доверенные устройства, GitHub с точным SHA — `stage2_test.go`
- [x] агент: подготовка окружения (Setup, Folder), инструменты — `TestSetupRunsOncePerVersion`, `TestToolsAndRules`
- [x] проверка встроенных шаблонов на реальных данных
- [x] интерфейс: 4 входа, форма, шаблоны, конструктор, конфигурация
- [x] CLI `run`/`check`/`export`, Python SDK
## Этап 3. Цепочки и автоматизация

- [x] сервер: движок (`chain.go`), условия (`expr.go`), правила событий (`rules.go`), расписания цепочек — `chain_test.go`
- [x] интерфейс: визуальный редактор, граф запуска, правила, расписания
## Этап 4. Выполнение, история, анализ

- [x] агент `runner.go`, Main `runs.go`, `history.go`: журналы по частям и попыткам, прогресс, метрики, расход, контрольные точки, типы ошибок и повторов, проекты, сравнение, CSV/JSON — `stage4_test.go`
- [x] интерфейс, SDK (Progress, Checkpoint)
## Этап 5. Устройства и планировщик

- [x] правила владельца, датчики (`device.go`, `senses_*.go`), инвентаризация (`tools.go`), тест скорости и выбор устройства, несколько видеокарт (`gpu.go`) — `stage4_test.go`
- [x] Android: приложение пишет `device.json` (зарядка, Wi-Fi)
- [x] интерфейс
## Этап 6. Хранилище

- [x] синхронизация папок (`sync.go`, флаг агента `-sync-dir имя=путь`) — `TestFolderSync`, `TestLargeSyncResumes`
- [x] жизненный цикл (`lifecycle.go`) — `TestLifecycleKeepsWhatIsNeeded`
- [x] площадки и разнесение копий (`sites.go`, `repair.go`) — `TestCopiesSpreadOverSites`
- [x] папки хранилища в задачах (`mounts*.go`): FUSE на Linux проверен в контейнере с `/dev/fuse` (`TestMountFUSE`), на остальных ОС копия (`TestMountAsCopy`)
- [x] интерфейс
## Этап 7. Хостинг

- [x] диски и управляемые PostgreSQL, MySQL, Redis (`keep.go` на Main, `keeper.go` на агенте) — `TestDiskOutlivesVersions`, `TestBrokenBackupHarmsNothing`; `TestManagedDatabases` на настоящих серверах в Docker (`ORBITA_DOCKER_TEST=1`, MySQL ещё `ORBITA_DOCKER_MYSQL=1`)
- [x] Docker Compose (`compose.go`) — `TestComposePlan`, `TestComposeDeploy` (сети не создаются, имена не разрешаются)
- [x] постепенная публикация и автооткат (`rollout.go`) — `TestGradualPublicationAndRollback`
- [x] интерфейс
## Приёмка

- [x] `go test ./...`: 275 тестов; PostgreSQL 17 в контейнере; vet для Windows, Linux (amd64, arm64), macOS, Android; 19 тестов SDK; проверка JS панели линтером на неопределённые и повторные имена
- [x] настоящий Docker: PostgreSQL, MySQL, Redis, Compose, образы задач
- [x] браузер: администратор и ограниченный пользователь, светлая и тёмная темы, 1440 и 390 px, восстановление черновика, шесть сценариев, 36 комбинаций, цепочка, расписание, секрет, правило, синхронизация, правило хранения, база, диск, постепенная публикация
- [x] миграция настоящей 1.8 (JSON и PostgreSQL), старые агенты с новым Main, возврат на 1.8
- [x] отказ: `kill -9` агента и Main посреди задачи, продолжение с контрольной точки с верным итогом
- [x] встроенные шаблоны на реальных данных: исправлены «Распознавание речи» и «Увеличение изображений»
- [x] детектор гонок в контейнере Go 1.26 на Linux: 261 тест, гонок нет
- [x] FUSE на живом агенте в контейнере

Не проверено: телефон Android с новым приложением (код собран, на устройстве не запускался), устройство с несколькими видеокартами NVIDIA (есть одна; распределение проверено тестами), агент на macOS (только vet).

## Замечания приёмки 24.12.2026

Исправлены все 15. Каждое сначала воспроизведено скриптами ревью; после исправления те же скрипты без изменений проходят (13 тестов Go с Docker, 4 проверки клиентов).

| № | Что исправлено | Код | Тесты |
|---|---|---|---|
| 1 | Main продолжает отправку только того же содержимого и сверяет SHA-256 до публикации | `sync.go`, `storeapi.go`, `storage.go` | `TestAcceptResumedUpload`, `TestSyncGoesOn`, `TestPostgresTrialAndUpload` |
| 2 | MySQL и Redis: прежние файлы откладываются в том, откат после ошибки и после перезапуска агента | `keeper.go` | `TestRestoreMySQL`, `TestRestoreRedis`, `TestDiskRestoreBrokenOff` |
| 3 | PostgreSQL: копия готовится в новой базе, имена меняются одной транзакцией | `keeper.go` | `TestRestorePostgres` |
| 4 | Начало недокачанного файла сверяется с источником | `sync.go` | `TestAcceptDownloadResume`, `TestSyncGoesOn` |
| 5 | Этап ждёт все задачи серии; ошибка, отмена, повтор и результат учитывают каждую | `chain.go` | `TestAcceptChainSeparate`, `TestChainSeriesStage` |
| 6 | CLI и SDK ждут всю серию | `runcli.go`, `sdk/orbita.py` | `SeriesTest` |
| 7 | Форма открывает описание, только если вернёт его без потерь | `web/newtask.js`, `web/work.js` | `TestPanelForm` |
| 8 | Файлы пробных запусков помечаются вместе с сохранением и не вызывают правил | `storefs.go`, `rules.go` | `TestAcceptTrialStorage`, `TestTrialFilesAreQuiet` |
| 9 | `parallel` действует для отдельных задач на всех устройствах вместе | `queue.go`, `launch.go`, `plan.go` | `TestAcceptSeriesLimit`, `TestSeriesLimitEverywhere` |
| 10 | Потеря устройства при заданной политике расходует один повтор и ждёт задержку | `runs.go` | `TestAcceptAgentRetryPolicy`, `TestLostDeviceByPolicy` |
| 11 | Повтор запроса возвращает тот же ответ, другой запрос под тем же ключом отклоняется | `work.go`, `schedule.go` | `TestAcceptRepeatedChainSchedule`, `TestRepeatedLaunches`, `SeriesTest` |
| 12 | Экспорт повтора сохраняет имена и значения; для выбранных сочетаний есть `input.rows` | `launch.go`, `params.go`, `work.go` | `TestAcceptExportOfRepeatedMatrix`, `TestExportKeepsNamedValues` |
| 13 | Версии вложенных шаблонов закрепляются при создании цепочки | `chain.go` | `TestAcceptChainTemplateSnapshot`, `TestChainKeepsTemplateVersions` |
| 14 | Повтор номера карты отклоняется агентом, Main считает карту один раз | `gpu.go` | `TestAcceptDuplicateGPU`, `TestCardsNamedOnce` |
| 15 | «Нет данных» отличается от нуля | `gpu.go`, `web/devices.js` | `TestAcceptMissingGPUSensors`, `TestPanelForm` |

## Видеокарты разных производителей 24.12.2026

- [x] поиск карт и датчики (`gpucards.go`, `gpu_unix.go`, `gpu_windows.go`): NVIDIA — nvidia-smi, остальные — sysfs, DXGI со счётчиками Windows, system_profiler — `TestCardsOfLinux`, `TestCardsOfMac`
- [x] выбор производителей в форме, YAML (`gpu.vendors`), CLI (`-gpu-vendor`) и API (`GPUVendors`); без указания — NVIDIA, как раньше — `TestTasksChooseMakers`, `TestMakersAreChecked`, `TestPanelForm`
- [x] выдача карт программам и контейнерам — `TestProgramsSeeTheirCards`; выбор карт флагом `-gpus` — `TestOfferedCards`
- [x] стенд с RTX 3060: запуск с `vendors: any`, отказ с причиной для AMD, форма в светлой (1440 px) и тёмной (390 px) темах
- [x] `go test`: 281 тест в Windows; детектор гонок в Linux: 264 пройдено, 20 пропущено, гонок нет; vet для шести платформ; 19 тестов SDK

Не проверено: настоящие карты AMD, Intel и Apple (есть только NVIDIA). Способ поиска для Windows сверен с nvidia-smi на RTX 3060, для Linux и macOS — на образцах данных.

## Подготовка выпуска 1.9, 24.12.2026

- [x] номер 1.9 в программе, образе, установщике, Compose и сценариях запуска; порядок обновления с 1.7 и 1.8 в руководстве
- [x] список ещё не зарегистрированных модулей принадлежит своему Main, а не всему процессу (`storeseal.go`) — `TestBufferedCodeBelongsToItsMain`; тесты проходят последовательно и в случайном порядке
- [x] интерфейс просмотрен в двух темах, 1440 и 390 px: вкладки, план, редактор YAML, конструктор, диалоги, карточки
- [x] тексты панели, шаблонов и сообщений сервера приведены к академическому стилю
- [x] `go test`: 282 теста; PostgreSQL 17, базы и Compose в настоящем Docker
- [x] комплект: установщик Linux 1.8 → 1.9 и чистая установка (systemd, JSON), образы 1.8 → 1.9 с PostgreSQL, самообновление агента 1.8 в Windows; детектор гонок в Linux: 265 пройдено, 20 пропущено, гонок нет

## Подготовка выпуска 1.9.1, 24.12.2026

- [x] единственная копия не удаляется при быстром переименовании агента (`repair.go`: `confirmKept`, `sameFolder`) — `TestRenamedAgentKeepsItsOnlyCopy`; на коде 1.9 тест падает
- [x] номер папки с данными (`storeid.go`), учёт места после перезапуска (`disk.go`), обход неисправного устройства, удаление при отключённом устройстве (`away_test.go`)
- [x] учёт и удаление кода и сборок (`storecode.go`), недоступные файлы (`storelost.go`)
- [x] настоящее состояние прямого обмена, меню файлов, таблицы использования: две темы, от 340 до 2050 px
- [x] `go test` с PostgreSQL 17: 291 тест; vet для Linux, macOS и Android ARM64
- [x] комплект: установщик Linux 1.9 → 1.9.1 со службой systemd (JSON) и с Docker (PostgreSQL), самообновление агента, возврат на 1.9 и обратно

- [x] события программы читаются один раз: в конце задачи их разбирали одновременно цикл и завершение (`runner.go`) — `TestEventsAreReadOnce`
- [x] детектор гонок в Linux с PostgreSQL 17 и FUSE: гонок нет; тесты задач и хранилища повторены восемь раз
- [x] тесты с настоящим Docker: контейнерные задачи, Compose, управляемые PostgreSQL, MySQL и Redis, восстановление копий
- [x] `TestDistributedStorage` не зависит от поддельного второго агента: 300 повторов под нагрузкой

Не проверено: обновление через `start.cmd` в Windows.
