package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"reflect"
	"sync"
	"time"

	"github.com/Huginn-Tech/opermit/internal/store"
)

const (
	keepTime = 5 * time.Second        // for a result; the chain makes a block about every ten
	liveTime = 500 * time.Millisecond // for where the index stands
	failTime = 1 * time.Second        // for an error
	loadTime = 10 * time.Second       // to get either
	patience = 300 * time.Millisecond // of a visitor, when there is an earlier result
	tooOld   = 2 * time.Minute        // past its end such a result shows only when no newer one can be had

	maxKept     = 256      // results in a cache
	maxBytes    = 32 << 20 // of the results under names that visitors choose
	maxLoads    = 2        // of those at a time, so that the rest finds a connection
	clientLoads = 20       // of one client, running or waiting: the concurrent reads that the Developers page allows
)

// cache holds the results of queries that read many rows, so a flood of
// requests costs one set of queries each time a result expires. One load runs
// for a name at a time. The result not used for longest goes first.
type cache struct {
	mu      sync.Mutex
	entries map[string]*entry
	apart   *cache               // see visitors
	slots   chan struct{}        // taken by the loads of visitors
	loads   map[netip.Prefix]int // of each of them, running or waiting for a slot
}

// from marks a request's context with its client.
type from struct{}

// enter counts a load of a visitor. One who has clientLoads of them is refused,
// and takes nothing from the others.
func (c *cache) enter(ctx context.Context) (leave func(), err error) {
	client, known := ctx.Value(from{}).(netip.Prefix)
	if !known { // no request
		return func() {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loads[client] == clientLoads {
		return nil, errLoads
	}
	c.loads[client]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.loads[client]--; c.loads[client] == 0 {
			delete(c.loads, client)
		}
	}, nil
}

// visitors is the cache for names that a visitor can choose, such as an
// address or a filter. It is apart, so that a flood of names neither throws
// out what all pages share nor takes its connections.
//
// When such a load needs another name of this cache, nothing outside of a load
// may ask for that name: its load would wait for a slot while the loads in all
// slots wait for it.
func (c *cache) visitors() *cache {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.apart == nil {
		c.apart = &cache{slots: make(chan struct{}, maxLoads), loads: map[netip.Prefix]int{}}
	}
	return c.apart
}

type entry struct {
	tag     string // what value was loaded for
	value   any
	loaded  bool      // there is a value
	err     error     // of the last load
	until   time.Time // when value, or err, has expired
	ended   time.Time // when value has
	lasting bool      // an expired value is better than none
	used    time.Time
	bytes   int
	loading *loading // nil when no load runs
}

type loading struct {
	done  chan struct{} // closed once value and err are set
	tag   string
	value any
	err   error
}

// inLoad marks the context of a load. What it asks the cache for has to be up
// to date, or an earlier result would be kept as a new one.
type inLoad struct{}

// cached returns the result kept under a name, or else that of load. Requests
// that come while it loads wait for it.
func cached[T any](ctx context.Context, c *cache, name string, load func(context.Context) (T, error)) (T, error) {
	return lookup(ctx, c, name, keepTime, load)
}

func lookup[T any](ctx context.Context, c *cache, name string, keep time.Duration, load func(context.Context) (T, error)) (T, error) {
	return result(ctx, c, name, "", keep, false, load)
}

// lasting is cached for what every page needs: while a load is slow, and when
// it fails, the last result stays.
func lasting[T any](ctx context.Context, c *cache, name string, load func(context.Context) (T, error)) (T, error) {
	return result(ctx, c, name, "", liveTime, true, load)
}

// kept is lasting for results that change only with another operation, or with
// the minute where they look back a day. A page that keeps all its figures
// under one name also keeps the status they were loaded with, see showing.
func kept[T any](ctx context.Context, c *cache, status store.Status, name string, load func(context.Context) (T, error)) (T, error) {
	tag := fmt.Sprintf("%d %s %d", status.Ops, status.LastOp, time.Now().Unix()/60)
	return result(ctx, c, name, tag, time.Minute, true, load)
}

// showing is the status of a page whose figures may be earlier ones. It names
// their operations, so the script sees that there are more and asks again.
func showing(now, loaded store.Status) store.Status {
	loaded.Head, loaded.Finalized, loaded.Time = now.Head, now.Finalized, now.Time
	return loaded
}

func result[T any](ctx context.Context, c *cache, name, tag string, keep time.Duration, lasting bool, load func(context.Context) (T, error)) (T, error) {
	var none T
	key := fmt.Sprintf("%s %T", name, none) // two pages may choose the same name
	inside := ctx.Value(inLoad{}) != nil
	var late <-chan time.Time
	for {
		mine := false // the load runs with what this request may spend
		c.mu.Lock()
		e := c.entries[key]
		if e == nil {
			if c.entries == nil {
				c.entries = map[string]*entry{}
			}
			e = &entry{lasting: lasting}
			c.entries[key] = e
		}
		e.used = time.Now()
		earlier, _ := e.value.(T)
		useful := e.loaded && lasting && !inside
		recent := e.used.Before(e.ended.Add(tooOld)) ||
			e.err != nil && e.used.Before(e.until.Add(loadTime)) // the next load may well fail too
		err, l := e.err, e.loading
		fresh := e.used.Before(e.until) && (err != nil || e.tag == tag)
		if l == nil && !fresh {
			mine = true
			l = &loading{done: make(chan struct{}), tag: tag}
			e.loading = l
			c.trim()
			go fill(context.WithoutCancel(ctx), c, e, l, keep, inside, load)
		}
		c.mu.Unlock()

		switch {
		case fresh && (err == nil || useful):
			return earlier, nil
		case fresh:
			return none, err
		case useful && recent && late == nil:
			late = time.After(patience)
		}
		select {
		case <-l.done:
			if l.tag != tag || !mine && refused(l.err) {
				continue // it was for the operation before, or for a client that has to wait
			}
			if l.err != nil && useful {
				return earlier, nil
			}
			value, _ := l.value.(T)
			return value, l.err
		case <-late:
			return earlier, nil
		case <-ctx.Done():
			return none, ctx.Err()
		}
	}
}

// fill loads an entry. A client that hangs up does not stop it: others wait
// for the result.
func fill[T any](ctx context.Context, c *cache, e *entry, l *loading, keep time.Duration, inside bool, load func(context.Context) (T, error)) {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, inLoad{}, true), loadTime)
	defer cancel()
	value, err := guarded(ctx, func(ctx context.Context) (T, error) {
		if e.lasting && c.slots != nil && !inside {
			leave, err := c.enter(ctx)
			if err != nil {
				var none T
				return none, err
			}
			defer leave()
			select {
			case c.slots <- struct{}{}:
				defer func() { <-c.slots }()
			case <-ctx.Done():
				var none T
				return none, ctx.Err()
			}
		}
		return load(ctx)
	})
	bytes := 0
	if c.slots != nil {
		bytes = weigh(reflect.ValueOf(&value), 16)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		e.tag, e.value, e.loaded, e.bytes, e.until = l.tag, value, true, bytes, time.Now().Add(keep)
		e.ended = e.until
	} else {
		e.until = time.Now()
		if !refused(err) {
			e.until = e.until.Add(failTime)
		}
		if e.loaded && e.lasting { // no page says so
			slog.Error("web", "err", err)
		}
	}
	e.err, e.loading = err, nil
	l.value, l.err = value, err
	c.trim()
	close(l.done)
}

