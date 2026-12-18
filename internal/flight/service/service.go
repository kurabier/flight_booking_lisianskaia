// Package service holds Flight Service business logic: validation, cache-aside
// reads and cache invalidation after mutations.
package service

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"

	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/domain"
)

// Cache is the caching contract the service needs (implemented by cache.Redis).
type Cache interface {
	GetFlight(ctx context.Context, id int64) (domain.Flight, bool)
	SetFlight(ctx context.Context, f domain.Flight)
	GetSearch(ctx context.Context, origin, destination string, date *time.Time) ([]domain.Flight, bool)
	SetSearch(ctx context.Context, origin, destination string, date *time.Time, flights []domain.Flight)
	InvalidateFlight(ctx context.Context, f domain.Flight)
}

type Service struct {
	repo  domain.Repository
	cache Cache
}

func New(repo domain.Repository, cache Cache) *Service {
	return &Service{repo: repo, cache: cache}
}

var iataRe = regexp.MustCompile(`^[A-Z]{3}$`)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidArgument, fmt.Sprintf(format, args...))
}

// GetFlight is cache-aside: cache -> (miss) DB -> write to cache with TTL.
func (s *Service) GetFlight(ctx context.Context, id int64) (domain.Flight, error) {
	if id <= 0 {
		return domain.Flight{}, invalid("flight_id must be positive")
	}
	if f, ok := s.cache.GetFlight(ctx, id); ok {
		return f, nil
	}
	f, err := s.repo.GetFlight(ctx, id)
	if err != nil {
		return domain.Flight{}, err
	}
	s.cache.SetFlight(ctx, f)
	return f, nil
}

// SearchFlights is cache-aside as well. date (if not nil) is normalized to a UTC calendar date.
func (s *Service) SearchFlights(ctx context.Context, origin, destination string, date *time.Time) ([]domain.Flight, error) {
	if !iataRe.MatchString(origin) {
		return nil, invalid("origin must be a 3-letter uppercase IATA code")
	}
	if !iataRe.MatchString(destination) {
		return nil, invalid("destination must be a 3-letter uppercase IATA code")
	}
	if origin == destination {
		return nil, invalid("origin and destination must differ")
	}
	if date != nil {
		d := date.UTC()
		d = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		date = &d
	}

	if flights, ok := s.cache.GetSearch(ctx, origin, destination, date); ok {
		return flights, nil
	}
	flights, err := s.repo.SearchFlights(ctx, origin, destination, date)
	if err != nil {
		return nil, err
	}
	s.cache.SetSearch(ctx, origin, destination, date, flights)
	return flights, nil
}

func (s *Service) ReserveSeats(ctx context.Context, flightID int64, bookingID string, seatCount int32) (domain.ReserveResult, error) {
	if flightID <= 0 {
		return domain.ReserveResult{}, invalid("flight_id must be positive")
	}
	if seatCount <= 0 {
		return domain.ReserveResult{}, invalid("seat_count must be positive")
	}
	id, err := uuid.Parse(bookingID)
	if err != nil {
		return domain.ReserveResult{}, invalid("booking_id must be a UUID")
	}
	res, err := s.repo.ReserveSeats(ctx, flightID, id, seatCount)
	if err != nil {
		return domain.ReserveResult{}, err
	}
	if !res.AlreadyReserved {
		// Invalidate after the commit: readers can no longer see stale seat counts.
		s.cache.InvalidateFlight(ctx, res.Flight)
	}
	return res, nil
}

func (s *Service) ReleaseReservation(ctx context.Context, bookingID string) (domain.ReleaseResult, error) {
	id, err := uuid.Parse(bookingID)
	if err != nil {
		return domain.ReleaseResult{}, invalid("booking_id must be a UUID")
	}
	res, err := s.repo.ReleaseReservation(ctx, id)
	if err != nil {
		return domain.ReleaseResult{}, err
	}
	if !res.AlreadyReleased {
		s.cache.InvalidateFlight(ctx, res.Flight)
	}
	return res, nil
}

func (s *Service) UpdateFlight(ctx context.Context, id int64, price *int64, status *domain.FlightStatus) (domain.Flight, error) {
	if id <= 0 {
		return domain.Flight{}, invalid("flight_id must be positive")
	}
	if price == nil && status == nil {
		return domain.Flight{}, invalid("nothing to update: set price_minor and/or status")
	}
	if price != nil && *price <= 0 {
		return domain.Flight{}, invalid("price_minor must be positive")
	}
	if status != nil && !status.Valid() {
		return domain.Flight{}, invalid("unknown flight status %q", *status)
	}
	f, err := s.repo.UpdateFlight(ctx, id, price, status)
	if err != nil {
		return domain.Flight{}, err
	}
	s.cache.InvalidateFlight(ctx, f)
	return f, nil
}
