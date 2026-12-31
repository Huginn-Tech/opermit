package aa

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

var validOps = []string{"simulations/valid", "simulations/valid-factory-paymaster", "simulations/valid-paymaster"}

// decodeOne returns the only operation of a recorded bundle.
func decodeOne(t *testing.T, fx fixture) (Op, *Bundle) {
	t.Helper()
	b, err := DecodeHandleOps(fx.Input)
	if err != nil || len(b.Ops) != 1 {
		t.Fatalf("decode: %v", err)
	}
	return b.Ops[0], b
}

// Mined bundles decode, pass through the JSON form and encode to the same bytes.
func TestEncodeHandleOps(t *testing.T) {
	for _, name := range validOps {
		t.Run(name, func(t *testing.T) {
			fx := load(t, name)
			op, b := decodeOne(t, fx)
			if EncodeHandleOps(b.Ops, b.Beneficiary) != fx.Input {
				t.Error("encoded input differs")
			}
			raw, err := json.Marshal(op.Fields("0.7"))
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := ParseOp(raw)
			if err != nil {
				t.Fatal(err)
			}
			if EncodeHandleOps([]Op{parsed}, b.Beneficiary) != fx.Input {
				t.Error("input encoded from JSON differs")
			}
		})
	}
}

func TestEncodeTwoOps(t *testing.T) {
	first, _ := decodeOne(t, load(t, validOps[0]))
	second, _ := decodeOne(t, load(t, validOps[1]))
	b, err := DecodeHandleOps(EncodeHandleOps([]Op{first, second}, first.Sender))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Ops) != 2 || b.Beneficiary != first.Sender {
		t.Fatalf("%d ops for %s", len(b.Ops), b.Beneficiary)
	}
	for i, op := range []Op{first, second} {
		if b.Ops[i].Hash("0.7", "", chain) != op.Hash("0.7", "", chain) {
			t.Errorf("operation %d differs", i)
		}
	}
}

// The canonical EntryPoint passes its hash of the operation to the account.
func TestCanonicalHash(t *testing.T) {
	for _, name := range validOps {
		fx := load(t, name)
		op, _ := decodeOne(t, fx)
		var got string
		for i := range fx.Trace.Calls {
			if c := &fx.Trace.Calls[i]; validateUserOp[callSelector(c)] {
				got = eth.Hex(eth.Bytes(c.Input)[36:68])
			}
		}
		if want := op.Hash("0.7", fx.EntryPoint, chain); got != want {
			t.Errorf("%s: the chain has %q, computed %s", name, got, want)
		}
	}
}

// Expected values were computed apart from this code. With no validation gas
// the EIP-7623 floor decides.
func TestMinPreVerificationGas(t *testing.T) {
	cases := []struct {
		validation, want, floor uint64
	}{
		{3902211, 86360, 131193},
		{2384768, 93703, 128340},
		{1318583, 91732, 123460},
	}
	for i, c := range cases {
		op, _ := decodeOne(t, load(t, validOps[i]))
		if got := op.MinPreVerificationGas(c.validation, 0); got != c.want {
			t.Errorf("%s: %d, want %d", validOps[i], got, c.want)
		}
		if got := op.MinPreVerificationGas(0, 0); got != c.floor {
			t.Errorf("%s: floor %d, want %d", validOps[i], got, c.floor)
		}
	}
	if s := eth.Hex(executeUserOp); s != "0x8dd7712f" {
		t.Errorf("executeUserOp selector %s", s)
	}
}

