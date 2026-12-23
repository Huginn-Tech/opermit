package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Huginn-Tech/cupel/internal/store"
)

// live says where the index stands. A page carries the one it was made from,
// GET /live returns the current one, and the script asks for the page again
// when a part of it changed.
type live struct {
	Now       int64  `json:"now"` // the server's clock in ms: that of a visitor can be wrong
	Head      int64  `json:"head"`
	Finalized int64  `json:"finalized"`
	Ops       int    `json:"ops"`
	Late      bool   `json:"late"`  // no new block for a while
	Build     string `json:"build"` // another one means that the markup may differ
}

const (
	lateAfter = 90 * time.Second // ten times what the chain takes for a block
	holdTime  = 20 * time.Second // for a request while nothing happens
	maxHeld   = 1000             // requests at a time, further ones are answered at once
)

func liveNow(s store.Status) live {
	now := time.Now()
	return live{now.UnixMilli(), s.Head, s.Finalized, s.Ops, now.Sub(s.Time) > lateAfter, build}
}

func (l live) String() string {
	b, _ := json.Marshal(l)
	return string(b)
}

// stand is what the script sends back as the place it knows.
func stand(s store.Status) string { return fmt.Sprintf("%d.%d.%d", s.Head, s.Finalized, s.Ops) }

// live is asked by every open page. With ?after= it answers once the index has
// left that place, so a page hears of a block at once and asks seldom. The
// status comes from the cache that all pages share: waiting costs no query.
func (s *server) live(w http.ResponseWriter, r *http.Request) {
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if status, err = s.leaving(r.Context(), status, r.URL.Query().Get("after")); err != nil {
		s.fail(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.Write([]byte(liveNow(status).String()))
}

// leaving returns the status as soon as it is not that of the place any more,
// and the last one when the time is over or nobody listens.
func (s *server) leaving(ctx context.Context, status store.Status, place string) (store.Status, error) {
	defer s.held.Add(-1)
	if s.held.Add(1) > maxHeld {
		return status, nil
	}
	end := time.After(holdTime)
	for place == stand(status) {
		select {
		case <-time.After(liveTime / 2):
		case <-end:
			return status, nil
		case <-s.closing:
			return status, nil
		case <-ctx.Done():
			return status, nil
		}
		var err error
		if status, err = s.status(ctx); err != nil {
			return status, err
		}
	}
	return status, nil
}
