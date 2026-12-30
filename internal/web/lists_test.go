package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// listServer has a status and no database.
func listServer() http.Handler {
	s := &server{}
	h := s.handler()
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) {
		return store.Status{Head: 100, Ops: 3}, nil
	})
	return h
}

func get(h http.Handler, address string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", address, nil))
	return w
}

func TestFilterUnreadable(t *testing.T) {
	h := listServer()
	for _, k := range filterKinds {
		if k.Key == "reason" { // any text is one
			continue
		}
		other := "payer=account"
		if k.Key == "payer" {
			other = "size=65"
		}
		w := get(h, "/operations?"+other+"&"+k.Key+"=%3Cx%3E")
		body := html.UnescapeString(w.Body.String())
		if w.Code != 400 || !strings.Contains(body, "Invalid filter: "+k.Name) || !strings.Contains(body, k.Form) {
			t.Errorf("%s: %d\n%s", k.Key, w.Code, body)
		}
		if want := `href="/operations?` + other + `"`; !strings.Contains(body, want) {
			t.Errorf("%s: no way back %s", k.Key, want)
		}
	}
	if body := get(h, "/entrypoints?sort=x").Body.String(); !strings.Contains(body, ">All EntryPoints</a>") {
		t.Error("the button does not name the list:", body)
	}
	for _, address := range []string{"/accounts?sort=x", "/bundlers?sort=fees", "/accounts?after=x", "/blocks?before=x", "/blocks?before=-1"} {
		if w := get(h, address); w.Code != 400 {
			t.Errorf("%s: %d", address, w.Code)
		}
	}
}

// A form sends its empty fields too; the address to share has none.
func TestFilterForm(t *testing.T) {
	w := get(listServer(), "/operations?size=&payer=paymaster&entryPoint=&reason=&before=")
	if to := w.Header().Get("Location"); w.Code != 303 || to != "/operations?payer=paymaster" {
		t.Errorf("%d %s", w.Code, to)
	}
}

// The menu of signatures sends a scheme or a size under one name.
func TestSignatureForm(t *testing.T) {
	for query, want := range map[string]string{
		"signature=ML-DSA-44&payer=":          "/operations?scheme=ML-DSA-44",
		"signature=SPHINCS%2B&size=6176":      "/operations?scheme=SPHINCS%2B&size=6176",
		"signature=2420&size=2912&payer=none": "/operations?payer=none&size=2420",
		"signature=&size=2912":                "/operations?size=2912",
		"signature=":                          "/operations",
	} {
		w := get(listServer(), "/operations?"+query)
		if to := w.Header().Get("Location"); w.Code != 303 || to != want {
			t.Errorf("%s: %d %s", query, w.Code, to)
		}
	}
}

func TestSignaturePicker(t *testing.T) {
	schemes := []store.Scheme{{Ops: 12}, {Name: aa.MLDSA44, Ops: 9}, {Name: aa.LMS, Ops: 3}}
	sizes := []store.Size{{Bytes: 2912, Cost: store.Cost{Scheme: aa.MLDSA44}}, {Bytes: 416, Cost: store.Cost{ECDSA: true}}, {Bytes: 65, Cost: store.Cost{ECDSA: true}}}
	for _, c := range []struct{ query, text, want string }{
		{"", "", "Type: any ML-DSA-44 LMS 65; Size: 416 2912;"},
		{"scheme=any", "Post-quantum", "Type: any ML-DSA-44 LMS 65; Size: 416 2912;"},
		{"size=65", "ECDSA, 65 bytes", "Type: any ML-DSA-44 LMS 65; Size: 416 2912;"},
		{"size=2912", "2,912 bytes", "Type: any ML-DSA-44 LMS 65; Size: 416 2912;"},
		{"size=2912&scheme=LMS", "LMS", "Type: any ML-DSA-44 LMS 65; Size: 416 2912;"},
		{"size=7", "7 bytes", "Type: any ML-DSA-44 LMS 65; Size: 416 2912 7;"},
		{"scheme=WOTS", "WOTS", "Type: any ML-DSA-44 LMS 65 WOTS; Size: 416 2912;"},
	} {
		q, _ := url.ParseQuery(c.query)
		p, got := signaturePicker(q, schemes, sizes), []string{}
		for _, g := range p.Groups {
			values := ""
			for _, o := range g.Options {
				values += " " + o.Value
			}
			got = append(got, g.Name+":"+values+";")
		}
		if p.Text != c.text || strings.Join(got, " ") != c.want {
			t.Errorf("%s: %q, %s", c.query, p.Text, got)
		}
	}
}

