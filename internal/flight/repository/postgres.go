// Package repository implements domain.Repository on PostgreSQL (pgx).
package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/domain"
)

type Postgres struct {
	pool *pgxpool.Pool
}

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

var _ domain.Repository = (*Postgres)(nil)

const flightSelect = `
SELECT f.id, f.flight_number, f.airline_code, a.name, f.origin_code, f.destination_code,
       f.departure_time, f.arrival_time, f.total_seats, f.available_seats, f.price_minor, f.status
FROM flights f
JOIN airlines a ON a.code = f.airline_code`

const reservationColumns = `booking_id, flight_id, seat_count, status, created_at, updated_at`

func scanFlight(row pgx.Row) (domain.Flight, error) {
	var f domain.Flight
	var status string
	err := row.Scan(&f.ID, &f.FlightNumber, &f.AirlineCode, &f.AirlineName, &f.Origin, &f.Destination,
		&f.DepartureTime, &f.ArrivalTime, &f.TotalSeats, &f.AvailableSeats, &f.PriceMinor, &status)
	f.Status = domain.FlightStatus(status)
	return f, err
}

func scanReservation(row pgx.Row) (domain.Reservation, error) {
	var r domain.Reservation
	var status string
	err := row.Scan(&r.BookingID, &r.FlightID, &r.SeatCount, &status, &r.CreatedAt, &r.UpdatedAt)
	r.Status = domain.ReservationStatus(status)
	return r, err
}

