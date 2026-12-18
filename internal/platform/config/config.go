package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type BookingConfig struct {
	HTTPAddr    string
	DatabaseURL string

	// Flight Service client.
	FlightAddr         string
	APIKey             string
	CallTimeout        time.Duration // таймаут одной попытки gRPC-вызова
	RetryMaxAttempts   int
	RetryBaseBackoff   time.Duration
	CBFailureThreshold int           // число ошибок в окне, после которого размыкаем
	CBWindowSize       int           // размер скользящего окна последних вызовов
	CBOpenTimeout      time.Duration // сколько ждём в OPEN до HALF_OPEN
}

type FlightConfig struct {
	GRPCAddr    string
	DatabaseURL string
	APIKey      string

	// Redis: либо Sentinel (RedisSentinelAddrs непуст), либо одиночный узел.
	RedisAddr          string
	RedisSentinelAddrs []string
	RedisMasterName    string
	RedisPassword      string
	RedisDB            int
	CacheTTL           time.Duration
}

func LoadBookingConfig() (BookingConfig, error) {
	cfg := BookingConfig{
		HTTPAddr:   getEnv("BOOKING_HTTP_ADDR", ":8080"),
		FlightAddr: getEnv("FLIGHT_GRPC_TARGET", "flight-service:50051"),
	}

	var err error
	if cfg.DatabaseURL, err = requiredEnv("BOOKING_DATABASE_URL"); err != nil {
		return cfg, err
	}
	if cfg.APIKey, err = requiredEnv("FLIGHT_API_KEY"); err != nil {
		return cfg, err
	}
	if cfg.CallTimeout, err = durationEnv("FLIGHT_CALL_TIMEOUT", 2*time.Second); err != nil {
		return cfg, err
	}
	if cfg.RetryMaxAttempts, err = intEnv("RETRY_MAX_ATTEMPTS", 3); err != nil {
		return cfg, err
	}
	if cfg.RetryBaseBackoff, err = durationEnv("RETRY_BASE_BACKOFF", 100*time.Millisecond); err != nil {
		return cfg, err
	}
	if cfg.CBFailureThreshold, err = intEnv("CB_FAILURE_THRESHOLD", 5); err != nil {
		return cfg, err
	}
	if cfg.CBWindowSize, err = intEnv("CB_WINDOW_SIZE", 10); err != nil {
		return cfg, err
	}
	if cfg.CBOpenTimeout, err = durationEnv("CB_OPEN_TIMEOUT", 15*time.Second); err != nil {
		return cfg, err
	}

	switch {
	case cfg.RetryMaxAttempts < 1:
		return cfg, fmt.Errorf("RETRY_MAX_ATTEMPTS must be >= 1")
	case cfg.CBFailureThreshold < 1:
		return cfg, fmt.Errorf("CB_FAILURE_THRESHOLD must be >= 1")
	case cfg.CBWindowSize < cfg.CBFailureThreshold:
		return cfg, fmt.Errorf("CB_WINDOW_SIZE must be >= CB_FAILURE_THRESHOLD")
	}
	return cfg, nil
}

func LoadFlightConfig() (FlightConfig, error) {
	cfg := FlightConfig{
		GRPCAddr:        getEnv("FLIGHT_GRPC_ADDR", ":50051"),
		RedisAddr:       os.Getenv("REDIS_ADDR"),
		RedisMasterName: getEnv("REDIS_MASTER_NAME", "mymaster"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
	}
	for _, a := range strings.Split(os.Getenv("REDIS_SENTINEL_ADDRS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			cfg.RedisSentinelAddrs = append(cfg.RedisSentinelAddrs, a)
		}
	}
	if cfg.RedisAddr == "" && len(cfg.RedisSentinelAddrs) == 0 {
		return cfg, fmt.Errorf("REDIS_ADDR or REDIS_SENTINEL_ADDRS is required")
	}

	var err error
	if cfg.DatabaseURL, err = requiredEnv("FLIGHT_DATABASE_URL"); err != nil {
		return cfg, err
	}
	if cfg.APIKey, err = requiredEnv("FLIGHT_API_KEY"); err != nil {
		return cfg, err
	}
	if cfg.RedisDB, err = intEnv("REDIS_DB", 0); err != nil || cfg.RedisDB < 0 {
		return cfg, fmt.Errorf("REDIS_DB must be a non-negative integer")
	}
	if cfg.CacheTTL, err = durationEnv("CACHE_TTL", 5*time.Minute); err != nil {
		return cfg, err
	}
	if cfg.CacheTTL <= 0 {
		return cfg, fmt.Errorf("CACHE_TTL must be positive (cache keys must always expire)")
	}
	return cfg, nil
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func requiredEnv(key string) (string, error) {
	v := os.Getenv(key)
	if v == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return v, nil
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return n, nil
}

func durationEnv(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration like 500ms or 10s: %w", key, err)
	}
	return d, nil
}
