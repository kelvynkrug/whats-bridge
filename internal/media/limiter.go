package media

import (
	"context"
	"fmt"
	"sync"
)

// Limiter caps how many tasks run at the same time. Callers past the cap wait in a FIFO
// queue, in arrival order. The slot is released even when the task fails or panics.
type Limiter struct {
	mu      sync.Mutex
	max     int
	active  int
	waiting []chan struct{}
}

// NewLimiter builds a Limiter with max slots. max must be at least 1.
func NewLimiter(max int) (*Limiter, error) {
	if max < 1 {
		return nil, fmt.Errorf("invalid concurrency limit: %d", max)
	}
	return &Limiter{max: max}, nil
}

// Run waits for a free slot and runs task. If ctx ends while waiting in the queue, Run
// leaves the queue and returns ctx.Err() without running task.
func (l *Limiter) Run(ctx context.Context, task func() error) error {
	if err := l.acquire(ctx); err != nil {
		return err
	}
	defer l.release()
	return task()
}

// Running is the number of tasks running now.
func (l *Limiter) Running() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active
}

// Queued is the number of tasks waiting for a slot.
func (l *Limiter) Queued() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiting)
}

// Max is the number of slots.
func (l *Limiter) Max() int { return l.max }

func (l *Limiter) acquire(ctx context.Context) error {
	l.mu.Lock()
	if l.active < l.max {
		l.active++
		l.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	l.waiting = append(l.waiting, ch)
	l.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		for i, w := range l.waiting {
			if w == ch {
				l.waiting = append(l.waiting[:i], l.waiting[i+1:]...)
				l.mu.Unlock()
				return ctx.Err()
			}
		}
		l.mu.Unlock()
		// The slot was handed over at the same time ctx ended: give it back.
		l.release()
		return ctx.Err()
	}
}

func (l *Limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.waiting) > 0 {
		// The slot goes straight to the next in line: active does not change.
		next := l.waiting[0]
		l.waiting = l.waiting[1:]
		close(next)
		return
	}
	l.active--
}
