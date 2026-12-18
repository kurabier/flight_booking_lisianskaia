package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	flightv1 "github.com/kurabier/flight_booking_lisianskaia/gen/flight/v1"
	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/cache"
	flightgrpc "github.com/kurabier/flight_booking_lisianskaia/internal/flight/grpc"
	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/repository"
	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/service"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/auth"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/config"
	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/database"
	platformredis "github.com/kurabier/flight_booking_lisianskaia/internal/platform/redis"
	"github.com/kurabier/flight_booking_lisianskaia/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("flight service failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadFlightConfig()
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
	if err := database.Migrate(ctx, pool, migrations.Flight, "flight"); err != nil {
		return err
	}

	rdb := platformredis.NewClient(cfg)
	defer rdb.Close()

	svc := service.New(repository.NewPostgres(pool), cache.NewRedis(rdb, cfg.CacheTTL))

	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		loggingInterceptor,
		auth.ServerInterceptor(cfg.APIKey),
	))
	flightv1.RegisterFlightServiceServer(srv, flightgrpc.NewServer(svc))
	reflection.Register(srv)

	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("flight service listening", "addr", cfg.GRPCAddr, "cache_ttl", cfg.CacheTTL)
		errCh <- srv.Serve(lis)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down")
		done := make(chan struct{})
		go func() { srv.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			srv.Stop()
		}
		return nil
	}
}
