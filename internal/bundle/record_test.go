package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// mined are bundles of one operation on the canonical EntryPoint.
var mined = []struct{ name, tx string }{
	{"factory", "0x1d4476cebad47709bcc6e9b09a1f718614156c09b5beb8e0f70bf66f0ed43b79"},
	{"paymaster", "0xb00b08a331e9a4b68acc7a2b26bcbd3e7f789b33477d9fea6a901edb5e916c60"},
	{"factory-paymaster", "0xba49bc39b5e13018208c76529a35be2fa0ece9e709b4d29f0c9de9c83eb2a66f"},
	{"factory-large-signature", "0xdd4a1d6ba6497dc865b787a08813b50cb7dba4f55ceaecc6500a7a6396ebc1c1"},
}

// recordedKinds are the ways each operation is sent: as it was mined, without
// its gas fields, and with a signature of the same length that is not one.
var recordedKinds = []string{"complete", "real", "stub"}

// knownFor is the validation gas the index would know of.
func knownFor(kind string, use gasUse) uint64 {
	if kind == "complete" {
		return 0
	}
	return use.account
}

// recording is a file in testdata/estimates.
type recording struct {
	Tx        string          `json:"tx"`
	Block     string          `json:"block"`     // the one before the bundle
	Input     string          `json:"input"`     // of the bundle
	Receipt   json.RawMessage `json:"receipt"`   // of the bundle
	Trace     json.RawMessage `json:"trace"`     // of the bundle
	Op        json.RawMessage `json:"op"`        // as sent for estimation
	Exchanges []exchange      `json:"exchanges"` // of the estimate, in order
}

