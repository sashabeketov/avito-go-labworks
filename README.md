# TripGo — Trip Service

Сервис поездок и координат на Go и PostgreSQL с HTTP, gRPC и Kafka. Он создаёт и завершает поездки, хранит точки маршрута и обменивается сообщениями с другими сервисами. [HTTP-контракт](contracts/openapi/trip-service.openapi.yaml) · [gRPC-контракт](contracts/proto/trip/v1/trip_service.proto).

## Требования

- Go 1.27 (версия указана в `go.mod`);
- Docker и `tripgoctl` для PostgreSQL, Redpanda, Push Service и телеметрии;
- `protoc` для генерации и `grpcurl` для ручной проверки (на macOS — `brew install protobuf grpcurl`);
- `make`.

Go-инструменты `goose`, `oapi-codegen`, `mockgen`, `protoc-gen-go` и `protoc-gen-go-grpc` закреплены в `go.mod`.

## Запуск

Из корня репозитория:

```bash
tripgoctl cluster start
tripgoctl environment start
tripgoctl connect
make migrate
make run
```

`tripgoctl connect` создаёт `.env` с адресами PostgreSQL, коллектора, gRPC-заглушки Push Service и брокера. Команда также печатает URL Redpanda Console и команды `rpk` для этого окружения. Этот файл и `.tripgo/` не коммитятся. `Makefile` сначала загружает `.env.example`, затем значения из `.env`; так собственные параметры из примера доступны вместе с адресами, выданными `tripgoctl`. Для `run` и миграций `.env` обязателен. По умолчанию HTTP слушает `:8080`, gRPC — `:9091`.

Проверка запущенного сервиса:

```bash
curl -i http://localhost:8080/health
curl -i http://localhost:8080/ready
```

Для ручной проверки поездок импортируйте в Postman [коллекцию](postman/tripgo-lab1.postman_collection.json) и [окружение](postman/tripgo-local.postman_environment.json). Выберите `TripGo Local` и выполняйте папку «Основной сценарий» по порядку: после создания коллекция сохранит ID в `trip_id`.

## Команды

| Команда | Назначение |
|---|---|
| `make run` | Запустить сервис |
| `make migrate` | Применить все новые миграции |
| `make migrate-status` | Показать состояние миграций |
| `make migrate-down` | Откатить одну миграцию |
| `make generate` | Пересоздать код из OpenAPI и protobuf, а также моки |
| `make generate-mocks` | Пересоздать моки через `mockgen` |
| `make test` | Unit-, HTTP- и gRPC-тесты с `-race`, показать покрытие домена и usecase |
| `make test-integration` | Применить миграции и дважды выполнить интеграционные тесты на PostgreSQL и Kafka с `-race` |
| `make lint` | Проверить код линтерами и форматтерами |

`make migrate-down` меняет схему и может удалить данные. Для проверки отката используйте отдельную тестовую БД.

## Переменные окружения ЛР1

Имена и локальные значения по умолчанию находятся в [`.env.example`](.env.example). Обязательные параметры приложения проверяются при запуске сервиса; `GOOSE_DRIVER` используется только командами миграций. `DATABASE_URL` для текущего окружения берётся из `.env`, созданного `tripgoctl`.

| Переменная | Назначение |
|---|---|
| `HTTP_ADDR` | Адрес HTTP-сервера |
| `HTTP_READ_TIMEOUT`, `HTTP_READ_HEADER_TIMEOUT` | Ограничения времени чтения запроса и заголовков |
| `HTTP_WRITE_TIMEOUT`, `HTTP_IDLE_TIMEOUT` | Ограничения времени ответа и простоя соединения |
| `SHUTDOWN_TIMEOUT` | Максимальное ожидание активных запросов при остановке |
| `DATABASE_URL` | Строка подключения к PostgreSQL |
| `DATABASE_MAX_CONNS`, `DATABASE_MIN_CONNS` | Размеры пула соединений |
| `DATABASE_MAX_CONN_LIFETIME` | Максимальное время жизни соединения |
| `DATABASE_CONNECT_TIMEOUT` | Таймаут установки соединения |
| `DATABASE_QUERY_TIMEOUT` | Таймаут операций с БД |
| `DATABASE_PING_TIMEOUT` | Таймаут проверки доступности БД |
| `GOOSE_DRIVER` | Драйвер миграций (`postgres`) |
| `LOG_LEVEL` | Уровень JSON-логов: `debug`, `info`, `warn` или `error` |

