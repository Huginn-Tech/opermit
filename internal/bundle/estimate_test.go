package bundle

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// exchange is one request to a node and its answer.
type exchange struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

// replayNode gives the answers in order to requests for the same methods,
// and records the parameters it was sent.
func replayNode(t *testing.T, answers []exchange) (*eth.Client, *[]exchange) {
	t.Helper()
	sent := &[]exchange{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []exchange
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch) != 1 {
			t.Errorf("%d requests, %v", len(batch), err)
			return
		}
		n := len(*sent)
		*sent = append(*sent, batch[0])
		if n >= len(answers) || batch[0].Method != answers[n].Method {
			t.Errorf("request %d is an unexpected %s", n, batch[0].Method)
			return
		}
		member, value := "result", answers[n].Result
		if value == nil {
			member, value = "error", answers[n].Error
		}
		fmt.Fprintf(w, `[{"jsonrpc":"2.0","id":0,%q:%s}]`, member, value)
	}))
	t.Cleanup(srv.Close)
	return eth.New(srv.URL), sent
}

func traced(t *testing.T, name string) (aa.Op, exchange) {
	t.Helper()
	op, _, trace := recorded(t, name)
	return op, exchange{Method: "debug_traceCall", Result: trace}
}

// atLeast is a floor that is the same for every operation.
func atLeast(gas uint64) floor {
	return func(*aa.Usage) (uint64, uint64) { return gas, gas }
}

func simulated(calls string) exchange {
	return exchange{Method: "eth_simulateV1", Result: json.RawMessage(`[{"calls":[` + calls + `]}]`)}
}

// Traces recorded with fees stand in for those an estimate makes. Expected
// values were computed apart from this code.
func TestEstimateGas(t *testing.T) {
	// 37,876 is 16,000 and what the calldata costs.
	const call = `{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}`
	cases := []struct {
		name   string
		noGas  bool // sent without gas fields
		known  uint64
		traces int  // before eth_simulateV1
		call   bool // eth_simulateV1 is needed, and one more trace
		want   aa.Gas
	}{
		// Passes as sent: one trace, and known does not matter.
		{"valid", false, 5_000_000, 1, false, aa.Gas{PreVerification: 87564, Verification: 4302875, Call: 20481}},
		{"valid-paymaster", false, 0, 1, false, aa.Gas{PreVerification: 96524, Verification: 1453018, Call: 14035, PaymasterVerification: 24742, PostOp: 50000}},
		{"valid-factory-paymaster", false, 0, 1, false, aa.Gas{PreVerification: 98783, Verification: 2625739, Call: 12279, PaymasterVerification: 24831, PostOp: 50000}},
		// The signature does not match what was sent.
		{"bad-signature", false, 0, 3, true, aa.Gas{PreVerification: 87480, Verification: 4332828, Call: 20600}},
		{"bad-signature", true, 0, 2, true, aa.Gas{PreVerification: 87480, Verification: 4332828, Call: 20600}},
		{"bad-signature", true, 500_000, 1, true, aa.Gas{PreVerification: 87480, Verification: 4699850, Call: 20600}},
		// An account that takes any signature.
		{"valid", true, 1000, 2, false, aa.Gas{PreVerification: 87480, Verification: 4336007, Call: 20481}},
	}
	for _, c := range cases {
		op, trace := traced(t, c.name)
		if c.noGas {
			op = op.WithGas(aa.Gas{})
		}
		var answers []exchange
		for range c.traces {
			answers = append(answers, trace)
		}
		if c.call {
			answers = append(answers, simulated(call), trace)
		}
		node, sent := replayNode(t, answers)
		got, err := EstimateGas(context.Background(), node, op, atLeast(c.known), state{block: "0x22775"})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if *got != c.want || len(*sent) != len(answers) {
			t.Errorf("%s: got %+v after %d requests, want %+v", c.name, *got, len(*sent), c.want)
		}
		for _, s := range *sent {
			var params []any
			if err := json.Unmarshal(s.Params, &params); err != nil || params[1] != "0x22775" {
				t.Errorf("%s: %s at %v, %v", c.name, s.Method, params[1], err)
			}
		}
	}
}

