package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/store"
)

func TestAddresses(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 191002}, nil })
	kept(context.Background(), &s.cache, store.Status{Head: 191002}, "terms", func(context.Context) ([]store.Term, error) { return nil, nil })
	h := s.handler()
	a := "0x" + strings.Repeat("ab", 20)
	for from, to := range map[string]string{
		"/account/" + a: "/address/" + a, "/entrypoint/" + a: "/address/" + a, "/paymaster/" + a: "/address/" + a,
		"/bundler/" + a: "/address/" + a, "/bundler/%2f%2fexample.org": "/address/%2F%2Fexample.org",
		"/search?q=191,002": "/block/191002", "/rpc": "/developers",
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
	page := get(h, "/search?q=%3Cscript%3Ex").Body.String()
	if strings.Contains(page, "<script>x") || !strings.Contains(page, "&lt;script&gt;x") || !strings.Contains(page, `href="/block/191002"`) {
		t.Error(page)
	}
	if strings.Contains(string(style), "</style") || !strings.Contains(string(style), ".sheet") {
		t.Error("style.css is not joined")
	}
	if code := get(h, "/nowhere?part=none").Code; code != http.StatusNotFound {
		t.Errorf("unknown part: %d", code)
	}
}

func TestNewestBlock(t *testing.T) {
	s, ctx := &server{}, context.Background()
	cached(ctx, &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 10}, nil })
	cached(ctx, &s.cache, "newest", func(context.Context) (store.Status, error) { return store.Status{Head: 11}, nil })
	kept(ctx, s.cache.visitors(), store.Status{}, "block 11", func(context.Context) (blockPage, error) { return blockPage{Number: 11}, nil })
	h := s.handler()
	for path, want := range map[string]int{"/block/11": http.StatusOK, "/block/12": http.StatusNotFound} {
		if got := get(h, path).Code; got != want {
			t.Errorf("%s: %d", path, got)
		}
	}
}
