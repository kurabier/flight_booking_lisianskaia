// Package resilience provides gRPC client interceptors that make calls to a
// downstream service fault tolerant: a circuit breaker and retry with
// exponential backoff. Both live outside of business logic.
package resilience

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Closed:
		return "CLOSED"
	case Open:
		return "OPEN"
	case HalfOpen:
		return "HALF_OPEN"
	}
	return "UNKNOWN"
}

// ErrCircuitOpen is returned without calling the downstream service while the
// breaker is OPEN (or while HALF_OPEN already has its probe in flight).
var ErrCircuitOpen error = circuitOpenError{}

type circuitOpenError struct{}

func (circuitOpenError) Error() string {
	return "circuit breaker is open: flight service is unavailable"
}

// GRPCStatus lets status.Code(err) report UNAVAILABLE for this error.
func (circuitOpenError) GRPCStatus() *status.Status {
	return status.New(codes.Unavailable, circuitOpenError{}.Error())
}

type BreakerConfig struct {
	// FailureThreshold failures among the last WindowSize calls open the circuit.
	FailureThreshold int
	WindowSize       int
	// OpenTimeout is how long the circuit stays OPEN before a probe is allowed.
	OpenTimeout time.Duration
	// IsFailure decides whether an error counts against the downstream service.
	// Defaults to IsInfrastructureError.
	IsFailure func(error) bool
}

// IsInfrastructureError is true for errors that say the downstream service is
// unhealthy. Business errors (NOT_FOUND, RESOURCE_EXHAUSTED, ...) are not failures.
func IsInfrastructureError(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown:
		return true
	}
	return false
}

type Breaker struct {
	cfg  BreakerConfig
	name string
	now  func() time.Time

	mu         sync.Mutex
	state      State
	generation uint64 // bumped on every state change; stale call results are ignored
	window     []bool // ring buffer of recent results; true = failure
	next       int
	filled     int
	failures   int
	openedAt   time.Time
	probing    bool // HALF_OPEN: the single probe request is in flight
}

func NewBreaker(name string, cfg BreakerConfig) *Breaker {
	if cfg.FailureThreshold < 1 {
		cfg.FailureThreshold = 5
	}
	if cfg.WindowSize < cfg.FailureThreshold {
		cfg.WindowSize = cfg.FailureThreshold
	}
	if cfg.OpenTimeout <= 0 {
		cfg.OpenTimeout = 15 * time.Second
	}
	if cfg.IsFailure == nil {
		cfg.IsFailure = IsInfrastructureError
	}
	return &Breaker{cfg: cfg, name: name, now: time.Now, window: make([]bool, cfg.WindowSize)}
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

// allow reserves permission to make a call. The returned func must be called with
// the call's result.
func (b *Breaker) allow() (func(error), error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case Open:
		if b.now().Sub(b.openedAt) < b.cfg.OpenTimeout {
			return nil, ErrCircuitOpen
		}
		b.transition(HalfOpen)
		b.probing = true
	case HalfOpen:
		if b.probing {
			return nil, ErrCircuitOpen
		}
		b.probing = true
	}
	gen := b.generation
	return func(err error) { b.record(gen, err) }, nil
}

func (b *Breaker) record(gen uint64, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if gen != b.generation {
		return // the call started before the last state change
	}
	// A call cancelled by the caller says nothing about the downstream service.
	neutral := status.Code(err) == codes.Canceled || errors.Is(err, context.Canceled)
	failed := !neutral && b.cfg.IsFailure(err)

	switch b.state {
	case HalfOpen:
		b.probing = false
		switch {
		case neutral: // free the probe slot, stay HALF_OPEN
		case failed:
			b.transition(Open)
		default:
			b.transition(Closed)
		}
	case Closed:
		if neutral {
			return
		}
		b.push(failed)
		if b.failures >= b.cfg.FailureThreshold {
			b.transition(Open)
		}
	}
}

func (b *Breaker) push(failed bool) {
	if b.filled == len(b.window) && b.window[b.next] {
		b.failures--
	}
	b.window[b.next] = failed
	if failed {
		b.failures++
	}
	b.next = (b.next + 1) % len(b.window)
	if b.filled < len(b.window) {
		b.filled++
	}
}

func (b *Breaker) transition(to State) {
	from := b.state
	b.state = to
	b.generation++
	b.probing = false
	b.next, b.filled, b.failures = 0, 0, 0
	for i := range b.window {
		b.window[i] = false
	}
	if to == Open {
		b.openedAt = b.now()
	}
	slog.Warn("circuit breaker state change", "breaker", b.name, "from", from.String(), "to", to.String())
}

// Interceptor returns a gRPC unary client interceptor guarded by the breaker.
func (b *Breaker) Interceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		done, err := b.allow()
		if err != nil {
			slog.Warn("circuit breaker rejected call", "breaker", b.name, "method", method)
			return err
		}
		err = invoker(ctx, method, req, reply, cc, opts...)
		done(err)
		return err
	}
}
