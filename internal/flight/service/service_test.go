package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/domain"
)

type fakeCache struct {
	flights     map[int64]domain.Flight
	searches    map[string][]domain.Flight
	invalidated []int64
}

func newCache() *fakeCache {
	return &fakeCache{flights: map[int64]domain.Flight{}, searches: map[string][]domain.Flight{}}
}
func (c *fakeCache) GetFlight(_ context.Context, id int64) (domain.Flight, bool) {
	f, ok := c.flights[id]
	return f, ok
}
func (c *fakeCache) SetFlight(_ context.Context, f domain.Flight) { c.flights[f.ID] = f }
func (c *fakeCache) GetSearch(_ context.Context, o, d string, _ *time.Time) ([]domain.Flight, bool) {
	r, ok := c.searches[o+d]
	return r, ok
}
func (c *fakeCache) SetSearch(_ context.Context, o, d string, _ *time.Time, f []domain.Flight) {
	c.searches[o+d] = f
}
func (c *fakeCache) InvalidateFlight(_ context.Context, f domain.Flight) {
	delete(c.flights, f.ID)
	delete(c.searches, f.Origin+f.Destination)
	c.invalidated = append(c.invalidated, f.ID)
}

type fakeRepo struct {
	domain.Repository
	flight         domain.Flight
	getCalls       int
	searchCalls    int
	alreadyReserve bool
}

func (r *fakeRepo) GetFlight(context.Context, int64) (domain.Flight, error) {
	r.getCalls++
	return r.flight, nil
}
func (r *fakeRepo) SearchFlights(context.Context, string, string, *time.Time) ([]domain.Flight, error) {
	r.searchCalls++
	return []domain.Flight{r.flight}, nil
}
func (r *fakeRepo) ReserveSeats(context.Context, int64, uuid.UUID, int32) (domain.ReserveResult, error) {
	return domain.ReserveResult{Flight: r.flight, AlreadyReserved: r.alreadyReserve}, nil
}

func TestGetFlightIsCacheAside(t *testing.T) {
	repo := &fakeRepo{flight: domain.Flight{ID: 1, Origin: "SVO", Destination: "LED"}}
	svc := New(repo, newCache())
	for i := 0; i < 3; i++ {
		if _, err := svc.GetFlight(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
	}
	if repo.getCalls != 1 {
		t.Fatalf("DB hit %d times, want 1 (rest served from cache)", repo.getCalls)
	}
}

func TestSearchIsCacheAsideAndValidated(t *testing.T) {
	repo := &fakeRepo{flight: domain.Flight{ID: 1, Origin: "SVO", Destination: "LED"}}
	svc := New(repo, newCache())
	for i := 0; i < 2; i++ {
		if _, err := svc.SearchFlights(context.Background(), "SVO", "LED", nil); err != nil {
			t.Fatal(err)
		}
	}
	if repo.searchCalls != 1 {
		t.Fatalf("DB search %d times, want 1", repo.searchCalls)
	}
	for _, c := range [][2]string{{"svo", "LED"}, {"SVO", ""}, {"SVO", "SVO"}} {
		if _, err := svc.SearchFlights(context.Background(), c[0], c[1], nil); err == nil {
			t.Errorf("%v: expected validation error", c)
		}
	}
}

func TestReserveInvalidatesCacheOnlyForNewReservations(t *testing.T) {
	cache := newCache()
	repo := &fakeRepo{flight: domain.Flight{ID: 1, Origin: "SVO", Destination: "LED"}}
	svc := New(repo, cache)
	booking := uuid.NewString()

	_, _ = svc.GetFlight(context.Background(), 1) // warm
	if _, err := svc.ReserveSeats(context.Background(), 1, booking, 2); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.flights[1]; ok || len(cache.invalidated) != 1 {
		t.Fatal("reserve must invalidate the flight entry")
	}

	repo.alreadyReserve = true // idempotent replay changes nothing
	if _, err := svc.ReserveSeats(context.Background(), 1, booking, 2); err != nil {
		t.Fatal(err)
	}
	if len(cache.invalidated) != 1 {
		t.Fatal("an idempotent replay must not invalidate")
	}
}

func TestReserveRejectsBadInput(t *testing.T) {
	svc := New(&fakeRepo{}, newCache())
	if _, err := svc.ReserveSeats(context.Background(), 1, "nope", 1); err == nil {
		t.Error("bad booking_id accepted")
	}
	if _, err := svc.ReserveSeats(context.Background(), 1, uuid.NewString(), 0); err == nil {
		t.Error("zero seats accepted")
	}
	if _, err := svc.UpdateFlight(context.Background(), 1, nil, nil); err == nil {
		t.Error("empty update accepted")
	}
}