func TestParseOpRefuses(t *testing.T) {
	const address = "0x00000000000000000000000000000000000000aa"
	cases := []struct {
		field   string
		value   any // nil removes the field
		message string
	}{
		{"sender", nil, "missing field sender"},
		{"sender", "0xaa", "invalid field sender: expected an address"},
		{"signature", nil, "missing field signature"},
		{"callData", "", `invalid field callData: expected bytes in hex, "0x" for none`},
		{"callData", "0xabc", `invalid field callData: expected bytes in hex, "0x" for none`},
		{"nonce", 1, "invalid field nonce: expected a number in hex, as a string"},
		{"nonce", "0x", "invalid field nonce: expected a number in hex, as a string"},
		{"nonce", "0x-1", "invalid field nonce: expected a number in hex, as a string"},
		{"nonce", "0x1" + address[2:] + address[2:], "field nonce is too large"},
		{"callGasLimit", "0x1" + address[2:32], "field callGasLimit is too large"},
		{"maxFeePerGas", "0x1", "maxPriorityFeePerGas is higher than maxFeePerGas"},
		{"factory", nil, "field factoryData without factory"},
		{"factoryData", nil, "missing field factoryData"},
		{"factory", "0x7702", "invalid field factory: expected an address"},
		{"paymaster", nil, "field paymasterVerificationGasLimit without paymaster"},
		{"factory", "0x", "field factoryData without factory"},
		{"paymaster", "0x", "field paymasterVerificationGasLimit without paymaster"},
		{"paymasterPostOpGasLimit", "0x", "invalid field paymasterPostOpGasLimit: expected a number in hex, as a string"},
		{"callGasLimit", nil, "missing field callGasLimit"},
		{"paymasterAndData", address, "field paymasterAndData is not supported: use paymaster, its gas limits and paymasterData"},
		{"initCode", "0x", "field initCode is not supported: use factory and factoryData"},
		{"eip7702Auth", map[string]any{}, "field eip7702Auth is not supported"},
	}
	op, _ := decodeOne(t, load(t, "simulations/valid-factory-paymaster"))
	for _, c := range cases {
		m := op.Fields("0.7")
		m[c.field] = c.value
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ParseOp(raw)
		var r *Rejection
		if !errors.As(err, &r) || r.Code != -32602 || r.Message != c.message {
			t.Errorf("%s = %v: got %v, want %q", c.field, c.value, err, c.message)
		}
	}
	for _, raw := range []string{"null", "[]", `"0x"`, ""} {
		var r *Rejection
		if _, err := ParseOp(json.RawMessage(raw)); !errors.As(err, &r) || r.Code != -32602 {
			t.Errorf("%q: got %v", raw, err)
		}
	}
}

// Clients write what an operation does not have in several ways. None changes
// what the account signed.
func TestParseOpEmptyMembers(t *testing.T) {
	for _, c := range []struct {
		name, op string
		members  map[string]any
	}{
		{"thirdweb", "simulations/valid", map[string]any{
			"factoryData": "0x", "paymasterData": "0x", "paymasterVerificationGasLimit": "0x0", "paymasterPostOpGasLimit": "0x0"}},
		{"go4337", "simulations/valid", map[string]any{"factory": "0x", "factoryData": "0x", "paymaster": "0x", "paymasterData": "0x"}},
		{"null", "simulations/valid", map[string]any{"factory": nil, "factoryData": "0x", "paymaster": nil, "paymasterData": nil}},
		{"limits of 0 as null", "simulations/valid-paymaster", map[string]any{"paymasterVerificationGasLimit": nil, "paymasterPostOpGasLimit": nil}},
	} {
		op, _ := decodeOne(t, load(t, c.op))
		op.InitCode = nil
		if len(op.PaymasterAndData) > 0 {
			op = op.WithGas(Gas{PreVerification: 1, Verification: 1, Call: 1})
		}
		m := op.Fields("0.7")
		for k, v := range c.members {
			m[k] = v
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseOp(raw)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if got.Hash("0.7", "", chain) != op.Hash("0.7", "", chain) {
			t.Errorf("%s: another hash", c.name)
		}
	}
}

// paymasterData may be left out.
func TestParseOpNoPaymasterData(t *testing.T) {
	op, _ := decodeOne(t, load(t, "simulations/valid-paymaster"))
	m := op.Fields("0.7")
	delete(m, "paymasterData")
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseOp(raw)
	if err != nil {
		t.Fatal(err)
	}
	if eth.Hex(got.PaymasterAndData) != eth.Hex(op.PaymasterAndData[:52]) {
		t.Errorf("paymasterAndData %x", got.PaymasterAndData)
	}
}

// A v0.7 field too short to split is returned packed.
func TestFieldsShort(t *testing.T) {
	op, _ := decodeOne(t, load(t, "simulations/valid-paymaster"))
	op.PaymasterAndData, op.InitCode = op.PaymasterAndData[:20], []byte{1}
	m := op.Fields("0.7")
	if m["paymasterAndData"] != eth.Hex(op.PaymasterAndData) || m["initCode"] != "0x01" || m["paymaster"] != nil {
		t.Errorf("got %v", m)
	}
}
