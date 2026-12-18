package resilience

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newTestBreaker(threshold, window int, timeout time.Duration) (*Breaker, *time.Time) {
	b := NewBreaker("test", BreakerConfig{FailureThreshold: threshold, WindowSize: window, OpenTimeout: timeout})
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }
	return b, &now
}

func call(b *Breaker, err error) error {
	done, openErr := b.allow()
	if openErr != nil {
		return openErr
	}
	done(err)
	return err
}

var errUnavailable = status.Error(codes.Unavailable, "down")

func TestBreakerOpensAfterThresholdAndRejects(t *testing.T) {
	b, _ := newTestBreaker(3, 5, 10*time.Second)
	for i := 0; i < 3; i++ {
		call(b, errUnavailable)
	}
	if b.State() != Open {
		t.Fatalf("state = %v, want OPEN", b.State())
	}
	if err := call(b, nil); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("err = %v, want ErrCircuitOpen", err)
	}
	if status.Code(ErrCircuitOpen) != codes.Unavailable {
		t.Fatalf("ErrCircuitOpen must map to UNAVAILABLE")
	}
}

func TestBreakerIgnoresBusinessErrors(t *testing.T) {
	b, _ := newTestBreaker(2, 5, time.Second)
	for i := 0; i < 10; i++ {
		call(b, status.Error(codes.NotFound, "no such flight"))
		call(b, status.Error(codes.ResourceExhausted, "sold out"))
	}
	if b.State() != Closed {
		t.Fatalf("state = %v, want CLOSED", b.State())
	}
}

func TestBreakerSlidingWindow(t *testing.T) {
	b, _ := newTestBreaker(3, 5, time.Second)
	// F S F S S S S: failures roll out of the window before reaching 3.
	for _, err := range []error{errUnavailable, nil, errUnavailable, nil, nil, nil, nil} {
		call(b, err)
	}
	if b.State() != Closed {
		t.Fatalf("state = %v, want CLOSED", b.State())
	}
}

func TestBreakerHalfOpenProbe(t *testing.T) {
	b, now := newTestBreaker(2, 2, 10*time.Second)
	call(b, errUnavailable)
	call(b, errUnavailable)
	if b.State() != Open {
		t.Fatalf("want OPEN")
	}

	*now = now.Add(9 * time.Second)
	if err := call(b, nil); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("still within timeout, want rejection, got %v", err)
	}

	*now = now.Add(2 * time.Second)
	done, err := b.allow() // probe
	if err != nil || b.State() != HalfOpen {
		t.Fatalf("want probe allowed in HALF_OPEN, err=%v state=%v", err, b.State())
	}
	if _, err := b.allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("only one probe at a time, got %v", err)
	}
	done(errUnavailable) // probe failed -> OPEN again
	if b.State() != Open {
		t.Fatalf("state = %v, want OPEN", b.State())
	}

	*now = now.Add(11 * time.Second)
	if err := call(b, nil); err != nil { // successful probe
		t.Fatal(err)
	}
	if b.State() != Closed {
		t.Fatalf("state = %v, want CLOSED", b.State())
	}
}

func TestBreakerCancelledProbeFreesSlot(t *testing.T) {
	b, now := newTestBreaker(1, 1, time.Second)
	call(b, errUnavailable)
	*now = now.Add(2 * time.Second)
	done, _ := b.allow()
	done(status.Error(codes.Canceled, "client went away"))
	if b.State() != HalfOpen {
		t.Fatalf("state = %v, want HALF_OPEN", b.State())
	}
	if _, err := b.allow(); err != nil {
		t.Fatalf("probe slot must be free again: %v", err)
	}
}

// fakeInvoker returns the queued errors one by one.
func fakeInvoker(results []error, calls *int) grpc.UnaryInvoker {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		err := results[*calls]
		*calls++
		return err
	}
}

func TestRetry(t *testing.T) {
	tests := []struct {
		name      string
		results   []error
		wantCalls int
		wantCode  codes.Code
	}{
		{"success first time", []error{nil}, 1, codes.OK},
		{"unavailable then ok", []error{errUnavailable, nil}, 2, codes.OK},
		{"deadline then ok", []error{status.Error(codes.DeadlineExceeded, "x"), nil}, 2, codes.OK},
		{"gives up after 3 attempts", []error{errUnavailable, errUnavailable, errUnavailable, nil}, 3, codes.Unavailable},
		{"not found is not retried", []error{status.Error(codes.NotFound, "x"), nil}, 1, codes.NotFound},
		{"resource exhausted is not retried", []error{status.Error(codes.ResourceExhausted, "x"), nil}, 1, codes.ResourceExhausted},
		{"invalid argument is not retried", []error{status.Error(codes.InvalidArgument, "x"), nil}, 1, codes.InvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			ic := RetryInterceptor(RetryConfig{MaxAttempts: 3, BaseBackoff: time.Millisecond})
			err := ic(context.Background(), "/m", nil, nil, nil, fakeInvoker(tt.results, &calls))
			if calls != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tt.wantCalls)
			}
			if status.Code(err) != tt.wantCode {
				t.Errorf("code = %v, want %v", status.Code(err), tt.wantCode)
			}
		})
	}
}

func TestRetryBackoffIsExponential(t *testing.T) {
	var calls int
	ic := RetryInterceptor(RetryConfig{MaxAttempts: 3, BaseBackoff: 40 * time.Millisecond})
	start := time.Now()
	_ = ic(context.Background(), "/m", nil, nil, nil, fakeInvoker([]error{errUnavailable, errUnavailable, errUnavailable}, &calls))
	// waits: 40ms + 80ms between 3 attempts
	if el := time.Since(start); el < 120*time.Millisecond || el > 400*time.Millisecond {
		t.Fatalf("elapsed %v, want ~120ms", el)
	}
}

func TestRetryStopsWhenContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls int
	ic := RetryInterceptor(RetryConfig{MaxAttempts: 3, BaseBackoff: time.Millisecond})
	inv := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		calls++
		cancel()
		return errUnavailable
	}
	_ = ic(ctx, "/m", nil, nil, nil, inv)
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}
