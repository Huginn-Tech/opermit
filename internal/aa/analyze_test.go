package aa

import (
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

var chain = big.NewInt(19480)

type fixture struct {
	EntryPoint string
	Input      string
	Receipt    eth.Receipt
	Trace      eth.Call
}

// Fixtures are QMS testnet transactions, named by block number. Each holds
// one user operation.
func load(t *testing.T, block string) fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + block + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	return fx
}

func TestSelectors(t *testing.T) {
	if HandleOps07 != "0x765e827f" || HandleOps06 != "0x1fad948c" {
		t.Fatalf("handleOps selectors: %s %s", HandleOps07, HandleOps06)
	}
}

func TestAnalyze(t *testing.T) {
	cases := []struct {
		block      string
		version    string
		outcome    string
		reason     string // the operation's, or the bundle's when it names none
		hash       string // leading bytes; empty when the chain never revealed it
		signature  int
		validation uint64
	}{
		{"89522", "0.7", Success, "", "0x8651959e", 2508, 131348},
		{"98419", "0.7", Success, "", "0xef0c14f1", 2340, 150870},
		{"137156", "0.6", Success, "", "0x4ffce2c8", 65, 15527},
		{"154974", "0.7", Failed, "Faucet: nothing to claim", "0x7e7ed98e", 2485, 5867764},
		{"155450", "0.7", Reverted, "AA23 reverted: account: prefund failed", "0x", 2485, 5779822},
		{"155717", "0.7", Reverted, "AA10 sender already constructed", "", 2485, 0},
		{"155722", "0.7", Reverted, "AA25 invalid account nonce", "0x", 2485, 5868846},
		{"180482", "0.7", Failed, "out of gas", "0x849b5116", 2485, 5869324},
		{"182870", "0.6", Reverted, "QuantumSafeAccount: only EntryPoint", "0x5abf710f", 65, 417},
	}
	for _, c := range cases {
		t.Run(c.block, func(t *testing.T) {
			fx := load(t, c.block)
			r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Ops) != 1 {
				t.Fatalf("ops: %d", len(r.Ops))
			}
			o := r.Ops[0]
			reason := o.Reason
			if reason == "" {
				reason = r.Reason
			}
			if r.Version != c.version || o.Outcome != c.outcome || reason != c.reason {
				t.Errorf("got v%s %s %q", r.Version, o.Outcome, reason)
			}
			if (c.hash == "") != (o.Hash == "") || !strings.HasPrefix(o.Hash, c.hash) {
				t.Errorf("hash %q", o.Hash)
			}
			if len(o.Signature) != c.signature || o.ValidationGas != c.validation {
				t.Errorf("signature %d bytes, validation %d gas", len(o.Signature), o.ValidationGas)
			}
		})
	}
}

// Block 95091: a call to an address that had no contract yet.
func TestNoEntryPoint(t *testing.T) {
	fx := load(t, "95091")
	if _, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace); err != ErrNoEntryPoint {
		t.Fatalf("got %v", err)
	}
}

// The hash the chain reveals equals the standard formula, for both versions.
func TestStandardHash(t *testing.T) {
	for _, block := range []string{"137156", "154974"} {
		fx := load(t, block)
		r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
		if err != nil || !r.Ops[0].Standard {
			t.Errorf("block %s: %v, hash %s", block, err, r.Ops[0].Hash)
		}
	}
}

// A revert may name any operation index; one outside the bundle is ignored.
func TestFailedOpOutOfRange(t *testing.T) {
	fx := load(t, "155450")
	fx.Trace.Output = errFailedOp + strings.Repeat("0", 56) + "ffffffff" + strings.Repeat("0", 62) + "40" + strings.Repeat("0", 64)
	r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
	if err != nil || r.FailedOp != -1 {
		t.Fatalf("failed op %d, %v", r.FailedOp, err)
	}
}

