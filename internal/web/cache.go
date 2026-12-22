package web

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"
)

const (
	keepTime = 5 * time.Second  // for a result; the chain makes a block about every nine
	failTime = 1 * time.Second  // for an error
	loadTime = 10 * time.Second // to get either
)

// cache holds the results of queries that read many rows, so a flood of
// requests costs one set of queries each time a result expires.
type cache struct {
	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	ready chan struct{} // closed once value and err are set
	value any
	err   error
	until time.Time // zero while it loads
}

func (e *entry) expired() bool { return !e.until.IsZero() && time.Now().After(e.until) }

// cached returns the result kept under key, or else that of load. Requests
// that come while it loads wait for it.
func cached[T any](ctx context.Context, c *cache, key string, load func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	e := c.entries[key]
	hit := e != nil && !e.expired()
	if !hit {
		if c.entries == nil {
			c.entries = map[string]*entry{}
		}
		maps.DeleteFunc(c.entries, func(_ string, e *entry) bool { return e.expired() })
		e = &entry{ready: make(chan struct{}), err: errors.New("loading did not finish")}
		c.entries[key] = e
	}
	c.mu.Unlock()
	if !hit {
		fill(ctx, c, e, load)
	}

	select {
	case <-e.ready:
		value, _ := e.value.(T)
		return value, e.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// fill loads an entry. A client that hangs up does not stop it: others wait
// for the result.
func fill[T any](ctx context.Context, c *cache, e *entry, load func(context.Context) (T, error)) {
	defer func() { // also when load panics
		keep := keepTime
		if e.err != nil {
			keep = failTime
		}
		c.mu.Lock()
		e.until = time.Now().Add(keep)
		c.mu.Unlock()
		close(e.ready)
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTime)
	defer cancel()
	value, err := load(ctx)
	e.value, e.err = value, err
}
