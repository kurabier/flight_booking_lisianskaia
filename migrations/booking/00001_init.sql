-- +goose Up
CREATE TABLE bookings (
    id                UUID         PRIMARY KEY,
    user_id           VARCHAR(64)  NOT NULL CHECK (btrim(user_id) <> ''),
    -- Ссылка на рейс в Flight Service (другая БД, FK невозможен).
    flight_id         BIGINT       NOT NULL CHECK (flight_id > 0),
    passenger_name    VARCHAR(200) NOT NULL CHECK (btrim(passenger_name) <> ''),
    passenger_email   VARCHAR(254) NOT NULL CHECK (btrim(passenger_email) <> ''),
    seat_count        INTEGER      NOT NULL CHECK (seat_count > 0),
    -- Снимок стоимости на момент бронирования: seat_count * flight.price.
    total_price_minor BIGINT       NOT NULL CHECK (total_price_minor > 0),
    status            VARCHAR(16)  NOT NULL DEFAULT 'CONFIRMED'
                      CHECK (status IN ('CONFIRMED', 'CANCELLED')),
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE INDEX bookings_user_idx ON bookings (user_id, created_at DESC);

-- +goose Down
DROP TABLE bookings;