func TestListLink(t *testing.T) {
	q := url.Values{"payer": {"account"}, "before": {"9.0x1.0"}, "outcome": {"failed"}}
	for _, c := range []struct{ key, value, want string }{
		{"outcome", "", "/operations?payer=account"},
		{"outcome", "reverted", "/operations?outcome=reverted&payer=account"},
		{"reason", "a & b", "/operations?outcome=failed&payer=account&reason=a+%26+b"},
	} {
		if got := listLink("/operations", q, c.key, c.value); got != c.want {
			t.Errorf("%s=%s: %s", c.key, c.value, got)
		}
	}
	if len(q) != 3 {
		t.Error("the parameters have changed", q)
	}
	if got := listLink("/operations", url.Values{"payer": {"account"}}, "payer", ""); got != "/operations" {
		t.Error(got)
	}
}

func TestFilterText(t *testing.T) {
	for _, c := range []struct{ key, value, want string }{
		{"size", "2912", "2,912 bytes"},
		{"payer", "none", "Not charged"},
		{"entryPoint", "0x0000000071727de22e5e9d8baf0edac6f37da032", "EntryPoint v0.7"},
		{"verifier", "none", "None"},
		{"verifier", "0x40df7e23f0ff67f6819169c1e77e61bd4541e117", "MLDSAVerifier"},
		{"reason", "none", "No reason given"},
		{"reason", "AA25 invalid account nonce", "AA25 Invalid nonce"},
		{"reason", "execution reverted", "Call reverted"},
		{"reason", "Faucet: nothing to claim", "Nothing to claim"},
		{"reason", strings.Repeat("É", 1000), strings.Repeat("É", 79) + "…"},
		{"outcome", "included", "Included"},
		{"call", "0xa9059cbb", "transfer"},
		{"call", "0x12345678", "0x12345678"},
		{"day", "2026-12-20", "20 Dec"},
	} {
		i := slices.IndexFunc(filterKinds, func(k filterKind) bool { return k.Key == c.key })
		if got := filterKinds[i].text(c.value, nil); got != c.want {
			t.Errorf("%s=%s: %q, want %q", c.key, c.value, got, c.want)
		}
	}
}

// A message has the name that the list of reasons gives it, and one that no
// operation has stays out of the title.
func TestChosen(t *testing.T) {
	reasons := []store.Failure{{Raw: "AA24 signature error", Outcomes: []string{aa.Failed}}, {Outcomes: []string{aa.Failed}}}
	for q, want := range map[string]string{
		"":                            "",
		"outcome=failed&size=2420":    "Signature size: 2,420 bytes · Status: Failed · ",
		"reason=AA24+signature+error": "Reason: AA24 signature error · ",
		"reason=none&before=9.0x1.0":  "Reason: No reason given · ",
		"reason=Moved&payer=none":     "Fee payer: Not charged · ",
	} {
		if values, _ := url.ParseQuery(q); chosen(values, reasons) != want {
			t.Errorf("%s: %q", q, chosen(values, reasons))
		}
	}
}

func TestOrder(t *testing.T) {
	rows := []store.Party{{Address: "a", Median: 5}, {Address: "b"}, {Address: "c", Median: 9}, {Address: "d", Median: 5}, {Address: "e"}}
	value := func(p store.Party) float64 { return measured(p.Median) }
	names := func(rows []store.Party) (s string) {
		for _, r := range rows {
			s += r.Address
		}
		return s
	}
	// Equal rows keep their order, and those without a value are last.
	if down, up := names(order(rows, value, false)), names(order(rows, value, true)); down != "cadbe" || up != "adcbe" {
		t.Error(down, up)
	}
	if names(rows) != "abcde" {
		t.Error("the list that others share has changed")
	}
}

func TestCutList(t *testing.T) {
	all := make([]int, 120)
	for i := range all {
		all[i] = i
	}
	cut := func(after string) ([]int, more) {
		return cutList(all, func(n int) string { return num(n) }, after, func(last string) string { return "?after=" + last })
	}
	for _, c := range []struct {
		after                 string
		from, to, first, show int
		href                  string
	}{
		{"", 0, 49, 1, 50, "?after=49"},
		{"49", 50, 99, 51, 100, "?after=99"},
		{"99", 100, 119, 101, 120, ""},
		{"gone", 0, 49, 1, 50, "?after=49"},
	} {
		rows, next := cut(c.after)
		if rows[0] != c.from || rows[len(rows)-1] != c.to || next != (more{First: c.first, Shown: c.show, Total: 120, Href: c.href}) {
			t.Errorf("after %q: %d to %d, %+v", c.after, rows[0], rows[len(rows)-1], next)
		}
	}
	if rows, next := cut("119"); len(rows) != 0 || next.Href != "" {
		t.Error(rows, next)
	}
}