Переменные `OTEL_*` из `.env.example` задают имя сервиса, адрес коллектора, протокол `http/protobuf` и сэмплирование трейсов. `tripgoctl connect` записывает актуальные адреса коллектора и Push Service в `.env`.

## HTTP API

| Метод и путь | Успех | Ошибки |
|---|---|---|
| `POST /api/v1/trips` | `201`, поездка и `Location` | `400 invalid_request`, `409 driver_busy`, `500 internal_error` |
| `GET /api/v1/trips/{tripId}` | `200`, поездка | `400 invalid_request`, `404 trip_not_found`, `500 internal_error` |
| `POST /api/v1/trips/{tripId}/finish` | `200`, завершённая поездка | `400 invalid_request`, `404 trip_not_found`, `409 trip_completed`, `500 internal_error` |
| `POST /api/v1/trips/{tripId}/positions` | `201`, сохранённая координата | `400 invalid_request`, `404 trip_not_found`, `409 trip_completed`, `500 internal_error` |
| `GET /api/v1/trips/{tripId}/positions` | `200`, точки маршрута | `400 invalid_request`, `404 trip_not_found`, `500 internal_error` |
| `GET /health` | `200 {"status":"ok"}` | — |
| `GET /ready` | `200 {"status":"ok"}` | `503 {"status":"unavailable"}` |

Ошибки поездок возвращаются с `Content-Type: application/problem+json`. Внутренние ошибки записываются в лог, но текст ошибки БД не включается в ответ клиенту. `/health` не обращается к БД; `/ready` проверяет её через `Ping`.

## Принятые решения

### Архитектура

- `internal/http/trip/{create,get,finish}` разбирает запросы и вызывает соответствующий usecase. `internal/http/router.go` связывает эти обработчики со сгенерированным OpenAPI-интерфейсом, а `internal/http/domainerror` переводит доменные ошибки в `Problem`.
- `internal/usecase/trip/{create,get,finish}` содержит сценарии работы. Каждый пакет объявляет в своём `contract.go` только нужные ему интерфейсы репозиториев и менеджера транзакций.
- `internal/domain/trip` хранит правила перехода статуса и доменные ошибки; `internal/model` содержит структуры данных, передаваемые между слоями. Домен не импортирует HTTP или PostgreSQL.
- `internal/repository/trip` реализует SQL-запросы и объявляет минимальный интерфейс исполнителя в своём `contract.go`. `internal/infra/postgres` создаёт пул, а `internal/infra/postgres/transaction` управляет транзакциями и хранит текущую транзакцию в контексте.
- `internal/http/position/{create,list}` и `internal/usecase/position/{create,list}` обрабатывают координаты; `internal/repository/position` сохраняет точки и читает маршрут.
- `internal/container` создаёт конкретные реализации и соединяет их. `cmd/trip-service/main.go` читает конфигурацию, запускает сервер и завершает его по сигналу.
- `internal/infra/telemetry` настраивает OpenTelemetry SDK и JSON-логгер. HTTP middleware идут в порядке `Recover → Tracing → Logging → Metrics`; `otelpgx` создаёт спаны запросов PostgreSQL, а измеритель рядом с пулом записывает длительность с именами операций и таблиц. Usecase сообщает об успешном создании и завершении поездки через узкий интерфейс.

Контейнер собирает зависимости, чтобы `main` мог сосредоточиться на конфигурации и жизненном цикле процесса. `domain/trip` объявляет доменные ошибки, а `http/domainerror` переводит их в HTTP-ответы. В `domain/vobject` находятся правила допустимых значений координат, денег и статуса.

При панике обработчика `Logging` формирует ответ до завершения `Tracing`. Так `otelhttp` учитывает `500` в гистограмме, а единственная запись запроса содержит стек и идентификатор трейса. Если обработчик уже отправил окончательный HTTP-статус, middleware сохраняет его и отмечает панику в логе и спане.

Доменный `Trip.Finish` проверяет переход `active → completed`; условный `UPDATE` в репозитории повторно проверяет статус в PostgreSQL, чтобы два конкурентных запроса не завершили одну поездку дважды. Часы и генератор UUID передаются в usecase как зависимости, чтобы позднее проверять их детерминированно.

### Координаты ЛР3

