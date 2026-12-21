// Package web serves the site.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

//go:embed templates static
var files embed.FS

type server struct {
	db    *store.DB
	pages map[string]*template.Template
}

func Serve(ctx context.Context, addr string, db *store.DB) error {
	s := &server{db: db, pages: map[string]*template.Template{}}
	for _, name := range []string{"home", "op", "tx", "account", "missing"} {
		s.pages[name] = template.Must(template.New("").Funcs(funcs).ParseFS(files,
			"templates/layout.html", "templates/"+name+".html"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /op/{hash}", s.op)
	mux.HandleFunc("GET /tx/{hash}", s.tx)
	mux.HandleFunc("GET /tx/{hash}/{index}", s.op)
	mux.HandleFunc("GET /account/{address}", s.account)
	mux.HandleFunc("GET /search", s.search)
	static := http.FileServerFS(files)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		age := "300"
		if strings.HasPrefix(r.URL.Path, "/static/fonts/") {
			age = "31536000, immutable"
		}
		w.Header().Set("Cache-Control", "public, max-age="+age)
		static.ServeHTTP(w, r)
	})

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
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

// card is one outcome on the home page: how often it happened and the
// latest operation that ended that way.
type card struct {
	Count int
	Text  string
	Op    opView
}

// bar is one day of the activity chart.
type bar struct {
	store.Day
	Height float64 // percent of the busiest day
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts, err := s.db.Outcomes(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	var cards []card
	for _, c := range []card{
		{Text: "Validated and executed."},
		{Text: "Included and charged. The call reverted."},
		{Text: "Bundle reverted. State changes were rolled back."},
	} {
		outcome := []string{aa.Success, aa.Failed, aa.Reverted}[len(cards)]
		ops, err := s.db.Example(ctx, outcome)
		if err != nil {
			s.fail(w, err)
			return
		}
		if len(ops) > 0 {
			c.Count, c.Op = counts[outcome], view(ops[0])
			cards = append(cards, c)
		}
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
		bars[i] = bar{d, float64(d.Ops) / float64(peak) * 100}
	}
	latest, err := s.db.LatestOps(ctx, 25)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", "Cupel · ERC-4337 user operations on QMS", map[string]any{
		"Cards": cards, "Days": bars, "Latest": views(latest),
		"Range": days[0].Date.Format("2 Jan") + " – " + days[len(days)-1].Date.Format("2 Jan"),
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
	s.render(w, r, http.StatusOK, "op", v.Verdict+" · "+short(v.ID())+" · Cupel", map[string]any{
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
	s.render(w, r, http.StatusOK, "tx", "Bundle "+short(hash)+" · Cupel", map[string]any{
		"Bundle": view(ops[0]), "Ops": views(ops),
	})
}

func (s *server) account(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(r.PathValue("address"))
	ops, err := s.db.OpsBySender(r.Context(), address, 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(ops) == 0 {
		s.missing(w, r, "No user operations from this address were found.")
		return
	}
	stats, err := s.db.Account(r.Context(), address)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "account", "Account "+short(address)+" · Cupel", map[string]any{
		"Address": address, "Stats": stats, "Ops": views(ops),
	})
}

// search sends a pasted hash or address to the page that shows it.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	switch {
	case isAddress.MatchString(q):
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