// TestRecordEstimates estimates the gas of operations that were mined, on the
// state before each, and writes down what the node answered.
func TestRecordEstimates(t *testing.T) {
	url := os.Getenv("OPERMIT_NODE")
	if url == "" {
		t.Skip("OPERMIT_NODE is not set")
	}
	dir := filepath.Join("testdata", "estimates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, m := range mined {
		t.Run(m.name, func(t *testing.T) {
			rec, op := minedBundle(t, eth.New(url), m.tx)
			t.Logf("block %s, signature of %d bytes", rec.Block, len(op.Signature))
			use := minedUse(t, rec.Trace)
			logUse(t, op, rec, use)
			for _, kind := range recordedKinds {
				rec.Op = asSent(t, op, kind)
				parsed, err := aa.ParseOpToEstimate(rec.Op)
				if err != nil {
					t.Fatal(err)
				}
				log := &recorder{}
				node := eth.New(url)
				node.HTTP.Transport = log
				gas, err := EstimateGas(context.Background(), node, parsed, atLeast(knownFor(kind, use)), state{block: rec.Block})
				var r *aa.Rejection
				switch {
				case errors.As(err, &r):
					t.Logf("%s: rejected, %d %s", kind, r.Code, r.Message)
				case err != nil:
					t.Errorf("%s: %v", kind, err)
				default:
					t.Logf("%s: estimated %+v after %d requests", kind, *gas, len(log.exchanges))
				}
				rec.Exchanges = log.exchanges
				raw, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, m.name+"-"+kind+".json"), append(raw, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func minedBundle(t *testing.T, node *eth.Client, hash string) (recording, aa.Op) {
	t.Helper()
	res, err := node.Batch(context.Background(), []eth.Request{
		{Method: "eth_getTransactionByHash", Params: []any{hash}},
		{Method: "eth_getTransactionReceipt", Params: []any{hash}},
		{Method: "debug_traceTransaction", Params: []any{hash, eth.Tracer}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tx struct {
		To          string
		Input       string
		BlockNumber eth.Uint
	}
	if err := json.Unmarshal(res[0], &tx); err != nil {
		t.Fatal(err)
	}
	b, err := aa.DecodeHandleOps(tx.Input)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Ops) != 1 || !strings.EqualFold(tx.To, EntryPoint) {
		t.Fatalf("%d operations sent to %s", len(b.Ops), tx.To)
	}
	return recording{
		Tx:      hash,
		Block:   "0x" + strconv.FormatUint(uint64(tx.BlockNumber)-1, 16),
		Input:   tx.Input,
		Receipt: res[1],
		Trace:   shorten("debug_traceTransaction", res[2]),
	}, b.Ops[0]
}

// asSent is the operation as a client sends it for estimation.
func asSent(t *testing.T, op aa.Op, kind string) json.RawMessage {
	t.Helper()
	if kind == "stub" {
		op.Signature = bytes.Repeat([]byte{0xff}, len(op.Signature))
	}
	m := op.Fields("0.7")
	if kind != "complete" {
		for _, name := range []string{"preVerificationGas", "verificationGasLimit", "callGasLimit", "maxFeePerGas",
			"maxPriorityFeePerGas", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit"} {
			delete(m, name)
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// gasUse is what an operation used when it was mined.
type gasUse struct {
	validation uint64 // all of it, as the EntryPoint counted
	account    uint64 // validateUserOp, as the index stores it
	paymaster  uint64
	context    int // bytes the paymaster returned for postOp
	call       uint64
}

func minedUse(t *testing.T, raw json.RawMessage) gasUse {
	t.Helper()
	var trace eth.Call
	if err := json.Unmarshal(raw, &trace); err != nil {
		t.Fatal(err)
	}
	var use gasUse
	for _, c := range trace.Calls {
		in := eth.Bytes(c.Input)
		switch {
		case strings.HasPrefix(c.Input, "0x19822f7c"):
			use.account = uint64(c.GasUsed)
		case strings.HasPrefix(c.Input, "0x52b7512c"):
			use.paymaster = uint64(c.GasUsed)
			use.context = len(c.Output)/2 - 97 // after three words
		case c.To == c.From && len(in) >= 4+15*32 && len(c.Calls) > 0:
			// innerHandleOp, with preVerificationGas in word 7 and preOpGas,
			// which includes it, in word 14.
			word := func(i int) uint64 { return new(big.Int).SetBytes(in[4+32*i : 36+32*i]).Uint64() }
			use.validation = word(14) - word(7)
			use.call = uint64(c.Calls[0].GasUsed)
		}
	}
	if use.account == 0 || use.validation == 0 {
		t.Fatal("no operation in the trace")
	}
	return use
}

func logUse(t *testing.T, op aa.Op, rec recording, use gasUse) {
	t.Helper()
	paymasterVerification, postOp := op.PaymasterGas()
	t.Logf("client's limits: PreVerification:%s Verification:%s Call:%s PaymasterVerification:%s PostOp:%s",
		op.PreVerificationGas, op.VerificationGasLimit, op.CallGasLimit, paymasterVerification, postOp)
	var receipt eth.Receipt
	if err := json.Unmarshal(rec.Receipt, &receipt); err != nil {
		t.Fatal(err)
	}
	t.Logf("mined: validation %d (validateUserOp %d), call %d, transaction %d, least preVerificationGas %d",
		use.validation, use.account, use.call, receipt.GasUsed, op.MinPreVerificationGas(use.validation, use.context))
}

// recorder passes requests on and keeps them with their shortened answers.
type recorder struct{ exchanges []exchange }

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	sent, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(sent))
	res, err := http.DefaultTransport.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(answer))

	// The client sends batches, here always of one.
	var requests, answers []exchange
	if err := json.Unmarshal(sent, &requests); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(answer, &answers); err != nil {
		return nil, err
	}
	if len(requests) == 1 && len(answers) == 1 {
		e := requests[0]
		e.Result, e.Error = shorten(e.Method, answers[0].Result), answers[0].Error
		r.exchanges = append(r.exchanges, e)
	}
	return res, nil
}

// shorten leaves out what no estimate reads: logs and block fields of
// eth_simulateV1, and of a trace the root's input, successful calls the
// account, factory and paymaster make, and most of the inputs and outputs of
// nested calls.
func shorten(method string, result json.RawMessage) json.RawMessage {
	var short any
	if method == "eth_simulateV1" {
		var blocks []struct {
			Calls []map[string]any `json:"calls"`
		}
		if json.Unmarshal(result, &blocks) != nil {
			return result
		}
		for _, b := range blocks {
			for _, c := range b.Calls {
				delete(c, "logs")
			}
		}
		short = blocks
	} else {
		var root map[string]any
		if json.Unmarshal(result, &root) != nil || root == nil {
			return result
		}
		delete(root, "input")
		for _, c := range calls(root) {
			input, _ := c["input"].(string)
			if c["to"] == c["from"] { // innerHandleOp
				for _, x := range calls(c) {
					shortenCall(x, 0)
					delete(x, "calls")
				}
				continue
			}
			shortenCall(c, 68)
			if strings.HasPrefix(input, "0x570e1a36") { // createSender, which is sent again
				c["input"] = input
			}
			keepFailed(c)
		}
		short = root
	}
	raw, err := json.Marshal(short)
	if err != nil {
		return result
	}
	return raw
}

func calls(c map[string]any) []map[string]any {
	list, _ := c["calls"].([]any)
	var out []map[string]any
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// shortenCall cuts the input to the selector and some more bytes.
func shortenCall(c map[string]any, size int) {
	size = 2 + 2*max(size, 4)
	if in, _ := c["input"].(string); len(in) > size {
		c["input"] = in[:size]
	}
}

// keepFailed drops nested calls unless they or a call below them failed.
func keepFailed(c map[string]any) bool {
	var kept []map[string]any
	for _, x := range calls(c) {
		if keepFailed(x) {
			shortenCall(x, 0)
			kept = append(kept, x)
		}
	}
	delete(c, "calls")
	if kept != nil {
		c["calls"] = kept
	}
	return kept != nil || c["error"] != nil
}
