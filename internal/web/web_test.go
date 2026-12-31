package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestAddresses(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 191002}, nil })
	kept(context.Background(), &s.cache, store.Status{Head: 191002}, "terms", func(context.Context) ([]store.Term, error) { return nil, nil })
	kept(context.Background(), &s.cache, store.Status{Head: 191002}, "reasons", func(context.Context) ([]store.Failure, error) { return nil, nil })
	h := s.handler()
	a := "0x" + strings.Repeat("ab", 20)
	for from, to := range map[string]string{
		"/account/" + a: "/address/" + a, "/entrypoint/" + a: "/address/" + a, "/paymaster/" + a: "/address/" + a,
		"/bundler/" + a: "/address/" + a, "/bundler/%2f%2fexample.org": "/address/%2F%2Fexample.org",
		"/search?q=191,002": "/block/191002", "/search?q=Block+191,002": "/block/191002", "/search?q=https://opermit.huginn.tech/block/191002": "/block/191002", "/rpc": "/developers", "/api/v1": "/api#rest",
		"/try/": "/try", "/api/": "/api", "/operations/?outcome=failed": "/operations?outcome=failed", "/address/" + a + "/": "/address/" + a,
		"/api/v1/operations/": "", "/%2Fexample.org/": "/example.org", "/%2F%2Fexample.org/%2F": "/example.org", "/%5Cexample.org/": "/%5Cexample.org",
		"/%2F%5Cexample.org/": "/%5Cexample.org", "/%09/example.org/": "/%09/example.org", "/https://example.org/": "/https:/example.org/",
	} {
		if got := get(h, from).Header().Get("Location"); got != to {
			t.Errorf("%s leads to %q", from, got)
		}
	}
	for path, want := range map[string]string{
		"/static/style.css": "public, max-age=300", "/static/style.css?v=0": "public, max-age=300", asset("style.css"): "public, max-age=31536000, immutable",
		"/static/fonts/chivo-mono-1.woff2": "public, max-age=31536000, immutable", "/static/css/base.css": "no-cache", "/nowhere": "no-cache",
	} {
		if got := get(h, path).Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: %q", path, got)
		}
	}
	for _, path := range []string{"/sdk/mldsa44.d.mts", "/sdk/fees.d.mts"} {
		if got := get(h, path); got.Code != http.StatusOK || got.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s: %d %q", path, got.Code, got.Header().Get("Content-Type"))
		}
	}
	page := get(h, "/search?q=%3Cscript%3Ex").Body.String()
	if strings.Contains(page, "<script>x") || !strings.Contains(page, "&lt;script&gt;x") || !strings.Contains(page, `href="/block/191002"`) {
		t.Error(page)
	}
	if strings.Contains(string(style), "</style") || !strings.Contains(string(style), ".sheet") {
		t.Error("style.css is not joined")
	}
	hash := "0x" + strings.Repeat("ab", 32)
	for _, path := range []string{"/op/", "/tx/", "/tx/" + hash + "/", "/block/", "/address/"} {
		if got := get(h, path+"0.%20Send%205%20QMS"); got.Code != http.StatusNotFound || strings.Contains(got.Body.String(), "Send 5") {
			t.Errorf("%s: %d with the text of the link", path, got.Code)
		}
	}
	if got := get(h, "/address/0x12ab").Body.String(); !strings.Contains(got, ">0x12ab<") {
		t.Error("an address that is cut off does not show")
	}
	if code := get(h, "/nowhere?part=none").Code; code != http.StatusNotFound {
		t.Errorf("unknown part: %d", code)
	}
}

