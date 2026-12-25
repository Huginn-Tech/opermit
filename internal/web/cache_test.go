package web

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestCache(t *testing.T) {
	var c cache
	loads := 0
	load := func(context.Context) (int, error) {
		loads++
		time.Sleep(20 * time.Millisecond) // for the others to arrive
		return loads, nil
	}
	expire := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, e := range c.entries {
			e.until = time.Now().Add(-time.Second)
		}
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
		expire()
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

// A client that has to wait must not have the others wait: neither those who ask
// with it nor those who ask next.
func TestCacheRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		ask := func(err error) (int, error) {
			return cached(t.Context(), &c, "a", func(context.Context) (int, error) {
				time.Sleep(time.Millisecond)
				return 1, err
			})
		}
		go func() {
			if _, err := ask(errSpent); err == nil {
				t.Error("answered over the limit")
			}
		}()
		synctest.Wait()
		if v, err := ask(nil); v != 1 || err != nil {
			t.Errorf("with it: %d, %v", v, err)
		}
		c.entries = nil
		ask(errSpent)
		if v, err := ask(nil); v != 1 || err != nil {
			t.Errorf("after it: %d, %v", v, err)
		}

		// One who finds the bundler busy waited in line for all of them.
		c.entries = nil
		from := time.Now()
		for range 3 {
			go ask(&aa.Rejection{Code: limitExceeded})
		}
		synctest.Wait()
		if _, err := ask(nil); err == nil || time.Since(from) != time.Millisecond {
			t.Errorf("busy: %v after %v", err, time.Since(from))
		}
	})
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

func TestKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		loads := 0
		get := func(s store.Status, name string) {
			kept(t.Context(), &c, s, name, func(context.Context) (int, error) { loads++; return loads, nil })
		}
		s := store.Status{Ops: 2, LastOp: "0xaa.0", Head: 7}
		get(s, "home")
		s.Head++ // another block without an operation
		get(s, "home")
		if loads != 1 {
			t.Errorf("%d loads without a new operation", loads)
		}
		s.LastOp = "0xbb.0" // a reorg
		get(s, "home")
		s.Ops++
		get(s, "home")
		if loads != 3 {
			t.Errorf("%d loads after two changes", loads)
		}
		word, _ := kept(t.Context(), &c, s, "home", func(context.Context) (string, error) { return "word", nil })
		if word != "word" {
			t.Errorf("got the result of another type")
		}
		for i := range maxKept {
			time.Sleep(time.Millisecond)
			get(s, "home") // in use
			get(s, strconv.Itoa(i))
		}
		if len(c.entries) != maxKept || loads != 3+maxKept {
			t.Errorf("%d entries, %d loads", len(c.entries), loads)
		}
	})
}

// A result that has expired stays while a load is slow, and when it fails.
func TestKeptLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		status := store.Status{Ops: 1}
		loads, value, takes, fails := 0, 1, time.Duration(0), error(nil)
		load := func(context.Context) (int, error) {
			loads++
			v, err := value, fails
			time.Sleep(takes)
			return v, err
		}
		want := func(what string, v int, waits time.Duration) {
			t.Helper()
			start := time.Now()
			got, err := kept(t.Context(), &c, status, "home", load)
			if got != v || err != nil || time.Since(start) != waits {
				t.Errorf("%s: got %d, %v after %v", what, got, err, time.Since(start))
			}
		}
		want("first", 1, 0)

		status.Ops, value, takes = 2, 2, 3*time.Second
		for range 5 {
			want("slow", 1, patience)
		}
		synctest.Wait()
		if loads != 2 {
			t.Errorf("%d loads, one at a time", loads)
		}
		time.Sleep(takes)
		synctest.Wait()
		want("loaded", 2, 0)

		time.Sleep(10 * time.Minute) // without a visitor
		want("too old", 2, takes)

		status.Ops, value, takes, fails = 3, 3, 0, errors.New("down")
		for range 5 {
			want("down", 2, 0)
		}
		if loads != 4 {
			t.Errorf("%d loads in the second after a failure", loads)
		}
		time.Sleep(24 * time.Hour)
		want("still down", 2, 0)
		time.Sleep(2 * failTime)
		fails = nil
		want("up again", 3, 0)

		time.Sleep(10 * time.Hour)
		takes, fails = loadTime, errors.New("no answer")
		want("silent", 3, loadTime)
		time.Sleep(2 * failTime)
		want("still silent", 3, patience)
		synctest.Wait()
		time.Sleep(90 * time.Second)
		status.Ops, value, takes, fails = 4, 4, 2*patience, nil
		want("too old, after a failure", 4, takes)

		// what has to be true now is not served late
		cached(t.Context(), &c, "node", load)
		time.Sleep(2 * keepTime)
		fails = errors.New("down")
		if _, err := cached(t.Context(), &c, "node", load); err != fails {
			t.Errorf("cached: got %v", err)
		}
	})
}

