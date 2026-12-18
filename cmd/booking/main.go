package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/handler"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/repository"
	"github.com/kurabier/flight_booking_lisianskaia/internal/booking/service"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/auth"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/config"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/database"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/resilience"
	"github.com/kurabier/flight_booking_lisianskaia/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("booking service failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadBookingConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := database.Migrate(ctx, pool, migrations.Booking, "booking"); err != nil {
		return err
	}

	breaker := resilience.NewBreaker("flight-service", resilience.BreakerConfig{
		FailureThreshold: cfg.CBFailureThreshold,
		WindowSize:       cfg.CBWindowSize,
		OpenTimeout:      cfg.CBOpenTimeout,
	})
	// Interceptor order (outermost first): the circuit breaker sees one result per
	// logical call (after retries) and short-circuits everything while OPEN;
	// retry wraps each attempt with a timeout; auth adds the API key.
	conn, err := grpc.NewClient(cfg.FlightAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{
			// Fast reconnects, so the service is reachable soon after Flight Service recovers.
			Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 2 * time.Second},
			MinConnectTimeout: 2 * time.Second,
		}),
		grpc.WithChainUnaryInterceptor(
			breaker.Interceptor(),
			resilience.RetryInterceptor(resilience.RetryConfig{
				MaxAttempts:    cfg.RetryMaxAttempts,
				BaseBackoff:    cfg.RetryBaseBackoff,
				AttemptTimeout: cfg.CallTimeout,
			}),
			auth.ClientInterceptor(cfg.APIKey),
		),
	)
	if err != nil {
		return err
	}
	defer conn.Close()

	svc := service.New(repository.NewPostgres(pool), flightv1.NewFlightServiceClient(conn))
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler.New(svc).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("booking service listening", "addr", cfg.HTTPAddr, "flight_target", cfg.FlightAddr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		slog.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
