//go:build integration

// Integration tests against a running stack (docker compose up).
//
//	go test -tags integration ./test/integration/ -v
//
// Env: FLIGHT_GRPC_TARGET (default localhost:50051), FLIGHT_API_KEY.
package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func client(t *testing.T) flightv1.FlightServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(env("FLIGHT_GRPC_TARGET", "localhost:50051"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return flightv1.NewFlightServiceClient(conn)
}

func authed(key string) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = cancel // released when the timeout fires; fine for short-lived tests
	return metadata.AppendToOutgoingContext(ctx, "x-api-key", key)
}

func apiKey() string { return env("FLIGHT_API_KEY", "change-me-to-a-long-random-secret") }

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Fatalf("code = %v (%v), want %v", got, err, want)
	}
}

func TestAuthentication(t *testing.T) {
	c := client(t)
	noKey, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := c.GetFlight(noKey, &flightv1.GetFlightRequest{FlightId: 1})
	wantCode(t, err, codes.Unauthenticated)
	_, err = c.GetFlight(authed("wrong"), &flightv1.GetFlightRequest{FlightId: 1})
	wantCode(t, err, codes.Unauthenticated)
	// every method is protected
	_, err = c.SearchFlights(noKey, &flightv1.SearchFlightsRequest{Origin: "SVO", Destination: "LED"})
	wantCode(t, err, codes.Unauthenticated)
	_, err = c.ReserveSeats(noKey, &flightv1.ReserveSeatsRequest{})
	wantCode(t, err, codes.Unauthenticated)
	_, err = c.ReleaseReservation(noKey, &flightv1.ReleaseReservationRequest{})
	wantCode(t, err, codes.Unauthenticated)
	_, err = c.UpdateFlight(noKey, &flightv1.UpdateFlightRequest{})
	wantCode(t, err, codes.Unauthenticated)
}

func firstFlight(t *testing.T, c flightv1.FlightServiceClient) *flightv1.Flight {
	t.Helper()
	d := time.Now().UTC().AddDate(0, 0, 3)
	resp, err := c.SearchFlights(authed(apiKey()), &flightv1.SearchFlightsRequest{
		Origin: "SVO", Destination: "LED", Date: timestamppb.New(d)})
	if err != nil || len(resp.Flights) == 0 {
		t.Fatalf("search: %v (flights=%d)", err, len(resp.GetFlights()))
	}
	return resp.Flights[0]
}

func TestReserveIsIdempotentAndReleaseRestoresSeats(t *testing.T) {
	c := client(t)
	f := firstFlight(t, c)
	booking := uuid.NewString()

	r1, err := c.ReserveSeats(authed(apiKey()), &flightv1.ReserveSeatsRequest{FlightId: f.Id, SeatCount: 2, BookingId: booking})
	if err != nil {
		t.Fatal(err)
	}
	if r1.AlreadyReserved {
		t.Fatal("first call must not be 'already reserved'")
	}
	// retry with the same booking_id: no second reservation, no second decrement
	r2, err := c.ReserveSeats(authed(apiKey()), &flightv1.ReserveSeatsRequest{FlightId: f.Id, SeatCount: 2, BookingId: booking})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.AlreadyReserved || r2.Flight.AvailableSeats != r1.Flight.AvailableSeats {
		t.Fatalf("retry must be a no-op: already=%v seats %d vs %d", r2.AlreadyReserved, r2.Flight.AvailableSeats, r1.Flight.AvailableSeats)
	}
	// same booking_id with different parameters is a conflict
	_, err = c.ReserveSeats(authed(apiKey()), &flightv1.ReserveSeatsRequest{FlightId: f.Id, SeatCount: 3, BookingId: booking})
	wantCode(t, err, codes.AlreadyExists)

	got, _ := c.GetFlight(authed(apiKey()), &flightv1.GetFlightRequest{FlightId: f.Id})
	if got.Flight.AvailableSeats != f.AvailableSeats-2 {
		t.Fatalf("available = %d, want %d", got.Flight.AvailableSeats, f.AvailableSeats-2)
	}

	rel, err := c.ReleaseReservation(authed(apiKey()), &flightv1.ReleaseReservationRequest{BookingId: booking})
	if err != nil || rel.Reservation.Status != flightv1.ReservationStatus_RESERVATION_STATUS_RELEASED {
		t.Fatalf("release: %v %v", err, rel)
	}
	rel2, err := c.ReleaseReservation(authed(apiKey()), &flightv1.ReleaseReservationRequest{BookingId: booking})
	if err != nil || !rel2.AlreadyReleased {
		t.Fatalf("second release must succeed as no-op: %v %v", err, rel2)
	}
	got, _ = c.GetFlight(authed(apiKey()), &flightv1.GetFlightRequest{FlightId: f.Id})
	if got.Flight.AvailableSeats != f.AvailableSeats {
		t.Fatalf("available = %d, want %d (seats returned exactly once)", got.Flight.AvailableSeats, f.AvailableSeats)
	}
}

