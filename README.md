# Flight Booking: gRPC + Redis

Два микросервиса на Go. **Booking Service** предоставляет REST API клиентам и хранит бронирования в
своей PostgreSQL. **Flight Service** предоставляет gRPC API, хранит рейсы и резервации в своей
PostgreSQL и кеширует данные в Redis (Sentinel).

```
Client (REST) -> Booking Service --gRPC (x-api-key)--> Flight Service
                      |                                   |        \
                 PostgreSQL                          PostgreSQL     Redis master + replica + 3 sentinels
```

## Запуск

```bash
docker compose up --build      # или docker-compose up --build
```

Миграции (goose, встроены в бинарники) применяются автоматически при старте. В Flight Service
засеяны демо-рейсы на ближайшие 60 дней. Booking Service слушает `localhost:8080`, а gRPC
Flight Service доступен на `localhost:50051` (нужен заголовок `x-api-key`).

```bash
D=$(date -d "+1 day" +%F)
curl "localhost:8080/flights?origin=SVO&destination=LED&date=$D"
curl localhost:8080/flights/9
curl -X POST localhost:8080/bookings -d '{"user_id":"u1","flight_id":9,"passenger_name":"Ivan Petrov","passenger_email":"ivan@example.com","seat_count":2}'
curl localhost:8080/bookings/<id>
curl "localhost:8080/bookings?user_id=u1"
curl -X POST localhost:8080/bookings/<id>/cancel
```

Остановить и очистить данные: `docker compose down -v`.

## REST API (Booking Service)

| Метод | Путь | Ответ |
|---|---|---|
| GET | `/flights?origin=&destination=&date=YYYY-MM-DD` | 200, список рейсов SCHEDULED (`date` необязателен) |
| GET | `/flights/{id}` | 200 / 404 |
| POST | `/bookings` | 201 / 400 / 404 (нет рейса) / 409 (мало мест, рейс не SCHEDULED) / 503 |
| GET | `/bookings/{id}` | 200 / 404 |
| GET | `/bookings?user_id=X` | 200 |
| POST | `/bookings/{id}/cancel` | 200 / 404 / 409 (не CONFIRMED) / 503 |

Деньги везде в минорных единицах (копейки RUB): `price_minor`, `total_price_minor`.
Ошибки возвращаются как `{"code": "...", "error": "..."}`. Статусы gRPC отображаются так:
INVALID_ARGUMENT → 400, NOT_FOUND → 404, RESOURCE_EXHAUSTED / FAILED_PRECONDITION / ALREADY_EXISTS → 409,
UNAVAILABLE (в том числе открытый breaker) → 503, DEADLINE_EXCEEDED → 504, остальное → 502.

## gRPC-контракт

`api/proto/flight/v1/flight.proto` (код в `gen/`, пересборка: `make proto`).
Методы: `SearchFlights`, `GetFlight`, `ReserveSeats`, `ReleaseReservation` и `UpdateFlight`
(цена и/или статус, нужен для инвалидации кеша). Даты передаются как `google.protobuf.Timestamp`,
статусы как enum. Коды ошибок описаны в комментариях к сервису.

## Схема данных

`docs/er-diagram.md`: Mermaid-диаграмма, нормализация (3НФ) и ограничения целостности.

## Что и где реализовано

| Пункт | Реализация |
|---|---|
| 1. gRPC-контракт | `api/proto/flight/v1/flight.proto`, `internal/flight/grpc` (маппинг ошибок) |
| 2. ER в 3НФ | `docs/er-diagram.md`, `migrations/*/00001_init.sql` |
| 3. PostgreSQL ×2, миграции, сервисы | `migrations/`, `internal/{booking,flight}/repository` |
| 4. Флоу бронирования по gRPC | `internal/booking/service` (`CreateBooking`, `CancelBooking`) |
| 5. Транзакции | `internal/flight/repository/postgres.go`: `SELECT … FOR UPDATE` по рейсу, резервация и места в одной транзакции |
| 6. Аутентификация | `internal/platform/auth`: ключ в metadata `x-api-key`, `FLIGHT_API_KEY` из окружения контейнера; сервер отвечает UNAUTHENTICATED на все методы |
| 7. Кеш Redis | `internal/flight/cache`: cache-aside, TTL на всех ключах (`CACHE_TTL`, по умолчанию 5m), инвалидация, логи `cache hit` / `cache miss` |
| 8. Retry | `internal/platform/resilience/retry.go` |
| 9. Redis Sentinel | `docker-compose.yml` (master + replica + 3 sentinel), клиент `NewFailoverClient` |
| 10. Circuit Breaker | `internal/platform/resilience/circuitbreaker.go` (interceptor) |

## Проектные решения

**Резервирование (п. 5).** `ReserveSeats` в одной транзакции блокирует строку рейса
(`FOR UPDATE`), проверяет статус и наличие мест, уменьшает `available_seats` и вставляет
резервацию. Одновременные запросы на последние места идут последовательно, поэтому продать
больше мест, чем есть, нельзя. Это проверено: 12 параллельных запросов на рейс с 3 местами дают
3 × 201 и 9 × 409. `ReleaseReservation` берёт блокировки в том же порядке (рейс, затем резервация),
чтобы не было дедлоков.

