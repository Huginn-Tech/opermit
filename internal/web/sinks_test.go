package web

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// evil leaves a text, an attribute with either quote and a link.
const evil = `javascript:x"'><script>x</script>`

var (
	inline  = regexp.MustCompile(`<script>|<script [^>]*>[^<]|<style|\sstyle=|\son[a-z]+=`)
	leading = regexp.MustCompile(`\s(?:href|src|action|formaction)="([^"]*)"`)
	ours    = regexp.MustCompile(`^(?:[#?]|/$|/[^/\\]|https://)`)
)

// clean fails when a page has script or style of its own, or a link that text
// from outside begins.
func clean(t *testing.T, name, html string) {
	t.Helper()
	if at := inline.FindStringIndex(html); at != nil {
		t.Errorf("%s: %.120s", name, html[max(0, at[0]-60):])
	}
	for _, m := range leading.FindAllStringSubmatch(html, -1) {
		if !ours.MatchString(m[1]) {
			t.Errorf("%s: a link to %s", name, m[1])
		}
	}
}

func evilOp(outcome string) store.Op {
	return store.Op{Outcome: outcome, Hash: evil, TxHash: evil, Reason: evil, Sender: evil, Paymaster: evil, Factory: evil, Bundler: evil, Beneficiary: evil,
		EntryPoint: evil, Version: evil, Nonce: evil, GasUsed: 9, GasCost: evil, GasPrice: evil, ValidationGas: 3, SignatureBytes: 300, Block: 7, BlockHash: evil,
		BundleReason: evil, Verifier: evil, Scheme: evil, ValidationCalls: []aa.CallStat{{To: evil, Name: evil}, {To: evil, Selector: evil}}, Time: time.Now(),
		Call: &aa.Call{Kind: "call", To: []string{evil}, Selector: evil, Value: evil}}
}

func TestListsAreEscaped(t *testing.T) {
	s, _ := newServer(t, accept)
	s.handler()
	for _, outcome := range []string{aa.Success, aa.Failed, aa.Reverted, aa.NotExecuted} {
		o := evilOp(outcome)
		cost := store.Cost{Verifier: evil, Scheme: evil, Ops: 9, Accounts: 2, Median: 3, High: 4, Gas: 5, Precompiles: []store.Precompile{{Name: evil, Least: 1, Most: 2}}, Latest: o}
		sizes := []store.Size{{Bytes: 300, Cost: cost, Parts: []store.Cost{cost, cost}}}
		common := store.Common{Top: []store.Shared{{Value: evil, Version: evil, Ops: 2}, {Value: evil, Ops: 1}}, All: 9}

		home := &homeData{Overview: store.Overview{Ops: 1, Days: make([]store.DayFigures, store.Days)}, Latest: opTable{Ops: []store.Op{o}, Columns: allColumns}, Schemes: schemeCosts([]store.Scheme{{Name: evil, Ops: 9, Median: 3, Gas: 5}}, []store.Size{{Bytes: 65, Cost: store.Cost{Ops: 9, Median: 3}}}),
			Signatures: []written{{Op: o, Kind: evil, Bytes: evil}}, Roles: []roleRow{{Name: "Bundlers", Href: "/bundlers", Role: "bundler", Total: 1, Address: evil, Ops: 1}},
			Reasons: []reasonRow{{Reason: &aa.Reason{Raw: evil, Label: evil, Meaning: evil}, Href: "/operations?reason=" + url.QueryEscape(evil)}}}
		home.Totals = totals(home.Overview)
		home.drawPayers()
		home.Days, home.Hours = drawFlow(nil, time.Now(), store.Days), drawFlow(nil, time.Now(), 0)
		clean(t, "home, "+outcome, drawn(t, s, "home", homePage{homeData: home, Host: evil, Calls: apiCalls("https://"+evil, evil)}))

		for role := range addressRoles {
			clean(t, role+", "+outcome, drawn(t, s, "address", &addressPage{Address: evil, Role: role, List: "/operations?sender=" + evil, Ops: []store.Op{o}, First: o, Drawn: o,
				Counts: store.Counts{Success: 1}, Sizes: sizes, Everyone: sizes, Called: 1, Keys: []store.KeyEvent{{Op: o, Event: evil, Verifier: evil}}, KeyTotal: 9, Figures: store.AddressFigures{Fees: evil, Sponsored: evil, FeeOps: 1, SponsoredOps: 1,
					Common: map[string]store.Common{"entrypoint": common, "bundler": common, "paymaster": common, "factory": common, "account": common, "target": common, "self": common, "function": common}}}))
		}
		clean(t, "developers", drawPage(t, "developers", true, developersPage{Endpoint: evil, Limits: limits(), Asked: evil, Starter: &starter{evil, evil, evil, evil}}))
		clean(t, "blocks", drawn(t, s, "blocks", map[string]any{"Rows": []blockRow{{store.BlockRow{Number: 7, TxHash: evil, Hash: evil, Bundler: evil, Counts: store.Counts{Failed: 1}}}}, "Live": "ops", "Finalized": int64(5), "More": more{}}))
		clean(t, "ops", drawn(t, s, "ops", map[string]any{"Table": opTable{Ops: []store.Op{o}, Columns: allColumns}, "More": more{First: 1, Shown: 2, Total: 3, Href: "/operations?before=" + url.QueryEscape(evil)},
			"Pickers": []picker{{filterKind: filterKinds[0], Value: evil, Text: evil, Full: evil, Groups: []optionGroup{{evil, []option{{evil, evil}}}}}},
			"Chips":   []chip{{Name: "Reason", Text: evil, Href: "/operations"}}, "Hidden": []option{{"reason", evil}}, "Filtered": true, "JSON": "/api/v1/operations?reason=" + url.QueryEscape(evil)}))
	}
	for _, state := range []string{store.Pending, store.Sent, store.Dropped, store.Failed} {
		clean(t, "pending, "+state, drawn(t, s, "pending", waitPage{evil, &store.PoolOp{Hash: evil, Sender: evil, Nonce: evil, Paymaster: evil, Factory: evil, State: state, Reason: evil}}))
	}
}

