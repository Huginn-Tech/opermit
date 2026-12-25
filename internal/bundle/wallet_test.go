package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

var _ storage = (*store.DB)(nil)

// memoryDB does in memory what store.DB does in PostgreSQL.
type memoryDB struct {
	txs  []store.SentTx
	fail error // answer to a save, which is done all the same
}

func (db *memoryDB) Sent(context.Context, string) ([]store.SentTx, error) {
	return slices.Clone(db.txs), nil
}

func (db *memoryDB) SaveSent(_ context.Context, _ string, tx store.SentTx) error {
	db.txs = slices.DeleteFunc(db.txs, func(old store.SentTx) bool {
		return old.Nonce != tx.Nonce || old.Input != nil && tx.Input != nil && !bytes.Equal(old.Input, tx.Input)
	})
	db.txs = append(db.txs, tx)
	return db.fail
}

func (db *memoryDB) DropSent(_ context.Context, hash string) error {
	db.txs = slices.DeleteFunc(db.txs, func(tx store.SentTx) bool { return tx.Hash == hash })
	return nil
}

// walletNode is a node as the wallet and the loop see it.
type walletNode struct {
	t        *testing.T
	client   *eth.Client
	db       memoryDB
	block    uint64
	latest   uint64            // nonce of the wallet's account
	pending  uint64            // the same with the node's pool
	refuse   string            // answer to a broadcast, if not empty
	code     int               // of that answer
	receipts map[string]string // status by hash
	charged  string            // more members of every receipt
	output   string            // of a traced transaction
	got      []string          // every transaction broadcast
	tip      uint64            // to pay, a tenth less than the node suggests
	base     uint64            // the block's base fee
	balance  string            // of the wallet
	empty    string            // an address without code
	broken   string            // a method that is answered with an error

	trace       json.RawMessage     // of any operation that is simulated
	rules       string              // answer to its trace for ERC-7562, a result or error member
	stake       int64               // of every address, in wei for a day
	deposit     int64               // of every address, in wei
	simulations int                 // how many were
	checks      []string            // the blocks operations were traced on, for either reason
	simulated   map[string]string   // the last of these calls
	invalid     map[string]string   // why bundles with an operation of this sender revert
	inCompany   map[string]string   // the same for bundles that hold others too
	meanwhile   func()              // called in every dry run
	failing     map[string]bool     // senders whose bundles the node cannot run
	paid        uint64              // to the wallet by a bundle that uses 100,000 gas
	dryRuns     []map[string]string // calls that ran a bundle
	bundle      json.RawMessage     // the trace of such a call, if not of one that pays the above
	executed    string              // answer of eth_simulateV1
	lent        []string            // for each call that was traced, who was lent a balance for it
	nonce       uint64              // the next one of any account
}

const testNonce = 17

var walletKey = secp256k1.PrivKeyFromBytes([]byte{1}) // the private key 1, known to everyone