// refused reports an error that belongs to the client whose request ran the load.
func refused(err error) bool {
	return errors.Is(err, errCalls) || errors.Is(err, errLoads) || errors.Is(err, errSpent)
}

// guarded turns a panic into an error: a load runs outside of the request,
// where a panic would end the process.
func guarded[T any](ctx context.Context, load func(context.Context) (T, error)) (value T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in a load: %v", r)
		}
	}()
	return load(ctx)
}

// trim drops what has expired, and then the results over the limits.
func (c *cache) trim() {
	now, bytes := time.Now(), 0
	maps.DeleteFunc(c.entries, func(_ string, e *entry) bool {
		return e.loading == nil && now.After(e.until) && !(e.lasting && e.loaded)
	})
	for _, e := range c.entries {
		bytes += e.bytes
	}
	for len(c.entries) > maxKept || bytes > maxBytes {
		oldest := ""
		for key, e := range c.entries {
			if e.loading == nil && (oldest == "" || e.used.Before(c.entries[oldest].used)) {
				oldest = key
			}
		}
		if oldest == "" {
			return
		}
		bytes -= c.entries[oldest].bytes
		delete(c.entries, oldest)
	}
}

// weigh is roughly the memory of a value and of what it points to.
func weigh(v reflect.Value, depth int) int {
	n := int(v.Type().Size())
	if depth == 0 || v.Type() == reflect.TypeFor[time.Time]() {
		return n
	}
	switch v.Kind() {
	case reflect.String:
		n += v.Len()
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			n += weigh(v.Elem(), depth-1)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() <= reflect.Complex128 { // numbers
			return n + v.Len()*int(v.Type().Elem().Size())
		}
		for i := range v.Len() {
			n += weigh(v.Index(i), depth-1)
		}
	case reflect.Map:
		for key, value := range v.Seq2() {
			n += weigh(key, depth-1) + weigh(value, depth-1)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			n += weigh(v.Field(i), depth-1)
		}
	}
	return n
}

// Results over the whole index that several pages show.

func (s *server) overview(ctx context.Context, status store.Status) (store.Overview, error) {
	return kept(ctx, &s.cache, status, "overview", s.db.Overview)
}

func (s *server) sizes(ctx context.Context, status store.Status) ([]store.Size, error) {
	return kept(ctx, &s.cache, status, "sizes", func(ctx context.Context) ([]store.Size, error) { return s.db.Sizes(ctx, store.Filter{}) })
}

func (s *server) schemeSums(ctx context.Context, status store.Status) ([]store.Scheme, error) {
	return kept(ctx, &s.cache, status, "schemes", s.db.Schemes)
}

func (s *server) totals(ctx context.Context, status store.Status) (store.Totals, error) {
	return kept(ctx, &s.cache, status, "totals", s.db.Totals)
}

func (s *server) rank(ctx context.Context, status store.Status, role string) ([]store.Party, error) {
	return kept(ctx, &s.cache, status, "rank "+role, func(ctx context.Context) ([]store.Party, error) { return s.db.Rank(ctx, role) })
}
