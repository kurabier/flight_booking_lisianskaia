-- +goose Up
-- +goose StatementBegin

INSERT INTO airlines (code, name) VALUES
    ('SU', 'Aeroflot'),
    ('S7', 'S7 Airlines'),
    ('DP', 'Pobeda'),
    ('U6', 'Ural Airlines');

INSERT INTO airports (code, name, city) VALUES
    ('SVO', 'Sheremetyevo',  'Moscow'),
    ('VKO', 'Vnukovo',       'Moscow'),
    ('DME', 'Domodedovo',    'Moscow'),
    ('LED', 'Pulkovo',       'Saint Petersburg'),
    ('AER', 'Sochi',         'Sochi'),
    ('KZN', 'Kazan',         'Kazan'),
    ('SVX', 'Koltsovo',      'Yekaterinburg');

-- Демо-рейсы на ближайшие 60 дней (относительно момента применения миграции).
-- (номер, авиакомпания, откуда, куда, время вылета UTC, длительность в минутах, мест, цена в копейках)
INSERT INTO flights (flight_number, airline_code, origin_code, destination_code,
                     departure_time, arrival_time, total_seats, available_seats, price_minor)
SELECT r.flight_number, r.airline_code, r.origin, r.destination,
       d.day + r.dep_time,
       d.day + r.dep_time + make_interval(mins => r.duration_min),
       r.seats, r.seats, r.price_minor
FROM generate_series(current_date, current_date + 59, interval '1 day') AS d(day)
CROSS JOIN (VALUES
    ('SU1234', 'SU', 'SVO', 'LED', time '07:30', 90,  180, 650000::bigint),
    ('SU1235', 'SU', 'LED', 'SVO', time '10:00', 90,  180, 640000::bigint),
    ('S7101',  'S7', 'VKO', 'LED', time '12:15', 85,  150, 520000::bigint),
    ('DP401',  'DP', 'VKO', 'AER', time '06:00', 170, 200, 480000::bigint),
    ('SU1400', 'SU', 'SVO', 'AER', time '15:40', 175, 220, 990000::bigint),
    ('U6301',  'U6', 'DME', 'SVX', time '09:20', 150, 160, 710000::bigint),
    ('S7205',  'S7', 'DME', 'KZN', time '18:05', 85,  120, 430000::bigint),
    ('SU1500', 'SU', 'SVO', 'KZN', time '20:30', 90,  3,   350000::bigint)
) AS r(flight_number, airline_code, origin, destination, dep_time, duration_min, seats, price_minor);

-- +goose StatementEnd

-- +goose Down
DELETE FROM flights;
DELETE FROM airports;
DELETE FROM airlines;