func TestLongReason(t *testing.T) {
	encode := func(s string) string {
		return eth.Hex(word(big.NewInt(int64(len(s)))))[2:] + eth.Hex([]byte(s))[2:]
	}
	at := func(n int64) string { return eth.Hex(word(big.NewInt(n)))[2:] }
	long := strings.Repeat("a", 1<<20)
	inner := errString + at(32) + encode(long)
	for name, data := range map[string]string{
		"Error":              inner,
		"FailedOp":           errFailedOp + at(0) + at(64) + encode(long),
		"FailedOpWithRevert": errFailedOpWithRevert + at(0) + at(96) + at(160) + encode("AA23 reverted"+strings.Repeat(" ", 19)) + encode(string(eth.Bytes(inner))),
	} {
		if _, reason := DecodeRevert(eth.Bytes(data)); len(reason) != maxReason {
			t.Errorf("%s: %d bytes", name, len(reason))
		}
	}
}

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"Faucet: nothing to claim":      "Faucet: nothing to claim",
		"Grüße, 你好":                     "Grüße, 你好",
		"a\x00b\x1b[31m\r\nc\td\u00a0e": "ab[31m  c d e",
		"pay \u202eevil\u2066 now":      "pay evil now",
		"\ufeffzero\u200bwidth\u200d":   "zerowidth",
		"blank\u3164\ufe0f":             "blank",
		"\xffbad":                       "?bad",
	} {
		if got := text([]byte(in)); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// Calls beyond the longest list are summed in one entry, so that nothing is
// missing from the totals.
func TestCallStats(t *testing.T) {
	var c eth.Call
	for i := range maxCallStats + 3 {
		call := eth.Call{To: precompile(0x1000 + i), Input: "0x01020304", GasUsed: 5}
		c.Calls = append(c.Calls, call, call)
		if i == maxCallStats-1 {
			if n := len(callStats(&c)); n != maxCallStats {
				t.Errorf("%d entries for as many calls as fit", n)
			}
		}
	}
	c.Calls = append(c.Calls, c.Calls[0]) // one that is listed, after the list is full
	stats := callStats(&c)
	if len(stats) != maxCallStats+1 {
		t.Fatalf("%d entries", len(stats))
	}
	if first := stats[0]; first.To != precompile(0x1000) || first.Count != 3 || first.Gas != 15 {
		t.Errorf("first entry %+v", first)
	}
	if last := stats[maxCallStats]; last != (CallStat{Name: "Other calls", Count: 6, Gas: 30}) {
		t.Errorf("last entry %+v", last)
	}
}

// Operations that share bytes are refused.
func TestOverlappingOps(t *testing.T) {
	in := eth.Bytes(load(t, "154974").Input[10:])
	// Claim two operations and point both offsets at the only one.
	in[95] = 2
	two := append(append(append([]byte{}, in[:96]...), in[96:128]...), in[96:]...)
	two[127], two[159] = 0x40, 0x40
	if _, err := DecodeHandleOps(HandleOps07 + eth.Hex(two)[2:]); err == nil {
		t.Fatal("decoded")
	}
}

// Block 98419: the values the EntryPoint's own event reports.
func TestCharged(t *testing.T) {
	fx := load(t, "98419")
	r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
	if err != nil {
		t.Fatal(err)
	}
	o := r.Ops[0]
	if o.GasCost.String() != "26072001825040" || o.GasUsed.String() != "260720" {
		t.Errorf("charged %s wei for %s gas", o.GasCost, o.GasUsed)
	}
	if o.Paymaster() != "0x05d9e21fb4a3b0e875735a2556c0ba29fd428ad7" || o.PaymasterValidationGas == 0 {
		t.Errorf("paymaster %s, %d gas", o.Paymaster(), o.PaymasterValidationGas)
	}
	if o.LogStart != 0 || o.LogEnd != 4 {
		t.Errorf("logs %d..%d", o.LogStart, o.LogEnd)
	}
}

func TestTruncatedInput(t *testing.T) {
	input := load(t, "154974").Input
	for n := 0; n < len(input); n += 62 {
		if _, err := DecodeHandleOps(input[:n]); err == nil {
			t.Fatalf("decoded %d of %d characters", n, len(input))
		}
	}
}
