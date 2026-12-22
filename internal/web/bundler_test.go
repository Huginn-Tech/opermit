package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/bundle"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// memoryDB holds the operations a test puts in.
type memoryDB struct {
	pool    []store.PoolOp
	indexed []store.Op
	receipt string
}

func (db *memoryDB) Meta(context.Context, string) (string, error) { return "0x4c18", nil }

func (db *memoryDB) EntryPoints(context.Context) ([]string, error) {
	return []string{"0x01", "0x02"}, nil
}

func (db *memoryDB) OpsByHash(_ context.Context, hash string) ([]store.Op, error) {
	var ops []store.Op
	for _, o := range db.indexed {
		if o.Hash == hash {
			ops = append(ops, o)
		}
	}
	return ops, nil
}

func (db *memoryDB) Receipt(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(cmp.Or(db.receipt, `{"logs":[]}`)), nil
}

func (db *memoryDB) PoolOp(_ context.Context, hash string) (*store.PoolOp, error) {
	for i := range db.pool {
		if db.pool[i].Hash == hash {
			return &db.pool[i], nil
		}
	}
	return nil, nil
}

// received is what the bundler's listener was sent.
type received struct {
	mu    sync.Mutex
	calls []string // method and params
}

func (r *received) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// newServer has a listener that answers every call with the given member.
func newServer(t *testing.T, answer func(method string) string) (*server, *received) {
	t.Helper()
	got := &received{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var q rpcRequest
		if err := json.Unmarshal(body, &q); err != nil || r.Method != http.MethodPost {
			t.Errorf("the listener was sent %s %s", r.Method, body)
		}
		got.mu.Lock()
		got.calls = append(got.calls, q.Method+" "+string(q.Params))
		got.mu.Unlock()
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,%s}`, q.ID, answer(q.Method))
	}))
	t.Cleanup(listener.Close)
	return &server{rpcDB: &memoryDB{}, bundler: newBundler(listener.URL)}, got
}

func accept(string) string { return `"result":"0x01"` }

const (
	client   = "192.0.2.1:1000"
	send     = `{"jsonrpc":"2.0","id":7,"method":"eth_sendUserOperation","params":[{"nonce":"0x1"},"0xe"]}`
	estimate = `{"jsonrpc":"2.0","id":8,"method":"eth_estimateUserOperationGas","params":[{"nonce":"0x1"},"0xe"]}`
)

func request(from, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(body))
	r.RemoteAddr = from
	return r
}

// post returns the reply to a request body.
func post(s *server, from, body string) string {
	rec := httptest.NewRecorder()
	s.rpc(rec, request(from, body))
	return strings.TrimSpace(rec.Body.String())
}

type answer struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  *rpcError
}

func (a answer) code() int {
	if a.Error == nil {
		return 0
	}
	return a.Error.Code
}

func ask(t *testing.T, s *server, from, body string) answer {
	t.Helper()
	var a answer
	if reply := post(s, from, body); json.Unmarshal([]byte(reply), &a) != nil {
		t.Errorf("reply %s", reply)
	}
	return a
}

func askBatch(t *testing.T, s *server, body string) []answer {
	t.Helper()
	var a []answer
	if reply := post(s, client, body); json.Unmarshal([]byte(reply), &a) != nil {
		t.Fatalf("reply %s", reply)
	}
	return a
}

func TestForward(t *testing.T) {
	s, got := newServer(t, accept)
	if reply, want := post(s, client, send), `{"id":7,"jsonrpc":"2.0","result":"0x01"}`; reply != want {
		t.Errorf("got %s, want %s", reply, want)
	}
	if reply, want := post(s, client, estimate), `{"id":8,"jsonrpc":"2.0","result":"0x01"}`; reply != want {
		t.Errorf("got %s, want %s", reply, want)
	}
	want := []string{
		`eth_sendUserOperation [{"nonce":"0x1"},"0xe"]`,
		`eth_estimateUserOperationGas [{"nonce":"0x1"},"0xe"]`,
	}
	if !slices.Equal(got.all(), want) {
		t.Errorf("forwarded %q", got.all())
	}
}

func TestForwardBatch(t *testing.T) {
	s, got := newServer(t, accept)
	batch := askBatch(t, s, `[{"id":1,"method":"eth_chainId"},`+send+`,
		{"id":"x","method":"eth_estimateUserOperationGas"},
		{"id":4,"method":"debug_bundler_dumpMempool"}, 5]`)
	want := []struct {
		id, result string
		code       int
	}{
		{"1", `"0x4c18"`, 0},
		{"7", `"0x01"`, 0},
		{`"x"`, `"0x01"`, 0},
		{"4", "", -32601},
		{"null", "", -32600},
	}
	if len(batch) != len(want) {
		t.Fatalf("%d answers", len(batch))
	}
	for i, w := range want {
		if a := batch[i]; string(a.ID) != w.id || string(a.Result) != w.result || a.code() != w.code {
			t.Errorf("answer %d: id %s, result %s, error %+v", i, a.ID, a.Result, a.Error)
		}
	}
	if calls := []string{`eth_sendUserOperation [{"nonce":"0x1"},"0xe"]`, "eth_estimateUserOperationGas null"}; !slices.Equal(got.all(), calls) {
		t.Errorf("forwarded %q", got.all())
	}
}

func TestForwardError(t *testing.T) {
	const refusal = `{"code":-32504,"message":"paymaster 0xb is banned","data":{"paymaster":"0xb"}}`
	s, _ := newServer(t, func(string) string { return `"error":` + refusal })
	if reply, want := post(s, client, send), `{"error":`+refusal+`,"id":7,"jsonrpc":"2.0"}`; reply != want {
		t.Errorf("got %s, want %s", reply, want)
	}
}

// A bundler that is down or answers nonsense shows only as an internal error.
func TestForwardFails(t *testing.T) {
	check := func(name string, s *server) {
		t.Helper()
		if a := ask(t, s, client, send); a.code() != -32603 || a.Error.Message != "internal error" {
			t.Errorf("%s: got %+v", name, a.Error)
		}
	}
	for name, member := range map[string]string{
		"no result": `"other":1`,
		"not JSON":  `<html>`,
		"too long":  `"result":"` + strings.Repeat("0", maxReply) + `"`,
	} {
		s, _ := newServer(t, func(string) string { return member })
		check(name, s)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	check("down", &server{rpcDB: &memoryDB{}, bundler: newBundler(closed.URL)})
}

func TestWithoutBundler(t *testing.T) {
	db := &memoryDB{pool: []store.PoolOp{{Hash: opHash, State: store.Sent}}}
	s := &server{rpcDB: db}
	other := ask(t, s, client, `{"id":1,"method":"eth_call"}`)
	for _, body := range []string{send, estimate} {
		if a := ask(t, s, client, body); a.code() != -32601 || a.Error.Message != other.Error.Message {
			t.Errorf("got %+v", a.Error)
		}
	}
	if strings.Contains(other.Error.Message, "eth_sendUserOperation") {
		t.Errorf("got %q", other.Error.Message)
	}
	if a := ask(t, s, client, `{"id":1,"method":"eth_supportedEntryPoints"}`); string(a.Result) != `["0x01","0x02"]` {
		t.Errorf("entry points %s", a.Result)
	}
	if a := ask(t, s, client, byHash("eth_getUserOperationByHash")); string(a.Result) != "null" {
		t.Errorf("got %s", a.Result)
	}
}

func TestSupportedEntryPoint(t *testing.T) {
	s, _ := newServer(t, accept)
	a := ask(t, s, client, `{"id":1,"method":"eth_supportedEntryPoints"}`)
	if string(a.Result) != `["0x0000000071727De22E5E9d8BAf0edAc6f37da032"]` || !strings.EqualFold(entryPoint, bundle.EntryPoint) {
		t.Errorf("got %s", a.Result)
	}
}

func TestForwardQueue(t *testing.T) {
	entered, release := make(chan struct{}, maxRunning+maxWaiting), make(chan struct{})
	s, got := newServer(t, func(string) string {
		entered <- struct{}{}
		<-release
		return accept("")
	})
	var wg sync.WaitGroup
	for i := range maxRunning + maxWaiting {
		wg.Go(func() {
			if a := ask(t, s, fmt.Sprintf("192.0.2.%d:1000", i+1), estimate); a.Error != nil {
				t.Errorf("client %d: got %+v", i, a.Error)
			}
		})
	}
	for range maxRunning {
		<-entered
	}
	for len(s.bundler.places) < maxRunning+maxWaiting {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // for a call too many to arrive
	if n := len(got.all()); n != maxRunning {
		t.Errorf("%d calls at a time", n)
	}
	if a := ask(t, s, "192.0.2.99:1000", send); a.code() != aa.Throttled {
		t.Errorf("beyond the queue: got %+v", a.Error)
	}
	close(release)
	wg.Wait()
	if n := len(got.all()); n != maxRunning+maxWaiting {
		t.Errorf("%d calls forwarded", n)
	}
	if len(s.bundler.places) != 0 || len(s.bundler.slots) != 0 {
		t.Error("places are still taken")
	}
}

// A client has one call at a time. A second one is refused and costs nothing.
func TestForwardOneEach(t *testing.T) {
	entered, release := make(chan struct{}, 3), make(chan struct{})
	s, _ := newServer(t, func(string) string {
		entered <- struct{}{}
		<-release
		return accept("")
	})
	var wg sync.WaitGroup
	for _, from := range []string{client, "192.0.2.2:1000"} {
		wg.Go(func() {
			if a := ask(t, s, from, send); a.Error != nil {
				t.Errorf("%s: got %+v", from, a.Error)
			}
		})
		<-entered
	}
	if a := ask(t, s, client, send); a.code() != aa.Throttled || !strings.HasPrefix(a.Error.Message, "too many requests") {
		t.Errorf("a second call: got %+v", a.Error)
	}
	close(release)
	wg.Wait()
	if a := ask(t, s, client, send); a.Error != nil {
		t.Errorf("after the first: got %+v", a.Error)
	}
	if n := s.bundler.spent[clientOf(request(client, ""))]; n != 2*sendCost {
		t.Errorf("spent %d", n)
	}
}

func TestForwardHangUp(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	s, _ := newServer(t, func(string) string {
		close(entered)
		<-release
		return accept("")
	})
	ctx, hangUp := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.rpc(httptest.NewRecorder(), request(client, estimate).WithContext(ctx))
	}()
	<-entered
	hangUp()
	select {
	case <-done:
		t.Error("the slot is free while the bundler is at work")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
}

// Nothing is forwarded for a request that has run out of time.
func TestForwardLate(t *testing.T) {
	s, got := newServer(t, accept)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		s.rpc(httptest.NewRecorder(), request(client, send).WithContext(ctx))
	}
	if n := len(got.all()); n != 0 {
		t.Errorf("%d calls forwarded", n)
	}
}

func TestClientBudget(t *testing.T) {
	s, got := newServer(t, accept)
	const most = clientBudget / estimateCost
	for i := range most {
		if a := ask(t, s, client, estimate); a.Error != nil {
			t.Fatalf("estimate %d: got %+v", i, a.Error)
		}
	}
	for _, body := range []string{estimate, send} {
		if a := ask(t, s, "192.0.2.1:2000", body); a.code() != aa.Throttled {
			t.Errorf("over budget: got %+v", a.Error)
		}
	}
	if n := len(got.all()); n != most {
		t.Errorf("%d calls forwarded", n)
	}
	if a := ask(t, s, client, `{"id":1,"method":"eth_chainId"}`); a.Error != nil {
		t.Errorf("read: got %+v", a.Error)
	}
	if a := ask(t, s, "192.0.2.2:1000", send); a.Error != nil {
		t.Errorf("another client: got %+v", a.Error)
	}
	s.bundler.minute = s.bundler.minute.Add(-time.Minute)
	if a := ask(t, s, client, estimate); a.Error != nil {
		t.Errorf("a minute later: got %+v", a.Error)
	}
}

func TestBudgetClients(t *testing.T) {
	b := newBundler("")
	nth := func(i int) netip.Prefix {
		return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 32)
	}
	enter := func(i int) bool {
		defer b.leave(nth(i))
		return b.enter(nth(i), 1)
	}
	for i := range maxClients {
		if !enter(i) {
			t.Fatalf("client %d refused", i)
		}
	}
	if enter(maxClients) || !enter(0) || len(b.spent) != maxClients {
		t.Errorf("%d clients", len(b.spent))
	}
	b.minute = b.minute.Add(-time.Minute)
	if !enter(maxClients) || len(b.spent) != 1 {
		t.Errorf("a minute later: %d clients", len(b.spent))
	}
}

func TestClientOf(t *testing.T) {
	for from, want := range map[string]string{
		"192.0.2.1:1000":            "192.0.2.1/32",
		"[::ffff:192.0.2.1]:1000":   "192.0.2.1/32",
		"[2001:db8:0:1:2::3]:1000":  "2001:db8:0:1::/64",
		"[2001:db8:0:1:ff::9]:2000": "2001:db8:0:1::/64",
		"127.0.0.1:1000":            "203.0.113.5/32", // from our proxy
		"172.18.0.1:1000":           "203.0.113.5/32",
	} {
		r := request(from, "")
		r.Header.Set("X-Forwarded-For", "198.51.100.7, 203.0.113.5")
		if got := clientOf(r).String(); got != want {
			t.Errorf("%s: got %s, want %s", from, got, want)
		}
	}
	r := request("127.0.0.1:1000", "")
	r.Header.Set("X-Forwarded-For", "2001:db8:0:1:2::3")
	if got := clientOf(r).String(); got != "2001:db8:0:1::/64" {
		t.Errorf("IPv6 from our proxy: got %s", got)
	}
}

func TestSizeLimits(t *testing.T) {
	s, got := newServer(t, accept)
	batch := askBatch(t, s, "["+strings.Repeat(send+",", maxCalls)+send+"]")
	if len(batch) != maxCalls+1 {
		t.Fatalf("%d answers", len(batch))
	}
	for i, a := range batch {
		if i < maxCalls && a.Error != nil {
			t.Errorf("call %d: got %+v", i, a.Error)
		}
	}
	if a := batch[maxCalls]; a.code() != -32600 || string(a.ID) != "7" {
		t.Errorf("a call too many: got %+v", a.Error)
	}
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"batch of 51", "[" + strings.Repeat(send+",", 50) + send + "]", -32600},
		{"large call", `{"id":1,"method":"eth_sendUserOperation","params":["` + strings.Repeat("0", maxCall) + `"]}`, -32602},
		{"large body", `{"id":1,"method":"eth_sendUserOperation","params":["` + strings.Repeat("0", maxBody) + `"]}`, -32700},
	} {
		if a := ask(t, s, client, c.body); a.code() != c.code {
			t.Errorf("%s: got %+v", c.name, a.Error)
		}
	}
	if n := len(got.all()); n != maxCalls {
		t.Errorf("%d calls forwarded", n)
	}
}

var opHash = "0x" + strings.Repeat("ab", 32)

func byHash(method string) string {
	return fmt.Sprintf(`{"id":1,"method":%q,"params":[%q]}`, method, opHash)
}

func TestOperationInPool(t *testing.T) {
	s, _ := newServer(t, accept)
	db := &memoryDB{}
	s.rpcDB = db
	check := func(name, want string) {
		t.Helper()
		if a := ask(t, s, client, byHash("eth_getUserOperationByHash")); a.Error != nil || string(a.Result) != want {
			t.Errorf("%s: got %s, %+v", name, a.Result, a.Error)
		}
		if a := ask(t, s, client, byHash("eth_getUserOperationReceipt")); a.Error != nil || string(a.Result) != "null" {
			t.Errorf("%s: receipt %s, %+v", name, a.Result, a.Error)
		}
	}
	shown := `{"blockHash":null,"blockNumber":null,"entryPoint":"` + bundle.EntryPoint + `","transactionHash":null,"userOperation":{"nonce":"0x1"}}`

	check("unknown", "null")
	for state, want := range map[string]string{
		store.Pending:  "null",
		store.Sent:     shown,
		store.Included: shown,
		store.Failed:   "null",
		store.Dropped:  "null",
	} {
		db.pool = []store.PoolOp{{Hash: opHash, State: state, Reason: "AA23 reverted", UserOp: json.RawMessage(`{"nonce":"0x1"}`)}}
		check(state, want)
	}

	// Sent again after a bundle that reverted.
	db.pool[0].State = store.Sent
	db.indexed = []store.Op{{Hash: opHash, Standard: true, Outcome: aa.Reverted}}
	check("reverted before", shown)

	// Emitted by a contract that is not the operation's EntryPoint.
	db.indexed = []store.Op{{Hash: opHash, Outcome: aa.Success, TxHash: "0xc", Nonce: "1", GasCost: "1"}}
	check("false event", shown)
	db.pool = nil
	check("false event only", "null")

	// Once indexed, the index answers.
	db.indexed = []store.Op{{
		Hash: opHash, Standard: true, Outcome: aa.Success, TxHash: "0xc", Block: 5, BlockHash: "0xd", EntryPoint: bundle.EntryPoint,
		Nonce: "1", GasCost: "1", UserOp: json.RawMessage(`{"nonce":"0x1"}`),
	}}
	if a := ask(t, s, client, byHash("eth_getUserOperationByHash")); !strings.Contains(string(a.Result), `"blockNumber":"0x5"`) {
		t.Errorf("indexed: got %s", a.Result)
	}
	if a := ask(t, s, client, byHash("eth_getUserOperationReceipt")); !strings.Contains(string(a.Result), `"success":true`) {
		t.Errorf("indexed: receipt %s", a.Result)
	}
}

// A batch of receipts ends before they are too large together. The logs of the
// operation count twice, as the reply holds them twice.
func TestReadLimit(t *testing.T) {
	db := &memoryDB{indexed: []store.Op{{Hash: opHash, Standard: true, Outcome: aa.Success, TxHash: "0xc", Nonce: "1", GasCost: "1", LogEnd: 1, UserOp: json.RawMessage(`{}`)}}}
	s := &server{rpcDB: db}
	receipt := byHash("eth_getUserOperationReceipt")
	batch := "[" + strings.Repeat(receipt+",", 49) + receipt + "]"
	for i, a := range askBatch(t, s, batch) {
		if a.Error != nil {
			t.Errorf("small receipt %d: got %+v", i, a.Error)
		}
	}
	db.receipt = `{"logs":["` + strings.Repeat("0", maxRead/4) + `"]}`
	for i, a := range askBatch(t, s, batch) {
		if i < 1 && a.Error != nil || i >= 1 && a.code() != -32600 {
			t.Errorf("large receipt %d: got %+v", i, a.Error)
		}
	}
	db.receipt = "null"
	if a := ask(t, s, client, receipt); a.code() != -32002 || a.Error.Data["transactionHash"] != "0xc" {
		t.Errorf("receipt that was not stored: got %+v", a.Error)
	}
	if a := ask(t, s, client, byHash("eth_getUserOperationByHash")); a.Error != nil || string(a.Result) == "null" {
		t.Errorf("its operation: got %s, %+v", a.Result, a.Error)
	}
}

func TestHandler(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{}, nil })
	h := s.handler()
	for path, code := range map[string]int{
		"/developers":                          200,
		"/none":                                404,
		"/api/v1/none":                         404,
		"/static/style.css":                    200,
		"/static/site.js":                      200,
		"/static/fonts/geist.woff2":            200,
		"/static/fonts/":                       404,
		"/static/%2e%2e/templates/layout.html": 404,
		"/static/%2e%2e/static/style.css":      404,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Errorf("%s: %d", path, rec.Code)
		}
		for name, want := range map[string]string{
			"Content-Security-Policy": policy,
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "strict-origin-when-cross-origin",
		} {
			if got := rec.Header().Get(name); got != want {
				t.Errorf("%s: %s %q", path, name, got)
			}
		}
		if strings.HasPrefix(path, "/api/") && rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s: closed to other origins", path)
		}
		// The policy stops inline scripts.
		if strings.Contains(rec.Body.String(), "<script>") {
			t.Errorf("%s: inline script", path)
		}
	}
}

func TestOtherCalls(t *testing.T) {
	op := template.Must(template.New("").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/op.html"))
	v := view(store.Op{ValidationCalls: []aa.CallStat{{To: "0x02", Name: "sha256", Count: 1}, {Name: "Other calls", Count: 7}}})
	var buf bytes.Buffer
	if err := op.ExecuteTemplate(&buf, "layout", page{Data: map[string]any{"Op": v}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`sha256 <span class="faint">precompile</span>`, `Other calls <span class="soft">×7</span>`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("no %s", want)
		}
	}
}

func TestDevelopersPage(t *testing.T) {
	developers := template.Must(template.New("").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/developers.html"))
	for _, enabled := range []bool{false, true} {
		var buf bytes.Buffer
		if err := developers.ExecuteTemplate(&buf, "layout", page{Data: "https://example.org", Bundler: enabled}); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{"eth_sendUserOperation", "eth_estimateUserOperationGas"} {
			if strings.Contains(buf.String(), method) != enabled {
				t.Errorf("with a bundler %t: %s", enabled, method)
			}
		}
	}
}
