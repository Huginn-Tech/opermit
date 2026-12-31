package web

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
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

func (db *memoryDB) Service(context.Context, string) (store.Service, error) {
	return store.Service{Ops: 12, Median: 21}, nil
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
		if r.Method == http.MethodGet { // its status
			http.NotFound(w, r)
			return
		}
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
	Error  *aa.Rejection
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
		{"method":"eth_sendUserOperation","params":[{"nonce":"0x2"},"0xe"]}, {"id":null,"method":"eth_chainId"},
		{"id":4,"method":"debug_bundler_dumpMempool"}, 5]`)
	want := []struct {
		id, result string
		code       int
	}{
		{"1", `"0x4c18"`, 0},
		{"7", `"0x01"`, 0},
		{`"x"`, `"0x01"`, 0},
		{"null", `"0x4c18"`, 0},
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

// Notifications get no answer, not even an empty batch.
func TestNotification(t *testing.T) {
	const one = `{"method":"eth_chainId"}`
	for _, body := range []string{one, "[" + one + "," + one + "]"} {
		rec := httptest.NewRecorder()
		(&server{rpcDB: &memoryDB{}}).rpc(rec, request(client, body))
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestForwardError(t *testing.T) {
	const refusal = `{"code":-32504,"message":"paymaster 0xb is banned","data":{"paymaster":"0xb"}}`
	s, _ := newServer(t, func(string) string { return `"error":` + refusal })
	if reply, want := post(s, client, send), `{"error":`+refusal+`,"id":7,"jsonrpc":"2.0"}`; reply != want {
		t.Errorf("got %s, want %s", reply, want)
	}
}

// A bundler that is down or answers nonsense shows nothing of its own error.
func TestForwardFails(t *testing.T) {
	check := func(name string, s *server) {
		t.Helper()
		want := "temporarily unavailable, try again shortly"
		if name == "down" {
			want = "the bundler does not respond, try again shortly"
		}
		if a := ask(t, s, client, send); a.code() != -32603 || a.Error.Message != want {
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
	for len(s.bundler.estimates.places) < maxRunning+maxWaiting {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // for a call too many to arrive
	if n := len(got.all()); n != maxRunning {
		t.Errorf("%d calls at a time", n)
	}
	if a := ask(t, s, "192.0.2.99:1000", estimate); a.code() != limitExceeded {
		t.Errorf("beyond the queue: got %+v", a.Error)
	}
	// None of them is in the way of a send.
	wg.Go(func() {
		if a := ask(t, s, "192.0.2.99:1000", send); a.Error != nil {
			t.Errorf("send: got %+v", a.Error)
		}
	})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Error("a send waits for estimates")
	}
	close(release)
	wg.Wait()
	if n := len(got.all()); n != maxRunning+maxWaiting+1 {
		t.Errorf("%d calls forwarded", n)
	}
	for _, q := range []queue{s.bundler.sends, s.bundler.estimates} {
		if len(q.places) != 0 || len(q.slots) != 0 {
			t.Error("places are still taken")
		}
	}
}

// A client has clientCalls at a time. One more is refused and costs nothing.
func TestForwardAtOnce(t *testing.T) {
	entered, release := make(chan struct{}, clientCalls+2), make(chan struct{})
	s, _ := newServer(t, func(string) string {
		entered <- struct{}{}
		<-release
		return accept("")
	})
	var wg sync.WaitGroup
	for range clientCalls {
		wg.Go(func() {
			if a := ask(t, s, client, send); a.Error != nil {
				t.Errorf("got %+v", a.Error)
			}
		})
	}
	for len(s.bundler.sends.places) < clientCalls {
		time.Sleep(time.Millisecond)
	}
	if a := ask(t, s, client, send); a.code() != limitExceeded || a.Error.Message != "too many requests, 4 at a time" {
		t.Errorf("one more: got %+v", a.Error)
	}
	wg.Go(func() {
		if a := ask(t, s, "192.0.2.2:1000", send); a.Error != nil {
			t.Errorf("another client: got %+v", a.Error)
		}
	})
	close(release)
	wg.Wait()
	if a := ask(t, s, client, send); a.Error != nil {
		t.Errorf("after the first: got %+v", a.Error)
	}
	if n := s.bundler.spent[clientOf(request(client, ""))]; n != (clientCalls+1)*sendCost {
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
		if a := ask(t, s, "192.0.2.1:2000", body); a.code() != limitExceeded {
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
		if b.enter(nth(i), 1) != nil {
			return false
		}
		b.leave(nth(i))
		return true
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

func TestTurnEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, line, client := newBundler(""), newQueue(), netip.MustParsePrefix("192.0.2.1/32")
		for range maxRunning {
			if _, err := b.turn(t.Context(), client, line, 1); err != nil {
				t.Fatal(err)
			}
		}
		from := time.Now()
		if _, err := b.turn(t.Context(), client, line, 1); err == nil || time.Since(from) != turnTime {
			t.Errorf("%v after %v", err, time.Since(from))
		}
		if len(line.places) != maxRunning || b.active[client] != maxRunning {
			t.Errorf("left %d places, %d calls", len(line.places), b.active[client])
		}
	})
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
	// HAProxy adds a line of its own after those of the client.
	r = request("127.0.0.1:1000", "")
	r.Header.Add("X-Forwarded-For", "198.51.100.7")
	r.Header.Add("X-Forwarded-For", "203.0.113.5")
	if got := clientOf(r).String(); got != "203.0.113.5/32" {
		t.Errorf("two lines: got %s", got)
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
		{"large body", `{"id":1,"method":"eth_sendUserOperation","params":["` + strings.Repeat("0", maxBody) + `"]}`, -32600},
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
		a := ask(t, s, client, byHash("eth_getUserOperationReceipt"))
		if name == store.Failed || name == store.Dropped {
			if a.code() != -32001 || !strings.HasSuffix(a.Error.Message, ": AA23 reverted") {
				t.Errorf("%s: receipt %s, %+v", name, a.Result, a.Error)
			}
		} else if a.Error != nil || string(a.Result) != "null" {
			t.Errorf("%s: receipt %s, %+v", name, a.Result, a.Error)
		}
	}
	shown := `{"blockHash":null,"blockNumber":null,"entryPoint":"` + entryPoint + `","transactionHash":null,"userOperation":{"nonce":"0x1"}}`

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

	// Another bundle may have included it a moment ago.
	db.pool[0].State, db.pool[0].Updated = store.Dropped, time.Now()
	check("just dropped", "null")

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

func TestApprove(t *testing.T) {
	refusing := false
	s, got := newServer(t, func(string) string {
		if refusing {
			return `"error":{"code":-32504,"message":"no"}`
		}
		return `"result":{}`
	})
	ask7677 := func(from, sender, factory string) *aa.Rejection {
		clear(s.bundler.spent)
		return ask(t, s, from, fmt.Sprintf(
			`{"id":1,"method":"pm_getPaymasterData","params":[{"sender":%q,"factory":%s},"0xe","0x1",{}]}`, sender, factory)).Error
	}
	refusing = true
	for range clientApprovals {
		ask7677(client, "0xA", `"0xf"`) // costs nothing
	}
	refusing = false
	for i := range clientNewAccounts {
		for range 2 {
			if e := ask7677(client, fmt.Sprint("0xA", i), `"0xf"`); e != nil {
				t.Fatalf("account %d: %v", i, e)
			}
		}
	}
	if e := ask7677(client, "0xb", `"0xf"`); e == nil || !strings.Contains(e.Message, "new accounts") {
		t.Errorf("one account more: %v", e)
	}
	for i := range clientApprovals - 2*clientNewAccounts {
		if e := ask7677(client, "0xb", []string{"null", `"0x"`}[i%2]); e != nil {
			t.Fatalf("operation %d: %v", i, e)
		}
	}
	n := len(got.all())
	if e := ask7677(client, "0xb", "null"); e == nil || !strings.Contains(e.Message, fmt.Sprintf("at most %d sponsored", clientApprovals)) || len(got.all()) != n {
		t.Errorf("one operation more: %v", e)
	}
	if e := ask7677("192.0.2.2:1", "0xb", "null"); e != nil {
		t.Errorf("another client: %v", e)
	}
	for i := range clientApprovals { // tunnels give a /48 to anybody
		if e := ask7677(fmt.Sprintf("[2001:db8:1:%x::1]:1", i), "0xb", "null"); e != nil {
			t.Fatalf("network %d: %v", i, e)
		}
	}
	if e := ask7677("[2001:db8:1:ffff::1]:1", "0xb", "null"); e == nil {
		t.Error("another network of the same /48 got more")
	}
	if e := ask7677("[2001:db8:2::1]:1", "0xb", "null"); e != nil {
		t.Errorf("another /48: %v", e)
	}
	stub := `{"id":1,"method":"pm_getPaymasterStubData","params":[{},"0xe","0x1",{}]}`
	if a := ask(t, s, client, stub); a.Error != nil {
		t.Errorf("stub: %v", a.Error)
	}

	// A full table forgets those that had least, not one that had all.
	for i := range maxClients {
		if e := ask7677(fmt.Sprintf("[2001:db9:%x::1]:1", i), "0xb", "null"); e != nil {
			t.Fatalf("client %d: %v", i, e)
		}
	}
	if e := ask7677(client, "0xb", "null"); e == nil || len(s.bundler.approved) != maxClients {
		t.Errorf("got more after %d others, %d are known: %v", maxClients, len(s.bundler.approved), e)
	}

	s.bundler.day = s.bundler.day.Add(-24 * time.Hour)
	if e := ask7677(client, "0xb", `"0xf"`); e != nil {
		t.Errorf("the next day: %v", e)
	}
}

func TestAPIBundler(t *testing.T) {
	const start = `{"address":"0xad","fees":{"maxFeePerGas":"9","maxPriorityFeePerGas":"2"}`
	status := start + "}"
	var paths []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.String())
		if r.URL.Path != "/status" {
			status = `{"sender":"0x01","sponsored":false,"reason":"why"}`
		}
		io.WriteString(w, status)
	}))
	defer listener.Close()
	s := &server{rpcDB: &memoryDB{}, bundler: newBundler(listener.URL + "/")}
	get := func(query string) (int, string) {
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/bundler"+query, nil))
		return rec.Code, rec.Body.String()
	}
	code, body := get("")
	if code != 200 || !strings.Contains(body, `"verificationGas":12000000`) || !strings.Contains(body, `"pendingPerSender":4`) || !strings.Contains(body, `"maxFeePerGas":"9"`) || !strings.Contains(body, `"medianSecondsToBlock":21`) || strings.Contains(body, "sponsorship") {
		t.Errorf("%d %s", code, body)
	}
	for query, parameter := range map[string]string{
		"?sender=": "sender", "?sender=0x1": "sender", "?factory=" + entryPoint: "sender", "?sender=" + entryPoint + "&factory=/../status": "factory",
	} {
		if code, body := get(query); code != 400 || body != `{"error":"invalid parameter","parameter":"`+parameter+"\"}\n" {
			t.Errorf("%s: %d %s", query, code, body)
		}
	}
	code, body = get("?sender=" + entryPoint + "&factory=" + entryPoint)
	if code != 200 || !strings.Contains(body, `"account":{"sender":"0x01","sponsored":false,"reason":"why"}`) {
		t.Errorf("%d %s", code, body)
	}
	address := strings.ToLower(entryPoint)
	if want := []string{"/status", "/sponsorship/" + address + "?factory=" + address}; !slices.Equal(paths, want) {
		t.Errorf("asked for %v", paths)
	}

	// 9 and 2 wei are the least it takes.
	price := ask(t, s, client, `{"id":1,"method":"pimlico_getUserOperationGasPrice","params":[]}`)
	if got, want := string(price.Result), `{"fast":{"maxFeePerGas":"0xe","maxPriorityFeePerGas":"0x3"},"slow":{"maxFeePerGas":"0xa","maxPriorityFeePerGas":"0x3"},"standard":{"maxFeePerGas":"0xc","maxPriorityFeePerGas":"0x3"}}`; got != want {
		t.Errorf("got %s", got)
	}

	// The methods of ERC-7677 are named only where they do something.
	const unknown = `{"id":1,"method":"eth_call"}`
	if a := ask(t, s, client, unknown); strings.Contains(a.Error.Message, "pm_") {
		t.Errorf("got %q", a.Error.Message)
	}
	s.cache, status = cache{}, start+`,"sponsorship":{}}`
	if a := ask(t, s, client, unknown); a.code() != -32601 || !strings.Contains(a.Error.Message, "pm_getPaymasterData") {
		t.Errorf("got %+v", a.Error)
	}

	s.bundler = nil
	if code, _ := get(""); code != 404 {
		t.Errorf("without a bundler: %d", code)
	}
}