func TestErrorCodes(t *testing.T) {
	c := client(t)
	ctx := func() context.Context { return authed(apiKey()) }

	_, err := c.GetFlight(ctx(), &flightv1.GetFlightRequest{FlightId: 99999999})
	wantCode(t, err, codes.NotFound)
	_, err = c.GetFlight(ctx(), &flightv1.GetFlightRequest{FlightId: 0})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.ReserveSeats(ctx(), &flightv1.ReserveSeatsRequest{FlightId: 1, SeatCount: 0, BookingId: uuid.NewString()})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.ReserveSeats(ctx(), &flightv1.ReserveSeatsRequest{FlightId: 1, SeatCount: 1, BookingId: "not-a-uuid"})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.ReserveSeats(ctx(), &flightv1.ReserveSeatsRequest{FlightId: 99999999, SeatCount: 1, BookingId: uuid.NewString()})
	wantCode(t, err, codes.NotFound)
	_, err = c.ReleaseReservation(ctx(), &flightv1.ReleaseReservationRequest{BookingId: uuid.NewString()})
	wantCode(t, err, codes.NotFound)
	_, err = c.SearchFlights(ctx(), &flightv1.SearchFlightsRequest{Origin: "svo", Destination: "LED"})
	wantCode(t, err, codes.InvalidArgument)

	f := firstFlight(t, c)
	_, err = c.ReserveSeats(ctx(), &flightv1.ReserveSeatsRequest{FlightId: f.Id, SeatCount: f.TotalSeats + 1, BookingId: uuid.NewString()})
	wantCode(t, err, codes.ResourceExhausted)
}

func TestUpdateFlightInvalidatesCache(t *testing.T) {
	c := client(t)
	f := firstFlight(t, c)
	// warm the cache, then change the price and make sure no stale value is served
	if _, err := c.GetFlight(authed(apiKey()), &flightv1.GetFlightRequest{FlightId: f.Id}); err != nil {
		t.Fatal(err)
	}
	newPrice := f.PriceMinor + 100
	if _, err := c.UpdateFlight(authed(apiKey()), &flightv1.UpdateFlightRequest{FlightId: f.Id, PriceMinor: &newPrice}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.UpdateFlight(authed(apiKey()), &flightv1.UpdateFlightRequest{FlightId: f.Id, PriceMinor: &f.PriceMinor})
	})
	got, err := c.GetFlight(authed(apiKey()), &flightv1.GetFlightRequest{FlightId: f.Id})
	if err != nil || got.Flight.PriceMinor != newPrice {
		t.Fatalf("GetFlight returned stale data: %v %v", err, got)
	}
	res, err := c.SearchFlights(authed(apiKey()), &flightv1.SearchFlightsRequest{
		Origin: f.Origin, Destination: f.Destination, Date: f.DepartureTime})
	if err != nil {
		t.Fatal(err)
	}
	for _, sf := range res.Flights {
		if sf.Id == f.Id && sf.PriceMinor != newPrice {
			t.Fatalf("SearchFlights returned stale price %d", sf.PriceMinor)
		}
	}
}
