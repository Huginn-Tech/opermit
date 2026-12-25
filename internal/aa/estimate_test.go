package aa

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

func TestReadUsage(t *testing.T) {
	cases := []struct {
		name                                 string
		account, entryPoint, paymaster, call uint64
	}{
		{"valid", 166999, 47158, 0, 15892},
		{"valid-factory-paymaster", 1282326, 55617, 7574, 8436},
		{"valid-paymaster", 1288083, 32843, 7493, 10032},
		{"bad-signature", 166344, 44923, 0, 0},
	}
	for _, c := range cases {
		fx := load(t, "simulations/"+c.name)
		op, _ := decodeOne(t, fx)
		u, err := ReadUsage(op, &fx.Trace)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Account != c.account || u.EntryPoint != c.entryPoint || u.Paymaster != c.paymaster ||
			u.Call != c.call || u.PostOp != 0 || u.OutOfGas {
			t.Errorf("%s: got %+v", c.name, *u)
		}
		// Stopped at the signature, the call is left to run.
		if u.Passed != (c.call > 0) || !u.Passed != (eth.Hex(u.Execute) == eth.Hex(op.CallData)) {
			t.Errorf("%s: passed %v, left to run %x", c.name, u.Passed, u.Execute)
		}
		if (u.Create.To != "") != (len(op.InitCode) > 0) {
			t.Errorf("%s: account created by %q", c.name, u.Create.To)
		}
		sum := uint64(u.Create.GasUsed) + u.Account + u.EntryPoint + u.Paymaster
		if v, err := ReadValidation(op, &fx.Trace, recordedAt); err == nil && sum < v.Gas {
			t.Errorf("%s: validation used %d", c.name, v.Gas)
		}
	}
}

func TestReadUsageRejects(t *testing.T) {
	code := func(fx fixture) int {
		op, _ := decodeOne(t, fx)
		_, err := ReadUsage(op, &fx.Trace)
		var r *Rejection
		if !errors.As(err, &r) {
			t.Fatalf("got %v", err)
		}
		return r.Code
	}
	if c := code(load(t, "simulations/already-deployed")); c != -32500 {
		t.Errorf("already deployed: %d", c)
	}
	fx := load(t, "simulations/bad-signature")
	fx.Trace.Calls[1].Output = eth.Hex(word(big.NewInt(0xa66)))
	if c := code(fx); c != -32506 {
		t.Errorf("aggregator: %d", c)
	}

	fx = load(t, "simulations/valid")
	call := &fx.Trace.Calls[2].Calls[0]
	call.Error = "execution reverted"
	call.Output = errString + eth.Hex(append(append(word(big.NewInt(32)), word(big.NewInt(2))...), append([]byte("no"), make([]byte, 30)...)...))[2:]
	op, _ := decodeOne(t, fx)
	u, err := ReadUsage(op, &fx.Trace)
	var r *Rejection
	if !errors.As(err, &r) || r.Code != -32521 || r.Message != "no" || !u.Passed || eth.Hex(u.Execute) != eth.Hex(op.CallData) {
		t.Errorf("reverted call: got %+v, %v", u, err)
	}

	// What the tracer may have cut is not passed on as what the call reverted with.
	for _, c := range []struct {
		bytes int
		size  uint64
		whole bool
	}{{4095, 1 << 20, true}, {4096, 1 << 20, false}, {68, 1<<20 + 1, false}} {
		call.Output, fx.Trace.Size = "0x"+strings.Repeat("ab", c.bytes), c.size
		if _, err := ReadUsage(op, &fx.Trace); !errors.As(err, &r) || r.Code != -32521 || (r.Data["revertData"] == call.Output) != c.whole || (r.Data == nil) == c.whole {
			t.Errorf("%d bytes in a trace of %d: got %v", c.bytes, c.size, err)
		}
	}
}