func (p *Postgres) GetFlight(ctx context.Context, id int64) (domain.Flight, error) {
	f, err := scanFlight(p.pool.QueryRow(ctx, flightSelect+` WHERE f.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Flight{}, domain.ErrFlightNotFound
	}
	return f, err
}

func (p *Postgres) SearchFlights(ctx context.Context, origin, destination string, date *time.Time) ([]domain.Flight, error) {
	rows, err := p.pool.Query(ctx, flightSelect+`
WHERE f.origin_code = $1 AND f.destination_code = $2 AND f.status = 'SCHEDULED'
  AND ($3::timestamptz IS NULL
       OR (f.departure_time >= $3::timestamptz AND f.departure_time < $3::timestamptz + interval '24 hours'))
ORDER BY f.departure_time, f.id`, origin, destination, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	flights := []domain.Flight{}
	for rows.Next() {
		f, err := scanFlight(rows)
		if err != nil {
			return nil, err
		}
		flights = append(flights, f)
	}
	return flights, rows.Err()
}

// inTx runs fn in a transaction (READ COMMITTED) and commits if fn succeeds.
func (p *Postgres) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockFlight(ctx context.Context, tx pgx.Tx, id int64) (domain.Flight, error) {
	f, err := scanFlight(tx.QueryRow(ctx, flightSelect+` WHERE f.id = $1 FOR UPDATE OF f`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Flight{}, domain.ErrFlightNotFound
	}
	return f, err
}

// ReserveSeats atomically checks availability, decrements available_seats and
// creates the reservation. The flight row is locked with SELECT ... FOR UPDATE,
// so concurrent requests for the last seats are serialized and cannot oversell.
// It is idempotent by booking_id.
func (p *Postgres) ReserveSeats(ctx context.Context, flightID int64, bookingID uuid.UUID, seatCount int32) (domain.ReserveResult, error) {
	var res domain.ReserveResult
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		flight, err := lockFlight(ctx, tx, flightID)
		if err != nil {
			return err
		}

		// Idempotency: checked under the flight lock, so two concurrent calls with
		// the same booking_id are serialized and the second one sees the first.
		existing, err := scanReservation(tx.QueryRow(ctx,
			`SELECT `+reservationColumns+` FROM seat_reservations WHERE booking_id = $1`, bookingID))
		switch {
		case err == nil:
			if existing.FlightID != flightID || existing.SeatCount != seatCount {
				return domain.ErrReservationConflict
			}
			if existing.Status != domain.ReservationActive {
				return domain.ErrReservationInactive
			}
			res = domain.ReserveResult{Reservation: existing, Flight: flight, AlreadyReserved: true}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if flight.Status != domain.FlightScheduled {
			return domain.ErrFlightNotBookable
		}
		if flight.AvailableSeats < seatCount {
			return domain.ErrNotEnoughSeats
		}

		err = tx.QueryRow(ctx,
			`UPDATE flights SET available_seats = available_seats - $2, updated_at = now()
			 WHERE id = $1 RETURNING available_seats`, flightID, seatCount).Scan(&flight.AvailableSeats)
		if err != nil {
			return fmt.Errorf("decrement available seats: %w", err)
		}
		reservation, err := scanReservation(tx.QueryRow(ctx,
			`INSERT INTO seat_reservations (booking_id, flight_id, seat_count)
			 VALUES ($1, $2, $3) RETURNING `+reservationColumns, bookingID, flightID, seatCount))
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// Same booking_id raced in through a different flight's lock.
			return domain.ErrReservationConflict
		}
		if err != nil {
			return fmt.Errorf("insert reservation: %w", err)
		}
		res = domain.ReserveResult{Reservation: reservation, Flight: flight}
		return nil
	})
	return res, err
}

// ReleaseReservation returns the seats of an ACTIVE reservation to the flight and
// marks the reservation RELEASED, in one transaction. Idempotent.
func (p *Postgres) ReleaseReservation(ctx context.Context, bookingID uuid.UUID) (domain.ReleaseResult, error) {
	var res domain.ReleaseResult
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		// Lock order is always flight -> reservation (same as ReserveSeats), which
		// prevents deadlocks. The flight id is read without a lock first.
		var flightID int64
		err := tx.QueryRow(ctx, `SELECT flight_id FROM seat_reservations WHERE booking_id = $1`, bookingID).Scan(&flightID)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrReservationNotFound
		} else if err != nil {
			return err
		}

		flight, err := lockFlight(ctx, tx, flightID)
		if err != nil {
			return err
		}
		reservation, err := scanReservation(tx.QueryRow(ctx,
			`SELECT `+reservationColumns+` FROM seat_reservations WHERE booking_id = $1 FOR UPDATE`, bookingID))
		if err != nil {
			return err
		}

		switch reservation.Status {
		case domain.ReservationReleased:
			res = domain.ReleaseResult{Reservation: reservation, Flight: flight, AlreadyReleased: true}
			return nil
		case domain.ReservationActive:
		default:
			return domain.ErrReservationInactive
		}

		err = tx.QueryRow(ctx,
			`UPDATE flights SET available_seats = available_seats + $2, updated_at = now()
			 WHERE id = $1 RETURNING available_seats`, flightID, reservation.SeatCount).Scan(&flight.AvailableSeats)
		if err != nil {
			return fmt.Errorf("return seats: %w", err)
		}
		reservation, err = scanReservation(tx.QueryRow(ctx,
			`UPDATE seat_reservations SET status = 'RELEASED', updated_at = now()
			 WHERE booking_id = $1 RETURNING `+reservationColumns, bookingID))
		if err != nil {
			return fmt.Errorf("mark reservation released: %w", err)
		}
		res = domain.ReleaseResult{Reservation: reservation, Flight: flight}
		return nil
	})
	return res, err
}

func (p *Postgres) UpdateFlight(ctx context.Context, id int64, price *int64, status *domain.FlightStatus) (domain.Flight, error) {
	var out domain.Flight
	var statusArg *string
	if status != nil {
		s := string(*status)
		statusArg = &s
	}
	err := p.inTx(ctx, func(tx pgx.Tx) error {
		flight, err := lockFlight(ctx, tx, id)
		if err != nil {
			return err
		}
		if status != nil && !flight.Status.CanTransitionTo(*status) {
			return fmt.Errorf("%w: %s -> %s", domain.ErrInvalidTransition, flight.Status, *status)
		}
		_, err = tx.Exec(ctx,
			`UPDATE flights SET price_minor = COALESCE($2, price_minor),
			                    status = COALESCE($3, status), updated_at = now()
			 WHERE id = $1`, id, price, statusArg)
		if err != nil {
			return err
		}
		out, err = scanFlight(tx.QueryRow(ctx, flightSelect+` WHERE f.id = $1`, id))
		return err
	})
	return out, err
}