`POST /positions` принимает точку только для активной поездки. В одной транзакции условный `UPDATE` блокирует строку поездки и обновляет `last_position_at` через `GREATEST`, затем `INSERT` сохраняет точку. Поэтому поздно пришедшая старая координата не уменьшает время последней точки, а ошибка вставки откатывает и обновление поездки. Точки маршрута возвращаются по `recorded_at`, затем по `id`; для существующей поездки без точек ответ содержит пустой массив.

`recorded_at` обязателен и не может быть более чем на минуту в будущем. Широта и долгота проверяются по диапазонам контракта. Интеграционные тесты проверяют порядок, позднюю координату, ошибки отсутствующей и завершённой поездки и откат транзакции.

**Транзакции.** `TxManager.Do` начинает транзакцию, помещает её в `context.Context` и передаёт контекст функции. Репозитории берут исполнитель из контекста: при наличии транзакции используют её, иначе пул. Бизнес-код не зависит от `pgx`. Успешный вызов завершается `COMMIT`, ошибка или паника — `ROLLBACK`; вложенный `Do` переиспользует текущую транзакцию. Создание поездки записывает `trips` и `trip_status_history` внутри одного `Do`.

**Изоляция.** Выбран `Read Committed`. Для этих операций не нужна более строгая изоляция: запрет двух активных поездок закреплён уникальным индексом БД, а завершение выполняется условным `UPDATE`. После безрезультатного `UPDATE` повторное чтение различает отсутствующую и уже завершённую поездку.

**Один активный заказ на водителя.** Частичный уникальный индекс `trips_one_active_per_driver_idx` действует только для строк со статусом `active`. PostgreSQL обеспечивает правило при параллельных запросах; нарушение индекса с кодом `23505` преобразуется в доменную ошибку, а HTTP-слой возвращает `409 driver_busy`.

**Остановка.** По `SIGINT` или `SIGTERM` HTTP, сканер и воркеры завершаются в рамках одного `SHUTDOWN_TIMEOUT`. Затем закрываются ресурсы. Ошибка запуска или остановки приводит к ненулевому коду выхода.

## Опрос устаревших поездок

`PostgreSQL → сканер → ограниченная FIFO-очередь → воркеры → Push Service`

На каждом тике сканер выбирает активные поездки по времени последней координаты, а для поездок без точек берёт время старта. При полной очереди попытка постановки сразу получает `dropped`, а сканер пишет одно предупреждение за тик с числом пропусков. Поездка может попасть в выборку следующего тика. Пока задача в очереди или выполняется, повторная постановка получает `duplicate`.

После коммита координаты отменяется ожидающая задача по этой поездке. Перед отправкой пуша воркер повторно проверяет в PostgreSQL, что поездка активна и координаты всё ещё устарели. Это также учитывает изменения между обходом и постановкой в очередь. Фактическая отправка остаётся отдельной внешней операцией. Паника при обработке задачи учитывается как ошибка, запись дедупликации освобождается, а воркер продолжает работу. При остановке HTTP сначала заканчивает текущие запросы, сканер закрывает очередь, а воркеры дочитывают её в рамках общего `SHUTDOWN_TIMEOUT`.

| Переменная | Значение по умолчанию | Назначение |
|---|---|---|
| `POSITION_CHECK_INTERVAL` | `30s` | Период обхода |
| `POSITION_STALE_AFTER` | `60s` | Возраст координаты, после которого поездку опрашиваем |
| `POSITION_WORKERS` | `4` | Число воркеров |
| `POSITION_QUEUE_SIZE` | `100` | Буфер очереди |
| `PUSH_GRPC_ADDR` | Адрес из `tripgoctl connect` | gRPC-адрес Push Service |
| `PUSH_REQUEST_TIMEOUT` | `1s` | Таймаут вызова заглушки |

Создайте активную поездку и дождитесь, когда сканер сочтёт её устаревшей. `tripgoctl environment logs push-service` покажет команду `REQUEST_POSITION`. В Grafana можно посмотреть `tripgo_stale_checks_total`, `tripgo_position_requests_queue_size` и `tripgo_position_requests_workers_active`.


## ЛР4. gRPC и Kafka

### gRPC API

`tripgo.trip.v1.TripService` работает над теми же usecase, что и HTTP API. Встроены health check, reflection, логирование, recovery, метрики и трассировка. Трассировка подключена через `otelgrpc.StatsHandler`, поэтому контекст спана доступен интерцепторам. `ListPositions` принимает необязательные границы `from` и `to` включительно и `limit`. Нулевой `limit` возвращает все подходящие точки.

