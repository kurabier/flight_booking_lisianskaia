// Package domain contains Booking Service entities, errors and the repository contract.
package domain

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type BookingStatus string

const (
	StatusConfirmed BookingStatus = "CONFIRMED"
	StatusCancelled BookingStatus = "CANCELLED"
)

type Booking struct {
	ID              uuid.UUID
	UserID          string
	FlightID        int64
	PassengerName   string
	PassengerEmail  string
	SeatCount       int32
	TotalPriceMinor int64 // snapshot: seat_count * flight price at booking time
	Status          BookingStatus
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

var (
	ErrValidation        = errors.New("validation error")
	ErrBookingNotFound   = errors.New("booking not found")
	ErrNotCancellable    = errors.New("booking is not in CONFIRMED status")
	ErrFlightNotBookable = errors.New("flight is not open for booking")
)

type Repository interface {
	Create(ctx context.Context, b Booking) (Booking, error)
	Get(ctx context.Context, id uuid.UUID) (Booking, error)
	ListByUser(ctx context.Context, userID string) ([]Booking, error)
	// MarkCancelled sets CANCELLED only if the booking is currently CONFIRMED.
	// Returns ErrNotCancellable otherwise (and ErrBookingNotFound if missing).
	MarkCancelled(ctx context.Context, id uuid.UUID) (Booking, error)
}
