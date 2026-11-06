package provider

import (
	"context"
	"sync"

	"academic-search/internal/domain"

	"golang.org/x/time/rate"
)

// Executor serializes provider calls behind global and per-source limits.
type Executor struct {
	global   chan struct{}
	limiters map[domain.Provider]*rate.Limiter
	mu       sync.Mutex
}

// NewExecutor builds a shared search/research scheduler.
// globalConcurrency < 1 means unlimited global slots.
func NewExecutor(globalConcurrency int, limiters map[domain.Provider]*rate.Limiter) *Executor {
	var slots chan struct{}
	if globalConcurrency > 0 {
		slots = make(chan struct{}, globalConcurrency)
	}
	copied := make(map[domain.Provider]*rate.Limiter, len(limiters))
	for name, limiter := range limiters {
		if limiter != nil {
			copied[name] = limiter
		}
	}
	return &Executor{global: slots, limiters: copied}
}

// Run acquires scheduler slots then invokes fn.
func (e *Executor) Run(ctx context.Context, name domain.Provider, fn func(context.Context) error) error {
	if e == nil {
		return fn(ctx)
	}
	if e.global != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e.global <- struct{}{}:
			defer func() { <-e.global }()
		}
	}
	if limiter := e.limiter(name); limiter != nil {
		if err := limiter.Wait(ctx); err != nil {
			return err
		}
	}
	return fn(ctx)
}

func (e *Executor) limiter(name domain.Provider) *rate.Limiter {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.limiters[name]
}
