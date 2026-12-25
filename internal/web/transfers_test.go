package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestTransferAmount(t *testing.T) {
	places := func(n int) bundle.TokenInfo { return bundle.TokenInfo{Decimals: &n} }
	for _, c := range []struct {
		value, id string
		token     bundle.TokenInfo
		want      string
	}{
		{"25000000000000000000", "", places(18), "25"},
		{"1", "", places(18), `<span data-tip="0.000000000000000001">&lt;0.000001</span>`},
		{"1234567891", "", places(6), `1,234.567891`},
		{"12345678912", "", places(7), `<span data-tip="1,234.5678912">1,234.567891</span>`},
		{"1500", "", places(0), "1,500"},
		{"0", "", places(18), "0"},
		{"1500", "", bundle.TokenInfo{}, "1,500 base units"},
		{maxUint256, "", places(0), `<span data-tip="` + num(maxUint256) + `">1.157e77</span>`},
		{maxUint256, "", places(18), `">1.157e59</span>`},
		{"", "1234", bundle.TokenInfo{}, "#1234"},
		{"", maxUint256, bundle.TokenInfo{}, `<span data-tip="` + maxUint256 + `">#115792…9935</span>`},
	} {
		got := string(transfer{store.Transfer{Value: c.value, TokenID: c.id}, c.token}.Amount())
		if got != c.want && !(strings.HasPrefix(c.want, `">`) && strings.HasSuffix(got, c.want)) {
			t.Errorf("%s%s: %s", c.value, c.id, got)
		}
	}
}

// However many pages are opened at once, few tokens are asked at a time.
func TestTokensAtOnce(t *testing.T) {
	var running, most atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := running.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
		fmt.Fprint(w, `{"symbol":"X","decimals":18}`)
	}))
	defer node.Close()
	s, ctx := &server{bundler: newBundler(node.URL)}, context.Background()
	var pages sync.WaitGroup
	for i := range 8 {
		o := store.Op{TxHash: fmt.Sprint(i), LogEnd: 10}
		list := transfers{Total: 10}
		for j := range list.Total {
			list.List = append(list.List, transfer{Transfer: store.Transfer{Token: fmt.Sprintf("0x%d%d", i, j), Value: "1"}})
		}
		result(ctx, s.cache.visitors(), "transfers "+path(o), "", time.Minute, true, func(context.Context) (transfers, error) { return list, nil })
		pages.Go(func() {
			if got, err := s.transfers(ctx, o); err != nil || len(got.List) != list.Total || got.List[9].Symbol != "X" {
				t.Errorf("page %d: %+v, %v", i, got, err)
			}
		})
	}
	pages.Wait()
	if n := most.Load(); n > tokenRuns {
		t.Errorf("%d tokens asked at once", n)
	}
}
