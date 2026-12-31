// Package web serves the site, the REST API and the RPC.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/Huginn-Tech/opermit/sdk"
)

//go:embed templates static
var files embed.FS

type server struct {
	db      *store.DB
	rpcDB   rpcStorage // db, as far as the RPC uses it
	bundler *bundler   // nil without one
	pages   map[string]*template.Template
	cache   cache
	tokens  cache         // what tokens say of themselves, by address
	held    atomic.Int32  // requests waiting in live
	closing chan struct{} // closed when the server stops

	latest atomic.Pointer[store.Status] // of a page, for fail
}

// Serve runs the HTTP server until ctx ends. The RPC forwards to the bundle
// process at bundlerURL unless that is empty.
func Serve(ctx context.Context, addr, bundlerURL string, db *store.DB) error {
	s := &server{db: db, rpcDB: db, closing: make(chan struct{})}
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
	srv.RegisterOnShutdown(func() { close(s.closing) })
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		<-ctx.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second) // Docker kills after 10
		defer cancel()
		srv.Shutdown(ctx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-ended // the last answers are out
	return nil
}

// handler serves every route.
func (s *server) handler() http.Handler {
	s.pages = map[string]*template.Template{}
	names, _ := fs.Glob(files, "templates/*.html")
	for _, name := range names {
		if name != "templates/layout.html" && name != "templates/parts.html" {
			s.pages[strings.TrimSuffix(pathpkg.Base(name), ".html")] = template.Must(template.New("").Funcs(funcs).ParseFS(files,
				"templates/layout.html", "templates/parts.html", name))
		}
	}
	mux := http.NewServeMux()
	s.routes(mux)
	s.api(mux)
	mux.HandleFunc("GET /static/", s.static)
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "static/robots.txt") })
	mime.AddExtensionType(".mts", "text/plain; charset=utf-8") // some systems take it for a 3D model
	for _, name := range []string{"mldsa44.mjs", "mldsa44.d.mts", "fees.mjs", "fees.d.mts"} {
		mux.HandleFunc("GET /sdk/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=300")
			http.ServeFileFS(w, r, sdk.Files, name)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// A page asked for with a slash at its end is the page without it. One
		// slash in front keeps the target on this site.
		if to := "/" + strings.Trim(r.URL.Path, "/"); to != r.URL.Path && !strings.HasPrefix(to, "/api/") && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			moved(w, r, (&url.URL{Path: to, RawQuery: r.URL.RawQuery}).RequestURI())
			return
		}
		if r.URL.Path != "/rpc" && !strings.HasPrefix(r.URL.Path, "/api/") {
			s.notFound(w, r)
			return
		}
		// This route takes every request, so the mux never answers 405 itself.
		// It still knows which methods a path has.
		var allow []string
		for _, method := range []string{"GET", "HEAD", "OPTIONS", "POST"} {
			if _, route := mux.Handler(&http.Request{Method: method, URL: r.URL, Host: r.Host}); route != "/" {
				allow = append(allow, method)
			}
		}
		if allow == nil {
			s.apiError(w, http.StatusNotFound, "not found")
			return
		}
		w.Header().Set("Allow", strings.Join(allow, ", "))
		s.apiError(w, http.StatusMethodNotAllowed, "method not allowed")
	})
	return headers(mux)
}