// A load must not be given an earlier result: it would be kept as a new one.
func TestKeptInLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		page := func(ops int) (int, error) {
			s := store.Status{Ops: ops}
			return kept(t.Context(), &c, s, "home", func(ctx context.Context) (int, error) {
				return kept(ctx, &c, s, "overview", func(context.Context) (int, error) {
					time.Sleep(time.Second)
					if ops == 3 {
						return 0, errors.New("down")
					}
					return ops, nil
				})
			})
		}
		for _, w := range []struct{ ops, want int }{{1, 1}, {2, 1}, {2, 2}, {3, 2}, {3, 2}} {
			if got, err := page(w.ops); got != w.want || err != nil {
				t.Errorf("%d operations: got %d, %v", w.ops, got, err)
			}
			time.Sleep(time.Second)
		}
	})
}

func TestVisitors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		status := store.Status{Ops: 1}
		one := func(context.Context) (int, error) { return 1, nil }
		kept(t.Context(), &c, status, "overview", one)
		var running, tooMany atomic.Int32
		for i := range 3 * maxKept {
			go kept(t.Context(), c.visitors(), status, strconv.Itoa(i), func(context.Context) ([]string, error) {
				if running.Add(1) > maxLoads {
					tooMany.Add(1)
				}
				time.Sleep(time.Millisecond)
				running.Add(-1)
				return []string{strings.Repeat("x", 1<<20)}, nil
			})
		}
		synctest.Wait()
		start := time.Now()
		kept(t.Context(), &c, status, "ranks", one)
		if time.Since(start) != 0 {
			t.Error("a shared result waited for those of visitors")
		}
		time.Sleep(loadTime)
		synctest.Wait()
		if n := tooMany.Load(); n > 0 {
			t.Errorf("%d loads above the limit", n)
		}
		if n := len(c.visitors().entries); n < 30 || n > 32 {
			t.Errorf("%d results of 1 MB", n)
		}
		if len(c.entries) != 2 {
			t.Errorf("%d shared results", len(c.entries))
		}
	})
}

// A client has clientLoads at a time. One more is refused, and takes nothing from
// the others.
func TestClientLoads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c cache
		load := func(client, name string) error {
			ctx := context.WithValue(t.Context(), from{}, clientOf(request(client, "")))
			_, err := kept(ctx, c.visitors(), store.Status{}, name, func(context.Context) (int, error) {
				time.Sleep(time.Millisecond)
				return 1, nil
			})
			return err
		}
		for i := range clientLoads {
			go func() {
				if err := load("192.0.2.1:1", strconv.Itoa(i)); err != nil {
					t.Errorf("load %d: %v", i, err)
				}
			}()
		}
		synctest.Wait()
		if err := load("192.0.2.1:1", "more"); err != errLoads {
			t.Errorf("one more: %v", err)
		}
		if err := load("192.0.2.2:1", "more"); err != nil {
			t.Errorf("another client: %v", err)
		}
		time.Sleep(time.Second)
		if err := load("192.0.2.1:1", "later"); err != nil || len(c.visitors().loads) != 0 {
			t.Errorf("after them: %v, %v", err, c.visitors().loads)
		}
	})
}

func TestLoadPanics(t *testing.T) {
	var c cache
	if _, err := cached(t.Context(), &c, "a", func(context.Context) (int, error) { panic("oh") }); err == nil {
		t.Error("no error")
	}
}