// What a visitor asks for is in the page too: in the search field, as a
// filter, and as the host in the examples.
func TestVisitorIsEscaped(t *testing.T) {
	ctx, status := context.Background(), store.Status{Head: 100, Ops: 3}
	answer := strings.NewReplacer("AA24 signature error", `<script>x\"`, "out of gas", `<script>x\"`, `"scheme":"ML-DSA-44"`, `"scheme":"<script>x\""`, "0x1645eb", `<script>x\"`).Replace(refusedAnswer)
	h, _ := simulateServer(t, answer)
	clean(t, "simulate", visit(h, "/simulate?t=gas"))

	s := &server{rpcDB: &memoryDB{}}
	h = s.handler()
	failure := store.Failure{Raw: evil, Outcomes: []string{aa.Failed}, Ops: 2, Accounts: 1}
	party := store.Party{Address: "0x" + strings.Repeat("ab", 20), Ops: 1, Version: evil, EntryPoints: []string{evil, evil}, Fees: "1", Latest: evilOp(aa.Success), Sizes: []int{65}}
	cached(ctx, &s.cache, "status", func(context.Context) (store.Status, error) { return status, nil })
	kept(ctx, &s.cache, status, "overview", func(context.Context) (store.Overview, error) { return store.Overview{Ops: 3}, nil })
	kept(ctx, &s.cache, status, "reasons", func(context.Context) ([]store.Failure, error) { return []store.Failure{failure}, nil })
	kept(ctx, &s.cache, status, "terms", func(context.Context) ([]store.Term, error) {
		return []store.Term{{Filter: "reason", Value: evil, Ops: 2}, {Filter: "call", Value: evil, Ops: 1}}, nil
	})
	for _, role := range []string{"account", "paymaster", "bundler", "entrypoint", "factory"} {
		kept(ctx, &s.cache, status, "rank "+role, func(context.Context) ([]store.Party, error) { return []store.Party{party}, nil })
	}
	kept(ctx, &s.cache, status, "examples", func(context.Context) (map[string]apiRequest, error) {
		return map[string]apiRequest{"status": {Path: "/api/v1/status?" + evil, Body: evil}}, nil
	})
	q := url.QueryEscape(evil)
	for path, code := range map[string]int{
		"/reasons": 200, "/accounts": 200, "/paymasters": 200, "/bundlers": 200, "/entrypoints": 200, "/factories": 200, "/accounts?sort=" + q: 400,
		"/search?part=matches&q=javascript": 200, "/search?q=" + q: 302, "/search?q=none" + q: 404, "/operations?sender=" + q: 400, "/blocks?before=" + q: 400,
		"/address/" + url.PathEscape(evil): 404, "/op/" + url.PathEscape(evil): 404, "/nowhere?q=" + q: 404, "/api?q=" + q: 200,
	} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = `x"><script>x`
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Errorf("%s: %d", path, w.Code)
		}
		if to := w.Header().Get("Location"); to != "" && !strings.HasPrefix(to, "/operations?") {
			t.Errorf("%s leads to %s", path, to)
		}
		clean(t, path, w.Body.String())
	}
}

