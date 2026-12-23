package aa

import (
	"errors"
	"math/big"
	"slices"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// The fixtures in testdata/simulations are debug_traceCall results of
// handleOps([op], 0x0) on the canonical EntryPoint, on QMS testnet. "input"
// is the mined bundle the operation came from, or for a rejected one the
// calldata of the simulated call. Left out of the traces: the root's input,
// other inputs after 68 bytes except of the EntryPoint's call to itself,
// outputs below the EntryPoint's own calls, and in valid and bad-signature
// the account's 433 SHA-256 calls.

const recordedAt = 1797500000 // before the paymasters' time limits

func TestReadValidation(t *testing.T) {
	cases := []struct {
		name    string
		gas     uint64
		prefund string
		until   uint64
	}{
		{"valid", 3902211, "626714556404305", 0},
		{"valid-factory-paymaster", 2384768, "3600000000000000", 1797524901},
		{"valid-paymaster", 1318583, "3600000000000000", 1797512925},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := load(t, "simulations/"+c.name)
			op, _ := decodeOne(t, fx)
			v, err := ReadValidation(op, &fx.Trace, recordedAt)
			if err != nil {
				t.Fatal(err)
			}
			if v.Gas != c.gas || v.Prefund.String() != c.prefund || v.ValidUntil != c.until || v.ValidAfter != 0 || v.Context != 0 {
				t.Errorf("got %+v", *v)
			}
		})
	}
}

func rejection(t *testing.T, fx fixture, now uint64) *Rejection {
	t.Helper()
	op, _ := decodeOne(t, fx)
	v, err := ReadValidation(op, &fx.Trace, now)
	var r *Rejection
	if !errors.As(err, &r) {
		t.Fatalf("got %v, %v", v, err)
	}
	return r
}

// The numbered fixtures are mined bundles that reverted on another EntryPoint
// with the v0.7 interface.
func TestRecordedRejections(t *testing.T) {
	cases := []struct {
		name    string
		code    int
		message string
	}{
		{"simulations/bad-signature", -32507, "AA24 signature error"},
		{"simulations/already-deployed", -32500, "AA10 sender already constructed"},
		{"155450", -32500, "AA23 reverted: account: prefund failed"},
		{"155722", -32500, "AA25 invalid account nonce"},
	}
	for _, c := range cases {
		r := rejection(t, load(t, c.name), recordedAt)
		if r.Code != c.code || r.Message != c.message || len(r.Data) != 0 {
			t.Errorf("%s: got %d %q %v", c.name, r.Code, r.Message, r.Data)
		}
	}
}

// failedOp is the revert data of FailedOp(0, reason).
func failedOp(reason string) string {
	b := append(word(big.NewInt(0)), word(big.NewInt(64))...)
	b = append(b, word(big.NewInt(int64(len(reason))))...)
	b = append(b, reason...)
	return errFailedOp + eth.Hex(append(b, make([]byte, -len(reason)&31)...))[2:]
}

// The recorded trace with a paymaster, ending in reasons not seen on chain.
func TestRejectionCodes(t *testing.T) {
	const paymaster = "0x864c10f5151b6c1c2844a844c6de3e3282f7b82c"
	cases := []struct {
		reason    string
		code      int
		paymaster string
		until     string
	}{
		{"AA21 didn't pay prefund", -32500, "", ""},
		{"AA22 expired or not due", -32503, "", "0x0"},
		{"AA26 over verificationGasLimit", -32500, "", ""},
		{"AA31 paymaster deposit too low", -32508, paymaster, ""},
		{"AA32 paymaster expired or not due", -32503, paymaster, "0x6b23dedd"},
		{"AA33 reverted", -32501, paymaster, ""},
		{"AA34 signature error", -32507, paymaster, ""},
		{"AA36 over paymasterVerificationGasLimit", -32501, paymaster, ""},
	}
	fx := load(t, "simulations/valid-paymaster")
	for _, c := range cases {
		fx.Trace.Output = failedOp(c.reason)
		r := rejection(t, fx, recordedAt)
		if r.Code != c.code || r.Message != c.reason || r.Data["paymaster"] != c.paymaster || r.Data["validUntil"] != c.until {
			t.Errorf("%s: got %d %q %v", c.reason, r.Code, r.Message, r.Data)
		}
	}

	// The EntryPoint gives no reason when there is no code to call.
	op, _ := decodeOne(t, fx)
	bare := fx.Trace
	bare.Output, bare.Error = "0x", "execution reverted"
	check := func(name string, op Op, code int, want string) {
		t.Helper()
		_, err := ReadValidation(op, &bare, recordedAt)
		var r *Rejection
		if !errors.As(err, &r) || r.Code != code || r.Message != want {
			t.Errorf("%s: got %v", name, err)
		}
	}
	bare.Calls = slices.Clone(bare.Calls[:2])
	validate, pay := &bare.Calls[0], &bare.Calls[1]
	pay.Output, pay.GasUsed = "0x", 0
	check("paymaster", op, -32501, "AA30 paymaster not deployed")
	pay.GasUsed = 100
	check("paymaster that answers nothing", op, -32500, "execution reverted")
	bare.Calls = bare.Calls[:1]
	validate.Output, validate.GasUsed = "0x", 0
	check("account", op, -32500, "AA20 account not deployed: add factory and factoryData")
	validate.GasUsed = 100
	check("account that answers nothing", op, -32500, "execution reverted")

	fx.Trace.Output, fx.Trace.Error = "", "out of gas"
	if r := rejection(t, fx, recordedAt); r.Code != -32500 || r.Message != "out of gas" {
		t.Errorf("no reason: got %d %q", r.Code, r.Message)
	}
}

