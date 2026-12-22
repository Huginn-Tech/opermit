// Package web serves the site, the REST API and the RPC.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/store"
)

//go:embed templates static
var files embed.FS

type server struct {
	db      *store.DB
	rpcDB   rpcStorage // db, as far as the RPC uses it
	bundler *bundler   // nil without one
	pages   map[string]*template.Template
	cache   cache
}

// Serve runs the HTTP server until ctx ends. Address links point to the
// block explorer at explorerURL. The RPC forwards to the bundle process at
// bundlerURL unless that is empty.
func Serve(ctx context.Context, addr, explorerURL, bundlerURL string, db *store.DB) error {
	explorer = strings.TrimRight(explorerURL, "/")
	s := &server{db: db, rpcDB: db}
	if bundlerURL != "" {
		s.bundler = newBundler(bundlerURL)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       bodyTime,
		WriteTimeout:      bodyTime + rpcTime + callTime + 15*time.Second, // the longest RPC request, and its reply
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handler serves every route.
func (s *server) handler() http.Handler {
	s.pages = map[string]*template.Template{}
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
	mux.HandleFunc("GET /paymaster/{address}", s.account)
	mux.HandleFunc("GET /bundler/{address}", s.account)
	mux.HandleFunc("GET /operations", s.list)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /developers", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, "developers", "API · Cupel", "https://"+r.Host)
	})
	dir, _ := fs.Sub(files, "static")
	static := http.StripPrefix("/static/", http.FileServerFS(dir))
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			s.notFound(w, r)
			return
		}
		age := "300"
		if strings.HasPrefix(r.URL.Path, "/static/fonts/") {
			age = "31536000, immutable"
		}
		w.Header().Set("Cache-Control", "public, max-age="+age)
		static.ServeHTTP(w, r)
	})
	s.api(mux)
	mux.HandleFunc("/", s.notFound)
	return headers(mux)
}

// policy lets a page load only our own files. Inline styles are allowed for
// the widths of the bars and for the style element in mark.svg.
const policy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self'; font-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// headers adds the security headers to every response.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

type page struct {
	Title   string
	Query   string
	Status  store.Status
	Bundler bool // the RPC accepts operations
	Data    any
}

func (s *server) status(ctx context.Context) (store.Status, error) {
	return cached(ctx, &s.cache, "status", s.db.Status)
}

func (s *server) render(w http.ResponseWriter, r *http.Request, code int, name, title string, data any) {
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var buf bytes.Buffer
	p := page{Title: title, Query: r.URL.Query().Get("q"), Status: status, Bundler: s.bundler != nil, Data: data}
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

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.json(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	s.missing(w, r, "This page does not exist.")
}

var (
	isHash    = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	isAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	isCursor  = regexp.MustCompile(`^[0-9]{1,12}\.0x[0-9a-f]{64}\.[0-9]{1,6}$`)
)

// filter reads the list parameters of a request. It reports false when one
// of them is malformed.
func filter(q url.Values) (store.Filter, bool) {
	f := store.Filter{
		Sender: strings.ToLower(q.Get("sender")), EntryPoint: strings.ToLower(q.Get("entryPoint")),
		Paymaster: strings.ToLower(q.Get("paymaster")), Bundler: strings.ToLower(q.Get("bundler")),
		Outcome: q.Get("outcome"), Before: q.Get("before"),
	}
	for _, a := range []string{f.Sender, f.EntryPoint, f.Paymaster, f.Bundler} {
		if a != "" && !isAddress.MatchString(a) {
			return f, false
		}
	}
	known := f.Outcome == ""
	for _, o := range outcomes {
		known = known || o.Key == f.Outcome
	}
	return f, known && (f.Before == "" || isCursor.MatchString(f.Before))
}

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
	data, err := cached(r.Context(), &s.cache, "home", s.overview)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", "Cupel · ERC-4337 user operations on QMS", data)
}

// overview loads what the home page shows.
func (s *server) overview(ctx context.Context) (map[string]any, error) {
	tallies, err := s.tallies(ctx, true)
	if err != nil {
		return nil, err
	}
	days, err := s.db.Daily(ctx, 14)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	costs := make([]cost, len(sigs))
	for i, g := range sigs {
		costs[i] = cost{g, g.Gas / sigs[0].Gas * 100}
	}
	entryPoints, err := s.db.EntryPointStats(ctx)
	if err != nil {
		return nil, err
	}
	latest, err := s.db.List(ctx, store.Filter{}, 12)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"Outcomes": tallies, "Days": bars, "Peak": peak, "Costs": costs, "EntryPoints": entryPoints, "Latest": views(latest),
		"Range": days[0].Date.Format("2 Jan") + " – " + days[len(days)-1].Date.Format("2 Jan"),
	}, nil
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
	f, ok := filter(url.Values{"outcome": q["outcome"], "before": q["before"]})
	if !ok {
		s.missing(w, r, "This list does not exist.")
		return
	}
	tallies, err := cached(r.Context(), &s.cache, "tallies", func(ctx context.Context) ([]tally, error) {
		return s.tallies(ctx, false)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	ops, err := s.db.List(r.Context(), f, 50)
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
		i, bad := strconv.ParseUint(at, 10, 31)
		if bad != nil {
			s.missing(w, r, "This transaction has no user operation at that index.")
			return
		}
		ops, err = s.db.OpAt(r.Context(), hash, int32(i))
		if err == nil && len(ops) > 0 && ops[0].Hash != "" {
			var all []store.Op
			if all, err = s.db.OpsByHash(r.Context(), ops[0].Hash); err == nil {
				ops = append(ops, others(all, ops[0])...)
			}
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
	if !isHash.MatchString(hash) {
		s.missing(w, r, "That is not a valid hash.")
		return
	}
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

// account serves the page of an account, an EntryPoint, a paymaster or a
// bundler: the operations it took part in.
func (s *server) account(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(r.PathValue("address"))
	before := r.URL.Query().Get("before")
	if !isAddress.MatchString(address) || before != "" && !isCursor.MatchString(before) {
		s.missing(w, r, "That is not a valid address.")
		return
	}
	kind, f := "Account", store.Filter{Sender: address}
	switch strings.SplitN(r.URL.Path, "/", 3)[1] {
	case "entrypoint":
		kind, f = "EntryPoint", store.Filter{EntryPoint: address}
	case "paymaster":
		kind, f = "Paymaster", store.Filter{Paymaster: address}
	case "bundler":
		kind, f = "Bundler", store.Filter{Bundler: address}
	}
	// For an EntryPoint this can read most of the index.
	stats, err := cached(r.Context(), &s.cache, kind+" "+address, func(ctx context.Context) (store.Totals, error) {
		return s.db.Totals(ctx, f)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if stats.Ops == 0 {
		s.missing(w, r, "No user operations for this address were found.")
		return
	}
	f.Before = before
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
		role, err := s.db.Role(r.Context(), q)
		if err != nil {
			s.fail(w, err)
			return
		}
		if role == "" {
			role = "account"
		}
		http.Redirect(w, r, "/"+role+"/"+q, http.StatusFound)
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
