package web

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestLive(t *testing.T) {
	s, loads := &server{}, 0
	status := func(context.Context) (store.Status, error) {
		loads++
		return store.Status{Head: 191002, Finalized: 190990, Ops: 405, Time: time.Now()}, nil
	}
	if _, err := cached(context.Background(), &s.cache, "status", status); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		w := httptest.NewRecorder()
		s.live(w, httptest.NewRequest("GET", "/live", nil))
		var l live
		if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if l.Head != 191002 || l.Finalized != 190990 || l.Ops != 405 || l.Late || l.Build != build {
			t.Fatalf("got %+v", l)
		}
		if d := time.Since(time.UnixMilli(l.Now)); d < 0 || d > time.Second {
			t.Fatalf("clock is off by %v", d)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() > 120 {
			t.Fatalf("%v, %d bytes", w.Header(), w.Body.Len())
		}
	}
	if loads != 1 {
		t.Errorf("%d loads", loads)
	}
}

func TestLiveFails(t *testing.T) {
	s := &server{}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) {
		return store.Status{}, errors.New("down")
	})
	w := httptest.NewRecorder()
	s.live(w, httptest.NewRequest("GET", "/live", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d", w.Code)
	}
}

func TestLate(t *testing.T) {
	s := &server{}
	s.handler()
	for _, c := range []struct {
		age  time.Duration
		late bool
		tip  string
	}{{9 * time.Second, false, "Latest block"}, {80 * time.Second, false, "Latest block"}, {2 * time.Minute, true, "No new blocks"}} {
		l := liveNow(store.Status{Time: time.Now().Add(-c.age)})
		if l.Late != c.late {
			t.Errorf("block %v old: late is %v", c.age, l.Late)
		}
		var b strings.Builder
		if err := s.pages["missing"].ExecuteTemplate(&b, "layout", page{Live: l}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), `data-tip="`+c.tip+`"><b>QMS`) {
			t.Errorf("block %v old: no tooltip %q", c.age, c.tip)
		}
	}
}

// A page carries what /live returns, as an attribute.
func TestLiveAttribute(t *testing.T) {
	var b strings.Builder
	page := template.Must(template.New("").Parse(`<body data-state="{{.}}">`))
	if err := page.Execute(&b, live{Now: 1, Head: 2, Build: "a"}); err != nil {
		t.Fatal(err)
	}
	want := `<body data-state="{&#34;now&#34;:1,&#34;head&#34;:2,&#34;finalized&#34;:0,&#34;ops&#34;:0,&#34;late&#34;:false,&#34;build&#34;:&#34;a&#34;}">`
	if b.String() != want {
		t.Errorf("got %s", b.String())
	}
}

func TestLiveWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &server{closing: make(chan struct{})}
		first := store.Status{Head: 7, Finalized: 5, Ops: 3}
		result(t.Context(), &s.cache, "status", "", time.Hour, true, func(context.Context) (store.Status, error) { return first, nil })
		wait := func(place string) (store.Status, time.Duration) {
			start := time.Now()
			got, err := s.leaving(t.Context(), first, place)
			if err != nil {
				t.Error(err)
			}
			return got, time.Since(start)
		}
		if _, took := wait("6.5.3"); took != 0 {
			t.Errorf("another place: %v", took)
		}
		if _, took := wait(stand(first)); took != holdTime {
			t.Errorf("no block: %v", took)
		}
		go func() {
			time.Sleep(3 * time.Second)
			s.cache.mu.Lock()
			defer s.cache.mu.Unlock()
			for _, e := range s.cache.entries {
				e.value = store.Status{Head: 8, Finalized: 5, Ops: 3}
			}
		}()
		if got, took := wait(stand(first)); got.Head != 8 || took > 3*time.Second+liveTime {
			t.Errorf("a block: %d after %v", got.Head, took)
		}
		s.held.Store(maxHeld)
		if _, took := wait(stand(first)); took != 0 {
			t.Errorf("too many: %v", took)
		}
		s.held.Store(0)
		close(s.closing)
		if _, took := wait(stand(first)); took != 0 {
			t.Errorf("closing: %v", took)
		}
	})
}