func TestExpiresTooSoon(t *testing.T) {
	r := rejection(t, load(t, "simulations/valid-paymaster"), 1797512925-minLifetime+1)
	if r.Code != -32503 || r.Data["validUntil"] != "0x6b23dedd" || r.Data["paymaster"] == "" {
		t.Errorf("got %d %q %v", r.Code, r.Message, r.Data)
	}
}

func TestAggregator(t *testing.T) {
	fx := load(t, "simulations/bad-signature")
	fx.Trace.Calls[1].Output = eth.Hex(word(big.NewInt(0xa66)))
	if r := rejection(t, fx, recordedAt); r.Code != -32506 {
		t.Errorf("got %d %q", r.Code, r.Message)
	}
}

// Gas that covers validation only ends the call with AA95.
func TestValidatedWithoutExecution(t *testing.T) {
	fx := load(t, "simulations/valid")
	fx.Trace.Output = failedOp("AA95 out of gas")
	op, _ := decodeOne(t, fx)
	if v, err := ReadValidation(op, &fx.Trace, recordedAt); err != nil || v.Gas != 3902211 {
		t.Errorf("got %v, %v", v, err)
	}
}

func TestPaymasterContext(t *testing.T) {
	fx := load(t, "simulations/valid-paymaster")
	out := append(word(big.NewInt(64)), word(new(big.Int))...)
	out = append(out, word(big.NewInt(1))...)
	fx.Trace.Calls[1].Output = eth.Hex(append(out, word(big.NewInt(1))...))
	op, _ := decodeOne(t, fx)
	v, err := ReadValidation(op, &fx.Trace, recordedAt)
	if err != nil || v.Context == 0 || v.ValidUntil != 0 {
		t.Errorf("got %v, %v", v, err)
	}

	// The most that fits the 4,096 bytes a trace keeps, and one byte more.
	long := func(n int64) string {
		out := append(word(big.NewInt(64)), word(new(big.Int))...)
		return eth.Hex(append(append(out, word(big.NewInt(n))...), make([]byte, 4000)...))
	}
	fx.Trace.Calls[1].Output = long(4000)
	if v, err := ReadValidation(op, &fx.Trace, recordedAt); err != nil || v.Context == 0 {
		t.Errorf("4,000 bytes: got %v, %v", v, err)
	}
	fx.Trace.Calls[1].Output = long(4001)
	inner := &fx.Trace.Calls[2]
	for _, input := range []string{inner.Input, inner.Input[:2+2*68]} { // a context of a megabyte cuts this too
		inner.Input = input
		if r := rejection(t, fx, recordedAt); r.Code != -32501 || r.Data["paymaster"] == "" {
			t.Errorf("4,001 bytes: got %d %q %v", r.Code, r.Message, r.Data)
		}
	}
}

// A factory that calls the account itself cannot pass that off as the validation.
func TestNestedValidationIgnored(t *testing.T) {
	fx := load(t, "simulations/valid")
	forged := fx.Trace.Calls[1]
	forged.Output = "0x" + "000000000001" + "0000ffffffff" + "0000000000000000000000000000000000000000"
	fx.Trace.Calls[0].Calls = append(fx.Trace.Calls[0].Calls, forged)
	op, _ := decodeOne(t, fx)
	v, err := ReadValidation(op, &fx.Trace, recordedAt)
	if err != nil || v.ValidAfter != 0 || v.ValidUntil != 0 {
		t.Errorf("got %v, %v", v, err)
	}
}

// A trace that proves nothing is an error of ours, not the operation's.
func TestUnreadableTrace(t *testing.T) {
	fx := load(t, "simulations/valid")
	op, _ := decodeOne(t, fx)
	fx.Trace.Calls = fx.Trace.Calls[:2]
	for _, trace := range []eth.Call{{}, fx.Trace} {
		var r *Rejection
		if _, err := ReadValidation(op, &trace, recordedAt); err == nil || errors.As(err, &r) {
			t.Errorf("got %v", err)
		}
	}
}