**Идемпотентность (п. 8).** `booking_id` создаётся в Booking Service до вызова и служит ключом
идемпотентности (`UNIQUE` в `seat_reservations`). Повторный `ReserveSeats` с теми же параметрами
возвращает существующую резервацию (`already_reserved=true`) и не списывает места второй раз.
Тот же `booking_id` с другими параметрами даёт ALREADY_EXISTS. `ReleaseReservation` тоже идемпотентна,
поэтому ретраи безопасны для обоих методов.

**Согласованность между сервисами (п. 5).** Бронирование записывается только после успешного
`ReserveSeats`. Если запись в БД не удалась, места возвращаются компенсирующим
`ReleaseReservation`. Если `ReserveSeats` завершился неоднозначной ошибкой (таймаут), тоже делается
best-effort release, потому что запрос мог успеть примениться на сервере. При отмене сначала
освобождаются места, и только потом ставится CANCELLED. Если release не удался, бронирование остаётся
CONFIRMED и клиент может повторить запрос.

**Порядок интерцепторов в Booking Service:** `circuit breaker → retry → auth → вызов`.
Breaker снаружи, поэтому он получает один результат на логический вызов (после ретраев), а в OPEN
запрос отклоняется сразу, без ретраев и таймаутов. Retry делает до 3 попыток с паузами 100 мс и
200 мс (экспонента ×2) только для UNAVAILABLE и DEADLINE_EXCEEDED. Каждая попытка ограничена
`FLIGHT_CALL_TIMEOUT`. Breaker считает ошибками только UNAVAILABLE / DEADLINE_EXCEEDED / INTERNAL /
UNKNOWN: NOT_FOUND или RESOURCE_EXHAUSTED означают, что сервис жив и штатно отвечает. В HALF_OPEN
пропускается один пробный запрос, остальные получают 503 сразу. Переходы пишутся в лог, например
`circuit breaker state change ... from=CLOSED to=OPEN`.

**Кеш (п. 7).** Ключи `flight:{id}` и `search:{origin}:{destination}:{date|any}`, TTL берётся из
`CACHE_TTL` (должен быть > 0). После мутации (`ReserveSeats`, `ReleaseReservation`, `UpdateFlight`)
удаляются `flight:{id}`, поиск по маршруту на дату вылета и поиск без даты. Повторный
`ReserveSeats` (replay) кеш не трогает. Сбой Redis не ломает сервис: он логируется как warning и
считается промахом кеша, а данные берутся из PostgreSQL (проверено остановкой Redis-мастера).
Известное ограничение cache-aside: если чтение из БД и запись в кеш по времени накрывают
инвалидацию, в кеше может на время (до TTL) остаться устаревшее значение. Для задания это приемлемо,
а TTL ограничивает рассинхронизацию.

**Redis Sentinel (п. 9).** Для кворума нужно больше одного sentinel, поэтому запущены три
(кворум 2). Узлы адресуются по DNS-именам (`resolve-hostnames`, `announce-hostnames`). Клиент:
`redis.NewFailoverClient` из go-redis. Если задан только `REDIS_ADDR`, используется одиночный узел
(локальная разработка).

## Конфигурация (переменные окружения)

| Переменная | Сервис | По умолчанию |
|---|---|---|
| `FLIGHT_API_KEY` | оба | обязательна (в compose задан дефолт) |
| `BOOKING_DATABASE_URL`, `FLIGHT_DATABASE_URL` | booking, flight | обязательны |
| `FLIGHT_GRPC_TARGET` | booking | `flight-service:50051` |
| `FLIGHT_CALL_TIMEOUT` | booking | `2s` (таймаут одной попытки) |
| `RETRY_MAX_ATTEMPTS`, `RETRY_BASE_BACKOFF` | booking | `3`, `100ms` |
| `CB_FAILURE_THRESHOLD`, `CB_WINDOW_SIZE`, `CB_OPEN_TIMEOUT` | booking | `5`, `10`, `15s` |
| `REDIS_SENTINEL_ADDRS`, `REDIS_MASTER_NAME` | flight | задаются в compose, `mymaster` |
| `REDIS_ADDR`, `REDIS_PASSWORD`, `REDIS_DB` | flight | одиночный узел, если нет sentinel |
| `CACHE_TTL` | flight | `5m` |

Можно переопределять через shell/`.env` при запуске compose, например `CB_OPEN_TIMEOUT=30s docker compose up`.

## Тесты

```bash
go test -race ./...                                           # unit-тесты
docker compose up -d --build
go test -tags integration ./test/integration/ -v -count=1     # интеграционные, против поднятого стека
```

Вручную проверено на поднятом стеке:
- `docker compose stop flight-service`: запросы получают 503 после retry (~300 мс), затем после 5 ошибок
  breaker открывается и ответы приходят за ~1 мс с сообщением про circuit breaker.
  После `docker compose start flight-service` и `CB_OPEN_TIMEOUT` переходы идут OPEN → HALF_OPEN → CLOSED.
- `docker compose stop redis-master`: сервис отвечает без ошибок (кеш пропускается), sentinel
  повышает replica, кеш снова работает. Вернувшийся старый мастер становится replica.
