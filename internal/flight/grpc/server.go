// Package grpc exposes the Flight Service over gRPC.
package grpc

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/domain"
	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/service"
)

type Server struct {
	flightv1.UnimplementedFlightServiceServer
	svc *service.Service
}

func NewServer(svc *service.Service) *Server { return &Server{svc: svc} }

func (s *Server) SearchFlights(ctx context.Context, req *flightv1.SearchFlightsRequest) (*flightv1.SearchFlightsResponse, error) {
	var date *time.Time
	if req.GetDate() != nil {
		if err := req.GetDate().CheckValid(); err != nil {
			return nil, status.Error(codes.InvalidArgument, "date is not a valid timestamp")
		}
		d := req.GetDate().AsTime()
		date = &d
	}
	flights, err := s.svc.SearchFlights(ctx, req.GetOrigin(), req.GetDestination(), date)
	if err != nil {
		return nil, toStatus(err)
	}
	resp := &flightv1.SearchFlightsResponse{Flights: make([]*flightv1.Flight, 0, len(flights))}
	for _, f := range flights {
		resp.Flights = append(resp.Flights, flightToProto(f))
	}
	return resp, nil
}

func (s *Server) GetFlight(ctx context.Context, req *flightv1.GetFlightRequest) (*flightv1.GetFlightResponse, error) {
	f, err := s.svc.GetFlight(ctx, req.GetFlightId())
	if err != nil {
		return nil, toStatus(err)
	}
	return &flightv1.GetFlightResponse{Flight: flightToProto(f)}, nil
}

func (s *Server) ReserveSeats(ctx context.Context, req *flightv1.ReserveSeatsRequest) (*flightv1.ReserveSeatsResponse, error) {
	res, err := s.svc.ReserveSeats(ctx, req.GetFlightId(), req.GetBookingId(), req.GetSeatCount())
	if err != nil {
		return nil, toStatus(err)
	}
	return &flightv1.ReserveSeatsResponse{
		Reservation:     reservationToProto(res.Reservation),
		Flight:          flightToProto(res.Flight),
		AlreadyReserved: res.AlreadyReserved,
	}, nil
}

func (s *Server) ReleaseReservation(ctx context.Context, req *flightv1.ReleaseReservationRequest) (*flightv1.ReleaseReservationResponse, error) {
	res, err := s.svc.ReleaseReservation(ctx, req.GetBookingId())
	if err != nil {
		return nil, toStatus(err)
	}
	return &flightv1.ReleaseReservationResponse{
		Reservation:     reservationToProto(res.Reservation),
		AlreadyReleased: res.AlreadyReleased,
	}, nil
}

func (s *Server) UpdateFlight(ctx context.Context, req *flightv1.UpdateFlightRequest) (*flightv1.UpdateFlightResponse, error) {
	var st *domain.FlightStatus
	if req.Status != nil {
		v, ok := flightStatusFromProto(req.GetStatus())
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "unknown flight status")
		}
		st = &v
	}
	f, err := s.svc.UpdateFlight(ctx, req.GetFlightId(), req.PriceMinor, st)
	if err != nil {
		return nil, toStatus(err)
	}
	return &flightv1.UpdateFlightResponse{Flight: flightToProto(f)}, nil
}

// toStatus maps business errors to gRPC status codes.
func toStatus(err error) error {
	code := codes.Internal
	switch {
	case errors.Is(err, domain.ErrInvalidArgument):
		code = codes.InvalidArgument
	case errors.Is(err, domain.ErrFlightNotFound), errors.Is(err, domain.ErrReservationNotFound):
		code = codes.NotFound
	case errors.Is(err, domain.ErrNotEnoughSeats):
		code = codes.ResourceExhausted
	case errors.Is(err, domain.ErrFlightNotBookable), errors.Is(err, domain.ErrReservationInactive),
		errors.Is(err, domain.ErrInvalidTransition):
		code = codes.FailedPrecondition
	case errors.Is(err, domain.ErrReservationConflict):
		code = codes.AlreadyExists
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	}
	if code == codes.Internal {
		// Do not leak DB details to callers.
		slog.Error("internal error", "error", err)
		return status.Error(codes.Internal, "internal error")
	}
	return status.Error(code, err.Error())
}

func flightToProto(f domain.Flight) *flightv1.Flight {
	return &flightv1.Flight{
		Id:             f.ID,
		FlightNumber:   f.FlightNumber,
		AirlineCode:    f.AirlineCode,
		AirlineName:    f.AirlineName,
		Origin:         f.Origin,
		Destination:    f.Destination,
		DepartureTime:  timestamppb.New(f.DepartureTime),
		ArrivalTime:    timestamppb.New(f.ArrivalTime),
		TotalSeats:     f.TotalSeats,
		AvailableSeats: f.AvailableSeats,
		PriceMinor:     f.PriceMinor,
		Status:         flightStatusToProto(f.Status),
	}
}

func reservationToProto(r domain.Reservation) *flightv1.SeatReservation {
	return &flightv1.SeatReservation{
		BookingId: r.BookingID.String(),
		FlightId:  r.FlightID,
		SeatCount: r.SeatCount,
		Status:    reservationStatusToProto(r.Status),
		CreatedAt: timestamppb.New(r.CreatedAt),
		UpdatedAt: timestamppb.New(r.UpdatedAt),
	}
}

func flightStatusToProto(s domain.FlightStatus) flightv1.FlightStatus {
	switch s {
	case domain.FlightScheduled:
		return flightv1.FlightStatus_FLIGHT_STATUS_SCHEDULED
	case domain.FlightDeparted:
		return flightv1.FlightStatus_FLIGHT_STATUS_DEPARTED
	case domain.FlightCancelled:
		return flightv1.FlightStatus_FLIGHT_STATUS_CANCELLED
	case domain.FlightCompleted:
		return flightv1.FlightStatus_FLIGHT_STATUS_COMPLETED
	}
	return flightv1.FlightStatus_FLIGHT_STATUS_UNSPECIFIED
}

func flightStatusFromProto(s flightv1.FlightStatus) (domain.FlightStatus, bool) {
	switch s {
	case flightv1.FlightStatus_FLIGHT_STATUS_SCHEDULED:
		return domain.FlightScheduled, true
	case flightv1.FlightStatus_FLIGHT_STATUS_DEPARTED:
		return domain.FlightDeparted, true
	case flightv1.FlightStatus_FLIGHT_STATUS_CANCELLED:
		return domain.FlightCancelled, true
	case flightv1.FlightStatus_FLIGHT_STATUS_COMPLETED:
		return domain.FlightCompleted, true
	}
	return "", false
}

func reservationStatusToProto(s domain.ReservationStatus) flightv1.ReservationStatus {
	switch s {
	case domain.ReservationActive:
		return flightv1.ReservationStatus_RESERVATION_STATUS_ACTIVE
	case domain.ReservationReleased:
		return flightv1.ReservationStatus_RESERVATION_STATUS_RELEASED
	case domain.ReservationExpired:
		return flightv1.ReservationStatus_RESERVATION_STATUS_EXPIRED
	}
	return flightv1.ReservationStatus_RESERVATION_STATUS_UNSPECIFIED
}
