package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestTry(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	status := store.Status{Head: 195127, Finalized: 195124, Time: time.Now()}
	blocks := make([]store.RecentBlock, 14)
	for i := range blocks {
		blocks[i] = store.RecentBlock{Number: status.Head - int64(i), Time: status.Time.Add(time.Duration(-9*i) * time.Second)}
	}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return status, nil })
	cached(context.Background(), &s.cache, "try 0 195127", func(context.Context) (tryPage, error) {
		created := []store.Op{{GasUsed: 7_000_000}, {GasUsed: 9_000_000}, {GasUsed: 7_100_000}, {GasUsed: 7_160_001}, {}}
		return newTryPage(created, []store.Op{{GasUsed: 1_371_000}}, nil, latest(blocks, status.Finalized)), nil
	})
	h := s.handler()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	res := get("/try")
	page := res.Body.String()
	for _, want := range []string{
		`<h1>Live demo</h1>`, `data-kit="` + asset("mldsa44.js"), `src="` + asset("try.js"),
		`<span data-tip="Median of 4 operations">7,130,001</span>`, `data-fig="call"><span data-tip="Median of 1 operation">1,371,000</span>`, `<rect width="1371000"`,
		`data-fig="replace"><span class="dim">–</span>`, `id="latest"`, `id="wallet" type="button">Connect wallet</button>`,
		`<b>Included</b><span class="dim">Next block</span>`, `<b>Finalized</b><span class="dim">2 blocks later</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("no %s in %s", want, page)
		}
	}
	// Only this page may ask the node of the chain and show pictures that are not of the site.
	if p := res.Header().Get("Content-Security-Policy"); !strings.Contains(p, "connect-src 'self' "+nodeRPC+";") || !strings.Contains(p, "img-src 'self' data:;") || !strings.Contains(p, "script-src 'self';") {
		t.Error(p)
	}
	if p := get("/nothing").Header().Get("Content-Security-Policy"); p != policy {
		t.Error(p)
	}
	if mark := get("/try?part=mark&q=%3Cscript%3E").Body.String(); !strings.HasPrefix(mark, `<svg class="glyph" width="26"`) || strings.Contains(mark, "script") {
		t.Error(mark)
	}
}
