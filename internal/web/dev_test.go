package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/account"
	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/bundle"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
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
	text := drawPage(t, "api", true, apiData{nil, limits(), aa.Cupel})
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
	for _, m := range regexp.MustCompile(`"((?:eth|pm|cupel)_\w+)"`).FindAllStringSubmatch(code.String(), -1) {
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
	if plain := drawPage(t, "api", false, apiData{nil, limits(), aa.Cupel}); strings.Contains(plain, "eth_sendUserOperation") || strings.Contains(plain, "pm_") {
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
	if !strings.Contains(quoted.Curl(), `'{"a":"it'\''s"}'`) {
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
		Endpoint: "https://example.org/rpc", Starter: &starter{someone, "0x1", "0x", "0x34"},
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
}

func checked(change func(*accountCheck)) developersPage {
	c := &accountCheck{
		Address: someone, Ops: 3, EntryPoint: bundle.EntryPoint, Sizes: []int{2420}, Gas: 1_238_422, Largest: 2556,
		State:    &bundle.Account{Balance: big.NewInt(1e15), Deposit: new(big.Int), Stake: new(big.Int), Code: 100},
		Contract: &bundle.Contract{EntryPoint: bundle.EntryPoint, Validates: true, Mismatch: bundle.SignatureRefused}, Sponsor: &bundle.SponsorDecision{},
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
		if needs := p.Needs(); c.word == "Not an account" && (needs[6].Got != "No answer" || needs[8].Got != dash || needs[9].Got != dash) {
			t.Errorf("%s is judged as an account: %+v", c.name, needs[6:])
		}
		drawPage(t, "developers", true, p)
	}
}

func TestDevelopersPage(t *testing.T) {
	attack := `"><script>x`
	p := developersPage{Limits: limits(), Asked: attack, Schemes: []schemeRow{{Name: "LMS", Sizes: []int{2508}, Placeholder: "0x55"}}}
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

func TestCheckTyped(t *testing.T) {
	s := &server{}
	for typed, want := range map[string]string{
		"0x12": "0x and 40 characters", "<b>": "0x and 40 characters", "0x" + strings.Repeat("g", 40): "0x and 40 characters",
		"0x" + strings.Repeat("AB", 32): `href="/op/0x` + strings.Repeat("ab", 32) + `"`, "0x" + strings.Repeat("aB", 20): "The checksum of this address is wrong",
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
}

// The copied commands run in one shell. A refused step leaves the operation as
// it was and works when it is repeated.
func TestCurlSession(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	all := curlLanguage().Languages()
	steps := all[len(all)-1].Steps
	if len(steps) != 6 {
		t.Fatalf("%d steps", len(steps))
	}
	script := `curl() {
  [ "$DOWN" ] && echo '{"error":{"code":-32504,"message":"later"},"id":1,"jsonrpc":"2.0"}' && return
  case "$*" in
  *StubData*) echo '{"id":1,"jsonrpc":"2.0","result":{"paymaster":"0xaa","paymasterData":"0x00"}}';;
  *estimate*'"paymasterData":"0x00"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"callGasLimit":"0x5"}}';;
  *PaymasterData*'"callGasLimit":"0x5"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"paymaster":"0xaa","paymasterData":"0x11"}}';;
  *simulate*'"paymasterData":"0x11"'*) echo '{"id":1,"jsonrpc":"2.0","result":{"outcome":"refused","userOpHash":"0x77","payer":"0xaa"}}';;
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
	if lines[0] != "" || lines[1] != "0x77" || len(op) != 8 || op["sender"] != someone || op["paymasterData"] != "0x11" {
		t.Errorf("%s", out)
	}
}
