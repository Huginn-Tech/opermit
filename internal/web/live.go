package web

import (
	"encoding/json"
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

// lateAfter is ten times what the chain takes for a block.
const lateAfter = 90 * time.Second

func liveNow(s store.Status) live {
	now := time.Now()
	return live{now.UnixMilli(), s.Head, s.Finalized, s.Ops, now.Sub(s.Time) > lateAfter, build}
}

func (l live) String() string {
	b, _ := json.Marshal(l)
	return string(b)
}

// live is asked by every open page every four seconds. The status comes from
// the cache that all of them share, so an open page costs no query.
func (s *server) live(w http.ResponseWriter, r *http.Request) {
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.Write([]byte(liveNow(status).String()))
}