// routes are the pages.
func (s *server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /validation", s.validation)

	mux.HandleFunc("GET /operations", s.operations)
	mux.HandleFunc("GET /accounts", s.accounts)
	mux.HandleFunc("GET /paymasters", s.paymasters)
	mux.HandleFunc("GET /bundlers", s.bundlers)
	mux.HandleFunc("GET /entrypoints", s.entryPoints)
	mux.HandleFunc("GET /factories", s.factories)
	mux.HandleFunc("GET /blocks", s.blocks)
	mux.HandleFunc("GET /reasons", s.reasons)

	mux.HandleFunc("GET /op/{hash}", s.op)
	mux.HandleFunc("GET /tx/{hash}", s.tx)
	mux.HandleFunc("GET /tx/{hash}/{index}", s.op)
	mux.HandleFunc("GET /block/{number}", s.block)

	mux.HandleFunc("GET /address/{address}", s.address)
	for _, role := range []string{"account", "entrypoint", "paymaster", "bundler"} {
		mux.HandleFunc("GET /"+role+"/{address}", func(w http.ResponseWriter, r *http.Request) {
			moved(w, r, "/address/"+url.PathEscape(r.PathValue("address")))
		})
	}

	mux.HandleFunc("GET /developers", s.developers)
	mux.HandleFunc("POST /developers", s.developers) // compares a public key, which is too long for an address
	mux.HandleFunc("GET /developers.md", s.guideText)
	mux.HandleFunc("GET /llms.txt", s.llms)
	mux.HandleFunc("GET /api", s.apiPage)

	mux.HandleFunc("GET /simulate", s.simulate)
	mux.HandleFunc("POST /simulate", s.simulate)

	mux.HandleFunc("GET /try", s.try)

	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /live", s.live)
}

// moved leads an old address to the page that has its content now.
func moved(w http.ResponseWriter, r *http.Request, to string) {
	http.Redirect(w, r, to, http.StatusMovedPermanently)
}

// elsewhere leads to the page of what was asked for. No cache keeps that: a hash
// that is not known yet can turn out to be one of a bundle.
func elsewhere(w http.ResponseWriter, r *http.Request, to string) {
	w.Header().Set("Cache-Control", "no-cache")
	http.Redirect(w, r, to, http.StatusFound)
}

// The stylesheets that make up style.css, in the order that decides between
// rules of equal weight.
var sheets = []string{"base", "blocks", "charts", "home", "op", "lists", "address", "dev", "simulate", "try", "phone"}

var style = join(sheets)

func join(names []string) []byte {
	var b bytes.Buffer
	for _, name := range names {
		css, err := files.ReadFile("static/css/" + name + ".css")
		if err != nil {
			panic(err)
		}
		b.Write(css)
	}
	return b.Bytes()
}

// build is a version of the pages: a hash over all files in the program. With
// it in their address, the style and the script can be cached for good.
var build = func() string {
	h := sha256.New()
	fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := files.ReadFile(name)
			fmt.Fprintf(h, "%s %d\n", name, len(b))
			h.Write(b)
		}
		return err
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

func asset(name string) string { return "/static/" + name + "?v=" + build }

func (s *server) static(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	content, err := files.ReadFile(name)
	if name == "static/style.css" {
		content, err = style, nil
	}
	if err != nil || strings.HasPrefix(name, "static/css/") {
		s.notFound(w, r)
		return
	}
	age := "300"
	// The name of a font has its version.
	if r.URL.Query().Get("v") == build || strings.HasPrefix(name, "static/fonts/") {
		age = "31536000, immutable"
	}
	w.Header().Set("Cache-Control", "public, max-age="+age)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
}

// policy lets a page load only our own files, without inline script or style.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// browser is the answer to somebody who asked for a page, see fail.
type browser struct {
	http.ResponseWriter
	host string
}

// Unwrap lets rpc set its deadlines.
func (b browser) Unwrap() http.ResponseWriter { return b.ResponseWriter }

// headers adds the security headers to every response.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=(), payment=(), usb=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups") // a wallet may open a window
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			w = browser{w, r.Host}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), from{}, clientOf(r))))
	})
}

// source is the address of the public repository. The footer links to it, and
// to its license, when it is set.
const source = "https://github.com/Huginn-Tech/opermit"

type menuItem struct{ Text, Href string }

var menu = []menuItem{
	{"User operations", "/operations"}, {"Accounts", "/accounts"}, {"Validation", "/validation"}, {"Paymasters", "/paymasters"},
	{"Bundlers", "/bundlers"}, {"EntryPoints", "/entrypoints"}, {"Developers", "/developers"},
}

// devTabs are the pages under Developers. All have that heading, so that nothing
// moves from one to the next.
var devTabs = []menuItem{{"Guide", "/developers"}, {"API", "/api"}, {"Simulate", "/simulate"}}

