// Package redis builds a go-redis client: Sentinel failover client when sentinel
// addresses are configured, otherwise a plain single-node client (local dev).
package redis

import (
	"log/slog"

	goredis "github.com/redis/go-redis/v9"

	"github.com/kurabier/flight_booking_lisianskaia/internal/platform/config"
)

func NewClient(cfg config.FlightConfig) goredis.UniversalClient {
	if len(cfg.RedisSentinelAddrs) > 0 {
		slog.Info("redis: using sentinel", "master", cfg.RedisMasterName, "sentinels", cfg.RedisSentinelAddrs)
		return goredis.NewFailoverClient(&goredis.FailoverOptions{
			MasterName:    cfg.RedisMasterName,
			SentinelAddrs: cfg.RedisSentinelAddrs,
			Password:      cfg.RedisPassword,
			DB:            cfg.RedisDB,
		})
	}
	slog.Info("redis: using single node", "addr", cfg.RedisAddr)
	return goredis.NewClient(&goredis.Options{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
}