// Every simulation of an estimate runs on the state the client asks for. The
// sender keeps the 1 QMS it is lent unless its balance is among the overrides.
func TestEstimateOverrides(t *testing.T) {
	op, trace := traced(t, "bad-signature")
	op.MaxFeePerGas = big.NewInt(1)
	word := "0x" + strings.Repeat("0", 63) + "1"
	for _, balance := range []string{"", "0x5"} {
		changed, err := parseOverrides(json.RawMessage(fmt.Sprintf(`{%q:{"stateDiff":{%q:%q}},"0x%s":{"code":"0xEF0100%s","nonce":"0x2"}}`,
			bob, word, word, strings.ToUpper(op.Sender[2:]), bob[2:])))
		if err != nil {
			t.Fatal(err)
		}
		if balance != "" {
			changed[op.Sender]["balance"] = balance
		}
		node, sent := replayNode(t, []exchange{trace, simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}`)})
		on := state{"latest", changed}
		used, err := measureGas(context.Background(), node, op, aa.Gas{}, on)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := simulateCallGas(context.Background(), node, op.Sender, used, on); err != nil {
			t.Fatal(err)
		}

		var traceParams, simulateParams []struct {
			StateOverrides  overrides
			BlockStateCalls []struct{ StateOverrides overrides }
		}
		json.Unmarshal((*sent)[0].Params, &traceParams) // the block does not fit, and stays empty
		json.Unmarshal((*sent)[1].Params, &simulateParams)
		if got := simulateParams[0].BlockStateCalls[0].StateOverrides; !reflect.DeepEqual(got, changed) {
			t.Errorf("executed on %v", got)
		}
		changed[op.Sender]["balance"] = cmp.Or(balance, "0xde0b6b3a7640000")
		if got := traceParams[2].StateOverrides; !reflect.DeepEqual(got, changed) {
			t.Errorf("traced on %v", got)
		}
	}
}

// A real signature shows what validation costs even when the call limit it
// covers is too low.
func TestEstimateGasLowCallLimit(t *testing.T) {
	op, trace := traced(t, "valid")
	var root map[string]any
	if err := json.Unmarshal(trace.Result, &root); err != nil {
		t.Fatal(err)
	}
	calls(calls(root)[2])[0]["error"] = "out of gas"
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	trace.Result = raw
	node, _ := replayNode(t, []exchange{trace, simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}`)})
	got, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
	if err != nil || got.Verification != 4302875 || got.Call != 20600 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// An account that wants to be paid before it looks at the signature, as the
// LMS accounts on the chain do, is measured with a fee of 1 wei.
func TestEstimateGasPaying(t *testing.T) {
	op, unpaid := verifierTrace(t, 0)
	_, paid := verifierTrace(t, 1_216_453) // of a verifier that is not known
	reverted := exchange{Method: "debug_traceCall", Result: json.RawMessage(
		`{"gasUsed":"0x40000","error":"execution reverted","output":"` + failedOp("AA23 reverted") + `"}`)}
	call := simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}`)
	for name, first := range map[string]exchange{"refuses": unpaid, "reverts": reverted} {
		node, sent := replayNode(t, []exchange{first, paid, call, paid})
		got, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
		if err != nil || got.Verification < 1_216_453*11/10 {
			t.Fatalf("%s: got %+v, %v", name, got, err)
		}
		for _, i := range []int{1, 3} {
			var params []json.RawMessage
			var tx map[string]string
			var options struct {
				StateOverrides map[string]struct{ Balance string }
			}
			json.Unmarshal((*sent)[i].Params, &params)
			json.Unmarshal(params[0], &tx)
			json.Unmarshal(params[2], &options)
			b, err := aa.DecodeHandleOps(tx["input"])
			if err != nil {
				t.Fatal(err)
			}
			if b.Ops[0].MaxFeePerGas.Int64() != 1 || tx["maxFeePerGas"] != "0x0" || options.StateOverrides[op.Sender].Balance == "" {
				t.Errorf("%s: request %d offers %d in a transaction at %s, %+v", name, i, b.Ops[0].MaxFeePerGas, tx["maxFeePerGas"], options)
			}
		}
	}

	// One that fails either way is refused for its first reason.
	node, _ := replayNode(t, []exchange{reverted, exchange{Method: "debug_traceCall", Result: json.RawMessage(
		`{"gasUsed":"0x40000","error":"execution reverted","output":"` + failedOp("AA21 didn't pay prefund") + `"}`)}})
	_, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
	var r *aa.Rejection
	if !errors.As(err, &r) || r.Message != "AA23 reverted" {
		t.Errorf("got %v", err)
	}
}

