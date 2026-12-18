package resilience

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type RetryConfig struct {
	MaxAttempts int           // total attempts including the first one
	BaseBackoff time.Duration // delay before the 2nd attempt; doubles each time
	// AttemptTimeout bounds each single attempt (0 = no per-attempt timeout).
	AttemptTimeout time.Duration
}

// Retryable reports whether an error is transient. Only UNAVAILABLE and
// DEADLINE_EXCEEDED are retried; business errors (INVALID_ARGUMENT, NOT_FOUND,
// RESOURCE_EXHAUSTED, ...) never are.
func Retryable(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	}
	return false
}

// RetryInterceptor retries transient failures with exponential backoff
// (BaseBackoff, 2*BaseBackoff, 4*BaseBackoff, ...). Retried methods must be
// idempotent; ReserveSeats is, thanks to booking_id.
func RetryInterceptor(cfg RetryConfig) grpc.UnaryClientInterceptor {
	if cfg.MaxAttempts < 1 {
		cfg.MaxAttempts = 1
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		var err error
		for attempt := 1; ; attempt++ {
			attemptCtx, cancel := ctx, context.CancelFunc(func() {})
			if cfg.AttemptTimeout > 0 {
				attemptCtx, cancel = context.WithTimeout(ctx, cfg.AttemptTimeout)
			}
			err = invoker(attemptCtx, method, req, reply, cc, opts...)
			cancel()

			if err == nil || !Retryable(err) || attempt >= cfg.MaxAttempts || ctx.Err() != nil {
				return err
			}

			backoff := cfg.BaseBackoff << (attempt - 1)
			slog.Warn("grpc call failed, retrying", "method", method, "attempt", attempt,
				"max_attempts", cfg.MaxAttempts, "backoff", backoff, "code", status.Code(err).String())
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return err
			case <-timer.C:
			}
		}
	}
}
