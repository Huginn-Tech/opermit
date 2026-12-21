// Package web serves the site, the REST API and the read RPC.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/store"
)

//go:embed templates static
var files embed.FS

type server struct {
	db    *store.DB
	pages map[string]*template.Template
}

// Serve runs the HTTP server until ctx ends. Address links point to the
// block explorer at explorerURL, or nowhere when it is empty. Requests from
// the addresses in team are counted apart in the usage figures.
func Serve(ctx context.Context, addr, explorerURL, team string, db *store.DB) error {
	explorer = strings.TrimRight(explorerURL, "/")
	u, err := newUsage(ctx, db, team)
	if err != nil {
		return err
	}
	go u.run(ctx)
	defer u.flush()
	s := &server{db: db, pages: map[string]*template.Template{}}
	for _, name := range []string{"home", "op", "tx", "account", "list", "developers", "missing"} {
		s.pages[name] = template.Must(template.New("").Funcs(funcs).ParseFS(files,
			"templates/layout.html", "templates/"+name+".html"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /op/{hash}", s.op)
	mux.HandleFunc("GET /tx/{hash}", s.tx)
	mux.HandleFunc("GET /tx/{hash}/{index}", s.op)
	mux.HandleFunc("GET /account/{address}", s.account)
	mux.HandleFunc("GET /entrypoint/{address}", s.account)
	mux.HandleFunc("GET /operations", s.list)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /developers", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "developers", "API · Cupel", "https://"+r.Host)
	})
	static := http.FileServerFS(files)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		age := "300"
		if strings.HasPrefix(r.URL.Path, "/static/fonts/") {
			age = "31536000, immutable"
		}
		w.Header().Set("Cache-Control", "public, max-age="+age)
		static.ServeHTTP(w, r)
	})
	s.api(mux)

	srv := &http.Server{Addr: addr, Handler: u.count(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type page struct {
	Title  string
	Query  string
	Status store.Status
	Data   any
}

func (s *server) render(w http.ResponseWriter, r *http.Request, code int, name, title string, data any) {
	status, err := s.db.Status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var buf bytes.Buffer
	p := page{Title: title, Query: r.URL.Query().Get("q"), Status: status, Data: data}
	if err := s.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

func (s *server) fail(w http.ResponseWriter, err error) {
	slog.Error("web", "err", err)
	http.Error(w, "Temporarily unavailable. Try again shortly.", http.StatusServiceUnavailable)
}

func (s *server) missing(w http.ResponseWriter, r *http.Request, what string) {
	s.render(w, r, http.StatusNotFound, "missing", "Not found · Cupel", what)
}

var (
	isHash    = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	isAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
)

// tally is one outcome with how often it happened and its latest example.
type tally struct {
	Key, Label, Tone string
	Count            int
	Share            float64
	Latest           *opView
}

func (s *server) tallies(ctx context.Context, examples bool) ([]tally, error) {
	counts, err := s.db.Outcomes(ctx)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	var out []tally
	for _, o := range outcomes {
		t := tally{Key: o.Key, Label: o.Label, Tone: o.Tone, Count: counts[o.Key]}
		if t.Count == 0 {
			continue
		}
		t.Share = float64(t.Count) / float64(total) * 100
		if examples {
			ops, err := s.db.List(ctx, store.Filter{Outcome: o.Key}, 1)
			if err != nil {
				return nil, err
			}
			if len(ops) > 0 {
				v := view(ops[0])
				t.Latest = &v
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// bar is one day of the activity chart.
type bar struct {
	store.Day
	Height float64 // percent of the busiest day
	Good   float64 // percent of the day that succeeded
}

// cost is one row of the validation cost table.
type cost struct {
	store.Signature
	Width float64 // percent of the most expensive row
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tallies, err := s.tallies(ctx, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	days, err := s.db.Daily(ctx, 14)
	if err != nil {
		s.fail(w, err)
		return
	}
	peak := 1
	for _, d := range days {
		peak = max(peak, d.Ops)
	}
	bars := make([]bar, len(days))
	for i, d := range days {
		bars[i] = bar{d, float64(d.Ops) / float64(peak) * 100, float64(d.Success) / float64(max(d.Ops, 1)) * 100}
	}
	sigs, err := s.db.Signatures(ctx, 5)
	if err != nil {
		s.fail(w, err)
		return
	}
	costs := make([]cost, len(sigs))
	for i, g := range sigs {
		costs[i] = cost{g, g.Gas / sigs[0].Gas * 100}
	}
	entryPoints, err := s.db.EntryPointStats(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	latest, err := s.db.List(ctx, store.Filter{}, 12)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", "Cupel · ERC-4337 user operations on QMS", map[string]any{
		"Outcomes": tallies, "Days": bars, "Peak": peak, "Costs": costs, "EntryPoints": entryPoints, "Latest": views(latest),
		"Range": days[0].Date.Format("2 Jan") + " – " + days[len(days)-1].Date.Format("2 Jan"),
	})
}

// older returns the link to the next page of a list, if there is one.
func older(r *http.Request, ops []store.Op, limit int) string {
	if len(ops) < limit {
		return ""
	}
	q := url.Values{"before": {ops[len(ops)-1].Cursor()}}
	if o := r.URL.Query().Get("outcome"); o != "" {
		q.Set("outcome", o)
	}
	return r.URL.Path + "?" + q.Encode()
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tallies, err := s.tallies(r.Context(), false)
	if err != nil {
		s.fail(w, err)
		return
	}
	ops, err := s.db.List(r.Context(), store.Filter{Outcome: q.Get("outcome"), Before: q.Get("before")}, 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "list", "User operations · Cupel", map[string]any{
		"Outcomes": tallies, "Outcome": q.Get("outcome"), "Ops": views(ops), "Older": older(r, ops, 50),
	})
}

// op serves /op/{hash} and /tx/{hash}/{index}.
func (s *server) op(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	if !isHash.MatchString(hash) {
		s.missing(w, r, "That is not a valid hash.")
		return
	}
	var ops []store.Op
	var err error
	if at := r.PathValue("index"); at != "" {
		i, _ := strconv.Atoi(at)
		if ops, err = s.db.OpsByTx(r.Context(), hash); err == nil && i >= 0 && i < len(ops) {
			ops = ops[i : i+1]
			if ops[0].Hash != "" {
				var all []store.Op
				if all, err = s.db.OpsByHash(r.Context(), ops[0].Hash); err == nil {
					ops = append(ops, others(all, ops[0])...)
				}
			}
		} else {
			ops = nil
		}
	} else {
		ops, err = s.db.OpsByHash(r.Context(), hash)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(ops) == 0 {
		s.missing(w, r, "No user operation with this hash was found.")
		return
	}
	v := view(ops[0])
	s.render(w, r, http.StatusOK, "op", v.Verdict+" · "+cut(v.ID(), 8, 6)+" · Cupel", map[string]any{
		"Op": v, "Attempts": views(ops[1:]),
	})
}

func others(all []store.Op, this store.Op) []store.Op {
	var out []store.Op
	for _, o := range all {
		if o.TxHash != this.TxHash || o.Index != this.Index {
			out = append(out, o)
		}
	}
	return out
}

func (s *server) tx(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	ops, err := s.db.OpsByTx(r.Context(), hash)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(ops) == 0 {
		s.missing(w, r, "No bundle transaction with this hash was found.")
		return
	}
	s.render(w, r, http.StatusOK, "tx", "Bundle "+cut(hash, 8, 6)+" · Cupel", map[string]any{
		"Bundle": view(ops[0]), "Ops": views(ops),
	})
}

// account serves /account/{address} and /entrypoint/{address}.
func (s *server) account(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(r.PathValue("address"))
	kind, f := "Account", store.Filter{Sender: address}
	if strings.HasPrefix(r.URL.Path, "/entrypoint/") {
		kind, f = "EntryPoint", store.Filter{EntryPoint: address}
	}
	stats, err := s.db.Totals(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	if stats.Ops == 0 {
		s.missing(w, r, "No user operations for this address were found.")
		return
	}
	f.Before = r.URL.Query().Get("before")
	ops, err := s.db.List(r.Context(), f, 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "account", kind+" "+cut(address, 8, 6)+" · Cupel", map[string]any{
		"Kind": kind, "Address": address, "Stats": stats, "Ops": views(ops), "Older": older(r, ops, 50),
	})
}

// search sends a pasted hash or address to the page that shows it.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	switch {
	case isAddress.MatchString(q):
		entryPoints, err := s.db.EntryPoints(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		if slices.Contains(entryPoints, q) {
			http.Redirect(w, r, "/entrypoint/"+q, http.StatusFound)
			return
		}
		http.Redirect(w, r, "/account/"+q, http.StatusFound)
	case isHash.MatchString(q):
		ops, err := s.db.OpsByHash(r.Context(), q)
		if err != nil {
			s.fail(w, err)
			return
		}
		if len(ops) > 0 {
			http.Redirect(w, r, "/op/"+q, http.StatusFound)
			return
		}
		http.Redirect(w, r, "/tx/"+q, http.StatusFound)
	default:
		s.missing(w, r, "Enter a user operation hash, a transaction hash or an account address.")
	}
}
