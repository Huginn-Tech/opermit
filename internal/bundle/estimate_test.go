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
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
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
		{"valid", false, 5_000_000, 1, false, aa.Gas{PreVerification: 84602, Verification: 4302875, Call: 20481}},
		{"valid-paymaster", false, 0, 1, false, aa.Gas{PreVerification: 92842, Verification: 1453018, Call: 14035, PaymasterVerification: 24742, PostOp: 50000}},
		{"valid-factory-paymaster", false, 0, 1, false, aa.Gas{PreVerification: 95101, Verification: 2625739, Call: 12279, PaymasterVerification: 24831, PostOp: 50000}},
		// The signature does not match what was sent.
		{"bad-signature", false, 0, 2, true, aa.Gas{PreVerification: 84518, Verification: 4332815, Call: 20600}},
		{"bad-signature", true, 0, 1, true, aa.Gas{PreVerification: 84518, Verification: 4332815, Call: 20600}},
		{"bad-signature", true, 500_000, 1, true, aa.Gas{PreVerification: 84518, Verification: 4699836, Call: 20600}},
		// An account that takes any signature.
		{"valid", true, 1000, 2, false, aa.Gas{PreVerification: 84518, Verification: 4335994, Call: 20481}},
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
		got, err := EstimateGas(context.Background(), node, op, c.known, "0x22775")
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
	got, err := EstimateGas(context.Background(), node, op, 0, "latest")
	if err != nil || got.Verification != 4302875 || got.Call != 20600 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestEstimateGasExecutionReverts(t *testing.T) {
	op, trace := traced(t, "bad-signature")
	op = op.WithGas(aa.Gas{})
	cases := []struct{ failure, message string }{
		{`{"code":3,"message":"execution reverted","data":"0x4e487b710000000000000000000000000000000000000000000000000000000000000011"}`, "panic 0x11"},
		{`{"code":3,"message":"execution reverted","data":"0x"}`, "execution reverted"},
		{`{"code":-32015,"message":"out of gas"}`, "out of gas"},
	}
	for _, c := range cases {
		node, _ := replayNode(t, []exchange{trace, simulated(`{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4","error":` + c.failure + `}`)})
		_, err := EstimateGas(context.Background(), node, op, 0, "latest")
		var r *aa.Rejection
		if !errors.As(err, &r) || r.Code != -32521 || r.Message != c.message {
			t.Errorf("got %v, want %q", err, c.message)
		}
	}

	// An account that was not created says nothing about the operation.
	node, _ := replayNode(t, []exchange{trace, simulated(`{"maxUsedGas":"0x38a000","error":{"code":3,"message":"no"}},{"maxUsedGas":"0x93f4"}`)})
	_, err := EstimateGas(context.Background(), node, op, 0, "latest")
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
	got, err := EstimateGas(context.Background(), node, op, 0, "latest")
	if err != nil || got.Verification != 4335994*3/2 {
		t.Errorf("got %+v, %v", got, err)
	}

	node, _ = replayNode(t, []exchange{trace, low, low})
	_, err = EstimateGas(context.Background(), node, op, 0, "latest")
	var r *aa.Rejection
	if !errors.As(err, &r) || r.Message != "AA26 over verificationGasLimit" {
		t.Errorf("got %v", err)
	}
}

func TestLimitsFor(t *testing.T) {
	// With no room for the whole margin the limits add up to the most allowed.
	g, err := limitsFor(&aa.Usage{Account: 7_000_000, Paymaster: 5000}, true)
	if err != nil || g.PaymasterVerification != 22_000 || g.Verification != maxValidationGas-22_000 {
		t.Errorf("got %+v, %v", g, err)
	}
	if _, err := limitsFor(&aa.Usage{Account: 7_490_000, Paymaster: 5000}, true); err != tooMuchValidation {
		t.Errorf("got %v", err)
	}
}

func TestRaiseLimit(t *testing.T) {
	start := aa.Gas{Verification: 6_000_000, Call: 1000, PaymasterVerification: 100_000}
	cases := []struct {
		err  error
		want aa.Gas
	}{
		{&aa.Rejection{Code: aa.ExecutionReverted, Message: "out of gas"}, aa.Gas{Verification: 6_000_000, Call: 1500, PaymasterVerification: 100_000}},
		{&aa.Rejection{Message: "AA23 reverted"}, aa.Gas{Verification: 7_400_000, Call: 1000, PaymasterVerification: 100_000}},
		{&aa.Rejection{Message: "AA36 over paymasterVerificationGasLimit"}, aa.Gas{Verification: 6_000_000, Call: 1000, PaymasterVerification: 150_000}},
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
				got, err := EstimateGas(context.Background(), node, op, knownFor(kind, use), rec.Block)
				if err != nil {
					t.Fatal(err)
				}
				if len(*sent) != len(rec.Exchanges) || kind == "complete" && len(*sent) != 1 {
					t.Errorf("%d requests, %d recorded", len(*sent), len(rec.Exchanges))
				}
				for i, s := range *sent {
					if i < len(rec.Exchanges) && !bytes.Equal(s.Params, rec.Exchanges[i].Params) {
						t.Errorf("request %d differs from the recorded one", i)
					}
				}

				within := func(field string, got, least, most uint64) {
					if got < least || got > most {
						t.Errorf("%s: %d, want %d to %d", field, got, least, most)
					}
				}
				least := b.Ops[0].MinPreVerificationGas(use.validation)
				within("verification", got.Verification, use.validation, use.validation*6/5)
				within("call", got.Call, use.call, 2*use.call+callOverhead)
				within("preVerification", got.PreVerification, least, least*11/10)
				if op.Paymaster() != "" {
					within("paymaster verification", got.PaymasterVerification, use.paymaster, 100_000)
				}
			})
		}
	}
}
