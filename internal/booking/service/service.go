// Package service holds Booking Service business logic and orchestrates calls to Flight Service.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/domain"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/resilience"
)

type Service struct {
	repo    domain.Repository
	flights flightv1.FlightServiceClient
}

func New(repo domain.Repository, flights flightv1.FlightServiceClient) *Service {
	return &Service{repo: repo, flights: flights}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
}

var iataRe = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Service) SearchFlights(ctx context.Context, origin, destination string, date *time.Time) ([]*flightv1.Flight, error) {
	origin, destination = strings.ToUpper(strings.TrimSpace(origin)), strings.ToUpper(strings.TrimSpace(destination))
	if !iataRe.MatchString(origin) || !iataRe.MatchString(destination) {
		return nil, invalid("origin and destination are required and must be 3-letter IATA codes")
	}
	req := &flightv1.SearchFlightsRequest{Origin: origin, Destination: destination}
	if date != nil {
		req.Date = timestamppb.New(*date)
	}
	resp, err := s.flights.SearchFlights(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp.GetFlights(), nil
}

func (s *Service) GetFlight(ctx context.Context, id int64) (*flightv1.Flight, error) {
	if id <= 0 {
		return nil, invalid("flight id must be a positive integer")
	}
	resp, err := s.flights.GetFlight(ctx, &flightv1.GetFlightRequest{FlightId: id})
	if err != nil {
		return nil, err
	}
	return resp.GetFlight(), nil
}

type CreateInput struct {
	UserID         string
	FlightID       int64
	PassengerName  string
	PassengerEmail string
	SeatCount      int32
}

func (in *CreateInput) validate() error {
	in.UserID = strings.TrimSpace(in.UserID)
	in.PassengerName = strings.TrimSpace(in.PassengerName)
	in.PassengerEmail = strings.TrimSpace(in.PassengerEmail)
	switch {
	case in.UserID == "" || len(in.UserID) > 64:
		return invalid("user_id is required (up to 64 chars)")
	case in.FlightID <= 0:
		return invalid("flight_id must be a positive integer")
	case in.PassengerName == "" || len(in.PassengerName) > 200:
		return invalid("passenger_name is required (up to 200 chars)")
	case in.SeatCount <= 0:
		return invalid("seat_count must be positive")
	}
	addr, err := mail.ParseAddress(in.PassengerEmail)
	if err != nil || addr.Address != in.PassengerEmail || len(in.PassengerEmail) > 254 {
		return invalid("passenger_email is not a valid email address")
	}
	return nil
}

// CreateBooking: GetFlight -> ReserveSeats -> snapshot price -> insert booking.
//
// The booking id is generated up front and used as the idempotency key of
// ReserveSeats, so retries of that call can never reserve seats twice. A booking
// row is written only after seats are reserved; if the write fails, the
// reservation is released, so no partial state is left behind.
func (s *Service) CreateBooking(ctx context.Context, in CreateInput) (domain.Booking, error) {
	if err := in.validate(); err != nil {
		return domain.Booking{}, err
	}

	flight, err := s.GetFlight(ctx, in.FlightID)
	if err != nil {
		return domain.Booking{}, err
	}
	if flight.GetStatus() != flightv1.FlightStatus_FLIGHT_STATUS_SCHEDULED {
		return domain.Booking{}, fmt.Errorf("%w: flight status is %s", domain.ErrFlightNotBookable, flight.GetStatus())
	}
	if flight.GetPriceMinor() > math.MaxInt64/int64(in.SeatCount) {
		return domain.Booking{}, invalid("seat_count is too large")
	}
	total := int64(in.SeatCount) * flight.GetPriceMinor()

	bookingID := uuid.New()
	if _, err := s.flights.ReserveSeats(ctx, &flightv1.ReserveSeatsRequest{
		FlightId: in.FlightID, SeatCount: in.SeatCount, BookingId: bookingID.String(),
	}); err != nil {
		// The call may have succeeded server-side even though we saw a timeout.
		// Release is idempotent, so a best-effort cleanup is always safe.
		if isAmbiguous(err) {
			s.releaseBestEffort(ctx, bookingID)
		}
		return domain.Booking{}, err
	}

	booking, err := s.repo.Create(ctx, domain.Booking{
		ID: bookingID, UserID: in.UserID, FlightID: in.FlightID,
		PassengerName: in.PassengerName, PassengerEmail: in.PassengerEmail,
		SeatCount: in.SeatCount, TotalPriceMinor: total, Status: domain.StatusConfirmed,
	})
	if err != nil {
		slog.Error("failed to save booking after reservation, releasing seats", "booking_id", bookingID, "error", err)
		s.releaseBestEffort(ctx, bookingID)
		return domain.Booking{}, err
	}
	return booking, nil
}

func (s *Service) GetBooking(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	return s.repo.Get(ctx, id)
}

func (s *Service) ListBookings(ctx context.Context, userID string) ([]domain.Booking, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, invalid("user_id is required")
	}
	return s.repo.ListByUser(ctx, userID)
}

// CancelBooking: check CONFIRMED -> ReleaseReservation -> mark CANCELLED.
// If releasing fails the booking stays CONFIRMED and the client may retry.
func (s *Service) CancelBooking(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	b, err := s.repo.Get(ctx, id)
	if err != nil {
		return domain.Booking{}, err
	}
	if b.Status != domain.StatusConfirmed {
		return domain.Booking{}, fmt.Errorf("%w (current: %s)", domain.ErrNotCancellable, b.Status)
	}

	_, err = s.flights.ReleaseReservation(ctx, &flightv1.ReleaseReservationRequest{BookingId: id.String()})
	switch {
	case err == nil:
	case status.Code(err) == codes.NotFound:
		slog.Warn("no reservation found for confirmed booking, cancelling anyway", "booking_id", id)
	default:
		return domain.Booking{}, err
	}
	return s.repo.MarkCancelled(ctx, id)
}

// releaseBestEffort undoes a reservation whose booking was not saved. It must
// not be bound to the request context, which may already be cancelled.
func (s *Service) releaseBestEffort(ctx context.Context, bookingID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := s.flights.ReleaseReservation(ctx, &flightv1.ReleaseReservationRequest{BookingId: bookingID.String()})
	if err != nil && status.Code(err) != codes.NotFound {
		slog.Error("compensating release failed; reservation may be orphaned", "booking_id", bookingID, "error", err)
	}
}

// isAmbiguous reports errors after which we do not know whether the server applied the request.
func isAmbiguous(err error) bool {
	if errors.Is(err, resilience.ErrCircuitOpen) {
		return false // rejected locally, the request never left this process
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	c := status.Code(err)
	return c == codes.DeadlineExceeded || c == codes.Unavailable || c == codes.Unknown
}
