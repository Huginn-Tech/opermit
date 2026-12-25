package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

type request struct {
	Method string
	Params []json.RawMessage
}

// fakeNode answers every request with reply, a result or error member, and
// keeps the last one in the returned request.
func fakeNode(t *testing.T, reply string) (*eth.Client, *request) {
	t.Helper()
	last := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batch := []request{}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch) != 1 {
			t.Errorf("%d requests, %v", len(batch), err)
			return
		}
		*last = batch[0]
		fmt.Fprintf(w, `[{"jsonrpc":"2.0","id":0,%s}]`, reply)
	}))
	t.Cleanup(srv.Close)
	return eth.New(srv.URL), last
}

// recorded returns a fixture of package aa: the operation, the bundle and the
// trace of its simulation.
func recorded(t *testing.T, name string) (op aa.Op, input string, trace json.RawMessage) {
	t.Helper()
	raw, err := os.ReadFile("../aa/testdata/simulations/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Input string
		Trace json.RawMessage
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	b, err := aa.DecodeHandleOps(fx.Input)
	if err != nil {
		t.Fatal(err)
	}
	return b.Ops[0], fx.Input, fx.Trace
}

func TestSimulate(t *testing.T) {
	op, input, trace := recorded(t, "valid")
	node, sent := fakeNode(t, `"result":`+string(trace))
	_, v, err := Simulate(context.Background(), node, op, "0x10", sender{address: bob}, firstFees, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v.Gas != 3902211 {
		t.Errorf("validation gas %d", v.Gas)
	}
	if sent.Method != "debug_traceCall" || len(sent.Params) != 3 || string(sent.Params[1]) != `"0x10"` {
		t.Fatalf("sent %s with %d parameters", sent.Method, len(sent.Params))
	}
	var call map[string]string
	if err := json.Unmarshal(sent.Params[0], &call); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"from":                 bob,
		"to":                   EntryPoint,
		"input":                input[:74] + strings.Repeat("0", 64) + input[138:], // the beneficiary word
		"gas":                  "0x63b805",
		"maxFeePerGas":         hexGas(firstFees.Max),
		"maxPriorityFeePerGas": hexGas(firstFees.Tip),
	}
	for k, w := range want {
		if call[k] != w {
			t.Errorf("%s: sent %q", k, call[k])
		}
	}
}

func TestSimulateNodeError(t *testing.T) {
	op, _, _ := recorded(t, "valid")
	node, _ := fakeNode(t, `"error":{"code":-32000,"message":"busy"}`)
	_, _, err := Simulate(context.Background(), node, op, "0x10", sender{address: bob}, firstFees, time.Now())
	var r *aa.Rejection
	var e *eth.Error
	if errors.As(err, &r) || !errors.As(err, &e) || e.Code != -32000 {
		t.Errorf("got %v", err)
	}
}

func TestSimulateGasLimit(t *testing.T) {
	op, _, _ := recorded(t, "valid")
	op.VerificationGasLimit = big.NewInt(MaxValidationGas + 1)
	node, sent := fakeNode(t, `"result":null`)
	_, _, err := Simulate(context.Background(), node, op, "0x10", sender{address: bob}, firstFees, time.Now())
	var r *aa.Rejection
	if !errors.As(err, &r) || r.Code != aa.InvalidFields || sent.Method != "" {
		t.Errorf("got %v after %q", err, sent.Method)
	}
}

// Whatever breaks a rule stays out of the pool, and leaves it if it breaks
// one later.
func TestRules(t *testing.T) {
	const (
		clock = `{"type":"CALL","to":"` + carol + `","usedOpcodes":{"0x42":1}}`
		read  = `{"type":"CALL","to":"` + carol + `","accessedSlots":{"reads":{"0x03":["0x00"]}}}`
		gas   = `{"type":"STATICCALL","to":"` + mldsa44 + `","usedOpcodes":{"0x5a":40}}`
	)
	otherCode := func(b *Bundler) {
		node := b.node
		b.node, _ = fakeNode(t, `"result":"0x6001"`)
		if err := b.checkVerifiers(context.Background()); err != nil {
			t.Fatal(err)
		}
		b.node = node
	}
	cases := []struct {
		name    string
		rules   string
		stake   int64
		change  func(b *Bundler)
		code    int // 0 when the operation is accepted
		message string
	}{
		{"opcode", ruleTrace(clock), 0, nil, -32502, "account uses banned opcode: TIMESTAMP"},
		{"storage", ruleTrace(read), 0, nil, -32502, "the account needs a stake in the EntryPoint"},
		{"storage, low stake", ruleTrace(read), 1, nil, -32505, "larger or longer stake"},
		{"storage, staked", ruleTrace(read), 1e17, nil, 0, ""},
		{"known verifier", ruleTrace(gas), 0, nil, 0, ""},
		{"verifier with other code", ruleTrace(gas), 0, otherCode, -32502, "account uses banned opcode: GAS"},
		{"preimages", `"error":{"code":-32000,"message":"erc7562Tracer reached its limit of recorded preimage bytes"}`, 0, nil, -32502, "more data than can be checked"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, n, db := newBundler(t)
			if c.change != nil {
				c.change(b)
			}
			op := testOp(t, alice, 0, 3e8)
			n.rules, n.stake = c.rules, c.stake
			if c.code == 0 {
				add(t, b, op)
			} else if r := refused(t, b, op, c.code); !strings.Contains(r.Message, c.message) {
				t.Errorf("refused with %q", r.Message)
			}

			// The same found out only before it is sent.
			b, n, db = newBundler(t)
			if c.change != nil {
				c.change(b)
			}
			hash := add(t, b, op)
			n.rules, n.stake = c.rules, c.stake
			n.block++
			round(t, b)
			if o := db.find(hash); c.code == 0 && o.State != store.Sent || c.code != 0 && (o.State != store.Dropped || !strings.Contains(o.Reason, c.message)) {
				t.Errorf("%s, %q", o.State, o.Reason)
			}
			if want := []string{"0x64", "0x64", "0x65", "0x65"}; !slices.Equal(n.checks, want) {
				t.Errorf("traced on blocks %v", n.checks)
			}
		})
	}

	// Without the tracer's answer nothing is accepted.
	b, n, _ := newBundler(t)
	n.rules = `"error":{"code":-32601,"message":"unsupported tracer"}`
	var e *eth.Error
	if _, err := b.Add(context.Background(), testOp(t, alice, 0, 3e8)); !errors.As(err, &e) {
		t.Errorf("got %v", err)
	}
	// Nor is the node asked for a trace it would have to hold gigabytes for.
	n.trace, n.checks = json.RawMessage(fmt.Sprintf(`{"size":%d}`, maxTraced+1)), nil
	refused(t, b, testOp(t, alice, 0, 3e8), -32502)
	if len(n.checks) != 1 {
		t.Errorf("%d traces", len(n.checks))
	}
}

func TestStartWithoutTracer(t *testing.T) {
	b, _, _ := newBundler(t)
	for _, c := range []struct{ reply, want string }{
		{`"error":{"code":-32000,"message":"unsupported tracer"}`, "must have erc7562Tracer to check operations: rpc debug_traceCall: unsupported tracer"},
		{`"result":{"to":"0x01","input":"0x"}`, "incomplete"},
		{`"result":{"usedOpcodes":{"0x54":1},"accessedSlots":{"reads":{"0x01":[]}},"keccak":["0x00"]}`, ""},
	} {
		b.node, _ = fakeNode(t, c.reply)
		if err := b.checkTracer(context.Background()); c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("got %v, want %q", err, c.want)
		}
	}
	b.node, _ = fakeNode(t, `"error":{"code":-32000,"message":"unsupported tracer"}`)
	if err := b.Run(context.Background(), "127.0.0.1:0"); err == nil || !strings.Contains(err.Error(), "erc7562Tracer") {
		t.Errorf("started with %v", err)
	}
}
