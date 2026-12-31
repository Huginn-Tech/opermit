package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/jackc/pgx/v5"
)

const someone = "0x00000000000000000000000000000000000000aa"

// drawPage renders a page without a database.
func drawPage(t *testing.T, name string, bundler bool, data any) string {
	t.Helper()
	s := &server{}
	s.handler()
	var b bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&b, "layout", page{Base: "https://example.org", Bundler: bundler, Data: data}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Every route, every method and every filter of the code is on the API page.
func TestAPIPageIsComplete(t *testing.T) {
	text := drawPage(t, "api", true, apiData{nil, limits(), aa.Opermit})
	var code strings.Builder
	for _, name := range []string{"api.go", "bundler.go"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		code.Write(b)
	}
	routes := regexp.MustCompile(`HandleFunc\("(?:GET|POST) (/api/v1/[^"]*)"`).FindAllStringSubmatch(code.String(), -1)
	if len(routes) < 10 {
		t.Fatalf("found only %d routes", len(routes))
	}
	for _, m := range routes {
		path := regexp.MustCompile(`\{hash\}`).ReplaceAllString(strings.TrimPrefix(m[1], "/api/v1"), "{")
		last := path[strings.LastIndexByte(path, '/')+1:]
		if !strings.Contains(text, "</span>"+path) && !strings.Contains(text, "<code>"+last+"</code>") {
			t.Errorf("%s is not described", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`"((?:eth|pm|opermit)_\w+)"`).FindAllStringSubmatch(code.String(), -1) {
		if !strings.Contains(text, `id="`+m[1]+`"`) {
			t.Errorf("%s is not described", m[1])
		}
	}
	for _, g := range apiGroups(true) {
		for _, m := range append(g.Methods, [2]string{g.ID}) {
			if !strings.Contains(text, `id="`+m[0]+`"`) || !strings.Contains(text, m[1]+"</h3>") {
				t.Errorf("%s of the map is not on the page", m[0])
			}
		}
	}
	for _, p := range parameters {
		if !strings.Contains(text, "<code>"+p.name+"</code>") {
			t.Errorf("the filter %s is not described", p.name)
		}
	}
	if plain := drawPage(t, "api", false, apiData{nil, limits(), aa.Opermit}); strings.Contains(plain, "eth_sendUserOperation") || strings.Contains(plain, "pm_") {
		t.Error("methods of the bundler without a bundler")
	}
}

func TestRequest(t *testing.T) {
	long := "0x" + strings.Repeat("5a", 2420)
	q := call4337("eth_estimateUserOperationGas", map[string]string{"signature": long})
	q.Base, q.Answer = "https://example.org", `{"a<b": "c",`+"\n"+`  "result": "<script>"}`
	if !strings.Contains(q.Curl(), long) || strings.Contains(string(q.Shown()), long) || !strings.Contains(string(q.Shown()), "<i>2,420 bytes</i>") {
		t.Errorf("%s", q.Shown())
	}
	if text := string(q.JSON()); strings.Contains(text, "<script>") || !strings.Contains(text, `<span class="k">&#34;result&#34;:</span>`) {
		t.Error(text)
	}
	quoted := apiRequest{Path: "/rpc", Body: `{"a":"it's"}`}
	if !strings.Contains(quoted.Curl(), "'{\n  \"a\": \"it'\\''s\"\n}'") {
		t.Error(quoted.Curl())
	}
	if got := (apiRequest{Path: "/a?b=1&c=2", Base: "https://example.org"}).Curl(); got != "curl 'https://example.org/a?b=1&c=2'" {
		t.Error(got)
	}
}

// ask shows results only.
func TestAsk(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	ctx := context.Background()
	if q := s.ask(ctx, call4337("eth_chainId")); !strings.Contains(q.Answer, `"result": "0x4c18"`) {
		t.Errorf("%q", q.Answer)
	}
	for _, q := range []apiRequest{call4337("eth_none"), {Path: "/api/v1/none"}, {Path: "/api/v1/operations/0x12"}} {
		if q = s.ask(ctx, q); q.Answer != "" {
			t.Errorf("%s: %s", q.Path, q.Answer)
		}
	}
}

func TestShellBytes(t *testing.T) {
	want := "0x$(printf '55%.0s' $(seq 2336))$(printf '00%.0s' $(seq 84))"
	if got := shellBytes(eth.Hex(account.Placeholder)); got != want {
		t.Error(got)
	}
	if ecdsa := eth.Hex(bundle.Placeholder(65)); shellBytes(ecdsa) != ecdsa || len(ecdsa) != 132 {
		t.Error(shellBytes(ecdsa))
	}
}

// curlLanguage is a page with an account and a sponsor, which curl needs.
func curlLanguage() developersPage {
	return developersPage{
		Endpoint: "https://example.org/rpc", Starter: &starter{Sender: someone, Nonce: "0x1", CallData: "0x", Signature: "0x34"},
		Bundler: &bundle.Status{Sponsorship: &bundle.Sponsorship{Fees: bundle.Fees{Max: "15", Tip: "1"}}},
	}
}

func TestLanguages(t *testing.T) {
	p := curlLanguage()
	for _, l := range p.Languages() {
		for _, x := range l.Steps {
			if left := regexp.MustCompile(`\{[a-z]+[A-Za-z]*\}`).FindString(x.Code); left != "" {
				t.Errorf("%s, %s: %s is not filled in", l.Name, x.Name, left)
			}
		}
	}
	if n := len(p.Languages()) - len(developersPage{}.Languages()); n != 1 {
		t.Errorf("%d languages need an account and a sponsor", n)
	}
	// What a run prints stands under it, and only the command is copied.
	page := drawPage(t, "developers", true, p)
	for _, command := range []string{"node first.mjs", "go run ."} {
		hash := prints[command]
		_, run, _ := strings.Cut(page, `<pre tabindex="0" translate="no">`+command+"</pre>")
		run, _, _ = strings.Cut(run, "</div>")
		if !strings.Contains(run, `data-copy="`+command+`"`) || !strings.Contains(run, `<a class="lk" href="/op/`+hash+`">https://example.org/op/`+hash+"</a>\ntrue</pre>") {
			t.Errorf("%s prints %s", command, run)
		}
		if n := strings.Count(page, hash); n != 2 {
			t.Errorf("the example of %s is %d times on the page", command, n)
		}
	}
	// A key file signs alone only for an account with one key.
	for signature, want := range map[string]string{
		"": "SIG=0x...", eth.Hex(account.PlaceholderFor(false)): "key.json", eth.Hex(account.PlaceholderFor(true)): "SIG=0x...",
	} {
		p.Starter.Signature = signature
		if steps := p.Languages()[2].Steps; !strings.Contains(steps[4].Code, want) || strings.Contains(steps[1].Code, `SIG="0x..."`) != (signature == "") {
			t.Errorf("signature of %d: %s", len(signature), steps[4].Code)
		}
	}
}

// openTest returns an empty database of its own.
func openTest(t *testing.T) *store.DB {
	address, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil || address.Path == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_web_%d", rand.Uint64()) // checks can share a server
	if _, err := admin.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	address.Path = "/" + name
	db, err := store.Open(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		admin.Exec(ctx, "drop database "+name)
		admin.Close(ctx)
	})
	return db
}

// Whoever uses the nonce of the page finds another one there.
func TestStarter(t *testing.T) {
	ctx, db := context.Background(), openTest(t)
	s := &server{db: db}
	for i, factory := range []string{account.Factory, ""} {
		op := aa.OpResult{Op: aa.Op{Sender: someone, Nonce: big.NewInt(int64(i)), InitCode: eth.Bytes(factory), Signature: account.Placeholder}, Outcome: aa.Success}
		op.Hash = fmt.Sprintf("0x%d%063d", i+1, 0)
		if err := db.Save(ctx, []store.Block{{Number: uint64(i), Bundles: []store.Bundle{{
			TxHash: op.Hash, EntryPoint: bundle.EntryPoint, GasPrice: new(big.Int), Receipt: json.RawMessage("null"),
			Result: &aa.Result{Success: true, FailedOp: -1, Ops: []aa.OpResult{op}},
		}}}}); err != nil {
			t.Fatal(err)
		}
		got, err := s.starter(ctx)
		if want := fmt.Sprintf("0x%d%031d", i+1, 0); err != nil || got == nil || got.Sender != someone || got.Nonce != want {
			t.Errorf("%+v, %v, want the nonce %s", got, err, want)
		}
	}

	// Anybody can name the account in an operation that reverts.
	named := aa.OpResult{Op: aa.Op{Sender: someone, Nonce: new(big.Int), CallData: make([]byte, bundle.MaxOpSize), Signature: make([]byte, 65)}, Outcome: aa.Reverted}
	named.Hash = fmt.Sprintf("0x%064d", 3)
	if err := db.Save(ctx, []store.Block{{Number: 2, Bundles: []store.Bundle{{
		TxHash: named.Hash, EntryPoint: bundle.EntryPoint, GasPrice: new(big.Int), Receipt: json.RawMessage("null"),
		Result: &aa.Result{FailedOp: -1, Ops: []aa.OpResult{named}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.starter(ctx); err != nil || got == nil {
		t.Errorf("no starter: %v", err)
	}
	c, err := s.indexedAccount(ctx, someone)
	if err != nil || c.Factory != account.Factory || c.Largest > bundle.MaxOpSize || c.last().Signature != eth.Hex(account.Placeholder) {
		t.Errorf("the check reads an operation that the account did not sign: %+v, %v", c, err)
	}
}

func checked(change func(*accountCheck)) developersPage {
	c := &accountCheck{
		Address: someone, Ops: 3, EntryPoint: bundle.EntryPoint, Sizes: []int{2420}, Gas: 1_238_422, Largest: 2556,
		State:    &bundle.Account{Balance: big.NewInt(1e15), Deposit: new(big.Int), Stake: new(big.Int), Code: 100},
		Contract: &bundle.Contract{EntryPoint: bundle.EntryPoint, Validates: true, Mismatch: bundle.SignatureRejected}, Sponsor: &bundle.SponsorDecision{},
	}
	change(c)
	return developersPage{Limits: limits(), Check: c}
}

func TestVerdict(t *testing.T) {
	broke := func(c *accountCheck) { c.State.Balance = new(big.Int) }
	for _, c := range []struct {
		name   string
		change func(*accountCheck)
		word   string
		unmet  string // rows, by name
	}{
		{"supported", func(*accountCheck) {}, "Supported", "Sponsorship"},
		{"sponsored", func(c *accountCheck) { broke(c); c.Sponsor.Sponsored = true }, "Supported", ""},
		{"no funds", broke, "Supported", "Funds Sponsorship"},
		{"no contract", func(c *accountCheck) {
			*c = accountCheck{Address: someone, State: &bundle.Account{Balance: new(big.Int), Deposit: new(big.Int)}}
		}, "No contract", "Contract Funds"},
		{"other EntryPoint", func(c *accountCheck) { c.EntryPoint = someone }, "Other EntryPoint", "EntryPoint Sponsorship"},
		{"no entryPoint()", func(c *accountCheck) { c.EntryPoint = "" }, "No EntryPoint", "EntryPoint Sponsorship"},
		{"a paymaster", func(c *accountCheck) {
			c.Ops, c.Sizes, c.Contract = 0, nil, &bundle.Contract{EntryPoint: bundle.EntryPoint}
		}, "Not an account", ""},
		{"too large", func(c *accountCheck) { c.Largest = bundle.MaxOpSize + 1 }, "Over a limit", "Operation size Sponsorship"},
		{"reverts", func(c *accountCheck) { c.Contract.Mismatch = bundle.SignatureReverted }, "Supported", "Wrong signature Sponsorship"},
		{"a factory", func(c *accountCheck) {
			c.Ops, c.Sizes, c.Contract, c.Role, c.Created = 0, nil, &bundle.Contract{}, "factory", someone
		}, "Factory", ""},
		{"no bundler", func(c *accountCheck) { c.State, c.Contract, c.Sponsor = nil, nil, nil }, "Supported", ""},
	} {
		p := checked(c.change)
		if got := p.Verdict(); got.Word != c.word {
			t.Errorf("%s: %q", c.name, got.Word)
		}
		var unmet []string
		for _, n := range p.Needs() {
			if n.Met == "no" {
				unmet = append(unmet, n.Name)
			}
		}
		if got := strings.Join(unmet, " "); got != c.unmet {
			t.Errorf("%s: not met are %q", c.name, got)
		}
		if needs := p.Needs(); (c.word == "Not an account" || c.word == "Factory") && (needs[6].Got != "No response" || needs[8].Got != dash || needs[9].Got != dash) {
			t.Errorf("%s is judged as an account: %+v", c.name, needs[6:])
		}
		drawPage(t, "developers", true, p)
	}
}

// The code on the page is for the account that was checked.
func TestOwnAccount(t *testing.T) {
	signature := "0x" + strings.Repeat("5e", 2485) // as long as one of ours with two keys
	last := func(nonce, call string) json.RawMessage {
		return json.RawMessage(`{"nonce":"` + nonce + `","callData":"` + call + `","signature":"` + signature + `"}`)
	}
	for _, c := range []struct {
		name   string
		change func(*accountCheck)
		open   string
		want   []string
	}{
		{"SimpleAccount", func(c *accountCheck) { c.Factory = aa.SimpleFactory }, "own", []string{"{ client, owner, address }", aa.Checksum(someone)}},
		{"another scheme", func(c *accountCheck) { c.Fields = last("0x5", "0xb61d27f600") }, "own", []string{"key: 0n", "address, uint256, bytes", "stub =\n  '" + signature + "'", "the last signature"}},
		{"ERC-7579", func(c *accountCheck) { c.Fields = last("0x5", "0xe9ae5c5300") }, "own", []string{"bytes32, bytes", "encodePacked"}},
		{"one-time keys", func(c *accountCheck) { c.Schemes, c.Fields = []string{aa.LMS}, last("0x8e0000000000000000", "0x12") }, "own", []string{"key: 143n", "callData = '0x'"}},
		{"nothing sent", func(c *accountCheck) { c.Ops, c.Sizes = 0, nil }, "own", []string{eth.Hex(bundle.Placeholder(65)), "for ECDSA", "key: 0n"}},
		{"nothing sent, reverts", func(c *accountCheck) { c.Ops, c.Sizes, c.Contract.Mismatch = 0, nil, "" }, "own", []string{"'0x...'", "form and length of yours"}},
		{"our own", func(c *accountCheck) { c.Contract.Key, c.Contract.Size = someone, 2420 }, "own", []string{"mldsa44.mjs"}},
		{"our own with two keys", func(c *accountCheck) { c.Contract.Key, c.Contract.Size = someone, 2485 }, "own", []string{"opermit-account send"}},
		{"no contract", func(c *accountCheck) { c.State.Code, c.Contract = 0, nil }, "own", []string{"generatePrivateKey()", "{ client, owner }"}},
		{"other EntryPoint", func(c *accountCheck) { c.EntryPoint = someone }, "typescript", []string{"generatePrivateKey()"}},
	} {
		p := checked(c.change)
		steps := curlLanguage()
		p.Endpoint, p.Starter, p.Bundler = steps.Endpoint, steps.Starter, steps.Bundler
		all := p.Languages()
		own := all[len(all)-1]
		var code string
		for _, x := range own.Steps {
			code += x.Code + "\n"
		}
		if c.name == "our own" && strings.Contains(code, "existsSync") {
			t.Errorf("%s: the program makes another key: %s", c.name, code)
		}
		for _, want := range c.want {
			if !strings.Contains(code, want) {
				t.Errorf("%s: no %.40s in %s", c.name, want, code)
			}
		}
		if left := regexp.MustCompile(`\{[a-z]+[A-Za-z]*\}`).FindString(code); left != "" {
			t.Errorf("%s: %s is not filled in", c.name, left)
		}
		curl := all[2].Steps
		if simple := c.name == "SimpleAccount"; strings.Contains(string(curl[4].Note), "as an Ethereum message") != simple {
			t.Errorf("%s: signature %s", c.name, curl[4].Note)
		}
		if note := string(curl[0].Note); strings.Contains(note, "account check") == p.Fills() || strings.Contains(note, "key.json") && curl[4].Code != curlSign {
			t.Errorf("%s: operation %s", c.name, curl[0].Note)
		}
		for _, x := range own.Steps {
			if strings.Contains(string(x.Note), "account check") || strings.Contains(string(x.Note), "calls itself") && strings.Contains(code, "callData = '0x'") {
				t.Errorf("%s: %s", c.name, x.Note)
			}
		}
		if i := slices.IndexFunc(all, func(l language) bool { return l.Open }); all[i].Class != c.open {
			t.Errorf("%s: %s is open", c.name, all[i].Class)
		}
	}
}

func TestDevelopersPage(t *testing.T) {
	markup := `"><script>x`
	p := developersPage{Limits: limits(), Asked: markup, Schemes: []schemeRow{{Name: "LMS", Sizes: []int{2508}, Placeholder: "0x55"}}}
	page := drawPage(t, "developers", true, p)
	for _, size := range []int{65, 2420, 2485, 2508} {
		if hex := eth.Hex(bundle.Placeholder(size)); len(hex) != 2+2*size || !strings.Contains(page, `data-copy="`+hex+`"`) {
			t.Errorf("no placeholder of %d bytes", size)
		}
	}
	if strings.Contains(page, "<script>x") || !strings.Contains(page, "28,672") || !strings.Contains(page, "12,000,000") {
		t.Error(page)
	}
	if strings.Contains(drawPage(t, "developers", false, p), "Compare") {
		t.Error("the key comparison without a bundler")
	}
}

// The guide as text has every heading, name and piece of code of the page.
func TestGuideText(t *testing.T) {
	p := curlLanguage()
	p.Limits, p.Schemes = limits(), []schemeRow{{Name: aa.LMS, Sizes: []int{2508}, Median: 1_234_567, Low: 5, High: 9}}
	page := drawPage(t, "developers", true, p)
	text := markdown(page, "https://example.org/developers", "")
	_, body, _ := strings.Cut(page, `<div class="body">`)
	body, _, _ = strings.Cut(body, "</main>")
	names := regexp.MustCompile(`<(?:h2|h3|dt|th)[^>]*>([^<]+)<`).FindAllStringSubmatch(body, -1)
	if len(names) < 50 {
		t.Errorf("found only %d names", len(names))
	}
	for _, m := range names {
		if m[1] != "Placeholders" && m[1] != "Validation gas" && !strings.Contains(text, m[1]) { // buttons, and a drawing
			t.Errorf("no %s in the text", m[1])
		}
	}
	for _, l := range p.Languages() {
		one := markdown(page, "https://example.org/developers", l.Class)
		for _, x := range l.Steps {
			if code := "\n" + x.Code + "\n```\n"; !strings.Contains(text, code) || !strings.Contains(one, code) {
				t.Errorf("%s, %s: no code in the text", l.Name, x.Name)
			}
		}
		if !strings.Contains(one, "\n### "+l.Name+"\n") || strings.Count(one, "\n### ") != 1 {
			t.Errorf("%s is not alone in its text", l.Name)
		}
	}
	if markdown(page, "https://example.org/developers", "rust") != text {
		t.Error("an unknown language changes the text")
	}
	for _, want := range []string{
		"\n- Bundler RPC: https://example.org/rpc\n", "\n- EntryPoint v0.7: 0x0000000071727De22E5E9d8BAf0edAc6f37da032\n", "\n#### Program\n\n`first.mjs`\n\nSends a call", "\n```go\npackage main", "(https://example.org/try)",
		"\n|---|---|---|---|\n| [LMS](https://example.org/operations?scheme=LMS) | Account code | 2,508 | 1,234,567 (5 to 9) |", "](https://example.org/developers#limits)",
		"\n- Factory: [MLDSA44AccountFactory (0x",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	checked := checked(func(c *accountCheck) { c.Factory, c.State.Deposit = aa.SimpleFactory, big.NewInt(2e15) })
	checked.Endpoint = p.Endpoint
	text = markdown(drawPage(t, "developers", true, checked), "https://example.org/developers", "")
	if want := "\nSupported · Estimate with the placeholder, then sign and send. · [Code"; !strings.Contains(text, want) || !strings.Contains(text, "\nconst address = '"+aa.Checksum(someone)+"'") {
		t.Errorf("not for the account that was checked: %s", text)
	}
	if want := "0.001 QMS (balance) 0.002 QMS (deposit)\n"; !strings.Contains(text, want) {
		t.Errorf("no %q in %s", want, text)
	}
	if text := markdown(page, "https://a:b/developers", ""); !strings.Contains(text, "[Live demo](/try)") {
		t.Errorf("a Host that is none: %s", text)
	}
	if left := regexp.MustCompile(`</|&#|<(?:span|div|p|a) |\(\)`).FindString(regexp.MustCompile("(?s)```.*?```").ReplaceAllString(text, "")); left != "" {
		t.Errorf("%s is left of the page", left)
	}
}

// Every page that llms.txt names is there.
func TestLLMs(t *testing.T) {
	h := (&server{}).handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://example.org/llms.txt", nil))
	paths := regexp.MustCompile(`https://example\.org(/[^\s)]*)`).FindAllStringSubmatch(w.Body.String(), -1)
	mux := http.NewServeMux()
	(&server{}).routes(mux)
	if len(paths) != 5 || strings.Contains(w.Body.String(), "{") {
		t.Errorf("%s", w.Body)
	}
	for _, m := range paths {
		if m[1] == "/rpc" || m[1] == "/api/v1" || strings.HasPrefix(m[1], "/sdk/") {
			continue
		}
		if _, route := mux.Handler(httptest.NewRequest(http.MethodGet, m[1], nil)); route != "GET "+m[1] {
			t.Errorf("%s leads to %q", m[1], route)
		}
	}
}

func TestCheckTyped(t *testing.T) {
	s := &server{}
	for typed, want := range map[string]string{
		"0x12": "0x and 40 characters", "<b>": "0x and 40 characters", "0x" + strings.Repeat("g", 40): "0x and 40 characters",
		"0x" + strings.Repeat("AB", 32): `href="/op/0x` + strings.Repeat("ab", 32) + `"`, "0x" + strings.Repeat("aB", 20): "The checksum of this address is wrong",
		"'0x" + strings.Repeat("aB", 20) + "',": "The checksum of this address is wrong", "https://opermit.huginn.tech/address/0x" + strings.Repeat("aB", 20): "The checksum of this address is wrong",
		"0x" + strings.Repeat("ab", 20) + "c": "0x and 40 characters", "/op/0x" + strings.Repeat("ab", 32): "0x and 40 characters",
	} {
		if c, problem := s.checkTyped(context.Background(), clientOf(request("192.0.2.1:1", "")), typed); c != nil || !strings.Contains(string(problem), want) {
			t.Errorf("%s: %s", typed, problem)
		}
	}
}

// A secret pasted in place of a public key goes no further than this process.
func TestKeyAPI(t *testing.T) {
	var got [][]byte
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, b)
		if r.URL.Path != "/contract/"+someone+"/key" {
			t.Error(r.URL.Path)
		}
		w.Write([]byte(`{"signs":true}`))
	}))
	defer listener.Close()
	s := &server{rpcDB: &memoryDB{}, bundler: newBundler(listener.URL)}
	h := s.handler()
	send := func(address, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/accounts/"+address+"/key", strings.NewReader(body)))
		return rec
	}
	key := func(bytes int) string { return `{"publicKey":"0x` + strings.Repeat("5a", bytes) + `"}` }
	for _, c := range [][2]string{
		{someone, key(32)}, {someone, key(1311)}, {someone, key(1313)}, {someone, key(2560)}, {someone, "{}"}, {someone, "x"},
		{someone, `{"publicKey":"` + strings.Repeat("zz", 1312) + `"}`}, {"0x12", key(1312)},
	} {
		rec := send(c[0], c[1])
		if rec.Code != http.StatusBadRequest || len(got) != 0 || strings.Contains(rec.Body.String(), "5a5a") {
			t.Errorf("%.40s: %d %s", c[1], rec.Code, rec.Body)
		}
	}
	rec := send(someone, key(1312))
	var k bundle.KeyCheck
	if json.Unmarshal(rec.Body.Bytes(), &k); !k.Signs || len(got) != 1 || len(got[0]) != 1312 {
		t.Errorf("%d %s, %d calls", rec.Code, rec.Body, len(got))
	}
	for range clientBudget / estimateCost {
		rec = send(someone, key(1312))
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("over the budget: %d", rec.Code)
	}
	// There is no index here, so a read of it before the budget would panic.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/accounts/"+someone, nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("the account over the budget: %d", rec.Code)
	}
}

// What the page says under a comparison that was not made.
func TestCompareTyped(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"signs":true}`)) }))
	defer listener.Close()
	s := &server{bundler: newBundler(listener.URL)}
	key := strings.Repeat(strings.Repeat("5a", 32)+"\n", 41)
	ours := &accountCheck{Address: someone, Contract: &bundle.Contract{Key: someone}}
	compare := func(asked string, c *accountCheck) string {
		_, word := s.compareTyped(context.Background(), netip.Prefix{}, asked, c, key)
		return word
	}
	for range clientBudget / estimateCost {
		if word := compare(someone, ours); word != "" {
			t.Fatal(word)
		}
	}
	for _, c := range []struct {
		asked string
		check *accountCheck
		want  string
	}{
		{"", nil, "Account address missing."},
		{someone, nil, "The account was not checked."},
		{someone, ours, "Too many requests. Try again in a minute."},
	} {
		if word := compare(c.asked, c.check); word != c.want {
			t.Errorf("%q, %v: %q", c.asked, c.check != nil, word)
		}
	}
	page := drawPage(t, "developers", true, developersPage{Limits: limits(), Asked: someone, KeyWord: "The account was not checked."})
	if want := `action="/developers?account=` + someone + `#key"`; !strings.Contains(page, want) {
		t.Errorf("the next comparison is without the account: no %s", want)
	}
}

func TestOperationBytes(t *testing.T) {
	op := aa.Op{
		Sender: someone, InitCode: make([]byte, 30), CallData: make([]byte, 7), PaymasterAndData: make([]byte, 60), Signature: make([]byte, 65),
	}.WithGas(aa.Gas{})
	op.Nonce, op.MaxFeePerGas, op.MaxPriorityFeePerGas = new(big.Int), new(big.Int), new(big.Int)
	fields := map[string]string{}
	for name, value := range op.Fields("0.7") {
		fields[name] = value.(string)
	}
	if n := operationBytes(fields); n != 30+7+60+65 {
		t.Errorf("%d bytes: %v", n, fields)
	}
	if operationBytes(nil) != 0 {
		t.Error("no operation has bytes")
	}
}

func TestSchemeRow(t *testing.T) {
	row := schemeRow{Name: aa.MLDSA44}
	row.add([]store.Size{
		{Bytes: 2485, Cost: store.Cost{Low: 5, High: 9}, Parts: []store.Cost{{Verifier: account.Verifier}}},
		{Bytes: 2420, Cost: store.Cost{Low: 3, High: 4}, Parts: []store.Cost{{Verifier: account.Verifier}, {}}},
	})
	if row.Low != 3 || row.High != 9 || len(row.Verifiers) != 1 || row.Bytes() != "2,420 to 2,485" || len(row.Placeholder) != 2+2*2420 {
		t.Errorf("%+v", row)
	}
	for want, verifiers := range map[string][]string{
		"4 × HashBasedValidator": {hashBased1, hashBased2, hashBased1, hashBased2},
		"2 verifiers":            {"0x40df7e23f0ff67f6819169c1e77e61bd4541e117", mldsa}, // of two names
	} {
		if got := (schemeRow{Verifiers: verifiers}).Checker(); string(got) != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// The copied commands run in one shell. A refused step leaves the operation as
// it was and works when it is repeated.
func TestCurlSession(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	all := curlLanguage().Languages()
	steps := all[slices.IndexFunc(all, func(l language) bool { return l.Name == "curl" })].Steps
	if len(steps) != 7 {
		t.Fatalf("%d steps", len(steps))
	}
	script := `curl() {
  [ "$DOWN" ] && echo '{"error":{"code":-32504,"message":"later"},"id":1,"jsonrpc":"2.0"}' && return
  case "$*" in
  *StubData*) echo '{"id":1,"jsonrpc":"2.0","result":{"paymaster":"0xaa","paymasterData":"0x00"}}';;
  *estimate*'"paymasterData":"0x00"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"callGasLimit":"0x5","paymasterPostOpGasLimit":"0x0","paymasterVerificationGasLimit":"0x9","preVerificationGas":"0x6"}}';;
  *PaymasterData*'"callGasLimit":"0x5"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"paymaster":"0xaa","paymasterData":"0x11","paymasterPostOpGasLimit":"0x0","paymasterVerificationGasLimit":"0x9"}}';;
  *simulate*'"paymasterData":"0x11"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"outcome":"rejected","userOpHash":"0x77","payer":"0xaa"}}';;
  esac
}
` + steps[0].Code
	for _, x := range steps[1:4] {
		script += "\nDOWN=1\n" + x.Code + "\nDOWN=\n" + x.Code
	}
	sh := exec.Command("sh")
	sh.Stdin, sh.Stderr = strings.NewReader(script+"\necho \"{$OP}\""), new(bytes.Buffer)
	out, err := sh.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(out), "\n", 3)
	var op map[string]string
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &op); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if lines[0] != "" || lines[1] != "0x77" || len(op) != 11 || strings.Count(lines[2], ":") != len(op) || op["sender"] != someone || op["paymasterData"] != "0x11" {
		t.Errorf("%s", out)
	}
}
