package aa

import (
	"encoding/json"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

var chain = big.NewInt(19480)

type fixture struct {
	EntryPoint string
	Input      string
	Receipt    eth.Receipt
	Trace      eth.Call
}

// Fixtures are QMS testnet transactions, named by block number. Each holds
// one user operation. The traces were recorded without the kind of the calls and
// without what validation returned; both were added to the validation calls.
// Block 95211 was recorded with them.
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
		{"95211", "0.6", Success, "", "0xb3baf619", 65, 12131},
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

// Revert data, with the words of a contract behind the EntryPoint's code.
func errorOf(words string) string { return errString + at(32) + encoded(words) }
func failedWith(code, words string) string {
	return errFailedOpWithRevert + at(0) + at(96) + at(160) + encoded(code) + encoded(string(eth.Bytes(errorOf(words))))
}

func at(n int64) string { return eth.Hex(word(big.NewInt(n)))[2:] }
func encoded(s string) string {
	return at(int64(len(s))) + eth.Hex(append([]byte(s), make([]byte, -len(s)&31)...))[2:]
}

func TestLongReason(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	for name, data := range map[string]string{
		"Error":              errorOf(long),
		"FailedOp":           errFailedOp + at(0) + at(64) + encoded(long),
		"FailedOpWithRevert": failedWith("AA23 reverted", long),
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

// The calls of a contract that takes plain data are one entry.
func TestDataOnly(t *testing.T) {
	const helper = "0x642375fbac5fb029c1d730ece9c1bc2cc1225670"
	c := eth.Call{Calls: []eth.Call{{To: helper, Input: "0x4d1f17c2", GasUsed: 2}, {To: helper, Input: "0x3079b6a7", GasUsed: 3}}}
	if s := callStats(&c); len(s) != 1 || s[0] != (CallStat{To: helper, Count: 2, Gas: 5}) {
		t.Errorf("%+v", s)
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

// Block 98419 with its trace changed to what a contract could do that claims
// the operation of a foreign account or paymaster.
func TestUnproven(t *testing.T) {
	bad := zeroWord + oneWord[2:]
	for name, c := range map[string]struct {
		change func(trace, account, paymaster *eth.Call)
		want   bool // Unproven
	}{
		"as recorded":                 {func(_, _, _ *eth.Call) {}, false},
		"account asked by STATICCALL": {func(_, a, _ *eth.Call) { a.Type = "STATICCALL" }, false},
		"account refused":             {func(_, a, _ *eth.Call) { a.Error = "execution reverted" }, true},
		"account not asked":           {func(_, a, _ *eth.Call) { a.Input = "0x01020304" }, true},
		"another account asked":       {func(_, a, _ *eth.Call) { a.To = precompile(0x1234) }, true},
		"asked by another contract":   {func(_, a, _ *eth.Call) { a.From = precompile(0x1234) }, true},
		"account's code borrowed":     {func(_, a, _ *eth.Call) { a.Type = "DELEGATECALL" }, true},
		"account without code":        {func(_, a, _ *eth.Call) { a.Output = "0x" }, true},
		"signature bad":               {func(_, a, _ *eth.Call) { a.Output = oneWord }, true},
		"paymaster refused":           {func(_, _, p *eth.Call) { p.Error = "execution reverted" }, true},
		"paymaster not asked":         {func(_, _, p *eth.Call) { p.Input = "0x01020304" }, true},
		"paymaster's code borrowed":   {func(_, _, p *eth.Call) { p.Type = "CALLCODE" }, true},
		"paymaster without code":      {func(_, _, p *eth.Call) { p.Output = "0x" }, true},
		"sponsorship's signature bad": {func(_, _, p *eth.Call) { p.Output = bad }, true},
		"EIP-7702 account": {func(_, a, _ *eth.Call) {
			a.Calls = []eth.Call{{Type: "DELEGATECALL", From: a.To, To: precompile(0x1234), Input: a.Input, Output: a.Output}}
		}, false},
		// The factory of another operation asks first, itself or through the
		// EntryPoint's simulation, to have the account's answer overlooked.
		"asked before": {func(trace, a, _ *eth.Call) {
			own, simulated := *a, *a
			own.From, own.Error = precompile(0x1234), "execution reverted"
			simulated.Output = oneWord
			factory := eth.Call{Type: "CALL", From: a.From, To: precompile(0x1234), Calls: []eth.Call{own, simulated}}
			trace.Calls = append([]eth.Call{factory}, trace.Calls...)
		}, false},
	} {
		fx := load(t, "98419")
		var account, paymaster *eth.Call
		for i := range fx.Trace.Calls {
			switch x := &fx.Trace.Calls[i]; {
			case validateUserOp[callSelector(x)]:
				account = x
			case validatePaymaster[callSelector(x)]:
				paymaster = x
			}
		}
		c.change(&fx.Trace, account, paymaster)
		for _, status := range []eth.Uint{1, 0} {
			fx.Receipt.Status = status
			r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
			if err != nil || r.Ops[0].Unproven != (c.want && r.Success) {
				t.Errorf("%s, status %d: unproven %t, %v", name, status, r.Ops[0].Unproven, err)
			}
			if name == "asked before" && r.Ops[0].ValidationGas != 150870 {
				t.Errorf("%s: %d gas", name, r.Ops[0].ValidationGas)
			}
		}
	}
	fx := load(t, "98419")
	if r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, nil); err != nil || !r.Ops[0].Unproven {
		t.Errorf("without a trace: %v", err)
	}
	// The EntryPoint of block 95211 asks paymasters with a STATICCALL.
	fx = load(t, "95211")
	r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
	if err != nil || r.Ops[0].Unproven || r.Ops[0].Paymaster() == "" || fx.Trace.Calls[0].Type != "STATICCALL" {
		t.Errorf("asked with a STATICCALL: %v", err)
	}
}

// Block 98419, reverted by its paymaster: the words of a paymaster stand on an
// operation only when its account accepted it and no other one can be meant.
func TestWordsOfContracts(t *testing.T) {
	const reverted, words = "execution reverted", "Account frozen"
	for _, c := range []struct {
		account, output string
		ops             int
		want            string
	}{
		{zeroWord, failedWith("AA33 reverted", words), 1, "AA33 reverted: " + words},
		{zeroWord, errorOf(words), 1, words},
		{oneWord, failedWith("AA33 reverted", words), 1, "AA33 reverted"},
		{oneWord, errorOf(words), 1, reverted},
		{zeroWord, errorOf(words), 2, ""},
		{zeroWord, "0x", 2, reverted},
	} {
		fx := load(t, "98419")
		b, err := DecodeHandleOps(fx.Input)
		if err != nil {
			t.Fatal(err)
		}
		ops := slices.Repeat(b.Ops, c.ops)
		fx.Receipt.Status, fx.Trace.Error, fx.Trace.Output = 0, reverted, c.output
		for i := range fx.Trace.Calls {
			switch x := &fx.Trace.Calls[i]; {
			case validateUserOp[callSelector(x)]:
				x.Output = c.account
			case validatePaymaster[callSelector(x)]:
				x.Error, x.Output = reverted, errorOf(words)
			}
		}
		r, err := Analyze(fx.EntryPoint, chain, EncodeHandleOps(ops, b.Beneficiary), &fx.Receipt, &fx.Trace)
		if err != nil {
			t.Fatal(err)
		}
		for i, o := range r.Ops {
			if o.Reason != c.want {
				t.Errorf("operation %d of %d, account %s, output %.10s: %q, want %q", i, c.ops, c.account, c.output, o.Reason, c.want)
			}
		}
	}
}

// Block 98419 with a second operation. The account of the first one, or the postOp
// of its paymaster, reverts as an EntryPoint does and names the other.
func TestIndexOfContract(t *testing.T) {
	fx := load(t, "98419")
	b, err := DecodeHandleOps(fx.Input)
	if err != nil {
		t.Fatal(err)
	}
	second := b.Ops[0]
	second.Sender = precompile(0x1234)
	named := errFailedOp + at(1) + at(64) + encoded("Account frozen")
	call := eth.Call{Type: "CALL", From: fx.EntryPoint, To: b.Ops[0].Sender, Error: "execution reverted", Output: named}
	itself := call
	itself.To = fx.EntryPoint
	cut := call
	cut.Output = named[:2+2*68]
	wrapped := failedWith("AA23 reverted", "Account frozen")
	for name, c := range map[string]struct {
		call   eth.Call
		output string
		index  int
		first  string // reason of the first operation
		second string
	}{
		"handed on":                {call, named, -1, "", ""},
		"cut by the tracer":        {cut, named, -1, "", ""},
		"of the EntryPoint":        {eth.Call{}, named, 1, "", "Account frozen"},
		"of its call of itself":    {itself, named, 1, "", "Account frozen"},
		"in the EntryPoint's code": {call, wrapped, 0, "AA23 reverted: Account frozen", ""},
	} {
		trace := &eth.Call{To: fx.EntryPoint, Error: "execution reverted", Output: c.output, Calls: []eth.Call{c.call}}
		r, err := Analyze(fx.EntryPoint, chain, EncodeHandleOps([]Op{b.Ops[0], second}, b.Beneficiary), &eth.Receipt{}, trace)
		if err != nil {
			t.Fatal(err)
		}
		if r.FailedOp != c.index || r.Ops[0].Reason != c.first || r.Ops[1].Reason != c.second {
			t.Errorf("%s: index %d, %q and %q", name, r.FailedOp, r.Ops[0].Reason, r.Ops[1].Reason)
		}
	}
}

// Block 180482 with the answer of an EntryPoint that charges more than the prefund
// and takes the call back.
func TestFeeAbovePrefund(t *testing.T) {
	fx := load(t, "180482")
	walk(&fx.Trace, func(c *eth.Call) bool {
		if c.From == fx.EntryPoint && c.To == fx.EntryPoint {
			c.Error, c.Output, c.Calls = "execution reverted", "0xdeadaa51"+strings.Repeat("0", 56), []eth.Call{{}}
		}
		return true
	})
	r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
	if err != nil {
		t.Fatal(err)
	}
	if why := ReasonOf(r.Ops[0].Outcome, r.Ops[0].Reason); why.Label != "Fee above the prefund" {
		t.Errorf("got %+v", why)
	}
}

func TestFirstError(t *testing.T) {
	const reverted = "execution reverted"
	const invalid = "invalid opcode: INVALID"
	starved := []eth.Call{{Calls: []eth.Call{{Error: OutOfGas}}, Error: reverted, Output: "0x"}}
	unpaid := load(t, "155450").Trace.Calls[1] // an account that sends more than it has
	unpaid.Output = "0x"                       // and says nothing about it
	for _, c := range []struct {
		want string
		call eth.Call
	}{
		{reverted, eth.Call{Error: reverted, Output: "0x"}},
		{OutOfGas, eth.Call{Error: reverted, Output: "0x", Calls: starved}},
		{noBalance, unpaid},
		{"panic 0x11", eth.Call{Error: reverted, Output: errPanic + zeroWord[2:64] + "11", Calls: starved}},
		{invalid, eth.Call{Error: invalid, Calls: starved}},
		// Caught, and followed by another call.
		{reverted, eth.Call{Error: reverted, Calls: append(starved, eth.Call{})}},
	} {
		if got := firstError(&eth.Call{Calls: []eth.Call{c.call}}); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

// The account runs behind a proxy, whose code makes the calls in its name.
func TestFailedCall(t *testing.T) {
	const reverted = "execution reverted"
	account, other := precompile(0x1111), precompile(0x2222)
	batch := func(n int) Op {
		words := []any{32, n}
		for i := range n {
			words = append(words, 32*n+96*i+32*i)
		}
		for range n {
			words = append(words, other, 0, 96, 0)
		}
		return Op{Sender: account, CallData: calldata(Selector("executeBatch((address,uint256,bytes)[])"), words...)}
	}
	made := func(to string, failures ...string) eth.Call {
		c := eth.Call{Type: "DELEGATECALL", From: account, To: precompile(0x3333)}
		for _, failure := range failures {
			inner := []eth.Call{{Type: "CALL", From: to, To: account, Error: reverted, Calls: []eth.Call{{Type: "CALL", From: account, To: other, Error: reverted}}}}
			c.Calls = append(c.Calls, eth.Call{Type: "CALL", From: account, To: to, Error: failure, Calls: inner})
		}
		return c
	}
	for name, c := range map[string]struct {
		op   Op
		call eth.Call
		want int
	}{
		"the first of two":     {batch(2), made(other, reverted), 1},
		"the second":           {batch(2), made(other, "", OutOfGas), 2},
		"none of them":         {batch(2), made(other, "", ""), 0},
		"none was made":        {batch(2), made(other), 0},
		"a call alone":         {batch(1), made(other, reverted), 0},
		"more than were asked": {batch(2), made(other, "", "", reverted), 0},
		"another one":          {batch(2), made(account, reverted), 0},
	} {
		if got := failedCall(&eth.Call{Calls: []eth.Call{{Type: "CALL", To: account, Calls: []eth.Call{c.call}}}}, c.op); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// Block 89522 creates its account: the EntryPoint has another contract call the
// factory, which creates it.
func TestNoFactory(t *testing.T) {
	for name, c := range map[string]struct {
		change func(factory, create *eth.Call)
		want   bool // NoFactory
	}{
		"as recorded":             {func(_, _ *eth.Call) {}, false},
		"factory not called":      {func(f, _ *eth.Call) { f.To = precompile(0x1234) }, true},
		"factory refused":         {func(f, _ *eth.Call) { f.Error = "execution reverted" }, true},
		"factory's code borrowed": {func(f, _ *eth.Call) { f.Type = "DELEGATECALL" }, true},
		"another account made":    {func(_, c *eth.Call) { c.To = precompile(0x1234) }, true},
		"account only called":     {func(_, c *eth.Call) { c.Type = "CALL" }, true},
		"creation failed":         {func(_, c *eth.Call) { c.Error = "out of gas" }, true},
	} {
		fx := load(t, "89522")
		factory := &fx.Trace.Calls[0].Calls[0]
		create := &factory.Calls[0]
		factory.Type, create.Type = "CALL", "CREATE2" // not in the recording
		c.change(factory, create)
		r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
		if err != nil || r.Ops[0].NoFactory != c.want || r.Ops[0].Unproven {
			t.Errorf("%s: %+v, %v", name, r.Ops[0].NoFactory, err)
		}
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
