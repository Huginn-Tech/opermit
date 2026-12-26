package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestReadAddress(t *testing.T) {
	const entry = "0x0000000071727de22e5e9d8baf0edac6f37da032"
	for _, c := range []struct {
		given, want string
		fits        bool
	}{
		{entry, entry, true},
		{entry[2:], entry, true},
		{"0X" + strings.ToUpper(entry[2:]), entry, true},
		{"0x0000000071727De22E5E9d8BAf0edAc6f37da032", entry, true},
		{"0x0000000071727De22E5E9d8BAf0edAc6f37dA032", entry, false},
		{entry[:41], "", false},
		{entry + "0", "", false},
		{"0x" + strings.Repeat("g", 40), "", false},
		{"", "", false},
	} {
		if got, fits := readAddress(c.given); got != c.want || fits != c.fits {
			t.Errorf("%q: %q, %v", c.given, got, fits)
		}
	}
}

func TestAccountState(t *testing.T) {
	var asked atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path == "/account/0xslow" {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			return
		}
		w.Write([]byte(`{"block": 7, "balance": 12, "code": 23}`))
	}))
	defer node.Close()
	s, ctx := &server{bundler: newBundler(node.URL)}, context.Background()
	for range 2 {
		if a := s.accountState(ctx, "0x1"); a == nil || a.Block != 7 || a.Balance.Int64() != 12 || a.Code != 23 {
			t.Fatalf("state: %+v", a)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times for two visitors", n)
	}
	start := time.Now()
	if a := s.accountState(ctx, "0xslow"); a != nil || time.Since(start) > 2*stateWait {
		t.Errorf("a slow answer: %+v after %v", a, time.Since(start))
	}
	if a := (&server{}).accountState(ctx, "0x1"); a != nil {
		t.Errorf("without a bundler: %+v", a)
	}
}

func TestAddressFact(t *testing.T) {
	p := &addressPage{List: "/operations?sender=0x1"}
	if f := p.most("Bundler", "Bundlers", []addressValue{{Value: "x", Name: "x", Ops: 5}}, 1, 5); f.Label != "Bundler" || f.Ops != 0 || f.More != 0 {
		t.Errorf("one value of all operations: %+v", f)
	}
	f := p.most("Bundler", "Bundlers", []addressValue{{Value: "x", Name: "x", Ops: 5}, {Value: "y", Name: "y", Ops: 1}}, 4, 9)
	if f.Label != "Bundlers" || f.Ops != 5 || f.More != 3 || f.MoreTip != "y, 1 operation\nand 2 more" {
		t.Errorf("four values: %+v", f)
	}
}

// An address without code is not called a contract.
func TestAddressWord(t *testing.T) {
	sent := store.AddressFigures{Common: map[string]store.Common{"function": {Top: []store.Shared{{Value: "send"}}}}}
	called := store.AddressFigures{Common: map[string]store.Common{"function": {Top: []store.Shared{{Value: "0xa9059cbb"}}}}}
	for _, c := range []struct {
		page addressPage
		want string
	}{
		{addressPage{}, "Address"},
		{addressPage{Role: "contract", Figures: sent}, "Address"},
		{addressPage{Role: "contract", Figures: called}, "Contract"},
		{addressPage{Role: "contract", Figures: called, NoCode: true}, "Address"},
		{addressPage{Role: "account"}, "Account"},
	} {
		if got := c.page.Word(); got != c.want {
			t.Errorf("%s: %s, want %s", c.page.Role, got, c.want)
		}
	}
}

// An account that no operation created may still have come from a factory.
func TestFactoryOfAccount(t *testing.T) {
	for _, f := range (&addressPage{Role: "account"}).Overview() {
		if f.Label == "Factory" && f.Value == "" {
			t.Error("the page says that the account has no factory")
		}
	}
}

// The card of signatures names the scheme, as the rows below it do.
func TestSchemeOfAddress(t *testing.T) {
	const verifier = "0x40df7e23f0ff67f6819169c1e77e61bd4541e117"
	for _, c := range []struct {
		cost       store.Cost
		cell, fact string
	}{
		{store.Cost{Verifier: verifier, Scheme: aa.MLDSA44}, ">ML-DSA-44</a>", ">ML-DSA-44</a>"},
		{store.Cost{OwnCode: true, Scheme: aa.LMS}, ">LMS</a>", ">LMS</a>"},
		{store.Cost{Verifier: verifier}, ">MLDSAVerifier<", "2,485 bytes</a>"},
	} {
		c.cost.Latest = store.Op{Verifier: c.cost.Verifier}
		z := store.Size{Bytes: 2485, Cost: c.cost, Parts: []store.Cost{c.cost}}
		p := &addressPage{Role: "paymaster", Sizes: []store.Size{z}}
		if got := string(p.SizeCell(z)); !strings.Contains(got, c.cell) {
			t.Errorf("cell: %s, want %s", got, c.cell)
		}
		if got := string(p.SizeFacts()[0].Value); !strings.Contains(got, c.fact) {
			t.Errorf("fact: %s, want %s", got, c.fact)
		}
	}
	// One account before and after it moved to another verifier.
	two := size(2420, testCost(mldsa, 3, 9), testCost("0x1a4906c229762b55c89c9bb945e3e123860d4d30", 1, 9))
	if got := string((&addressPage{}).CheckedBy(two)); !strings.Contains(got, ">2 verifiers<") || !strings.Contains(got, "MLDSA44Verifier 4d30, 1 operation") {
		t.Errorf("two verifiers: %s", got)
	}
}

// An account is compared with those whose signatures the same contract checked.
func TestSameSize(t *testing.T) {
	cost := func(verifier string, ops int, median int64) store.Cost {
		return store.Cost{Verifier: verifier, Ops: ops, Median: median}
	}
	size := func(whole store.Cost, parts ...store.Cost) store.Size {
		return store.Size{Bytes: 2485, Cost: whole, Parts: parts}
	}
	everyone := []store.Size{size(cost("", 96, 58), cost("0xa", 90, 59), cost("0xb", 1, 12), cost("", 5, 7))}
	for name, c := range map[string]struct {
		own        store.Size
		value, url string
	}{
		"a verifier many use":         {size(cost("0xa", 1, 59), cost("0xa", 1, 59)), ">59<", "&verifier=0xa"},
		"a verifier nobody else uses": {size(cost("0xb", 1, 12), cost("0xb", 1, 12)), string(dash), ""},
		"no verifier":                 {size(cost("", 1, 7), cost("", 1, 7)), ">7<", "&verifier=none"},
		"two verifiers":               {size(cost("", 2, 30), cost("0xa", 1, 59), cost("0xb", 1, 12)), ">58<", "&outcome=included"},
		"another size":                {store.Size{Bytes: 65, Parts: []store.Cost{{}}}, string(dash), ""},
	} {
		p := &addressPage{Role: "account", Sizes: []store.Size{c.own}, Everyone: everyone}
		facts := p.SizeFacts()
		f := facts[len(facts)-1]
		if f.Label != "All accounts" || !strings.Contains(string(f.Value), c.value) || !strings.HasSuffix(f.OpsLink, c.url) || (f.OpsLink == "") != (c.url == "") ||
			strings.Contains(string(f.Value), "and verifier") != strings.Contains(c.url, "verifier") {
			t.Errorf("%s: %+v", name, f)
		}
	}
}
