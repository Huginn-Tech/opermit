package web

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestCache(t *testing.T) {
	var c cache
	loads := 0
	load := func(context.Context) (int, error) {
		loads++
		time.Sleep(20 * time.Millisecond) // for the others to arrive
		return loads, nil
	}
	expire := func(key string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.entries[key].until = time.Now().Add(-time.Second)
	}
	for round := 1; round <= 2; round++ {
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				if v, err := cached(context.Background(), &c, "a", load); v != round || err != nil {
					t.Errorf("round %d: got %d, %v", round, v, err)
				}
			})
		}
		wg.Wait()
		expire("a")
	}
	if loads != 2 {
		t.Errorf("%d loads", loads)
	}
	if v, _ := cached(context.Background(), &c, "b", load); v != 3 {
		t.Errorf("another key: got %d", v)
	}
	if len(c.entries) != 1 {
		t.Errorf("%d entries, expired ones included", len(c.entries))
	}
}

func TestCacheError(t *testing.T) {
	var c cache
	loads, down := 0, errors.New("down")
	for range 3 {
		_, err := cached(context.Background(), &c, "a", func(context.Context) (int, error) {
			loads++
			return 0, down
		})
		if err != down {
			t.Errorf("got %v", err)
		}
	}
	if loads != 1 {
		t.Errorf("%d loads", loads)
	}
}

// A client that hangs up must not leave its error to the others.
func TestCacheHangUp(t *testing.T) {
	var c cache
	gone, hangUp := context.WithCancel(context.Background())
	hangUp()
	load := func(ctx context.Context) (int, error) { return 1, ctx.Err() }
	cached(gone, &c, "a", load)
	if v, err := cached(context.Background(), &c, "a", load); v != 1 || err != nil {
		t.Errorf("got %d, %v", v, err)
	}
}