// The page and the REST API tell where an operation stands before it is
// indexed, and none of its fields.
func TestPending(t *testing.T) {
	s, _ := newServer(t, accept)
	db := &memoryDB{}
	s.rpcDB = db
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{}, nil })
	h := s.handler()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+strings.ToUpper(opHash[2:]), nil))
		return rec
	}
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	const sender = "0xa11ce00000000000000000000000000000000001"
	db.pool = []store.PoolOp{{
		Hash: opHash, Sender: sender, Nonce: "987654321", Paymaster: "0xfeed", Received: at, Updated: at.Add(time.Minute),
		UserOp: json.RawMessage(`{"callData":"0xsecret"}`),
	}}
	db.pool[0].Max, db.pool[0].Tip = 424242424, 424242424
	for _, c := range []struct {
		state, reason, want, page string
	}{
		{store.Pending, "", "", `href="/address/0xfeed"`},
		{store.Sent, "", "", "Sent"},
		{store.Included, "", "", "Sent"},
		{store.Failed, "AA23 reverted: <b>", `"reason":"AA23 reverted: \u003cb\u003e",`, "validation reverted</b>"},
		{store.Dropped, "expires too soon", `"reason":"expires too soon",`, "Not included within its validity period"},
		{store.Dropped, sender + " is banned", `"reason":"` + sender + ` is banned",`, "Rejected by the bundler</b>"},
		{store.Dropped, "the node rejected its transaction", `"reason":"the node rejected its transaction",`, "Rejected by the bundler</b>"},
		{store.Dropped, "the node could not run its bundle", `"reason":"the node could not run its bundle",`, "Rejected by the bundler</b>"},
		{store.Failed, "AA23 reverted: not its transaction", `"reason":"AA23 reverted: not its transaction",`, "validation reverted</b>"},
		{store.Failed, "AA23 reverted: it is banned", `"reason":"AA23 reverted: it is banned",`, "validation reverted</b>"},
	} {
		db.pool[0].State, db.pool[0].Reason = c.state, c.reason
		want := `{"operations":[],"pool":{"paymaster":"0xfeed",` + c.want + `"received":"2026-12-23T10:00:00Z","sender":"` + sender +
			`","state":"` + c.state + `","updated":"2026-12-23T10:01:00Z"}}` + "\n"
		if rec := get("/api/v1/operations/0x"); rec.Code != 200 || rec.Body.String() != want {
			t.Errorf("%s: %d %s", c.state, rec.Code, rec.Body)
		}
		rec := get("/op/0x")
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, sender) || !strings.Contains(body, c.page) {
			t.Errorf("%s: page %d", c.state, rec.Code)
		}
		for _, field := range []string{"secret", "987654321", "424242424", "&lt;b&gt;"} {
			if strings.Contains(body, field) {
				t.Errorf("%s: the page shows %s", c.state, field)
			}
		}
	}
	db.pool[0].State, db.pool[0].Reason = store.Dropped, "not included within 30 minutes"
	for left, want := range map[time.Duration]string{
		0:               "The operation can be sent again.",
		time.Hour:       "The operation can be sent again.",
		time.Minute / 2: "It needs a new signature to be sent again.",
		-10 * time.Hour: "It needs a new signature to be sent again.",
	} {
		if db.pool[0].ValidUntil = 0; left != 0 {
			db.pool[0].ValidUntil = uint64(time.Now().Add(left).Unix())
		}
		if body := get("/op/0x").Body.String(); !strings.Contains(body, want) {
			t.Errorf("valid for %s: not %q", left, want)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(byHash("eth_getUserOperationByHash"))))
	if !strings.Contains(rec.Body.String(), `"result":null`) {
		t.Errorf("the RPC answers %s", rec.Body)
	}

	// The index takes over, but for an event of another contract and for a
	// reverted bundle of an operation that still waits.
	for _, c := range []struct {
		name, state string
		op          store.Op
		gone        bool
	}{
		{"included", store.Pending, store.Op{EntryPoint: bundle.EntryPoint, Outcome: aa.Success}, true},
		{"false event", store.Pending, store.Op{EntryPoint: "0x01", Outcome: aa.Success}, false},
		{"reverted before", store.Pending, store.Op{EntryPoint: bundle.EntryPoint, Outcome: aa.Reverted}, false},
		{"reverted", store.Failed, store.Op{EntryPoint: bundle.EntryPoint, Outcome: aa.Reverted}, true},
	} {
		db.pool[0].State, c.op.Hash = c.state, opHash
		db.indexed = []store.Op{c.op}
		if o, err := s.pending(context.Background(), opHash); err != nil || (o == nil) != c.gone {
			t.Errorf("%s: got %+v, %v", c.name, o, err)
		}
	}
}