func newWallet(t *testing.T) (*Wallet, *walletNode) {
	t.Helper()
	n := &walletNode{
		t: t, block: 100, latest: testNonce, pending: testNonce, code: -32000, receipts: map[string]string{},
		tip: firstFees.Tip, base: 7, balance: "0x6124fee993bc0000", paid: 1e18, deposit: 1e18, rules: ruleTrace(`{}`),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []request
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
			return
		}
		replies := make([]string, len(batch))
		for i, req := range batch {
			replies[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,%s}`, i, n.answer(req))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(replies, ","))
	}))
	t.Cleanup(srv.Close)
	n.client = eth.New(srv.URL)
	return n.open(), n
}

// open starts the wallet as a new process would.
func (n *walletNode) open() *Wallet {
	n.t.Helper()
	w, err := OpenWallet(context.Background(), n.client, &n.db, walletKey)
	if err != nil {
		n.t.Fatal(err)
	}
	return w
}

func (n *walletNode) answer(r request) string {
	param := func(i int) (s string) {
		json.Unmarshal(r.Params[i], &s)
		return s
	}
	if r.Method == n.broken {
		return `"error":{"code":-32000,"message":"busy"}`
	}
	switch r.Method {
	case "eth_chainId":
		return `"result":"0x4c18"`
	case "eth_blockNumber":
		return fmt.Sprintf(`"result":"0x%x"`, n.block)
	case "debug_traceCall":
		var call map[string]string
		if err := json.Unmarshal(r.Params[0], &call); err != nil {
			n.t.Error(err)
		}
		var options struct {
			Tracer         string
			StateOverrides map[string]any
		}
		json.Unmarshal(r.Params[2], &options)
		for address := range options.StateOverrides {
			n.lent = append(n.lent, address)
		}
		if beneficiary := "0x" + call["input"][98:138]; beneficiary == zeroAddress { // a validation; a dry run pays the wallet
			n.checks = append(n.checks, param(1))
			if options.Tracer == aa.RuleTracer["tracer"] {
				return n.rules
			}
			n.simulations++
			n.simulated = call
			return `"result":` + string(n.trace)
		}
		n.dryRuns = append(n.dryRuns, call)
		for sender := range n.failing {
			if strings.Contains(call["input"], sender[2:]) {
				return `"error":{"code":-32000,"message":"execution timeout"}`
			}
		}
		b, err := aa.DecodeHandleOps(call["input"])
		if err != nil {
			n.t.Error(err)
			return `"result":null`
		}
		if n.meanwhile != nil {
			n.meanwhile()
		}
		for i, op := range b.Ops {
			reason, fails := n.invalid[op.Sender]
			if !fails && len(b.Ops) > 1 {
				reason, fails = n.inCompany[op.Sender]
			}
			if fails && reason == "" {
				return `"result":{"output":"0x","error":"out of gas"}`
			}
			if fails {
				return fmt.Sprintf(`"result":{"output":%q,"error":"execution reverted"}`, failedAt(i, reason))
			}
		}
		if n.bundle != nil {
			return `"result":` + string(n.bundle)
		}
		return fmt.Sprintf(`"result":{"output":"0x","gasUsed":"0x186a0","calls":[{"to":%q,"value":"0x%x"}]}`, call["from"], n.paid)
	case "eth_simulateV1":
		return n.executed
	case "eth_call": // getNonce or getDepositInfo
		if strings.Contains(string(r.Params[0]), getNonce) {
			return fmt.Sprintf(`"result":"0x%064x"`, n.nonce)
		}
		return fmt.Sprintf(`"result":"0x%064x%064x%064x%064x%064x"`, n.deposit, min(n.stake, 1), n.stake, 86400, 0)
	case "eth_getBalance":
		return fmt.Sprintf(`"result":%q`, n.balance)
	case "eth_getCode":
		if param(0) == n.empty {
			return `"result":"0x"`
		}
		return `"result":"0x00"`
	case "eth_getBlockByNumber":
		return fmt.Sprintf(`"result":{"number":"0x%x","baseFeePerGas":"0x%x"}`, n.block, n.base)
	case "eth_maxPriorityFeePerGas":
		return fmt.Sprintf(`"result":"0x%x"`, n.tip*10/9)
	case "eth_getTransactionCount":
		if param(1) == "pending" {
			return fmt.Sprintf(`"result":"0x%x"`, n.pending)
		}
		return fmt.Sprintf(`"result":"0x%x"`, n.latest)
	case "eth_sendRawTransaction":
		raw := param(0)
		if !slices.ContainsFunc(n.db.txs, func(tx store.SentTx) bool { return eth.Hex(tx.Raw) == raw }) {
			n.t.Error("broadcast before it was stored")
		}
		n.got = append(n.got, raw)
		if n.refuse != "" {
			return fmt.Sprintf(`"error":{"code":%d,"message":%q}`, n.code, n.refuse)
		}
		return `"result":"0x00"`
	case "eth_getTransactionReceipt":
		if status := n.receipts[param(0)]; status != "" {
			return fmt.Sprintf(`"result":{"status":%q%s}`, status, n.charged)
		}
		return `"result":null`
	case "debug_traceTransaction":
		if !strings.Contains(string(r.Params[1]), `"onlyTopCall":true`) { // as with an operation of very many calls
			return `"error":{"code":-32000,"message":"execution timeout"}`
		}
		why := "execution reverted"
		if n.output == "0x" {
			why = "out of gas"
		}
		return fmt.Sprintf(`"result":{"output":%q,"error":%q}`, n.output, why)
	}
	n.t.Errorf("unexpected %s", r.Method)
	return `"result":null`
}

// ruleTrace is a trace of handleOps in which validateUserOp makes one call.
func ruleTrace(call string) string {
	return fmt.Sprintf(`"result":{"to":%q,"calls":[{"type":"CALL","from":%[1]q,"to":%q,"input":"0x19822f7c","calls":[%s]}]}`, EntryPoint, alice, call)
}

// failedOp is the revert data of FailedOp(0, reason).
func failedOp(reason string) string { return failedAt(0, reason) }

func failedAt(op int, reason string) string {
	return fmt.Sprintf("0x220266b6%064x%064x%064x%x%s", op, 64, len(reason), reason, strings.Repeat("00", -len(reason)&31))
}

// mine puts the transaction with the given hash in a block.
func (n *walletNode) mine(hash, status string) {
	n.block++
	n.latest++
	n.pending = n.latest
	n.receipts[hash] = status
}

var (
	testCeiling = eth.Fees{Max: 1e9, Tip: 1e9}
	firstFees   = eth.Fees{Max: 100_000_015, Tip: 100_000_006} // the node's price
	secondFees  = eth.Fees{Max: 112_500_017, Tip: 112_500_007} // 12.5% more, rounded up
)

func sendBundle(t *testing.T, w *Wallet, ceiling eth.Fees) string {
	t.Helper()
	hash, err := w.Send(context.Background(), "0x765e827f", 500_000, ceiling)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// checkOutcome fails the test unless the outcome is want, or still open for nil.
func checkOutcome(t *testing.T, w *Wallet, want *Outcome) {
	t.Helper()
	got, err := w.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want == nil && got != nil || want != nil && (got == nil || *got != *want) {
		t.Fatalf("outcome %+v, want %+v", got, want)
	}
	if w.Outstanding() != (want == nil) {
		t.Fatalf("outstanding is %v", w.Outstanding())
	}
}

// broadcasts checks how many transactions reached the node and returns the last
// attempt.
func (n *walletNode) broadcasts(want int) store.SentTx {
	n.t.Helper()
	last := n.db.txs[len(n.db.txs)-1]
	if len(n.got) != want || n.got[want-1] != eth.Hex(last.Raw) {
		n.t.Fatalf("%d broadcasts, want %d ending with the last stored", len(n.got), want)
	}
	return last
}

func TestWalletSend(t *testing.T) {
	w, n := newWallet(t)
	hash := sendBundle(t, w, testCeiling)
	raw, want := eth.UnsignedTx{
		ChainID: 19480, Nonce: testNonce, Fees: firstFees, Gas: 500_000, To: EntryPoint, Input: eth.Bytes("0x765e827f"),
	}.Sign(walletKey)
	if tx := n.broadcasts(1); hash != want || tx.Hash != want || string(tx.Raw) != string(raw) {
		t.Errorf("sent %s, want %s", hash, want)
	}
	if _, err := w.Send(context.Background(), "0x", 1, testCeiling); err == nil {
		t.Error("sent a second transaction beside the first")
	}
	n.block++
	checkOutcome(t, w, nil)
	n.mine(hash, "0x1")
	checkOutcome(t, w, &Outcome{Hash: hash, Status: Included})

	sendBundle(t, w, testCeiling)
	if tx := n.broadcasts(2); tx.Nonce != testNonce+1 || len(n.db.txs) != 1 {
		t.Errorf("nonce %d with %d stored", tx.Nonce, len(n.db.txs))
	}
}

// A quiet network suggests a tip of 1 wei, and nodes refuse one of 0.
func TestQuoteLeastTip(t *testing.T) {
	_, n := newWallet(t)
	n.tip = 1
	if q, err := n.client.Quote(context.Background()); err != nil || q.Tip != 1 {
		t.Errorf("got %+v, %v", q, err)
	}
}

func TestWalletCeilingBelowPrice(t *testing.T) {
	w, n := newWallet(t)
	_, err := w.Send(context.Background(), "0x", 1, eth.Fees{Max: firstFees.Max - 1, Tip: firstFees.Tip})
	if !errors.Is(err, ErrFees) || w.Outstanding() || len(n.got) != 0 {
		t.Errorf("got %v after %d broadcasts", err, len(n.got))
	}
}

// A sponsored bundle offers a tip far below the node's and keeps it. When it is
// not mined its nonce is cancelled at the network's price.
func TestWalletLowTip(t *testing.T) {
	w, n := newWallet(t)
	sendBundle(t, w, eth.Fees{Max: 15, Tip: 1})
	low := eth.Fees{Max: 10, Tip: 1}
	if tx := n.broadcasts(1); tx.Fees != low {
		t.Errorf("sent at %+v", tx.Fees)
	}
	n.block += cancelCheap - 1
	checkOutcome(t, w, nil)
	if tx := n.broadcasts(2); tx.Cancel || tx.Fees != low {
		t.Errorf("raised to %+v", tx.Fees)
	}
	n.block++
	checkOutcome(t, w, nil)
	if tx := n.broadcasts(3); !tx.Cancel || tx.Fees != firstFees {
		t.Errorf("cancelled at %+v", tx.Fees)
	}
}

func TestWalletRestart(t *testing.T) {
	w, n := newWallet(t)
	n.refuse, n.code = "internal error", internalError // may or may not have arrived
	hash := sendBundle(t, w, testCeiling)

	n.block += 50
	n.refuse, n.code = "already known", -32000
	w = n.open()
	n.broadcasts(2)
	if n.got[0] != n.got[1] {
		t.Error("a different transaction after the restart")
	}
	checkOutcome(t, w, nil)
	n.broadcasts(2)

	n.mine(hash, "0x1")
	n.refuse = "nonce too low: next nonce 18, tx nonce 17"
	w = n.open()
	checkOutcome(t, w, &Outcome{Hash: hash, Status: Included})
}

func TestWalletReplace(t *testing.T) {
	w, n := newWallet(t)
	sendBundle(t, w, testCeiling)
	n.block++
	checkOutcome(t, w, nil)
	n.broadcasts(1)
	n.block++
	checkOutcome(t, w, nil)
	tx := n.broadcasts(2)
	if tx.Fees != secondFees || tx.Nonce != testNonce || tx.Gas != 500_000 || len(n.db.txs) != 2 {
		t.Errorf("replaced with %+v", tx)
	}
	n.mine(tx.Hash, "0x1")
	checkOutcome(t, w, &Outcome{Hash: tx.Hash, Status: Included})
}

func TestWalletUnderpriced(t *testing.T) {
	w, n := newWallet(t)
	sendBundle(t, w, testCeiling)
	n.block += 2
	n.refuse = "replacement transaction underpriced"
	checkOutcome(t, w, nil)
	n.broadcasts(2)
	n.refuse = ""
	checkOutcome(t, w, nil)
	want := eth.Fees{Max: 126_562_520, Tip: 126_562_508}
	if tx := n.broadcasts(3); tx.Fees != want {
		t.Errorf("raised to %+v", tx.Fees)
	}
}

func TestWalletEarlierAttemptMined(t *testing.T) {
	w, n := newWallet(t)
	first := sendBundle(t, w, testCeiling)
	n.block += 2
	n.refuse = "nonce too low: next nonce 18, tx nonce 17" // mined while the wallet was replacing it
	checkOutcome(t, w, nil)
	n.broadcasts(2)
	n.mine(first, "0x1")
	checkOutcome(t, w, &Outcome{Hash: first, Status: Included})
}

func TestWalletForeignTransaction(t *testing.T) {
	w, n := newWallet(t)
	n.pending++
	if _, err := w.Send(context.Background(), "0x", 1, testCeiling); !errors.Is(err, ErrForeign) || len(n.db.txs) != 0 {
		t.Errorf("pending transaction: got %v", err)
	}
	n.pending--

	sendBundle(t, w, testCeiling)
	n.mine("0x01", "0x1")
	n.block += 20
	for range 2 {
		if out, err := w.Check(context.Background()); out != nil || !errors.Is(err, ErrForeign) {
			t.Errorf("used nonce: got %v, %v", out, err)
		}
	}
	if _, err := w.Send(context.Background(), "0x", 1, testCeiling); err == nil {
		t.Error("sent after the nonce was lost")
	}
	n.broadcasts(1)
}

func TestWalletReverted(t *testing.T) {
	w, n := newWallet(t)
	hash := sendBundle(t, w, testCeiling)
	n.output = failedOp("AA25 invalid account nonce")
	n.mine(hash, "0x0")
	checkOutcome(t, w, &Outcome{Hash: hash, Status: Reverted, Reason: "AA25 invalid account nonce"})
}

func TestWalletCancel(t *testing.T) {
	w, n := newWallet(t)
	sendBundle(t, w, testCeiling)
	for range 2 { // the second changes nothing
		if err := w.Cancel(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	tx := n.broadcasts(2)
	_, want := eth.UnsignedTx{
		ChainID: 19480, Nonce: testNonce, Fees: eth.Fees{Max: 150_000_023, Tip: 150_000_009}, Gas: 21_000, To: w.Address,
	}.Sign(walletKey)
	if tx.Hash != want {
		t.Errorf("cancelled with %+v", tx)
	}
	n.mine(tx.Hash, "0x1")
	checkOutcome(t, w, &Outcome{Hash: tx.Hash, Status: Cancelled})
}

func TestWalletCeilingReached(t *testing.T) {
	w, n := newWallet(t)
	sendBundle(t, w, eth.Fees{Max: 110_000_000, Tip: 110_000_000})
	n.block += 9
	checkOutcome(t, w, nil)
	if tx := n.broadcasts(2); tx.Fees != firstFees || tx.Cancel {
		t.Errorf("passed the ceiling with %+v", tx.Fees)
	}
	n.block++
	checkOutcome(t, w, nil)
	if tx := n.broadcasts(3); !tx.Cancel {
		t.Error("not cancelled after ten blocks")
	}
	for range 40 {
		n.block += 2
		checkOutcome(t, w, nil)
	}
	if tx := n.broadcasts(43); !tx.Cancel || tx.Max <= 2*firstFees.Max || tx.Max > maxFee {
		t.Errorf("cancellation raised to %+v", tx.Fees)
	}
}

func TestWalletMaxFee(t *testing.T) {
	w, n := newWallet(t)
	most, unlimited := eth.Fees{Max: maxFee, Tip: maxFee}, eth.Fees{Max: 1e12, Tip: 1e12}
	n.tip = maxFee // and the base fee on top
	if _, err := w.Send(context.Background(), "0x", 1, unlimited); !errors.Is(err, ErrFees) || len(n.got) != 0 {
		t.Errorf("got %v after %d broadcasts", err, len(n.got))
	}

	n.tip = 1_500_000_000
	sendBundle(t, w, unlimited)
	if tx := n.broadcasts(1); tx.Ceiling != most {
		t.Errorf("ceiling %+v", tx.Ceiling)
	}
	if err := w.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tx := n.broadcasts(2); !tx.Cancel || tx.Fees != most {
		t.Errorf("cancelled with %+v", tx.Fees)
	}

	// No replacement can pay a tenth more, so the bundle stays.
	w, n = newWallet(t)
	n.tip = 1_900_000_000
	sendBundle(t, w, unlimited)
	if err := w.Cancel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tx := n.broadcasts(2); tx.Cancel || len(n.db.txs) != 1 {
		t.Errorf("%d stored, the last %+v", len(n.db.txs), tx.Fees)
	}
}

// A mined bundle that used 1,206,358 gas and was paid 121018108471267 wei.
func TestWalletLost(t *testing.T) {
	raw, err := os.ReadFile("../aa/testdata/89522.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Input   string
		Receipt struct{ Logs json.RawMessage }
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, status string
		cancel       bool
		price        uint64
		lost         uint64
	}{
		{"paid for itself", "0x1", false, 100_000_007, 0},
		{"underpaid", "0x1", false, 200_000_007, 120_253_499_973_239},
		{"reverted", "0x0", false, 100_000_007, 120_635_808_444_506},
		{"cancelled", "0x1", true, 100_000_007, 120_635_808_444_506},
	}
	for _, c := range cases {
		w, n := newWallet(t)
		n.charged = fmt.Sprintf(`,"gasUsed":"0x126856","effectiveGasPrice":"0x%x","logs":%s`, c.price, fx.Receipt.Logs)
		if _, err := w.Send(context.Background(), fx.Input, 2_000_000, testCeiling); err != nil {
			t.Fatal(err)
		}
		if c.cancel {
			if err := w.Cancel(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		n.mine(w.last().Hash, c.status)
		out, err := w.Check(context.Background())
		if err != nil || out == nil || out.Lost != c.lost {
			t.Errorf("%s: got %+v, %v", c.name, out, err)
		}
	}
}

// The database stored a transaction and reported an error all the same.
func TestWalletSaveFails(t *testing.T) {
	w, n := newWallet(t)
	n.db.fail = errors.New("timeout")
	if _, err := w.Send(context.Background(), "0x01", 1, testCeiling); !errors.Is(err, n.db.fail) || len(n.db.txs) != 1 {
		t.Fatalf("got %v with %d stored", err, len(n.db.txs))
	}
	n.db.fail = nil
	sendBundle(t, w, testCeiling)
	if w = n.open(); eth.Hex(w.Input()) != "0x765e827f" || len(n.db.txs) != 1 {
		t.Errorf("%d stored, the first with input %x", len(n.db.txs), w.Input())
	}
}

func TestWalletRefused(t *testing.T) {
	w, n := newWallet(t)
	n.refuse = "insufficient funds for gas * price + value: have 0 want 1"
	var e *eth.Error
	if _, err := w.Send(context.Background(), "0x", 1, testCeiling); !errors.As(err, &e) {
		t.Errorf("got %v", err)
	}
	if w.Outstanding() || len(n.db.txs) != 0 {
		t.Error("a refused transaction was kept")
	}
}

func TestLoadKey(t *testing.T) {
	good := strings.Repeat("0", 63) + "1"
	for _, s := range []string{good, "0x" + good} {
		t.Setenv("BUNDLER_KEY", s)
		if key, err := LoadKey(); err != nil || eth.Address(key.PubKey()) != eth.Address(walletKey.PubKey()) {
			t.Errorf("got %v", err)
		}
	}
	for _, s := range []string{"", "0x1", good[1:] + "g", strings.Repeat("0", 64), strings.Repeat("f", 64)} {
		t.Setenv("BUNDLER_KEY", s)
		if _, err := LoadKey(); err == nil || s != "" && strings.Contains(err.Error(), s) {
			t.Errorf("%q: got %v", s, err)
		}
	}
}
