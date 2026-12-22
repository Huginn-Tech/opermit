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
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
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
	v, err := Simulate(context.Background(), node, op)
	if err != nil {
		t.Fatal(err)
	}
	if v.Gas != 3902211 {
		t.Errorf("validation gas %d", v.Gas)
	}
	if sent.Method != "debug_traceCall" || len(sent.Params) != 3 {
		t.Fatalf("sent %s with %d parameters", sent.Method, len(sent.Params))
	}
	var call map[string]string
	if err := json.Unmarshal(sent.Params[0], &call); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"from":                 zeroAddress,
		"to":                   EntryPoint,
		"input":                input[:74] + strings.Repeat("0", 64) + input[138:], // the beneficiary word
		"gas":                  "0x63b805",
		"maxFeePerGas":         "0x5f5e109",
		"maxPriorityFeePerGas": "0x5f5e100",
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
	_, err := Simulate(context.Background(), node, op)
	var r *aa.Rejection
	var e *eth.Error
	if errors.As(err, &r) || !errors.As(err, &e) || e.Code != -32000 {
		t.Errorf("got %v", err)
	}
}

func TestSimulateGasLimit(t *testing.T) {
	op, _, _ := recorded(t, "valid")
	op.VerificationGasLimit = big.NewInt(maxValidationGas + 1)
	node, sent := fakeNode(t, `"result":null`)
	_, err := Simulate(context.Background(), node, op)
	var r *aa.Rejection
	if !errors.As(err, &r) || r.Code != aa.InvalidFields || sent.Method != "" {
		t.Errorf("got %v after %q", err, sent.Method)
	}
}
