// Package handler exposes the Booking Service REST API.
package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/domain"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/service"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/resilience"
)

type Handler struct{ svc *service.Service }

func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /flights", h.searchFlights)
	mux.HandleFunc("GET /flights/{id}", h.getFlight)
	mux.HandleFunc("POST /bookings", h.createBooking)
	mux.HandleFunc("GET /bookings", h.listBookings)
	mux.HandleFunc("GET /bookings/{id}", h.getBooking)
	mux.HandleFunc("POST /bookings/{id}/cancel", h.cancelBooking)
	return logRequests(mux)
}

// ---- JSON views ----

type flightJSON struct {
	ID             int64     `json:"id"`
	FlightNumber   string    `json:"flight_number"`
	AirlineCode    string    `json:"airline_code"`
	AirlineName    string    `json:"airline_name"`
	Origin         string    `json:"origin"`
	Destination    string    `json:"destination"`
	DepartureTime  time.Time `json:"departure_time"`
	ArrivalTime    time.Time `json:"arrival_time"`
	TotalSeats     int32     `json:"total_seats"`
	AvailableSeats int32     `json:"available_seats"`
	PriceMinor     int64     `json:"price_minor"` // kopecks (RUB) per seat
	Status         string    `json:"status"`
}

func flightView(f *flightv1.Flight) flightJSON {
	return flightJSON{
		ID: f.GetId(), FlightNumber: f.GetFlightNumber(), AirlineCode: f.GetAirlineCode(),
		AirlineName: f.GetAirlineName(), Origin: f.GetOrigin(), Destination: f.GetDestination(),
		DepartureTime: f.GetDepartureTime().AsTime(), ArrivalTime: f.GetArrivalTime().AsTime(),
		TotalSeats: f.GetTotalSeats(), AvailableSeats: f.GetAvailableSeats(), PriceMinor: f.GetPriceMinor(),
		Status: trimEnumPrefix(f.GetStatus().String()),
	}
}

func trimEnumPrefix(s string) string { return strings.TrimPrefix(s, "FLIGHT_STATUS_") }

type bookingJSON struct {
	ID              string    `json:"id"`
	UserID          string    `json:"user_id"`
	FlightID        int64     `json:"flight_id"`
	PassengerName   string    `json:"passenger_name"`
	PassengerEmail  string    `json:"passenger_email"`
	SeatCount       int32     `json:"seat_count"`
	TotalPriceMinor int64     `json:"total_price_minor"` // kopecks (RUB)
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func bookingView(b domain.Booking) bookingJSON {
	return bookingJSON{
		ID: b.ID.String(), UserID: b.UserID, FlightID: b.FlightID, PassengerName: b.PassengerName,
		PassengerEmail: b.PassengerEmail, SeatCount: b.SeatCount, TotalPriceMinor: b.TotalPriceMinor,
		Status: string(b.Status), CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
	}
}

// ---- handlers ----

func (h *Handler) searchFlights(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var date *time.Time
	if raw := q.Get("date"); raw != "" {
		d, err := time.Parse("2006-01-02", raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "date must be in YYYY-MM-DD format")
			return
		}
		date = &d
	}
	flights, err := h.svc.SearchFlights(r.Context(), q.Get("origin"), q.Get("destination"), date)
	if err != nil {
		handleError(w, r, err)
		return
	}
	out := make([]flightJSON, 0, len(flights))
	for _, f := range flights {
		out = append(out, flightView(f))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) getFlight(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "flight id must be an integer")
		return
	}
	f, err := h.svc.GetFlight(r.Context(), id)
	if err != nil {
		handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, flightView(f))
}

type createBookingRequest struct {
	UserID         string `json:"user_id"`
	FlightID       int64  `json:"flight_id"`
	PassengerName  string `json:"passenger_name"`
	PassengerEmail string `json:"passenger_email"`
	SeatCount      int32  `json:"seat_count"`
}