// The reason of a receipt is what the call reverted with, byte for byte, and
// comes from the EntryPoint's own log about this operation.
func TestReceiptReason(t *testing.T) {
	const topic = "0x1c4fada7374c0a9ee8841fc38afe82932dc0f8e69012e927f061a8bae611a201"
	entry := func(address, hash, revert string) string {
		return fmt.Sprintf(`{"address":%q,"topics":[%q,%q],"data":"0x%064x%064x%064x%s"}`, address, topic, hash, 0, 64, len(revert)/2, revert)
	}
	db := &memoryDB{indexed: []store.Op{{Hash: opHash, Standard: true, Outcome: aa.Failed, Reason: "custom error 0x4c9c8ce3", TxHash: "0xc", EntryPoint: bundle.EntryPoint, Nonce: "1", GasCost: "1", LogEnd: 3}}}
	db.receipt = `{"logs":[` + entry("0xbad", opHash, "01") + "," + entry(bundle.EntryPoint, "0x02", "02") + "," + entry(bundle.EntryPoint, opHash, "4c9c8ce3ff") + "]}"
	for end, want := range map[int]any{3: "0x4c9c8ce3ff", 2: "0x"} {
		db.indexed[0].LogEnd = end
		var got map[string]any
		json.Unmarshal(ask(t, &server{rpcDB: db}, client, byHash("eth_getUserOperationReceipt")).Result, &got)
		if got["userOpHash"] != opHash || got["reason"] != want {
			t.Errorf("%d logs: got %v", end, got["reason"])
		}
	}
}