func TestReadUsageUnreadable(t *testing.T) {
	fx := load(t, "simulations/valid")
	op, _ := decodeOne(t, fx)
	short := fx.Trace
	short.GasUsed = 21000
	for _, trace := range []eth.Call{{}, short} {
		var r *Rejection
		if _, err := ReadUsage(op, &trace); err == nil || errors.As(err, &r) {
			t.Errorf("got %v", err)
		}
	}
}

func TestReadUsageDetails(t *testing.T) {
	fx := load(t, "simulations/valid-paymaster")
	op, _ := decodeOne(t, fx)
	steps := fx.Trace.Calls
	steps[0].Calls[4].Calls[0].Error = "out of gas"
	steps[2].Calls = append(steps[2].Calls, eth.Call{To: op.Paymaster(), Input: postOp, GasUsed: 41000})
	u, err := ReadUsage(op, &fx.Trace)
	if err != nil || !u.OutOfGas || u.PostOp != 41000 || u.Call != 10032 {
		t.Errorf("got %+v, %v", u, err)
	}
}

// The EntryPoint wraps callData that starts with executeUserOp.
func TestExecution(t *testing.T) {
	fx := load(t, "simulations/bad-signature")
	op, _ := decodeOne(t, fx)
	op.CallData = append(executeUserOp[:4:4], 1, 2, 3)
	u, err := ReadUsage(op, &fx.Trace)
	if err != nil {
		t.Fatal(err)
	}
	d := &dec{b: u.Execute[4:]}
	hash := eth.Bytes(fx.Trace.Calls[1].Input)[36:68]
	if eth.Hex(u.Execute[:4]) != "0x8dd7712f" || d.num(0) != 64 || eth.Hex(d.word(32)) != eth.Hex(hash) ||
		d.addr(64) != op.Sender || eth.Hex(d.bytes(64+d.num(64+96))) != "0x8dd7712f010203" {
		t.Errorf("got %x", u.Execute[:200])
	}
}

func TestWithGas(t *testing.T) {
	op, _ := decodeOne(t, load(t, "simulations/valid-paymaster"))
	before := eth.Hex(op.PaymasterAndData)
	got := op.WithGas(Gas{1, 2, 3, 4, 5}).Fields("0.7")
	for name, want := range map[string]string{
		"preVerificationGas":            "0x1",
		"verificationGasLimit":          "0x2",
		"callGasLimit":                  "0x3",
		"paymasterVerificationGasLimit": "0x4",
		"paymasterPostOpGasLimit":       "0x5",
		"paymaster":                     op.Paymaster(),
		"paymasterData":                 eth.Hex(op.PaymasterAndData[52:]),
	} {
		if got[name] != want {
			t.Errorf("%s: %v", name, got[name])
		}
	}
	if eth.Hex(op.PaymasterAndData) != before {
		t.Error("the operation itself changed")
	}
}

func TestParseOpToEstimate(t *testing.T) {
	op, _ := decodeOne(t, load(t, "simulations/valid-paymaster"))
	m := op.Fields("0.7")
	parse := func() (Op, error) {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return ParseOpToEstimate(raw)
	}
	for _, name := range []string{"callGasLimit", "verificationGasLimit", "preVerificationGas", "maxFeePerGas",
		"paymasterVerificationGasLimit", "paymasterPostOpGasLimit"} {
		delete(m, name)
	}
	got, err := parse() // still with a priority fee
	if err != nil {
		t.Fatal(err)
	}
	if zero := op.WithGas(Gas{}); eth.Hex(got.PaymasterAndData) != eth.Hex(zero.PaymasterAndData) ||
		got.CallGasLimit.Sign() != 0 || got.MaxFeePerGas.Sign() != 0 || got.Nonce.Cmp(op.Nonce) != 0 {
		t.Errorf("got %+v", got)
	}

	m["callGasLimit"] = "1"
	if _, err := parse(); err == nil || err.Error() != "invalid field callGasLimit: expected a number in hex, as a string" {
		t.Errorf("got %v", err)
	}
	delete(m, "callGasLimit")
	delete(m, "signature")
	if _, err := parse(); err == nil || err.Error() != "missing field signature" {
		t.Errorf("got %v", err)
	}
}