| Метод | Действие |
|---|---|
| `CreateTrip` | Создать поездку |
| `GetTrip` | Получить поездку |
| `FinishTrip` | Завершить поездку |
| `AddPosition` | Сохранить координату |
| `ListPositions` | Получить точки маршрута |

| Доменная ошибка | gRPC | HTTP |
|---|---|---|
| Ошибка валидации | `INVALID_ARGUMENT` | 400 |
| `ErrTripNotFound` | `NOT_FOUND` | 404 |
| `ErrTripAlreadyCompleted` | `FAILED_PRECONDITION` | 409 |
| `ErrDriverHasActiveTrip` | `ALREADY_EXISTS` | 409 |
| Необработанная ошибка | `INTERNAL` | 500 |

Гейтвей Push Service использует только gRPC. Он переиспользует одно соединение и вызывает `SendPush` с дедлайном `PUSH_REQUEST_TIMEOUT`. Интерфейс воркера остался прежним. Коды `UNAVAILABLE`, `DEADLINE_EXCEEDED` и `RESOURCE_EXHAUSTED` видны в логах воркера и в лейбле `rpc.grpc.status_code`.

### Топики и обработка команд

| Топик | Сообщение | Ключ | Заголовки |
|---|---|---|---|
| `trip.events.v1` | `TripCompletedEvent` | `trip_id` | `event_type`, `event_id`, `content-type` |
| `trip.commands.v1` | `CreateTripCommand` | `driver_id` | `content-type` |
| `trip.commands.v1.dlq` | Исходное сообщение | Исходный ключ | Исходные заголовки и `dlq.reason`, `dlq.error`, `dlq.original_topic`, `dlq.original_partition`, `dlq.original_offset`, `dlq.occurred_at` |

Форматы JSON описаны в [контрактах событий](contracts/events/README.md). Группа `trip-service` обрабатывает разные партиции параллельно, а записи внутри партиции — последовательно. Ключ `driver_id` сохраняет порядок команд одного водителя. Consumer проверяет, что ключ совпадает с UUID водителя из тела команды в каноническом формате. События одной поездки связывает ключ `trip_id`.

- Новая команда резервирует `command_id` через `INSERT … ON CONFLICT DO NOTHING`, затем выполняет обычный сценарий создания поездки в той же транзакции. Отложенная проверка внешнего ключа `processed_commands.trip_id` позволяет вставить запись inbox до поездки. При откате откатываются обе записи.
- Повтор команды определяется по результату вставки. Поездка не создаётся, результат учитывается как `duplicate`.
- Ошибка разбора или обработки отправляет запись в DLQ. Оффсет коммитится после коммита БД, распознанного дубля или подтверждённой записи в DLQ. Если брокер не подтвердил DLQ или коммит оффсета, consumer возобновляет чтение с неподтверждённой записи. При повторной доставке запись DLQ тоже может появиться повторно.
- HTTP и gRPC прекращают приём запросов в начале shutdown. Затем consumer прекращает чтение, даёт уже запущенным командам закончить работу и подтверждает обработанные оффсеты в пределах общего таймаута `SHUTDOWN_TIMEOUT`. При его истечении процесс завершится с ошибкой.

Событие завершения публикуется после коммита поездки. Между коммитом и подтверждением Kafka процесс может завершиться или брокер может стать недоступным. Тогда завершённая поездка останется в PostgreSQL, а событие может потеряться. Ошибка публикации видна в логе и счётчике `tripgo.events.published{result="error"}`. HTTP возвращает `200`, gRPC — успешный ответ. Гарантировать отправку после перезапуска позволит transactional outbox из ЛР5.

### Конфигурация и проверка

| Переменная | Значение по умолчанию |
|---|---|
| `GRPC_ADDR` | `:9091` |
| `PUSH_GRPC_ADDR`, `BROKER_BROKERS` | Адреса из `tripgoctl connect` |
| `TRIP_EVENTS_TOPIC` | `trip.events.v1` |
| `TRIP_COMMANDS_TOPIC` | `trip.commands.v1` |
| `TRIP_COMMANDS_DLQ_TOPIC` | `trip.commands.v1.dlq` |
| `CONSUMER_GROUP` | `trip-service` |
| `BROKER_REQUEST_TIMEOUT`, `BROKER_RECOVERY_INTERVAL` | `3s`, `1s` |
| `CONSUMER_PARTITION_WORKERS`, `CONSUMER_COMMAND_TIMEOUT`, `CONSUMER_LAG_INTERVAL` | `4`, `15s`, `5s` |

