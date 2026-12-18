// Package repository implements the Booking repository on PostgreSQL.
package repository

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/domain"
)

type Postgres struct{ pool *pgxpool.Pool }

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

var _ domain.Repository = (*Postgres)(nil)

const columns = `id, user_id, flight_id, passenger_name, passenger_email, seat_count,
                 total_price_minor, status, created_at, updated_at`

func scan(row pgx.Row) (domain.Booking, error) {
	var b domain.Booking
	var status string
	err := row.Scan(&b.ID, &b.UserID, &b.FlightID, &b.PassengerName, &b.PassengerEmail, &b.SeatCount,
		&b.TotalPriceMinor, &status, &b.CreatedAt, &b.UpdatedAt)
	b.Status = domain.BookingStatus(status)
	return b, err
}

func (p *Postgres) Create(ctx context.Context, b domain.Booking) (domain.Booking, error) {
	return scan(p.pool.QueryRow(ctx,
		`INSERT INTO bookings (id, user_id, flight_id, passenger_name, passenger_email, seat_count, total_price_minor, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+columns,
		b.ID, b.UserID, b.FlightID, b.PassengerName, b.PassengerEmail, b.SeatCount, b.TotalPriceMinor, string(b.Status)))
}

func (p *Postgres) Get(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	b, err := scan(p.pool.QueryRow(ctx, `SELECT `+columns+` FROM bookings WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Booking{}, domain.ErrBookingNotFound
	}
	return b, err
}

func (p *Postgres) ListByUser(ctx context.Context, userID string) ([]domain.Booking, error) {
	rows, err := p.pool.Query(ctx,
		`SELECT `+columns+` FROM bookings WHERE user_id = $1 ORDER BY created_at DESC, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Booking{}
	for rows.Next() {
		b, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (p *Postgres) MarkCancelled(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	b, err := scan(p.pool.QueryRow(ctx,
		`UPDATE bookings SET status = 'CANCELLED', updated_at = now()
		 WHERE id = $1 AND status = 'CONFIRMED' RETURNING `+columns, id))
	if errors.Is(err, pgx.ErrNoRows) {
		if _, getErr := p.Get(ctx, id); errors.Is(getErr, domain.ErrBookingNotFound) {
			return domain.Booking{}, domain.ErrBookingNotFound
		}
		return domain.Booking{}, domain.ErrNotCancellable
	}
	return b, err
}