func TestEstimateGasExecutionReverts(t *testing.T) {
	op, trace := traced(t, "bad-signature")
	op = op.WithGas(aa.Gas{})
	panicked := "0x4e487b71" + fmt.Sprintf("%064x", 0x11)
	cases := []struct{ failure, message, data string }{
		{`{"code":3,"message":"execution reverted","data":"` + panicked + `"}`, "panic 0x11", panicked},
		{`{"code":3,"message":"execution reverted","data":"0x4c9c8ce3` + strings.Repeat("0", 8192) + `"}`, "custom error 0x4c9c8ce3", ""},
		{`{"code":3,"message":"execution reverted","data":"0x"}`, "execution reverted", ""},
		{`{"code":-32015,"message":"out of gas"}`, "out of gas", ""},
	}
	for _, c := range cases {
		node, _ := replayNode(t, []exchange{trace, trace, simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4","error":` + c.failure + `}`)})
		_, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
		var r *aa.Rejection
		if !errors.As(err, &r) || r.Code != -32521 || r.Message != c.message || r.Data["revertData"] != c.data {
			t.Errorf("got %v with %v, want %q", err, r.Data, c.message)
		}
	}

	// An account that was not created says nothing about the operation.
	node, _ := replayNode(t, []exchange{trace, trace, simulated(`{"maxUsedGas":"0x38a000","error":{"code":3,"message":"no"}},{"maxUsedGas":"0x93f4"}`)})
	_, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
	var r *aa.Rejection
	if err == nil || errors.As(err, &r) {
		t.Errorf("got %v", err)
	}
}

// A limit that turns out too low is raised once.
func TestEstimateGasRaises(t *testing.T) {
	op, trace := traced(t, "valid")
	op = op.WithGas(aa.Gas{})
	low := exchange{Method: "debug_traceCall", Result: json.RawMessage(
		`{"gasUsed":"0x400000","error":"execution reverted","output":"0x220266b6` +
			`0000000000000000000000000000000000000000000000000000000000000000` +
			`0000000000000000000000000000000000000000000000000000000000000040` +
			`000000000000000000000000000000000000000000000000000000000000001e` +
			`41413236206f76657220766572696669636174696f6e4761734c696d69740000"}`)}
	node, _ := replayNode(t, []exchange{trace, low, trace})
	got, err := EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
	if err != nil || got.Verification != 4336007*3/2 {
		t.Errorf("got %+v, %v", got, err)
	}

	node, _ = replayNode(t, []exchange{trace, low, low})
	_, err = EstimateGas(context.Background(), node, op, atLeast(0), state{block: "latest"})
	var r *aa.Rejection
	if !errors.As(err, &r) || r.Message != "AA26 over verificationGasLimit" {
		t.Errorf("got %v", err)
	}
}

func TestLimitsFor(t *testing.T) {
	op := testOp(t, alice, 0, 1)
	withPaymaster(&op, bob)
	// With no room for the whole margin the limits add up to the most allowed.
	g, err := limitsFor(op, &aa.Usage{Account: MaxValidationGas - 500_000, Paymaster: 5000}, 0)
	if err != nil || g.PaymasterVerification != 22_000 || g.Verification != MaxValidationGas-22_000 {
		t.Errorf("got %+v, %v", g, err)
	}
	if _, err := limitsFor(op, &aa.Usage{Account: MaxValidationGas - 10_000, Paymaster: 5000}, 0); err != tooMuchValidation {
		t.Errorf("got %v", err)
	}

	// A floor takes the room there is and no more.
	for _, c := range []struct{ floor, call, want uint64 }{
		{50_000, 0, 110_000}, // less than was used
		{200_000, 0, 220_000},
		{1 << 40, 0, MaxValidationGas - 22_000},
		{1 << 40, 6_000_000, 0},
		{1 << 40, 16_000_000, 110_000}, // which fits no transaction anyway
	} {
		used := &aa.Usage{Account: 100_000, Paymaster: 5000, Call: c.call}
		g, err := limitsFor(op, used, c.floor)
		if err != nil || c.want != 0 && g.Verification != c.want {
			t.Errorf("%+v: got %+v, %v", c, g, err)
		}
		op := op.WithGas(g)
		if gas, err := transactionGas(aa.EncodeHandleOps([]aa.Op{op}, bob), op); c.want == 0 && (err != nil || gas < MaxTransactionGas-5_000) {
			t.Errorf("%+v: a transaction of %d gas, %v", c, gas, err)
		}
	}
}

// verifierTrace is the trace of an operation whose account spends 60,000 gas
// and calls the ML-DSA-44 verifier, which spends the given amount.
func verifierTrace(t *testing.T, spent uint64) (aa.Op, exchange) {
	t.Helper()
	op, trace := traced(t, "bad-signature")
	var root map[string]any
	if err := json.Unmarshal(trace.Result, &root); err != nil {
		t.Fatal(err)
	}
	number := func(v any) (n eth.Uint) {
		n.UnmarshalJSON([]byte(v.(string)))
		return n
	}
	for _, c := range calls(root) {
		if input := c["input"].(string); input[:10] == "0x19822f7c" {
			total := number(root["gasUsed"]) - number(c["gasUsed"]) + 60_000 + eth.Uint(spent)
			root["gasUsed"], c["gasUsed"] = hexGas(uint64(total)), hexGas(60_000+spent)
			c["calls"] = []any{map[string]any{"to": mldsa44, "input": "0x", "gasUsed": hexGas(spent)}}
		}
	}
	var err error
	if trace.Result, err = json.Marshal(root); err != nil {
		t.Fatal(err)
	}
	return op.WithGas(aa.Gas{}), trace
}

// The verifier's gas as measured on the chain: with the published placeholder,
// and with random bytes, which it refuses after a look at the hints.
func TestEstimateVerifier(t *testing.T) {
	const placeholder, random, real = 1_216_453, 21_000, 1_223_507
	estimate := func(spent, known uint64, own bool) uint64 {
		t.Helper()
		op, trace := verifierTrace(t, spent)
		b, _, db := newBundler(t)
		node, _ := replayNode(t, []exchange{trace, simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}`), trace})
		b.node, db.known, db.own = node, known, own
		op.MaxFeePerGas, op.MaxPriorityFeePerGas = new(big.Int), new(big.Int)
		gas, err := b.Estimate(context.Background(), op, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transactionGas(b.input(op), op.WithGas(*gas)); err != nil {
			t.Errorf("an estimate that cannot be sent: %v", err)
		}
		return gas.Verification
	}

	op, trace := verifierTrace(t, real)
	var root eth.Call
	if err := json.Unmarshal(trace.Result, &root); err != nil {
		t.Fatal(err)
	}
	used, err := aa.ReadUsage(op, &root)
	if err != nil {
		t.Fatal(err)
	}
	need := uint64(used.Create.GasUsed) + used.Account + used.EntryPoint
	want := estimate(placeholder, 0, false)
	if want < need || want > need*5/4 {
		t.Errorf("placeholder: %d for %d", want, need)
	}
	// 7.3M is what the verifier takes for a message of 20,000 bytes, which
	// anybody can put in the index.
	for _, c := range []struct {
		spent, known uint64
		own          bool
	}{{random, 0, false}, {placeholder, 7_308_370, false}, {random, 7_308_370, false}, {random, 1_280_000, true}} {
		if got := estimate(c.spent, c.known, c.own); got < want*98/100 || got > want*102/100 {
			t.Errorf("%+v: %d, with the placeholder %d", c, got, want)
		}
	}
	// Whatever the index holds, there is an estimate, and a send takes it.
	if got := estimate(random, 1<<40, true); got != MaxValidationGas {
		t.Errorf("absurd figure: %d", got)
	}
}

func TestRaiseLimit(t *testing.T) {
	const high = MaxValidationGas - 1_500_000
	start := aa.Gas{Verification: high, Call: 1000, PaymasterVerification: 100_000}
	cases := []struct {
		err  error
		want aa.Gas
	}{
		{&aa.Rejection{Code: aa.ExecutionReverted, Message: "out of gas"}, aa.Gas{Verification: high, Call: 1500, PaymasterVerification: 100_000}},
		{&aa.Rejection{Message: "AA23 reverted"}, aa.Gas{Verification: MaxValidationGas - 100_000, Call: 1000, PaymasterVerification: 100_000}},
		{&aa.Rejection{Message: "AA36 over paymasterVerificationGasLimit"}, aa.Gas{Verification: high, Call: 1000, PaymasterVerification: 150_000}},
		{&aa.Rejection{Message: "AA25 invalid account nonce"}, start},
		{&aa.Rejection{Message: "no"}, start},
		{errors.New("busy"), start},
	}
	for _, c := range cases {
		got := start
		if raised := raiseLimit(&got, c.err); got != c.want || raised != (c.want != start) {
			t.Errorf("%v: %v, got %+v", c.err, raised, got)
		}
	}
}

// withoutTracer leaves out the text of the tracer, which has come to count
// bytes since the recordings were made.
func withoutTracer(t *testing.T, params []byte) []byte {
	t.Helper()
	var list []any
	if err := json.Unmarshal(params, &list); err != nil {
		t.Fatal(err)
	}
	if options, ok := list[len(list)-1].(map[string]any); ok {
		delete(options, "tracer")
	}
	out, _ := json.Marshal(list)
	return out
}

// unmeasured is what a mined operation cost its bundle beyond the gas that the
// EntryPoint counted, without the tenth of the unused execution limits that
// the EntryPoint added.
func unmeasured(t *testing.T, op aa.Op, rec recording, use gasUse) uint64 {
	t.Helper()
	var receipt eth.Receipt
	if err := json.Unmarshal(rec.Receipt, &receipt); err != nil {
		t.Fatal(err)
	}
	last := receipt.Logs[len(receipt.Logs)-1].Data // UserOperationEvent
	charged := hexInt(last[len(last)-64:]).Uint64()
	execution := charged - op.PreVerificationGas.Uint64() - use.validation
	_, limits := op.PaymasterGas()
	if limit := limits.Add(limits, op.CallGasLimit).Uint64(); execution < limit {
		execution -= (limit - execution) / 9
	}
	return uint64(receipt.GasUsed) - use.validation - execution
}

// The recordings are estimates of operations that were mined, on the state
// before: complete, without gas fields, and with a stub signature as well.
func TestRecordedEstimates(t *testing.T) {
	for _, m := range mined {
		for _, kind := range recordedKinds {
			name := m.name + "-" + kind
			t.Run(name, func(t *testing.T) {
				raw, err := os.ReadFile("testdata/estimates/" + name + ".json")
				if err != nil {
					t.Fatal(err)
				}
				var rec recording
				if err := json.Unmarshal(raw, &rec); err != nil {
					t.Fatal(err)
				}
				op, err := aa.ParseOpToEstimate(rec.Op)
				if err != nil {
					t.Fatal(err)
				}
				b, err := aa.DecodeHandleOps(rec.Input)
				if err != nil {
					t.Fatal(err)
				}
				use := minedUse(t, rec.Trace)
				node, sent := replayNode(t, rec.Exchanges)
				got, err := EstimateGas(context.Background(), node, op, atLeast(knownFor(kind, use)), state{block: rec.Block})
				if err != nil {
					t.Fatal(err)
				}
				if len(*sent) != len(rec.Exchanges) || kind == "complete" && len(*sent) != 1 {
					t.Errorf("%d requests, %d recorded", len(*sent), len(rec.Exchanges))
				}
				for i, s := range *sent {
					// The first run of an operation without limits asks for the most
					// there is, which was 7,500,000 when these were recorded. That
					// changes the calldata's cost, and so the limits, by a few gas.
					same := kind == "complete" || s.Method == "eth_simulateV1"
					if same && i < len(rec.Exchanges) && !bytes.Equal(withoutTracer(t, s.Params), withoutTracer(t, rec.Exchanges[i].Params)) {
						t.Errorf("request %d differs from the recorded one", i)
					}
				}

				within := func(field string, got, least, most uint64) {
					if got < least || got > most {
						t.Errorf("%s: %d, want %d to %d", field, got, least, most)
					}
				}
				least := b.Ops[0].MinPreVerificationGas(use.validation, use.context)
				within("verification", got.Verification, use.validation, use.validation*6/5)
				within("call", got.Call, use.call, 2*use.call+callOverhead)
				within("preVerification", got.PreVerification, least, least*11/10)
				within("least preVerification", least, unmeasured(t, b.Ops[0], rec, use), least)
				if op.Paymaster() != "" {
					within("paymaster verification", got.PaymasterVerification, use.paymaster, 100_000)
				}
			})
		}
	}
}