// A client that expects every member can read the receipt of an operation that
// paid for itself and did not fail.
func TestReceiptMembers(t *testing.T) {
	db := &memoryDB{receipt: `{"logs":[]}`, indexed: []store.Op{{Hash: opHash, Standard: true, Outcome: aa.Success, TxHash: "0xc", EntryPoint: bundle.EntryPoint, Nonce: "1", GasCost: "1"}}}
	for paymaster, want := range map[string]string{"": "0x0000000000000000000000000000000000000000", someone: someone} {
		db.indexed[0].Paymaster = paymaster
		var got map[string]any
		json.Unmarshal(ask(t, &server{rpcDB: db}, client, byHash("eth_getUserOperationReceipt")).Result, &got)
		if got["paymaster"] != want || got["reason"] != "0x" || got["success"] != true {
			t.Errorf("paid by %q: %v", paymaster, got)
		}
	}
}

func TestHashParams(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	for _, c := range []struct {
		method, params string
		code           int
	}{
		{"eth_getUserOperationReceipt", `"` + opHash + `"`, 0},
		{"eth_getUserOperationReceipt", `"` + opHash + `","latest"`, 0},
		{"eth_getUserOperationReceipt", `"` + opHash + `",{"blockNumber":"0x1"}`, 0},
		{"eth_getUserOperationReceipt", `"` + opHash + `","latest",1`, -32602},
		{"eth_getUserOperationReceipt", `"latest","` + opHash + `"`, -32602},
		{"eth_getUserOperationReceipt", "", -32602},
		{"eth_getUserOperationByHash", `"` + opHash + `"`, 0},
		{"eth_getUserOperationByHash", `"` + opHash + `","latest"`, -32602},
	} {
		if a := ask(t, s, client, fmt.Sprintf(`{"id":1,"method":%q,"params":[%s]}`, c.method, c.params)); a.code() != c.code {
			t.Errorf("%s of %s: %+v", c.method, c.params, a.Error)
		}
	}
}

// A batch of receipts ends before they are too large together. The logs of the
// operation count twice, as the reply holds them twice.
func TestReadLimit(t *testing.T) {
	db := &memoryDB{indexed: []store.Op{{Hash: opHash, Standard: true, Outcome: aa.Success, TxHash: "0xc", EntryPoint: bundle.EntryPoint, Nonce: "1", GasCost: "1", LogEnd: 1, UserOp: json.RawMessage(`{}`)}}}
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
		"/none":                                 404,
		"/api/v1/none":                          404,
		"/static/style.css":                     200,
		"/static/site.js":                       200,
		"/static/fonts/instrument-sans-1.woff2": 200,
		"/static/fonts/":                        404,
		"/robots.txt":                           200,
		"/static/%2e%2e/templates/layout.html":  404,
		"/static/%2e%2e/static/style.css":       404,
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
