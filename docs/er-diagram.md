# ER-диаграмма (Mermaid)

У каждого сервиса своя БД. Связь `seat_reservations.booking_id` ↔ `bookings.id` и
`bookings.flight_id` ↔ `flights.id` — межсервисная (логическая): внешний ключ между разными БД
невозможен, согласованность обеспечивается протоколом (см. README).

## Flight Service (`flight_db`)

```mermaid
erDiagram
    airlines ||--o{ flights : "operates"
    airports ||--o{ flights : "origin"
    airports ||--o{ flights : "destination"
    flights  ||--o{ seat_reservations : "has"

    airlines {
        char2 code PK "IATA, ^[A-Z0-9]{2}$"
        varchar name UK
    }
    airports {
        char3 code PK "IATA, ^[A-Z]{3}$"
        varchar name
        varchar city
    }
    flights {
        bigint id PK
        varchar flight_number "UNIQUE с датой вылета (UTC)"
        char2 airline_code FK
        char3 origin_code FK "<> destination_code"
        char3 destination_code FK
        timestamptz departure_time
        timestamptz arrival_time "> departure_time"
        int total_seats "> 0"
        int available_seats ">= 0 AND <= total_seats"
        bigint price_minor "> 0 (копейки)"
        varchar status "SCHEDULED|DEPARTED|CANCELLED|COMPLETED"
        timestamptz created_at
        timestamptz updated_at
    }
    seat_reservations {
        bigint id PK
        uuid booking_id UK "1 бронирование = 1 резервация"
        bigint flight_id FK
        int seat_count "> 0"
        varchar status "ACTIVE|RELEASED|EXPIRED"
        timestamptz created_at
        timestamptz updated_at
    }
```

## Booking Service (`booking_db`)

```mermaid
erDiagram
    bookings {
        uuid id PK
        varchar user_id "не пустой"
        bigint flight_id "ссылка на flights.id (Flight Service)"
        varchar passenger_name "не пустое"
        varchar passenger_email "не пустое"
        int seat_count "> 0"
        bigint total_price_minor "> 0, снимок seat_count * price"
        varchar status "CONFIRMED|CANCELLED"
        timestamptz created_at
        timestamptz updated_at
    }
```

## Нормализация (3НФ)

- Все атрибуты атомарны (1НФ), составных ключей нет, поэтому частичных зависимостей нет (2НФ).
- Транзитивные зависимости вынесены в справочники: название авиакомпании зависит от её кода,
  а название и город аэропорта — от IATA-кода аэропорта. Поэтому они лежат в `airlines` и
  `airports`, а в `flights` хранятся только ссылки (3НФ).
- `available_seats` — это не вычисляемое поле: это состояние, которое меняется атомарно вместе
  с `seat_reservations` в одной транзакции. Пересчитывать его суммой по резервациям на каждый
  запрос дорого и мешает `SELECT … FOR UPDATE`.
- `bookings.total_price_minor` — намеренный снимок цены на момент бронирования (по заданию),
  а не производная величина: цена рейса потом может измениться.
- Дата вылета не хранится отдельным столбцом, а берётся из `departure_time`. Ограничение
  «номер рейса + дата вылета уникальны» реализовано уникальным индексом по выражению
  `(flight_number, (departure_time AT TIME ZONE 'UTC')::date)`.

## Ограничения целостности

| Таблица | Ограничение |
|---|---|
| flights | `total_seats > 0`, `available_seats >= 0`, `available_seats <= total_seats`, `price_minor > 0` |
| flights | `origin_code <> destination_code`, `arrival_time > departure_time` |
| flights | `status IN (...)`, формат номера рейса, уникальность (номер рейса, дата вылета) |
| seat_reservations | `seat_count > 0`, `booking_id` UNIQUE, `status IN (...)`, FK на flights |
| bookings | `seat_count > 0`, `total_price_minor > 0`, `status IN (...)`, непустые `user_id`, `passenger_*` |