func TestRankCells(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	r := rankRow{Role: "account", List: "/operations?sender=0x1", Party: store.Party{Address: "0x40df7e23f0ff67f6819169c1e77e61bd4541e117",
		Ops: 1234, Version: "<b>", First: at, Last: at, Sizes: []int{65, 2304, 2912}, Latest: store.Op{Outcome: aa.Success, SignatureBytes: 2304},
		EntryPoints: []string{"0x0000000071727de22e5e9d8baf0edac6f37da032", "0x238fcce01e9dc3279c0b0868fcfb2ca3e1ed2152"}}}
	for key, want := range map[string]string{
		"name":    r.Address,
		"version": "&lt;b&gt;",
		"ops":     `<a class="lk" href="/operations?sender=0x1">1,234</a>`,
		"sig":     "data-tip=\"Other sizes\n65, 2,912 bytes\">+2",
		"median":  string(dash),
		"fees":    string(dash),
		"point":   "data-tip=\"EntryPoint v0.7\n0x238f…2152\">2 EntryPoints",
		"last":    "1h 00m ago",
	} {
		if got := string(r.Cell(key)); !strings.Contains(got, want) {
			t.Errorf("%s: %s", key, got)
		}
	}
	r.Fees = "0"
	if got := string(r.Cell("fees")); !strings.Contains(got, ">0<") {
		t.Error("a fee of zero is a fee:", got)
	}
	if !math.IsNaN(measured(0)) {
		t.Error("gas that was not measured has a value")
	}
}

func TestBlockStatus(t *testing.T) {
	for _, c := range []struct {
		counts     store.Counts
		sign, want string
	}{
		{store.Counts{Success: 2}, aa.Success, "Success"},
		{store.Counts{Reverted: 2}, aa.Reverted, "Bundle reverted"},
		{store.Counts{Success: 2, Failed: 1}, aa.Failed, "1 failed"},
		{store.Counts{Success: 1, Reverted: 1, NotExecuted: 1}, aa.Reverted, "1 reverted, 1 not executed"},
		{store.Counts{Failed: 1, Reverted: 2}, aa.Failed, "1 failed, 2 reverted"},
	} {
		b := blockRow{store.BlockRow{Counts: c.counts}}
		if got := b.Status(); got != stat(c.sign, c.want) {
			t.Errorf("%s, want %s with the sign of %s", got, c.want, c.sign)
		}
	}
}

func TestSignatureScheme(t *testing.T) {
	verifier := "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	for _, c := range []struct {
		op         store.Op
		want, tips []string
	}{
		{store.Op{Outcome: aa.Success, SignatureBytes: 2912, Verifier: verifier, Scheme: aa.MLDSA44},
			[]string{"2,912", `href="/operations?scheme=ML-DSA-44"`, ">ML-DSA-44</a>"}, []string{"MLDSA44Verifier\n" + verifier}},
		{store.Op{Outcome: aa.Success, SignatureBytes: 2508, Scheme: aa.LMS},
			[]string{"2,508", ">LMS</a>"}, []string{"account&#39;s own code"}},
		{store.Op{Outcome: aa.Success, SignatureBytes: 2912, Verifier: verifier},
			[]string{`href="/address/` + verifier, "MLDSA44<wbr>Verifier"}, nil},
	} {
		got := string(signature(c.op))
		for _, want := range append(c.want, c.tips...) {
			if !strings.Contains(got, want) {
				t.Errorf("%s\nhas no %s", got, want)
			}
		}
	}
}

