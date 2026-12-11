package media

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiterNeverExceedsCap(t *testing.T) {
	l, err := NewLimiter(3)
	if err != nil {
		t.Fatal(err)
	}
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_ = l.Run(context.Background(), func() error {
				n := active.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
				active.Add(-1)
				return nil
			})
		})
	}
	wg.Wait()
	if peak.Load() != 3 {
		t.Fatalf("peak = %d, want 3", peak.Load())
	}
	if l.Running() != 0 || l.Queued() != 0 {
		t.Fatalf("running=%d queued=%d after all tasks", l.Running(), l.Queued())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLimiterServesQueueInArrivalOrder(t *testing.T) {
	l, _ := NewLimiter(1)
	gate := make(chan struct{})
	var mu sync.Mutex
	var order []int
	push := func(n int) {
		mu.Lock()
		order = append(order, n)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = l.Run(context.Background(), func() error {
			<-gate
			push(0)
			return nil
		})
	})
	waitFor(t, func() bool { return l.Running() == 1 })
	for n := 1; n <= 3; n++ {
		wg.Go(func() {
			_ = l.Run(context.Background(), func() error { push(n); return nil })
		})
		waitFor(t, func() bool { return l.Queued() == n })
	}
	close(gate)
	wg.Wait()
	want := []int{0, 1, 2, 3}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

func TestLimiterFailingTaskReleasesSlotAndPropagatesError(t *testing.T) {
	l, _ := NewLimiter(1)
	boom := errors.New("boom")
	if err := l.Run(context.Background(), func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	ran := false
	if err := l.Run(context.Background(), func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("second task did not run: %v", err)
	}
	if l.Running() != 0 {
		t.Fatalf("running = %d", l.Running())
	}
}

func TestLimiterPanickingTaskReleasesSlot(t *testing.T) {
	l, _ := NewLimiter(1)
	func() {
		defer func() { _ = recover() }()
		_ = l.Run(context.Background(), func() error { panic("boom") })
	}()
	if l.Running() != 0 {
		t.Fatalf("running = %d after panic", l.Running())
	}
}

func TestLimiterInvalidCap(t *testing.T) {
	if _, err := NewLimiter(0); err == nil {
		t.Fatal("expected error for 0")
	}
	if _, err := NewLimiter(-1); err == nil {
		t.Fatal("expected error for -1")
	}
}

func TestLimiterCancelWhileQueuedLeavesQueue(t *testing.T) {
	l, _ := NewLimiter(1)
	gate := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_ = l.Run(context.Background(), func() error { <-gate; return nil })
		close(done)
	}()
	waitFor(t, func() bool { return l.Running() == 1 })
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- l.Run(ctx, func() error { t.Error("cancelled task ran"); return nil }) }()
	waitFor(t, func() bool { return l.Queued() == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if l.Queued() != 0 {
		t.Fatalf("queued = %d", l.Queued())
	}
	close(gate)
	<-done
	if l.Running() != 0 {
		t.Fatalf("running = %d", l.Running())
	}
}