func TestNewestBlock(t *testing.T) {
	s, ctx := &server{}, context.Background()
	cached(ctx, &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 10}, nil })
	cached(ctx, &s.cache, "newest", func(context.Context) (store.Status, error) { return store.Status{Head: 11}, nil })
	kept(ctx, s.cache.visitors(), store.Status{}, "block 11", func(context.Context) (blockPage, error) {
		return blockPage{Number: 11, group: group{Total: 2}}, nil
	})
	h := s.handler()
	for path, want := range map[string]int{"/block/11": http.StatusOK, "/block/12": http.StatusNotFound} {
		if got := get(h, path).Code; got != want {
			t.Errorf("%s: %d", path, got)
		}
	}
	if got := get(h, "/block/11").Body.String(); !strings.Contains(got, `<meta name="description" content="Block 11 on QMS Testnet, 2 user operations.">`) {
		t.Error("a block has no description of its own")
	}
	if got := get(h, "/block/12").Body.String(); !strings.Contains(got, `id="missing" data-live="head"`) {
		t.Error("a block that is not there yet does not come to its page")
	}
	if got := get(h, "/block/abc").Body.String(); strings.Contains(got, "data-live") {
		t.Error("what is no block number is asked for with every block")
	}
}

// Search engines are told the address of a page without its query, unless that
// is another page.
func TestCanonical(t *testing.T) {
	s := &server{}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 9}, nil })
	h := s.handler()
	for path, want := range map[string]string{
		"/": "/", "/operations": "/operations", "/operations?utm_source=x": "/operations", "/accounts?sort=gas": "/accounts", "/op/0xAB": "/op/0xab",
		"/operations?outcome=failed": "", "/operations?before=1.0x12.3": "", "/blocks?before=9": "", "/accounts?after=0x12": "", "/search?q=9": "",
	} {
		w := httptest.NewRecorder()
		s.render(w, httptest.NewRequest(http.MethodGet, path, nil), http.StatusOK, "search", page{Data: []match{}, Status: store.Status{Head: 9}})
		if _, got, _ := strings.Cut(w.Body.String(), `<link rel="canonical" href="https://example.com`); !strings.HasPrefix(got, want+`"`) && got+want != "" {
			t.Errorf("%s: %.40s", path, got)
		}
	}
	if got := get(h, "/nowhere"); got.Code != http.StatusNotFound || strings.Contains(got.Body.String(), "canonical") {
		t.Error("a page that does not exist has an address")
	}
}

// A browser gets a page when there is no answer, without the database. A script
// gets a line of text.
func TestFail(t *testing.T) {
	s := &server{}
	h := s.handler()
	ask := func(path, accept string) *httptest.ResponseRecorder {
		r, w := httptest.NewRequest(http.MethodGet, path, nil), httptest.NewRecorder()
		r.Header.Set("Accept", accept)
		h.ServeHTTP(w, r)
		return w
	}
	const html, line = "text/html,*/*;q=0.8", "Temporarily unavailable. Try again shortly.\n"
	if got := ask("/operations", html); got.Code != http.StatusServiceUnavailable || got.Body.String() != line {
		t.Errorf("before any page: %d %s", got.Code, got.Body)
	}
	s.latest.Store(&store.Status{Head: 191002})
	got := ask("/operations", html)
	if text := got.Body.String(); got.Code != http.StatusServiceUnavailable || got.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(text, "<h1>Temporarily unavailable</h1>") || !strings.Contains(text, "Try again shortly") || !strings.Contains(text, "191,002") || strings.Contains(text, `class="more"`) {
		t.Errorf("a browser: %d %s", got.Code, text)
	}
	if got := ask("/operations", "*/*"); got.Code != http.StatusServiceUnavailable || got.Body.String() != line {
		t.Errorf("a script: %d %s", got.Code, got.Body)
	}
	if got := ask("/api/v1/status", html); got.Code != http.StatusServiceUnavailable || got.Header().Get("Content-Type") != "application/json" {
		t.Errorf("the API: %d %s", got.Code, got.Body)
	}
	w := httptest.NewRecorder()
	if s.fail(browser{w, ""}, errLoads); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "<h1>Too many requests at a time</h1>") {
		t.Errorf("too many: %d %s", w.Code, w.Body)
	}
}

// A screen reader lists the tables of a page by their names.
func TestTableNames(t *testing.T) {
	names, _ := files.ReadDir("templates")
	for _, f := range names {
		text, _ := files.ReadFile("templates/" + f.Name())
		for _, table := range regexp.MustCompile(`<table[^>]*>`).FindAllString(string(text), -1) {
			if !strings.Contains(table, "aria-label=") {
				t.Errorf("%s: %s", f.Name(), table)
			}
		}
	}
}