// Every answer has the headers, and one page alone may ask another server.
func TestHeaders(t *testing.T) {
	s, _ := newServer(t, accept)
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 9}, nil })
	cached(context.Background(), &s.cache, "try 0 9", func(context.Context) (tryPage, error) { return tryPage{}, nil })
	h := s.handler()
	const page, plain, data = "text/html; charset=utf-8", "text/plain; charset=utf-8", "application/json"
	for _, c := range []struct {
		method, path string
		code         int
		kind         string
	}{
		{"GET", "/try", 200, page}, {"GET", "/nowhere", 404, page}, {"POST", "/try", 404, page}, {"GET", "/operations?size=x", 400, page},
		{"GET", "/nowhere?part=x", 404, plain}, {"GET", "/operations?size=", 303, page}, {"GET", "/bundler/x", 301, page}, {"GET", "/static/site.js", 200, "text/javascript; charset=utf-8"},
		{"GET", "/static/none", 404, page}, {"GET", "/live", 200, data}, {"GET", "/api/none", 404, data}, {"POST", "/api/v1/status", 405, data},
		{"PUT", "/rpc", 405, data}, {"POST", "/rpc", 200, data}, {"OPTIONS", "/rpc", 204, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		want := policy
		if c.path == "/try" && c.method == "GET" {
			want = tryPolicy
		}
		got := w.Header()
		if w.Code != c.code || got.Get("Content-Type") != c.kind {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, got.Get("Content-Type"))
		}
		if got.Get("Content-Security-Policy") != want || got.Get("X-Content-Type-Options") != "nosniff" || got.Get("X-Frame-Options") != "DENY" || got.Get("Referrer-Policy") == "" || got.Get("Set-Cookie") != "" {
			t.Errorf("%s %s: %v", c.method, c.path, got)
		}
	}
}

// The scripts write text, never markup, and run no text as code.
func TestScriptsWriteText(t *testing.T) {
	markup := regexp.MustCompile(`innerHTML|outerHTML\s*\+?=[^=]|insertAdjacentHTML|createContextualFragment|setHTMLUnsafe|srcdoc|document\.write|\beval\(|new Function\b|postMessage`)
	scripts, _ := fs.Glob(files, "static/*.js")
	if len(scripts) < 4 {
		t.Fatal(scripts)
	}
	for _, name := range scripts {
		text, _ := fs.ReadFile(files, name)
		if m := markup.Find(text); m != nil {
			t.Errorf("%s has %s", name, m)
		}
		if n := strings.Count(string(text), ".src ="); strings.HasSuffix(name, "/try.js") && n != 1 {
			t.Errorf("%s sets %d sources, one is the icon of a wallet", name, n)
		}
	}
	pages, _ := fs.Glob(files, "templates/*.html")
	for _, name := range pages {
		text, _ := fs.ReadFile(files, name)
		if m := inline.Find(text); m != nil {
			t.Errorf("%s has %s, which the policy refuses", name, m)
		}
	}
}