// page is what the layout shows. A handler sets the first group, render the
// second.
type page struct {
	Title   string // of the browser tab
	Heading string // in the band
	Note    string // small, beside the heading
	Menu    string // text of the current menu item
	Tab     string // of the current one of devTabs, on a page that has them
	Bare    bool   // the search opens from the bar only
	Data    any

	// Description is what a search result and the preview of a link say.
	// Without one it is that of the site.
	Description string
	Preview     string // title of that preview, where it is not Title

	// Status is the one the figures in Data were loaded with: the script
	// compares it with the latest. Render loads it when a page has no figures.
	Status store.Status

	Base    string // scheme and host
	Path    string // for search engines: the page without its query, or empty
	Query   string
	Live    live
	Bundler bool // the RPC accepts operations
}

func (s *server) status(ctx context.Context) (store.Status, error) {
	return lasting(ctx, &s.cache, "status", func(ctx context.Context) (store.Status, error) {
		at, err := s.db.Position(ctx)
		if err != nil {
			return store.Status{}, err
		}
		return result(ctx, &s.cache, "counts", at, time.Minute, true, s.db.Status)
	})
}

// render writes a page, or with ?part=name only its block "part-name".
func (s *server) render(w http.ResponseWriter, r *http.Request, code int, name string, p page) {
	if p.Status == (store.Status{}) {
		var err error
		if p.Status, err = s.status(r.Context()); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.latest.Store(&p.Status)
	q := r.URL.Query()
	p.Base, p.Query = "https://"+r.Host, q.Get("q")
	// A filter or a later page has rows, and a title, that the page without its query has not.
	given := func(k filterKind) bool { return q.Has(k.Key) }
	if code == http.StatusOK && !q.Has("q") && !q.Has("after") && !slices.ContainsFunc(filterKinds, given) {
		p.Path = strings.ToLower(r.URL.Path)
	}
	p.Live, p.Bundler = liveNow(p.Status), s.bundler != nil
	block := "layout"
	if part := q.Get("part"); part != "" {
		if block = "part-" + part; s.pages[name].Lookup(block) == nil {
			http.NotFound(w, r)
			return
		}
	}
	var buf bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&buf, block, p); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

// fail says that there is no answer now: to a browser on a page, which needs
// nothing from the database, and to a script in a line of text.
func (s *server) fail(w http.ResponseWriter, err error) {
	what, code := "Temporarily unavailable", http.StatusServiceUnavailable
	if refused(err) {
		what, code = "Too many requests at a time", http.StatusTooManyRequests
	} else if !errors.Is(err, context.Canceled) { // the visitor left
		slog.Error("web", "err", err)
	}
	const next = "Try again shortly."
	b, asked := w.(browser)
	if status := s.latest.Load(); asked && status != nil {
		var buf bytes.Buffer
		if err := s.pages["missing"].ExecuteTemplate(&buf, "layout", page{
			Title: what + " · Opermit", Heading: what, Status: *status, Base: "https://" + b.host, Live: liveNow(*status), Bundler: s.bundler != nil,
			Data: map[string]string{"Title": strings.TrimSuffix(next, "."), "Text": ""},
		}); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(code)
			w.Write(buf.Bytes())
			return
		}
	}
	http.Error(w, what+". "+next, code)
}

// missing answers that something ("Operation") does not exist. value is what
// was asked for, or empty. It is shown only when it is a number or hex: any
// other text of a link would read as if we had written it.
func (s *server) missing(w http.ResponseWriter, r *http.Request, what, value, text string) {
	if !isHex.MatchString(value) {
		value = ""
	}
	live := ""
	if what == "Block" && isNumber(value, 15) { // it can be the next one
		live = "head"
	}
	s.render(w, r, http.StatusNotFound, "missing", page{
		Title: what + " not found · Opermit", Heading: what + " not found", Data: map[string]string{
			"Value": value, "Title": strings.TrimSuffix(text, "."), "Text": "", "Href": "/operations", "Back": "All user operations", "Live": live},
	})
}

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.missing(w, r, "Page", "", "No page at this address.")
}

var (
	isHex     = regexp.MustCompile(`^(0[xX])?[0-9a-fA-F]{1,80}$`)
	isHash    = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	isAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	isCursor  = regexp.MustCompile(`^[0-9]{1,12}\.0x[0-9a-f]{64}\.[0-9]{1,6}$`)
)
