package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/domain"
)

type fakeFlights struct {
	flightv1.FlightServiceClient // unimplemented methods panic: tests must not call them
	flight                       *flightv1.Flight
	getErr, reserveErr, relErr   error
	reserved                     []*flightv1.ReserveSeatsRequest
	released                     []string
}

func (f *fakeFlights) GetFlight(ctx context.Context, in *flightv1.GetFlightRequest, _ ...grpc.CallOption) (*flightv1.GetFlightResponse, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &flightv1.GetFlightResponse{Flight: f.flight}, nil
}

func (f *fakeFlights) ReserveSeats(ctx context.Context, in *flightv1.ReserveSeatsRequest, _ ...grpc.CallOption) (*flightv1.ReserveSeatsResponse, error) {
	f.reserved = append(f.reserved, in)
	if f.reserveErr != nil {
		return nil, f.reserveErr
	}
	return &flightv1.ReserveSeatsResponse{}, nil
}

func (f *fakeFlights) ReleaseReservation(ctx context.Context, in *flightv1.ReleaseReservationRequest, _ ...grpc.CallOption) (*flightv1.ReleaseReservationResponse, error) {
	f.released = append(f.released, in.BookingId)
	if f.relErr != nil {
		return nil, f.relErr
	}
	return &flightv1.ReleaseReservationResponse{}, nil
}

type fakeRepo struct {
	items     map[uuid.UUID]domain.Booking
	createErr error
}

func newRepo() *fakeRepo { return &fakeRepo{items: map[uuid.UUID]domain.Booking{}} }

func (r *fakeRepo) Create(ctx context.Context, b domain.Booking) (domain.Booking, error) {
	if r.createErr != nil {
		return domain.Booking{}, r.createErr
	}
	r.items[b.ID] = b
	return b, nil
}
func (r *fakeRepo) Get(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	b, ok := r.items[id]
	if !ok {
		return domain.Booking{}, domain.ErrBookingNotFound
	}
	return b, nil
}
func (r *fakeRepo) ListByUser(ctx context.Context, u string) ([]domain.Booking, error) {
	return nil, nil
}
func (r *fakeRepo) MarkCancelled(ctx context.Context, id uuid.UUID) (domain.Booking, error) {
	b := r.items[id]
	b.Status = domain.StatusCancelled
	r.items[id] = b
	return b, nil
}

func scheduled() *flightv1.Flight {
	return &flightv1.Flight{Id: 7, PriceMinor: 650000, Status: flightv1.FlightStatus_FLIGHT_STATUS_SCHEDULED}
}

func validInput() CreateInput {
	return CreateInput{UserID: "u1", FlightID: 7, PassengerName: "Ivan", PassengerEmail: "ivan@example.com", SeatCount: 3}
}

func TestCreateBookingSnapshotsPriceAndUsesBookingIDAsIdempotencyKey(t *testing.T) {
	fl, repo := &fakeFlights{flight: scheduled()}, newRepo()
	b, err := New(repo, fl).CreateBooking(context.Background(), validInput())
	if err != nil {
		t.Fatal(err)
	}
	if b.TotalPriceMinor != 3*650000 || b.Status != domain.StatusConfirmed {
		t.Fatalf("booking = %+v", b)
	}
	if len(fl.reserved) != 1 || fl.reserved[0].BookingId != b.ID.String() || fl.reserved[0].SeatCount != 3 {
		t.Fatalf("reserve request = %+v", fl.reserved)
	}
}

func TestCreateBookingDoesNotSaveWhenReserveFails(t *testing.T) {
	fl, repo := &fakeFlights{flight: scheduled(), reserveErr: status.Error(codes.ResourceExhausted, "no seats")}, newRepo()
	_, err := New(repo, fl).CreateBooking(context.Background(), validInput())
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("err = %v", err)
	}
	if len(repo.items) != 0 {
		t.Fatal("booking must not be created")
	}
	if len(fl.released) != 0 {
		t.Fatal("a definite business error needs no compensation")
	}
}

func TestCreateBookingCompensatesOnAmbiguousReserveFailure(t *testing.T) {
	fl := &fakeFlights{flight: scheduled(), reserveErr: status.Error(codes.DeadlineExceeded, "timeout")}
	_, err := New(newRepo(), fl).CreateBooking(context.Background(), validInput())
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("err = %v", err)
	}
	if len(fl.released) != 1 || fl.released[0] != fl.reserved[0].BookingId {
		t.Fatalf("expected a compensating release of %v, got %v", fl.reserved[0].BookingId, fl.released)
	}
}

func TestCreateBookingReleasesSeatsWhenSaveFails(t *testing.T) {
	fl, repo := &fakeFlights{flight: scheduled()}, newRepo()
	repo.createErr = errors.New("db down")
	if _, err := New(repo, fl).CreateBooking(context.Background(), validInput()); err == nil {
		t.Fatal("expected error")
	}
	if len(fl.released) != 1 {
		t.Fatalf("released = %v, want exactly one compensation", fl.released)
	}
}

func TestCreateBookingFlightErrorsAndValidation(t *testing.T) {
	fl := &fakeFlights{getErr: status.Error(codes.NotFound, "flight not found")}
	if _, err := New(newRepo(), fl).CreateBooking(context.Background(), validInput()); status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v", err)
	}
	if len(fl.reserved) != 0 {
		t.Fatal("must not reserve for an unknown flight")
	}

	cancelled := scheduled()
	cancelled.Status = flightv1.FlightStatus_FLIGHT_STATUS_CANCELLED
	fl = &fakeFlights{flight: cancelled}
	if _, err := New(newRepo(), fl).CreateBooking(context.Background(), validInput()); !errors.Is(err, domain.ErrFlightNotBookable) {
		t.Fatalf("err = %v", err)
	}

	for name, mutate := range map[string]func(*CreateInput){
		"no user":    func(in *CreateInput) { in.UserID = " " },
		"zero seats": func(in *CreateInput) { in.SeatCount = 0 },
		"bad email":  func(in *CreateInput) { in.PassengerEmail = "x" },
		"no name":    func(in *CreateInput) { in.PassengerName = "" },
		"bad flight": func(in *CreateInput) { in.FlightID = 0 },
	} {
		in := validInput()
		mutate(&in)
		if _, err := New(newRepo(), &fakeFlights{flight: scheduled()}).CreateBooking(context.Background(), in); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want validation error", name, err)
		}
	}
}

func TestCancelBooking(t *testing.T) {
	repo := newRepo()
	id := uuid.New()
	repo.items[id] = domain.Booking{ID: id, Status: domain.StatusConfirmed}

	// release fails -> stays CONFIRMED
	fl := &fakeFlights{relErr: status.Error(codes.Unavailable, "down")}
	if _, err := New(repo, fl).CancelBooking(context.Background(), id); status.Code(err) != codes.Unavailable {
		t.Fatalf("err = %v", err)
	}
	if repo.items[id].Status != domain.StatusConfirmed {
		t.Fatal("booking must stay CONFIRMED when seats could not be released")
	}

	// success
	fl = &fakeFlights{}
	b, err := New(repo, fl).CancelBooking(context.Background(), id)
	if err != nil || b.Status != domain.StatusCancelled || len(fl.released) != 1 {
		t.Fatalf("b=%+v err=%v released=%v", b, err, fl.released)
	}

	// already cancelled -> conflict, no release call
	fl = &fakeFlights{}
	if _, err := New(repo, fl).CancelBooking(context.Background(), id); !errors.Is(err, domain.ErrNotCancellable) || len(fl.released) != 0 {
		t.Fatalf("err = %v released=%v", err, fl.released)
	}
}
