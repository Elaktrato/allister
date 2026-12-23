package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestSequelRunTicksUntilTheWaitFails: Run waits a tick, looks at the
// schedule, logs a failed look and carries on, and returns once the wait
// fails (the context ended).
func TestSequelRunTicksUntilTheWaitFails(t *testing.T) {
	var waits []time.Duration
	var logs []string
	looks := 0
	c := NewSequelChecker(SequelDeps{
		Users: func(context.Context) ([]int64, error) { looks++; return nil, errors.New("db locked") },
		Wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			if len(waits) > 2 {
				return context.Canceled
			}
			return nil
		},
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	done := make(chan struct{})
	go func() { c.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the wait failed")
	}
	if len(waits) != 3 || waits[0] != sequelTick || looks != 2 {
		t.Fatalf("waits %v, looks %d; want three ticks of %v and two looks", waits, looks, sequelTick)
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "sequel check:") || !strings.Contains(logs[0], "db locked") {
		t.Errorf("logs = %q", logs)
	}
}

// TestSequelRunQuietWhenCancelled: a look that fails because the context
// ended is not logged.
func TestSequelRunQuietWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var logs []string
	first := true
	c := NewSequelChecker(SequelDeps{
		Users: func(context.Context) ([]int64, error) { cancel(); return nil, context.Canceled },
		Wait: func(ctx context.Context, _ time.Duration) error {
			if first {
				first = false
				return nil
			}
			return ctx.Err()
		},
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	c.Run(ctx)
	if len(logs) != 0 {
		t.Errorf("logged after cancel: %q", logs)
	}
}

func TestSleepCtx(t *testing.T) {
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Errorf("short sleep: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("cancelled sleep: %v after %v", err, time.Since(start))
	}
}
