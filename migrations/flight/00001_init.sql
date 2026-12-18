-- +goose Up
-- +goose StatementBegin

CREATE TABLE airlines (
    code CHAR(2)      PRIMARY KEY CHECK (code ~ '^[A-Z0-9]{2}$'),
    name VARCHAR(100) NOT NULL UNIQUE
);

CREATE TABLE airports (
    code CHAR(3)      PRIMARY KEY CHECK (code ~ '^[A-Z]{3}$'),
    name VARCHAR(100) NOT NULL,
    city VARCHAR(100) NOT NULL
);

CREATE TABLE flights (
    id                  BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    flight_number       VARCHAR(8)   NOT NULL CHECK (flight_number ~ '^[A-Z0-9]{2}[0-9]{1,4}$'),
    airline_code        CHAR(2)      NOT NULL REFERENCES airlines (code),
    origin_code         CHAR(3)      NOT NULL REFERENCES airports (code),
    destination_code    CHAR(3)      NOT NULL REFERENCES airports (code),
    departure_time      TIMESTAMPTZ  NOT NULL,
    arrival_time        TIMESTAMPTZ  NOT NULL,
    total_seats         INTEGER      NOT NULL CHECK (total_seats > 0),
    available_seats     INTEGER      NOT NULL CHECK (available_seats >= 0),
    price_minor         BIGINT       NOT NULL CHECK (price_minor > 0),
    status              VARCHAR(16)  NOT NULL DEFAULT 'SCHEDULED'
                        CHECK (status IN ('SCHEDULED', 'DEPARTED', 'CANCELLED', 'COMPLETED')),
    created_at          TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ  NOT NULL DEFAULT now(),

    CONSTRAINT flights_available_le_total CHECK (available_seats <= total_seats),
    CONSTRAINT flights_route_differs      CHECK (origin_code <> destination_code),
    CONSTRAINT flights_arrival_after_dep  CHECK (arrival_time > departure_time)
);

-- Номер рейса + дата вылета (UTC) уникальны: SU1234 на 2026-04-01 — один рейс.
CREATE UNIQUE INDEX flights_number_date_uq
    ON flights (flight_number, ((departure_time AT TIME ZONE 'UTC')::date));

-- Поиск по маршруту и времени вылета.
CREATE INDEX flights_route_departure_idx
    ON flights (origin_code, destination_code, departure_time);

CREATE TABLE seat_reservations (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Идентификатор бронирования из Booking Service (чужая БД, поэтому без FK).
    -- Одному бронированию — ровно одна резервация.
    booking_id  UUID         NOT NULL UNIQUE,
    flight_id   BIGINT       NOT NULL REFERENCES flights (id),
    seat_count  INTEGER      NOT NULL CHECK (seat_count > 0),
    status      VARCHAR(16)  NOT NULL DEFAULT 'ACTIVE'
                CHECK (status IN ('ACTIVE', 'RELEASED', 'EXPIRED')),
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE INDEX seat_reservations_flight_idx ON seat_reservations (flight_id);

-- +goose StatementEnd

-- +goose Down
DROP TABLE seat_reservations;
DROP TABLE flights;
DROP TABLE airports;
DROP TABLE airlines;
