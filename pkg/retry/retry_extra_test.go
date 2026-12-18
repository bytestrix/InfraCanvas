package retry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func fastConfig(maxRetries int) *Config {
	return &Config{
		MaxRetries:     maxRetries,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		Multiplier:     2.0,
	}
}

func TestExtraDoNilConfigAndZeroRetries(t *testing.T) {
	// nil config falls back to DefaultConfig; a first-attempt success never sleeps.
	calls := 0
	if err := Do(func() error { calls++; return nil }, nil); err != nil || calls != 1 {
		t.Fatalf("Do(nil config) = %v after %d calls", err, calls)
	}

	// With MaxRetries=0 the operation runs exactly once and no backoff is applied.
	calls = 0
	sentinel := errors.New("boom")
	err := Do(func() error { calls++; return sentinel }, fastConfig(0))
	if err == nil || !strings.Contains(err.Error(), "after 1 attempts") || !errors.Is(err, sentinel) {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestExtraDoWithResultFailureAndNilConfig(t *testing.T) {
	calls := 0
	got, err := DoWithResult(func() (string, error) {
		calls++
		return "", errors.New("nope")
	}, fastConfig(2))
	if err == nil || got != "" || calls != 3 {
		t.Fatalf("DoWithResult = %q, %v after %d calls", got, err, calls)
	}

	gotInt, err := DoWithResult(func() (int, error) { return 7, nil }, nil)
	if err != nil || gotInt != 7 {
		t.Fatalf("DoWithResult(nil config) = %d, %v", gotInt, err)
	}
}

func TestExtraDoWithContextCancellation(t *testing.T) {
	t.Run("cancelled before first attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		err := DoWithContext(ctx, func() error { calls++; return nil }, DefaultConfig())
		if err == nil || !strings.Contains(err.Error(), "operation cancelled") {
			t.Fatalf("expected cancellation error, got %v", err)
		}
		if calls != 0 {
			t.Errorf("operation ran %d times despite cancelled context", calls)
		}
	})

	t.Run("cancelled during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		cfg := &Config{MaxRetries: 5, InitialBackoff: 200 * time.Millisecond, MaxBackoff: time.Second, Multiplier: 2}
		err := DoWithContext(ctx, func() error {
			calls++
			if calls == 1 {
				cancel()
			}
			return errors.New("fail")
		}, cfg)
		if err == nil || !strings.Contains(err.Error(), "operation cancelled during backoff") {
			t.Fatalf("expected cancellation during backoff, got %v", err)
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1", calls)
		}
	})

	t.Run("nil config and all attempts fail", func(t *testing.T) {
		calls := 0
		cfg := fastConfig(2)
		err := DoWithContext(context.Background(), func() error {
			calls++
			return errors.New("persistent")
		}, cfg)
		if err == nil || !strings.Contains(err.Error(), "after 3 attempts") || calls != 3 {
			t.Fatalf("DoWithContext = %v after %d calls", err, calls)
		}
		// nil config path: first attempt succeeds, so default backoff is never used.
		if err := DoWithContext(context.Background(), func() error { return nil }, nil); err != nil {
			t.Fatalf("nil config success: %v", err)
		}
	})
}

func TestExtraDoWithResultAndContext(t *testing.T) {
	t.Run("success after retries", func(t *testing.T) {
		calls := 0
		got, err := DoWithResultAndContext(context.Background(), func() (int, error) {
			calls++
			if calls < 3 {
				return 0, errors.New("transient")
			}
			return 99, nil
		}, fastConfig(4))
		if err != nil || got != 99 || calls != 3 {
			t.Fatalf("result = %d, err = %v, calls = %d", got, err, calls)
		}
	})

	t.Run("all attempts fail", func(t *testing.T) {
		calls := 0
		got, err := DoWithResultAndContext(context.Background(), func() (string, error) {
			calls++
			return "partial", errors.New("always")
		}, fastConfig(2))
		if err == nil || got != "" || calls != 3 {
			t.Fatalf("result = %q, err = %v, calls = %d", got, err, calls)
		}
	})

	t.Run("cancelled before first attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		got, err := DoWithResultAndContext(ctx, func() (int, error) {
			calls++
			return 1, nil
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "operation cancelled") || got != 0 || calls != 0 {
			t.Fatalf("result = %d, err = %v, calls = %d", got, err, calls)
		}
	})

	t.Run("cancelled during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		cfg := &Config{MaxRetries: 5, InitialBackoff: 200 * time.Millisecond, MaxBackoff: time.Second, Multiplier: 2}
		got, err := DoWithResultAndContext(ctx, func() (string, error) {
			calls++
			if calls == 1 {
				cancel()
			}
			return "", errors.New("fail")
		}, cfg)
		if err == nil || !strings.Contains(err.Error(), "operation cancelled during backoff") || got != "" || calls != 1 {
			t.Fatalf("result = %q, err = %v, calls = %d", got, err, calls)
		}
	})

	t.Run("nil config success", func(t *testing.T) {
		got, err := DoWithResultAndContext(context.Background(), func() (bool, error) { return true, nil }, nil)
		if err != nil || !got {
			t.Fatalf("result = %v, err = %v", got, err)
		}
	})
}

func TestExtraCalculateBackoffEdgeCases(t *testing.T) {
	tests := []struct {
		name   string
		cfg    *Config
		want   time.Duration
	}{
		{"multiplier one", &Config{InitialBackoff: 10 * time.Millisecond, MaxBackoff: time.Second, Multiplier: 1}, 10 * time.Millisecond},
		{"zero multiplier", &Config{InitialBackoff: 10 * time.Millisecond, MaxBackoff: time.Second, Multiplier: 0}, 0},
		{"already capped", &Config{InitialBackoff: 10 * time.Millisecond, MaxBackoff: 15 * time.Millisecond, Multiplier: 2}, 15 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calculateBackoff(1, tt.cfg); got != tt.want {
				t.Errorf("calculateBackoff = %s, want %s", got, tt.want)
			}
		})
	}
}