```bash
grpcurl -plaintext localhost:9091 list
grpcurl -plaintext -d '{"service":"tripgo.trip.v1.TripService"}' localhost:9091 grpc.health.v1.Health/Check
grpcurl -plaintext -d "{\"trip_id\":\"$TRIP_ID\"}" localhost:9091 tripgo.trip.v1.TripService/GetTrip
```

В Redpanda Console отправьте в `trip.commands.v1` валидную команду с новым `command_id`, тот же JSON повторно и битое сообщение. Для валидной команды укажите `driver_id` из тела в поле **Key**, а `content-type: application/json` — в заголовках. В первом случае появится поездка, во втором — счётчик `result="duplicate"`, в третьем — запись в DLQ. Завершите поездку и проверьте `trip.events.v1`. После обработки `rpk group describe trip-service` показывает нулевой лаг.

В Grafana доступны `rpc_server_duration_seconds`, `rpc_client_duration_seconds`, `messaging_publish_duration_seconds`, `tripgo_events_published_total`, `tripgo_commands_consumed_total` и `tripgo_consumer_lag`. gRPC передаёт W3C TraceContext через метаданные, Kafka — через заголовки. При доставке команды с `traceparent` в Jaeger можно увидеть `publish → consume → PostgreSQL` под общим `trace_id`. Внешние потребители `trip.events.v1` могут продолжить тот же трейс по заголовкам события.

## Проверка

```bash
go build ./...
make lint
make test
make migrate-status
make generate
```

Для проверки бизнес-правил: повторите создание с тем же `driver_id` до завершения первой поездки — ожидается `409 driver_busy`; завершите поездку дважды — `200`, затем `409 trip_completed`. При двадцати одновременных созданиях для одного водителя должна появиться одна поездка; при двух одновременных завершениях — один `200` и один `409`.

Для проверки телеметрии выполните HTTP-запрос и откройте Jaeger и Grafana по адресам из `tripgoctl connect`. В Jaeger у HTTP-спана должны быть вложенные спаны PostgreSQL; `trace_id` из JSON-лога должен находить тот же трейс. В Prometheus/Grafana доступны `http_server_request_duration_seconds`, `db_client_operation_duration_seconds`, `tripgo_trips_created_total`, `tripgo_trips_completed_total` и `tripgo_trips_active`.

### Тесты ЛР2

`make test` не требует запущенной БД. Моки зависимостей usecase и HTTP-хендлеров генерируются из их `contract.go` командой `make generate-mocks`; сгенерированные `mocks_test.go` хранятся в репозитории. Покрытие `internal/domain` и `internal/usecase` печатается последней строкой.

Для `make test-integration` сначала выполните `tripgoctl environment start` и `tripgoctl connect`. Команда применит миграции и запустит тесты с билд-тегом `integration` на реальных PostgreSQL и Kafka. Тесты репозиториев и ЛР4 используют отдельные UUID. Интеграционный тест ЛР4 создаёт собственные топики и группу, проверяет доставку по цепочке Kafka → Trip Service → PostgreSQL и удаляет данные, временную группу и топики после прогона.

### Что смотреть в Grafana

Откройте адрес Grafana из `tripgoctl connect` → **Explore** → источник **Prometheus** → режим **Code**, выберите диапазон **Last 1 hour** и выполните запрос. После новых HTTP-запросов полезны:

```promql
sum by (http_route, http_response_status_code) (http_server_request_duration_seconds_count)
```

```promql
sum by (db_collection_name, db_operation_name) (db_client_operation_duration_seconds_count)
```

```promql
tripgo_trips_created_total
```

Также проверьте `tripgo_trips_completed_total` и `tripgo_trips_active`. Для PR сделайте скриншот Explore с HTTP-метрикой и счётчиком поездок; в Jaeger отдельно покажите HTTP-спан с вложенным запросом PostgreSQL.

Идемпотентность по `Idempotency-Key` и Dockerfile относятся к заданиям со звёздочкой и здесь не реализованы. gRPC и события относятся к следующим лабораторным работам.
