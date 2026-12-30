package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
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
		if of := r.URL.Query().Get("entryPoint"); of != "0xe" {
			t.Errorf("asked EntryPoint %q", of)
		}
		w.Write([]byte(`{"block": 7, "balance": 12, "code": 23}`))
	}))
	defer node.Close()
	s, ctx := &server{bundler: newBundler(node.URL)}, context.Background()
	for range 2 {
		if a := s.accountState(ctx, "0x1", "0xe"); a == nil || a.Block != 7 || a.Balance.Int64() != 12 || a.Code != 23 {
			t.Fatalf("state: %+v", a)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times for two visitors", n)
	}
	start := time.Now()
	if a := s.accountState(ctx, "0xslow", "0xe"); a != nil || time.Since(start) > 2*stateWait {
		t.Errorf("a slow answer: %+v after %v", a, time.Since(start))
	}
	if a := (&server{}).accountState(ctx, "0x1", "0xe"); a != nil {
		t.Errorf("without a bundler: %+v", a)
	}
}

// Only the paymaster of the bundler has a budget, and only while it answers.
func TestSponsorshipOfPaymaster(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"sponsorship": {"paymaster": "0xa", "dailyBudget": "40", "remainingToday": "30"}}`))
	}))
	s, ctx := &server{bundler: newBundler(node.URL)}, context.Background()
	if of := s.sponsorship(ctx, "0xa"); of == nil || of.Left != "30" {
		t.Errorf("its own: %+v", of)
	}
	if of := s.sponsorship(ctx, "0xb"); of != nil {
		t.Errorf("another: %+v", of)
	}
	p := &addressPage{Role: "paymaster", Budget: &bundle.Sponsorship{Budget: "40000000000000000", Left: "39120000000000000"}}
	if f := p.Overview()[1]; f.Label != "Daily budget" || plain(f.Value) != "0.04 QMS0.03912 left today" {
		t.Errorf("budget: %+v", f)
	}
	node.Close()
	for name, s := range map[string]*server{"no bundler": {}, "no answer": {bundler: newBundler(node.URL)}} {
		if of := s.sponsorship(ctx, "0xa"); of != nil {
			t.Errorf("%s: %+v", name, of)
		}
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

// The list of replaceKeys is offered only when it has the changes the page counts.
func TestKeyList(t *testing.T) {
	p := &addressPage{List: "/operations?sender=0x1", KeyTotal: 8}
	for ops, want := range map[int]string{0: "", 7: "", 8: "/operations?sender=0x1&call=0xb67c23c3"} {
		p.Figures.Common = map[string]store.Common{"function": {Top: []store.Shared{{Value: "send", Ops: 8}, {Value: replaceKeys, Ops: ops}}}}
		if got := p.KeyList(); got != want {
			t.Errorf("%d operations: %q", ops, got)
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

func TestCallTargets(t *testing.T) {
	for all, want := range map[int]string{1: "Call target", 9: "Call targets"} {
		p := &addressPage{Role: "account"}
		p.Figures.Common = map[string]store.Common{"target": {Top: []store.Shared{{Value: mldsa, Ops: 2}}, All: all}}
		if facts := p.Overview(); facts[len(facts)-1].Label != want {
			t.Errorf("%d: %q, want %q", all, facts[len(facts)-1].Label, want)
		}
	}
}

func TestSponsoredOfBundler(t *testing.T) {
	p := &addressPage{Role: "bundler", List: "/operations?bundler=0xb"}
	p.Figures.SponsoredOps = 170
	for _, f := range p.Overview() {
		if f.Label == "Sponsored" && !strings.Contains(string(f.Value), ">170 operations</a>") {
			t.Errorf("sponsored: %+v", f)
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
		{store.Cost{Verifier: verifier}, ">MLDSAVerifier<", `2,485<span class="opt"> bytes</span></a>`},
	} {
		c.cost.Latest = store.Op{Verifier: c.cost.Verifier}
		z := store.Size{Bytes: 2485, Cost: c.cost, Parts: []store.Cost{c.cost}}
		p := &addressPage{Role: "paymaster", Sizes: []store.Size{z}}
		if got := string(p.SizeCell(z)); !strings.Contains(got, c.cell) {
			t.Errorf("cell: %s, want %s", got, c.cell)
		}
		if got := string(p.SizeAlone(z)); strings.Contains(got, c.cell) != (c.cost.Scheme != "") {
			t.Errorf("cell beside the verifier: %s", got)
		}
		if got := string(p.SizeFacts()[0].Value); !strings.Contains(got, c.fact) {
			t.Errorf("fact: %s, want %s", got, c.fact)
		}
	}
	// A verifier says what it checks, and not its own name.
	for name, want := range map[string]string{aa.MLDSA44: ">ML-DSA-44</a>", "": `<span class="by"></span>`} {
		c := store.Cost{Verifier: verifier, Scheme: name}
		z := store.Size{Bytes: 2485, Cost: c, Parts: []store.Cost{c}}
		p := &addressPage{Role: "verifier", Sizes: []store.Size{z}}
		if got := string(p.SizeCell(z)); !strings.Contains(got, want) || strings.Contains(got, "MLDSAVerifier") {
			t.Errorf("cell of the verifier: %s, want %s", got, want)
		}
		if got := string(p.SizeFacts()[0].Value); strings.Contains(got, ">ML-DSA-44</a>") != (name != "") {
			t.Errorf("fact of the verifier: %s", got)
		}
	}
	// One account before and after it moved to another verifier.
	two := size(2420, testCost(mldsa, 3, 9), testCost("0x1a4906c229762b55c89c9bb945e3e123860d4d30", 1, 9))
	if got := string((&addressPage{}).CheckedBy(two)); !strings.Contains(got, ">2 verifiers<") || !strings.Contains(got, "MLDSA44Verifier 4d30, 1 operation") {
		t.Errorf("two verifiers: %s", got)
	}
}

func TestShareOfVerifier(t *testing.T) {
	for gas, want := range map[int64]string{1: "&lt;0.1%<", 5000: "50.0%<"} {
		p := &addressPage{Role: "verifier", Sizes: []store.Size{size(65, testCost(mldsa, 1, gas))}, Everyone: []store.Size{size(2420, testCost("", 1, 10000))}}
		facts := p.SizeFacts()
		if f := facts[len(facts)-1]; f.Label != "Share" || !strings.HasPrefix(string(f.Value), want) {
			t.Errorf("%d gas of 10,000: %+v, want %s", gas, f, want)
		}
	}
}

// Rows of signature sizes stand by count, whatever came last.
func TestOrderOfSizes(t *testing.T) {
	at := func(bytes, ops, hour int) store.Size {
		z := size(bytes, testCost(mldsa, ops, 9))
		z.Latest = store.Op{SignatureBytes: bytes, Time: time.Date(2026, 12, 30, hour, 0, 0, 0, time.UTC)}
		return z
	}
	for role, want := range map[string][]int{"account": {65, 2336, 2304}, "bundler": {65, 2304, 2336}} {
		p := &addressPage{Role: role, Ops: []store.Op{{}}, Sizes: []store.Size{at(2336, 1, 9), at(2304, 1, 8), at(65, 3, 7)}}
		p.order()
		var got []int
		for _, z := range p.Sizes {
			got = append(got, z.Bytes)
		}
		if !slices.Equal(got, want) || p.Drawn.SignatureBytes != 2336 {
			t.Errorf("%s: %v with %d drawn, want %v", role, got, p.Drawn.SignatureBytes, want)
		}
		if fact := string(p.SizeFacts()[0].Value); !strings.Contains(fact, "#2336") {
			t.Errorf("%s: the size beside the drawing is %s", role, fact)
		}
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
