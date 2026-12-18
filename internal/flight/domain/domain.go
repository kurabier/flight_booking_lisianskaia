// Package domain contains Flight Service entities, business errors and the repository contract.
package domain

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type FlightStatus string

const (
	FlightScheduled FlightStatus = "SCHEDULED"
	FlightDeparted  FlightStatus = "DEPARTED"
	FlightCancelled FlightStatus = "CANCELLED"
	FlightCompleted FlightStatus = "COMPLETED"
)

func (s FlightStatus) Valid() bool {
	switch s {
	case FlightScheduled, FlightDeparted, FlightCancelled, FlightCompleted:
		return true
	}
	return false
}

// CanTransitionTo reports whether a status change is allowed. Terminal statuses
// (CANCELLED, COMPLETED) are final; DEPARTED may only become COMPLETED.
func (s FlightStatus) CanTransitionTo(to FlightStatus) bool {
	if s == to {
		return true
	}
	switch s {
	case FlightScheduled:
		return to.Valid()
	case FlightDeparted:
		return to == FlightCompleted
	}
	return false
}

type ReservationStatus string

const (
	ReservationActive   ReservationStatus = "ACTIVE"
	ReservationReleased ReservationStatus = "RELEASED"
	ReservationExpired  ReservationStatus = "EXPIRED"
)

type Flight struct {
	ID             int64        `json:"id"`
	FlightNumber   string       `json:"flight_number"`
	AirlineCode    string       `json:"airline_code"`
	AirlineName    string       `json:"airline_name"`
	Origin         string       `json:"origin"`
	Destination    string       `json:"destination"`
	DepartureTime  time.Time    `json:"departure_time"`
	ArrivalTime    time.Time    `json:"arrival_time"`
	TotalSeats     int32        `json:"total_seats"`
	AvailableSeats int32        `json:"available_seats"`
	PriceMinor     int64        `json:"price_minor"`
	Status         FlightStatus `json:"status"`
}

type Reservation struct {
	BookingID uuid.UUID
	FlightID  int64
	SeatCount int32
	Status    ReservationStatus
	CreatedAt time.Time
	UpdatedAt time.Time
}

type ReserveResult struct {
	Reservation     Reservation
	Flight          Flight
	AlreadyReserved bool
}

type ReleaseResult struct {
	Reservation     Reservation
	Flight          Flight
	AlreadyReleased bool
}

// Business errors; mapped to gRPC status codes in the transport layer.
var (
	ErrInvalidArgument     = errors.New("invalid argument")
	ErrFlightNotFound      = errors.New("flight not found")
	ErrReservationNotFound = errors.New("reservation not found")
	ErrNotEnoughSeats      = errors.New("not enough available seats")
	ErrFlightNotBookable   = errors.New("flight is not open for booking")
	ErrReservationConflict = errors.New("booking_id is already used by a different reservation")
	ErrReservationInactive = errors.New("reservation is not active")
	ErrInvalidTransition   = errors.New("invalid flight status transition")
)

// Repository is the persistence contract. Mutating methods are atomic: either
// all of their changes are applied or none.
type Repository interface {
	GetFlight(ctx context.Context, id int64) (Flight, error)
	SearchFlights(ctx context.Context, origin, destination string, date *time.Time) ([]Flight, error)
	ReserveSeats(ctx context.Context, flightID int64, bookingID uuid.UUID, seatCount int32) (ReserveResult, error)
	ReleaseReservation(ctx context.Context, bookingID uuid.UUID) (ReleaseResult, error)
	UpdateFlight(ctx context.Context, id int64, price *int64, status *FlightStatus) (Flight, error)
}