func (h *Handler) createBooking(w http.ResponseWriter, r *http.Request) {
	var req createBookingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body: "+err.Error())
		return
	}
	b, err := h.svc.CreateBooking(r.Context(), service.CreateInput{
		UserID: req.UserID, FlightID: req.FlightID, PassengerName: req.PassengerName,
		PassengerEmail: req.PassengerEmail, SeatCount: req.SeatCount,
	})
	if err != nil {
		handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, bookingView(b))
}

func (h *Handler) getBooking(w http.ResponseWriter, r *http.Request) {
	id, ok := parseBookingID(w, r)
	if !ok {
		return
	}
	b, err := h.svc.GetBooking(r.Context(), id)
	if err != nil {
		handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bookingView(b))
}

func (h *Handler) listBookings(w http.ResponseWriter, r *http.Request) {
	bookings, err := h.svc.ListBookings(r.Context(), r.URL.Query().Get("user_id"))
	if err != nil {
		handleError(w, r, err)
		return
	}
	out := make([]bookingJSON, 0, len(bookings))
	for _, b := range bookings {
		out = append(out, bookingView(b))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) cancelBooking(w http.ResponseWriter, r *http.Request) {
	id, ok := parseBookingID(w, r)
	if !ok {
		return
	}
	b, err := h.svc.CancelBooking(r.Context(), id)
	if err != nil {
		handleError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bookingView(b))
}

func parseBookingID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "booking id must be a UUID")
		return uuid.Nil, false
	}
	return id, true
}

// ---- errors ----

// handleError maps domain and gRPC errors to HTTP statuses.
func handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrValidation):
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	case errors.Is(err, domain.ErrBookingNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	case errors.Is(err, domain.ErrNotCancellable), errors.Is(err, domain.ErrFlightNotBookable):
		writeError(w, http.StatusConflict, "CONFLICT", err.Error())
		return
	case errors.Is(err, resilience.ErrCircuitOpen):
		w.Header().Set("Retry-After", "15")
		writeError(w, http.StatusServiceUnavailable, "FLIGHT_SERVICE_UNAVAILABLE",
			"flight service is temporarily unavailable (circuit breaker is open), try again later")
		return
	case r.Context().Err() != nil:
		return // the client went away; nobody to answer
	}

	st, ok := status.FromError(err)
	if !ok {
		slog.Error("unexpected error", "path", r.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "internal error")
		return
	}
	switch st.Code() {
	case codes.InvalidArgument:
		writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", st.Message())
	case codes.NotFound:
		writeError(w, http.StatusNotFound, "NOT_FOUND", st.Message())
	case codes.ResourceExhausted:
		writeError(w, http.StatusConflict, "NOT_ENOUGH_SEATS", st.Message())
	case codes.FailedPrecondition, codes.AlreadyExists:
		writeError(w, http.StatusConflict, "CONFLICT", st.Message())
	case codes.Unavailable:
		writeError(w, http.StatusServiceUnavailable, "FLIGHT_SERVICE_UNAVAILABLE", "flight service is unavailable, try again later")
	case codes.DeadlineExceeded:
		writeError(w, http.StatusGatewayTimeout, "FLIGHT_SERVICE_TIMEOUT", "flight service did not respond in time")
	default:
		// Includes UNAUTHENTICATED (our own misconfiguration): not the client's fault.
		slog.Error("downstream error", "path", r.URL.Path, "code", st.Code().String(), "message", st.Message())
		writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "flight service returned an unexpected error")
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("write response failed", "error", err)
	}
}

func writeError(w http.ResponseWriter, httpCode int, code, message string) {
	writeJSON(w, httpCode, map[string]string{"code": code, "error": message})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) { s.code = code; s.ResponseWriter.WriteHeader(code) }

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		slog.Info("http request", "method", r.Method, "path", r.URL.RequestURI(), "status", rec.code, "duration", time.Since(start))
	})
}
