package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/cupel/internal/store"
)

// usage counts requests per day and client. A client is a salted hash of
// the address and user agent; the address itself is not kept.
type usage struct {
	db   *store.DB
	salt string
	team []netip.Prefix // the operator's own addresses, counted apart

	mu   sync.Mutex
	hits map[store.Hit]int
}

var robot = regexp.MustCompile(`(?i)bot|crawl|spider|preview|monitor|curl|wget|python|go-http|^$`)

func newUsage(ctx context.Context, db *store.DB, team string) (*usage, error) {
	salt, err := db.Meta(ctx, store.Salt)
	if err != nil {
		return nil, err
	}
	if salt == "" {
		b := make([]byte, 16)
		rand.Read(b)
		salt = hex.EncodeToString(b)
		if err := db.SetMeta(ctx, store.Salt, salt); err != nil {
			return nil, err
		}
	}
	u := &usage{db: db, salt: salt, hits: map[store.Hit]int{}}
	for _, f := range strings.FieldsFunc(team, func(r rune) bool { return r == ',' || r == ' ' }) {
		p, err := netip.ParsePrefix(f)
		if err != nil {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return nil, fmt.Errorf("TEAM_ADDRS: %q is not an address or prefix", f)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		u.team = append(u.team, p)
	}
	return u, nil
}

type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// count records every request that was answered without an error.
func (u *usage) count(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{w, http.StatusOK}
		next.ServeHTTP(rec, r)

		path := r.URL.Path
		api := strings.HasPrefix(path, "/api/") || path == "/rpc"
		if rec.code >= 400 || r.Method == http.MethodOptions || strings.HasPrefix(path, "/static/") ||
			!api && robot.MatchString(r.UserAgent()) {
			return
		}
		addr := clientAddr(r)
		sum := sha256.Sum256([]byte(u.salt + addr.String() + r.UserAgent()))
		h := store.Hit{Day: time.Now().UTC().Truncate(24 * time.Hour), Client: hex.EncodeToString(sum[:8]), API: api}
		for _, p := range u.team {
			h.Team = h.Team || p.Contains(addr)
		}
		u.mu.Lock()
		u.hits[h]++
		u.mu.Unlock()
	})
}

// clientAddr is the address the reverse proxy saw, or the peer's without one.
func clientAddr(r *http.Request) netip.Addr {
	s := r.Header.Get("X-Forwarded-For")
	if i := strings.LastIndexByte(s, ','); i >= 0 {
		s = s[i+1:]
	}
	if s = strings.TrimSpace(s); s == "" {
		s, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	a, _ := netip.ParseAddr(s)
	return a.Unmap()
}

// run writes the counts to the database every ten seconds until ctx ends.
func (u *usage) run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			u.flush()
		}
	}
}

func (u *usage) flush() {
	u.mu.Lock()
	hits := u.hits
	u.hits = map[store.Hit]int{}
	u.mu.Unlock()
	if len(hits) == 0 {
		return
	}
	if err := u.db.AddUsage(context.Background(), hits); err != nil {
		slog.Error("usage", "err", err)
	}
}