// Anybody can write reasons and EntryPoints into the index. The menus are on
// the page of every visitor and offer the most frequent ones only.
func TestMenus(t *testing.T) {
	s, ctx, status := &server{}, context.Background(), store.Status{Ops: 1}
	reasons, parties := make([]store.Failure, 1000), make([]store.Party, 1000)
	for i := range reasons {
		reasons[i] = store.Failure{Raw: num(i) + strings.Repeat("'", 1000), Outcomes: []string{aa.Failed}}
		parties[i].Address = num(i)
	}
	kept(ctx, &s.cache, status, "reasons", func(context.Context) ([]store.Failure, error) { return reasons, nil })
	kept(ctx, &s.cache, status, "rank entrypoint", func(context.Context) ([]store.Party, error) { return parties, nil })
	kept(ctx, &s.cache, status, "schemes", func(context.Context) ([]store.Scheme, error) { return nil, nil })
	kept(ctx, &s.cache, status, "sizes", func(context.Context) ([]store.Size, error) { return nil, nil })
	kept(ctx, &s.cache, status, "overview", func(context.Context) (store.Overview, error) { return store.Overview{}, nil })
	rare := reasons[900].Raw
	menus, err := s.pickers(ctx, status, url.Values{"reason": {rare}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range menus {
		options := m.Groups[0].Options
		switch n := len(options); m.Key {
		case "payer": // no "Unknown": every payer is known here
			if n != 3 {
				t.Errorf("%d fee payers: %v", n, options)
			}
		case "entryPoint":
			if n != menuRows {
				t.Errorf("%d EntryPoints", n)
			}
		case "reason": // the chosen one is always among them
			if n != menuRows+1 || options[menuRows].Value != rare || m.Full != rare || len([]rune(m.Text)) != longText {
				t.Errorf("%d reasons, %q", n, m.Text)
			}
		}
	}
	// A message that no operation has is not shown, and still filters.
	menus, _ = s.pickers(ctx, status, url.Values{"reason": {"Moved to example.org"}})
	m := menus[slices.IndexFunc(menus, func(p picker) bool { return p.Key == "reason" })]
	if got := m.Groups[0].Options[menuRows]; m.Text != "Unknown message" || m.Full != m.Text || got != (option{"Moved to example.org", m.Text}) {
		t.Errorf("%q, %q, %v", m.Text, m.Full, got)
	}
}

// The list of accounts ends at 1,000. Their number does not.
func TestAccountTotal(t *testing.T) {
	s, ctx, status := &server{}, context.Background(), store.Status{Head: 100, Ops: 3}
	h := s.handler()
	parties := make([]store.Party, 1000)
	for i := range parties {
		parties[i] = store.Party{Address: fmt.Sprintf("0x%040x", i), Ops: 1, Fees: "0"}
	}
	cached(ctx, &s.cache, "status", func(context.Context) (store.Status, error) { return status, nil })
	kept(ctx, &s.cache, status, "overview", func(context.Context) (store.Overview, error) { return store.Overview{Accounts: 16667}, nil })
	kept(ctx, &s.cache, status, "rank account", func(context.Context) ([]store.Party, error) { return parties, nil })
	kept(ctx, &s.cache, status, "rank factory", func(context.Context) ([]store.Party, error) { return parties[:9], nil })
	body := get(h, "/accounts").Body.String()
	for _, want := range []string{"16,667 accounts", "of 16,667", "9 factories"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q", want)
		}
	}
}

func TestDailyOps(t *testing.T) {
	busy, quiet := string(dailyOps([]int{0, 40, 20, 1})), string(dailyOps([]int{0, 1, 0, 0}))
	today := time.Now().UTC()
	on := func(before int) string { return day(today.AddDate(0, 0, -before)) }
	for _, want := range []string{
		`class="none" data-tip="` + on(3) + "\n0 operations", `height="21" data-tip="` + on(2) + "\n40 operations",
		`height="11" data-tip="` + on(1), `height="2" data-tip="` + on(0) + "\n1 operation\"", "Last 4 days, most on " + on(2) + ", 40 operations",
	} {
		if !strings.Contains(busy, want) {
			t.Errorf("no %q in %s", want, busy)
		}
	}
	if !strings.Contains(quiet, `height="21"`) {
		t.Error("every row has a scale of its own:", quiet)
	}
	if none := string(dailyOps(make([]int, 4))); strings.Contains(none, "height") {
		t.Error("columns for nothing:", none)
	}
}

func TestDated(t *testing.T) {
	var c cache
	rows := func(ops int, err error) (int, store.Status) {
		status := store.Status{Head: int64(100 + ops), Ops: ops}
		got, shown, _ := dated(t.Context(), &c, status, "rows", func(context.Context) (int, error) { return ops, err })
		return got, shown
	}
	rows(1, nil)
	// The rows of before stay while a load fails, and the page says so.
	if got, shown := rows(2, errors.New("no connection")); got != 1 || shown.Ops != 1 || shown.Head != 102 {
		t.Errorf("rows of operation %d shown as of %d at block %d", got, shown.Ops, shown.Head)
	}
}
