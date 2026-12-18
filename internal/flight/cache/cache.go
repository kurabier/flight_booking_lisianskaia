// Package cache implements Redis caching for Flight Service.
//
// Keys:
//
//	flight:{id}                              — one flight
//	search:{origin}:{destination}:{date|any} — search result
//
// Every key is written with a TTL; nothing is cached forever. Redis failures are
// never fatal: they are logged and treated as a cache miss, so the service keeps
// working from PostgreSQL.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/kurabier/flight_booking_lisianskaia/internal/flight/domain"
)

const anyDate = "any"

type Redis struct {
	rdb redis.UniversalClient
	ttl time.Duration
}

func NewRedis(rdb redis.UniversalClient, ttl time.Duration) *Redis {
	return &Redis{rdb: rdb, ttl: ttl}
}

func FlightKey(id int64) string { return fmt.Sprintf("flight:%d", id) }

// SearchKey builds the search key; date is a UTC calendar date or nil for "any date".
func SearchKey(origin, destination string, date *time.Time) string {
	d := anyDate
	if date != nil {
		d = date.UTC().Format("2006-01-02")
	}
	return fmt.Sprintf("search:%s:%s:%s", origin, destination, d)
}

func (c *Redis) GetFlight(ctx context.Context, id int64) (domain.Flight, bool) {
	var f domain.Flight
	ok := c.get(ctx, FlightKey(id), &f)
	return f, ok
}

func (c *Redis) SetFlight(ctx context.Context, f domain.Flight) {
	c.set(ctx, FlightKey(f.ID), f)
}

func (c *Redis) GetSearch(ctx context.Context, origin, destination string, date *time.Time) ([]domain.Flight, bool) {
	var flights []domain.Flight
	ok := c.get(ctx, SearchKey(origin, destination, date), &flights)
	return flights, ok
}

func (c *Redis) SetSearch(ctx context.Context, origin, destination string, date *time.Time, flights []domain.Flight) {
	c.set(ctx, SearchKey(origin, destination, date), flights)
}

// InvalidateFlight drops the flight entry and every search entry that may contain
// it (its route with the departure date, and the route without a date).
func (c *Redis) InvalidateFlight(ctx context.Context, f domain.Flight) {
	dep := f.DepartureTime.UTC()
	keys := []string{
		FlightKey(f.ID),
		SearchKey(f.Origin, f.Destination, &dep),
		SearchKey(f.Origin, f.Destination, nil),
	}
	if err := c.rdb.Del(ctx, keys...).Err(); err != nil {
		slog.Warn("cache invalidate failed", "keys", keys, "error", err)
		return
	}
	slog.Info("cache invalidate", "keys", keys)
}

func (c *Redis) get(ctx context.Context, key string, dst any) bool {
	raw, err := c.rdb.Get(ctx, key).Bytes()
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, dst); err != nil {
			slog.Warn("cache entry corrupted, treating as miss", "key", key, "error", err)
			return false
		}
		slog.Info("cache hit", "key", key)
		return true
	case errors.Is(err, redis.Nil):
		slog.Info("cache miss", "key", key)
	default:
		slog.Warn("cache get failed, treating as miss", "key", key, "error", err)
	}
	return false
}

func (c *Redis) set(ctx context.Context, key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		slog.Error("cache marshal failed", "key", key, "error", err)
		return
	}
	if err := c.rdb.Set(ctx, key, raw, c.ttl).Err(); err != nil {
		slog.Warn("cache set failed", "key", key, "error", err)
	}
}
