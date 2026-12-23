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
	"time"

	"github.com/Huginn-Tech/cupel/internal/store"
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
	for _, c := range []struct {
		age  time.Duration
		late bool
	}{{9 * time.Second, false}, {80 * time.Second, false}, {2 * time.Minute, true}} {
		if l := liveNow(store.Status{Time: time.Now().Add(-c.age)}); l.Late != c.late {
			t.Errorf("block %v old: late is %v", c.age, l.Late)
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
