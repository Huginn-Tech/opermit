package web

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func opOf(o store.Op, fields map[string]string) opPage {
	o.UserOp, _ = json.Marshal(fields)
	return opPage{Op: o, Fields: fields}
}

func drawn(t *testing.T, s *server, name string, data any) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.render(rec, httptest.NewRequest("GET", "/op/", nil), 200, name, page{Data: data, Status: store.Status{Head: 9, Finalized: 5, Time: time.Now()}})
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// Every field that a contract, an account or a bundler writes, on every page.
func TestDetailsAreEscaped(t *testing.T) {
	const evil = `"><script>x</script>`
	s, _ := newServer(t, accept)
	s.handler()
	a := "0x" + strings.Repeat("ab", 20)
	for _, outcome := range []string{aa.Success, aa.Failed, aa.Reverted, aa.NotExecuted} {
		o := store.Op{Outcome: outcome, Hash: evil, TxHash: evil, Reason: evil, Sender: evil, Paymaster: evil, Factory: evil, Bundler: evil, Beneficiary: evil,
			EntryPoint: a, Version: evil, Nonce: evil, GasUsed: 9, GasCost: evil, GasPrice: evil, ValidationGas: 3, SignatureBytes: 300, Block: 7, BlockHash: evil,
			BundleReason: evil, Verifier: evil, Scheme: evil, ValidationCalls: []aa.CallStat{{To: a, Name: evil}, {To: evil, Selector: evil}}}
		p := opOf(o, map[string]string{"callData": evil, "signature": evil, "callGasLimit": evil, "sender": evil})
		p.Related = store.Related{Position: 1, Total: 2, Newer: &o, Older: &o, Neighbours: []store.Op{o}, Alike: 2, NonceUsed: &o, Created: &o, LastNonce: evil}
		p.Attempts = []store.Op{o, o}
		p.Moved = transfers{[]transfer{{store.Transfer{Token: evil, From: evil, To: evil, Value: evil}, bundle.TokenInfo{Symbol: evil}}, {Transfer: store.Transfer{TokenID: evil}}}, 2}
		group := groupOf([]store.Op{o})
		for name, html := range map[string]string{
			"op": drawn(t, s, "op", p), "tx": drawn(t, s, "tx", txPage{Op: o, group: group}), "block": drawn(t, s, "block", blockPage{group: group, Number: 7, Hash: evil}),
		} {
			if strings.Contains(html, "<script>x") {
				t.Errorf("%s of an operation with outcome %s has markup from the chain", name, outcome)
			}
		}
	}
}

func TestGasRows(t *testing.T) {
	fields := map[string]string{"verificationGasLimit": "0x64", "preVerificationGas": "0x14", "callGasLimit": "0x1e", "paymasterVerificationGasLimit": "0x10000000000000000"}
	base := store.Op{Outcome: aa.Success, Version: "0.7", GasUsed: 100, ValidationGas: 40, PaymasterValidationGas: 5,
		ValidationCalls: []aa.CallStat{{To: "0x01", Gas: 3}, {To: "0x02", Gas: 30}}}
	for _, c := range []struct {
		name   string
		change func(*store.Op)
		want   string
	}{
		{"0.7", func(*store.Op) {}, "Account validation 40/100, 30, 3, Paymaster validation 5, Call and overhead 35, Pre-verification 20, Gas used 100"},
		{"0.6 has one limit for several phases", func(o *store.Op) { o.Version = "0.6" }, "Account validation 40, 30, 3, Paymaster validation 5, Call and overhead 35, Pre-verification 20, Gas used 100"},
		{"new account", func(o *store.Op) { o.Factory = "0x03" }, "Account validation 40, 30, 3, Paymaster validation 5, Creation, call and overhead 35, Pre-verification 20, Gas used 100"},
		{"reverted", func(o *store.Op) { o.Outcome, o.GasUsed = aa.Reverted, 0 }, "Account validation 40/100, 30, 3, Paymaster validation 5"},
		{"on the canonical EntryPoint", func(o *store.Op) { o.EntryPoint = bundle.EntryPoint }, "Account validation 40/100, 30, 3, Paymaster validation 5, Call and overhead 35 with 10%, Pre-verification 20, Gas used 100"},
		{"out of gas there", func(o *store.Op) {
			o.EntryPoint, o.Outcome, o.Reason = bundle.EntryPoint, aa.Failed, aa.OutOfGas
		}, "Account validation 40/100, 30, 3, Paymaster validation 5, Call and overhead 35, Pre-verification 20, Gas used 100"},
		{"less than its parts", func(o *store.Op) { o.GasUsed = 50 }, "Account validation 40/100, 30, 3, Paymaster validation 5, Gas used 50"},
		{"not measured", func(o *store.Op) { o.ValidationGas, o.PaymasterValidationGas = 0, 0 }, "Gas used 100"},
	} {
		o := base
		c.change(&o)
		var got []string
		for _, g := range opOf(o, fields).GasRows() {
			row := strings.TrimSpace(g.Name + " " + num(g.Used))
			if g.Limit > 0 {
				row += "/" + num(g.Limit)
			}
			if strings.Contains(g.Tip, "10% of the unused call gas") {
				row += " with 10%"
			}
			got = append(got, row)
		}
		if strings.Join(got, ", ") != c.want {
			t.Errorf("%s: %s", c.name, strings.Join(got, ", "))
		}
	}
}

func TestWhatHappened(t *testing.T) {
	const hash = "0x1111111111111111111111111111111111111111111111111111111111111111"
	at := func(number int64, hash string) *store.Op { return &store.Op{Block: number, Hash: hash, TxHash: hash} }
	reverted := func(reason string) store.Op {
		return store.Op{Outcome: aa.Reverted, Hash: hash, TxHash: "0xaa", Reason: reason, Block: 50, Nonce: "7"}
	}
	for _, c := range []struct {
		name    string
		op      store.Op
		related store.Related
		want    []string
	}{
		{"the paymaster pays", store.Op{Outcome: aa.Failed, Reason: "no", GasCost: "5", Paymaster: "0x01"}, store.Related{}, []string{"The call reverted.", "The paymaster paid the fee."}},
		{"the account pays", store.Op{Outcome: aa.Failed, Reason: "no", GasCost: "5"}, store.Related{}, []string{"The account paid the fee."}},
		{"out of gas", store.Op{Outcome: aa.Failed, Reason: "out of gas", GasCost: "5", GasUsed: 90, ValidationGas: 20}, store.Related{}, []string{"The call used up its gas limit of 50."}},
		{"nonce used", reverted("AA25 invalid account nonce"), store.Related{NonceUsed: at(40, "0x22")}, []string{"Nonce 7 was used by", "/block/40", "The bundler paid the transaction fee."}},
		{"nonce used by itself", reverted("AA25 invalid account nonce"), store.Related{NonceUsed: at(40, hash)}, []string{"This operation was included in block"}},
		{"nonce ahead", reverted("AA25 invalid account nonce"), store.Related{LastNonce: "3"}, []string{"Last included nonce before this block: 3."}},
		{"included later", reverted("AA25 invalid account nonce"), store.Related{NonceUsed: at(60, hash)}, []string{"This operation was included later, in block"}},
		{"account exists", reverted("AA10 sender already constructed"), store.Related{Created: at(30, "0x33")}, []string{"The account was created in block"}},
		{"no prefund", reverted("AA21 didn't pay prefund"), store.Related{}, []string{"The account did not cover the operation's highest fee of 0.00125 QMS."}},
		{"no prefund, says the account", reverted("AA23 reverted: account: prefund failed"), store.Related{}, []string{"The account did not cover the operation's highest fee of 0.00125 QMS."}},
		{"empty paymaster", reverted("AA31 paymaster deposit too low"), store.Related{}, []string{"The paymaster's deposit did not cover the operation's highest fee of 0.00125 QMS."}},
		{"another one failed", func() store.Op { o := reverted("AA25 invalid account nonce"); o.Index = 1; return o }(), store.Related{}, []string{`href="/tx/0xaa/0"`, "Operation 1</a> of this bundle caused the revert."}},
	} {
		p := opOf(c.op, map[string]string{"callGasLimit": "0x32", "verificationGasLimit": "0x4b", "maxFeePerGas": "0x9184e72a000"})
		p.Related = c.related
		var said []string
		for _, s := range slices.Concat(p.Meaning(), p.Followed()) {
			said = append(said, string(s))
		}
		for _, want := range c.want {
			if text := strings.Join(said, " "); !strings.Contains(text, want) {
				t.Errorf("%s: %s", c.name, text)
			}
		}
	}

	batch := opOf(store.Op{Outcome: aa.Failed, Reason: "no", GasCost: "5"}, map[string]string{"callData": eth.Hex(batchOf(asked{To: kUSDT}, asked{To: router}))})
	if said := fmt.Sprint(batch.Meaning()); said != "[The call reverted. None of the calls had any effect. The account paid the fee.]" {
		t.Errorf("a batch: %s", said)
	}
}

// A signature that needs a second one beside it names both.
func TestChecked(t *testing.T) {
	const verifier = "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	for _, c := range []struct {
		op         store.Op
		precompile string
		want       string
	}{
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "ecrecover", `">ML-DSA-44</a> <span class="also">+ ECDSA</span></span>`},
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "p256verify", `">ML-DSA-44</a> <span class="also">+ ECDSA</span></span>`},
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "", `scheme=ML-DSA-44">ML-DSA-44</a>, </span>`},
		{store.Op{Scheme: aa.WOTS, Verifier: someone}, "ecrecover", `">WOTS</a> <span class="also">+ ECDSA</span></span>`},
		{store.Op{Scheme: aa.WOTS}, "ecrecover", `scheme=WOTS">WOTS</a>, </span>account code`},
		{store.Op{Scheme: "SPHINCS+"}, "", `scheme=SPHINCS%2B">SPHINCS+</a>`},
		{store.Op{Outcome: aa.Success, Sender: someone}, "ecrecover", accountCode},
	} {
		if c.precompile != "" {
			c.op.ValidationCalls = []aa.CallStat{{To: "0x0000000000000000000000000000000000000001", Name: c.precompile}}
		}
		if got := string(opPage{Op: c.op}.Checked()); !strings.Contains(got, c.want) {
			t.Errorf("%s with %q: %s, want %s", c.op.Scheme, c.precompile, got, c.want)
		}
	}
}

func TestSimulated(t *testing.T) {
	for _, c := range []struct {
		op   store.Op
		want bool
	}{
		{store.Op{Hash: "0x1", EntryPoint: bundle.EntryPoint, Outcome: aa.Failed}, true},
		{store.Op{Hash: "0x1", EntryPoint: bundle.EntryPoint, Outcome: aa.Reverted}, true},
		{store.Op{Hash: "0x1", EntryPoint: bundle.EntryPoint, Outcome: aa.Success}, false},
		{store.Op{Hash: "0x1", EntryPoint: "0x2", Version: "0.7", Outcome: aa.Failed}, false},
		{store.Op{EntryPoint: bundle.EntryPoint, Outcome: aa.Reverted}, false},
	} {
		if got := (opPage{Op: c.op}).Simulated(); got != c.want {
			t.Errorf("%+v: %v", c.op, got)
		}
	}
}

func TestGroup(t *testing.T) {
	g := groupOf([]store.Op{
		{Sender: "a", TxHash: "1", Outcome: aa.Success, GasUsed: 5, GasCost: "7", ValidationGas: 1 << 40},
		{Sender: "a", TxHash: "1", Outcome: aa.Failed, GasUsed: 5, GasCost: "8", ValidationGas: 4},
		{Sender: "b", TxHash: "2", Outcome: aa.Reverted, GasCost: "9"},
	})
	if many := groupOf(make([]store.Op, 330)); many.Total != 330 || len(many.Ops) != maxDrawn {
		t.Errorf("%d of %d operations are drawn", len(many.Ops), many.Total)
	}
	if g.Total != 3 || g.Accounts != 2 || g.Bundles != 2 || g.Failed != 1 || g.Reverted != 1 || g.Charged != 2 || g.Fees != "15" || g.Gas != 1<<24+4 {
		t.Errorf("%+v", g)
	}
}

func TestMessage(t *testing.T) {
	for _, c := range []struct{ to, data, want string }{
		{identity, "Signed with an ML-DSA-44 key", "Signed with an ML-DSA-44 key"},
		{someone, "Signed with an ML-DSA-44 key", ""},
		{identity, "", ""},
		{identity, "one\ntwo", ""},
		{identity, "turned \u202eround", ""},
		{identity, "\xa9\x05\x9c\xbb", ""},
		{identity, strings.Repeat("a", 101), ""},
	} {
		if got := (asked{To: c.to, Data: []byte(c.data)}).Message(); got != c.want {
			t.Errorf("%q to %s: %q", c.data, c.to, got)
		}
	}
	for selector, message := range map[string]bool{"0x5369676e": true, "0xdeadbeef": false} {
		list := string(call(store.Op{Sender: someone, Call: &aa.Call{Kind: "call", To: []string{identity}, Selector: selector}}, ""))
		if strings.Contains(list, "Message") != message || strings.Contains(list, selector) == message {
			t.Error(list)
		}
	}
	var line strings.Builder
	if err := parts.ExecuteTemplate(&line, "request", asked{To: identity, Value: "5000000000000000000", Data: []byte("hello")}); err != nil || !strings.Contains(line.String(), "5 QMS") {
		t.Error(line.String(), err)
	}
}

const (
	kUSDT = "0x5ca17ea8209c1c3c391e2a9f190d91e37f56f47c"
	kUSDC = "0x5c903c36e3fa2620c3ac55da38a9e794a5acab67"
	wqms  = "0x9aa510295ac664a3d5a3182a3efe959de2b12c34"
)

// calling is a call of a function with numbers and addresses in its arguments.
func calling(function string, words ...any) []byte {
	data := eth.Bytes(aa.Selector(function))
	for _, w := range words {
		n, _ := new(big.Int).SetString(fmt.Sprint(w), 0)
		data = append(data, n.FillBytes(make([]byte, 32))...)
	}
	return data
}

// batchOf is the call data of an account that makes these calls.
func batchOf(calls ...asked) []byte {
	heads, bodies := []any{32, len(calls)}, []byte(nil)
	for _, c := range calls {
		heads = append(heads, 32*len(calls)+len(bodies))
		bodies = append(bodies, calling("", c.To, 0, 96, len(c.Data))[4:]...)
		bodies = append(append(bodies, c.Data...), make([]byte, -len(c.Data)&31)...)
	}
	return append(calling("executeBatch((address,uint256,bytes)[])", heads...), bodies...)
}

func TestAsks(t *testing.T) {
	const transferred, approved, withdrawn, paidOut = "transfer(address,uint256)", "approve(address,uint256)", "withdraw(uint256)", "withdrawTo(address,uint256)"
	const all = "9973176020564126668"
	exact := `<span data-tip="9.973176020564126668">9.973176</span> kUSDT`
	to := ` <span class="dim">to</span> `
	least := ` <span class="dim">for at least</span> `
	other := "0x" + strings.Repeat("ab", 20)
	unnamed := `<span class="adr" data-tip="` + other + `"><span class="mono">0xabab…abab</span></span>`
	p := opPage{Op: store.Op{Sender: someone, EntryPoint: bundle.EntryPoint}}
	for name, c := range map[string]struct {
		to   string
		data []byte
		want string
	}{
		"transfer":           {kUSDT, calling(transferred, other, all), exact + to + unnamed},
		"transfer to itself": {kUSDT, calling(transferred, someone, all), exact + to + "itself"},
		"six decimals":       {"0xf2b80bc57f5e42d491840f9961c151d346768f37", calling(transferred, someone, 1234567891), "1,234.567891 USDT" + to + "itself"},
		"nothing":            {kUSDT, calling(transferred, someone, 0), "0 kUSDT" + to + "itself"},
		"the smallest unit":  {kUSDT, calling(transferred, someone, 1), `<span data-tip="0.000000000000000001">&lt;0.000001</span> kUSDT` + to + "itself"},
		"nearly everything":  {kUSDT, calling(transferred, someone, maxUint256[:77]+"4"), "1.157e59</span> kUSDT" + to + "itself"},
		"approve":            {kUSDT, calling(approved, router, all), exact + ` <span class="dim">for</span> <span class="adr" data-tip="` + router + `"><span>Uniswap<wbr>V2<wbr>Router02</span></span>`},
		"approve everything": {kUSDT, calling(approved, other, maxUint256), `<span data-tip="2^256 - 1">Maximum</span> kUSDT <span class="dim">for</span> ` + unnamed},
		"withdraw":           {wqms, calling(withdrawn, 100000000000000), "0.0001 WQMS"},
		"withdraw a deposit": {bundle.EntryPoint, calling(paidOut, someone, 1000000000000000000), "1 QMS" + to + "itself"},
		"swap":               {router, calling(swapForTokens, all, 5, 160, someone, 9, 2, kUSDT, wqms), exact + least + `<span data-tip="0.000000000000000005">&lt;0.000001</span> WQMS`},
		"swap over others":   {router, calling(swapForTokens, all, 0, 160, someone, 9, 3, kUSDT, other, kUSDC), exact + least + "0 kUSDC"},
		"swap for QMS":       {router, calling(swapForQMS, all, 2000000000000000000, 160, someone, 9, 2, kUSDT, other), exact + least + "2 QMS"},

		"unknown token":            {other, calling(transferred, someone, all), ""},
		"approve an unknown token": {other, calling(approved, router, maxUint256), ""},
		"withdraw from another":    {other, calling(withdrawn, 5), ""},
		"withdrawTo of another":    {other, calling(paidOut, someone, 5), ""},
		"swap of an unknown token": {router, calling(swapForTokens, all, 5, 160, someone, 9, 2, other, kUSDC), ""},
		"swap for an unknown one":  {router, calling(swapForTokens, all, 5, 160, someone, 9, 2, kUSDT, other), exact},
		"path of one":              {router, calling(swapForTokens, all, 5, 160, someone, 9, 1, kUSDT), exact},
		"path of one, for QMS":     {router, calling(swapForQMS, all, 5, 160, someone, 9, 1, kUSDT), exact},
		"path of none":             {router, calling(swapForTokens, all, 5, 160, someone, 9, 0), ""},
		"path too long":            {router, calling(swapForTokens, append([]any{all, 5, 160, someone, 9, 40}, slices.Repeat([]any{kUSDT}, 40)...)...), exact},
		"path outside":             {router, calling(swapForTokens, all, 5, 9999, someone, 9, 2, kUSDT, kUSDC), ""},
		"cut off":                  {kUSDT, calling(transferred, someone, all)[:67], ""},
		"no arguments":             {kUSDT, calling(transferred), ""},
		"dirty address":            {kUSDT, calling(transferred, "0x01"+other[2:], all), ""},
		"another function":         {kUSDT, calling("transferFrom(address,address,uint256)", someone, other, all), ""},
		"unknown function":         {kUSDT, calling("nobodyKnows(uint256)", 5), ""},
		"no data":                  {kUSDT, nil, ""},
	} {
		got := string(p.Asks(asked{To: c.to, Data: c.data}))
		if got != c.want && !(name == "nearly everything" && strings.HasSuffix(got, ">"+c.want)) {
			t.Errorf("%s:\ngot  %s\nwant %s", name, got, c.want)
		}
	}

	// Each call has its own amount, and /simulate none.
	data := eth.Hex(batchOf(asked{To: kUSDT, Data: calling(approved, router, all)}, asked{To: other, Data: calling(transferred, someone, 7)},
		asked{To: router, Data: calling(swapForTokens, all, 5000000000000000000, 160, someone, 9, 2, kUSDT, kUSDC)}))
	s, _ := newServer(t, accept)
	s.handler()
	page := drawn(t, s, "op", opOf(store.Op{Sender: someone, EntryPoint: bundle.EntryPoint, Outcome: aa.Failed}, map[string]string{"callData": data}))
	if n := strings.Count(page, `<span class="asks">`); n != 2 || !strings.Contains(page, `<span class="asks">`+exact+least+"5 kUSDC</span></p>") {
		t.Errorf("%d amounts in %s", n, page)
	}
	h, _ := simulateServer(t, refusedAnswer)
	if page := submit(h, url.Values{"op": {`{"sender":"` + someone + `","callData":"` + data + `"}`}}); !strings.Contains(page, "swapExactTokensForTokens") || strings.Contains(page, "asks") {
		t.Error("the calls of a simulation have changed")
	}
}

// The data of a call has the names of the parameters, amounts with their symbols
// and the call at which a batch stopped.
func TestReads(t *testing.T) {
	const addLiquidity = "addLiquidityETH(address,uint256,uint256,uint256,address,uint256)"
	p := opPage{Op: store.Op{Sender: someone, EntryPoint: bundle.EntryPoint}}
	for _, c := range []struct {
		to   string
		data []byte
		want string
	}{
		{router, calling(swapForTokens, 2000000000000000000, 3000000000000000000, 160, someone, 1798617600, 2, kUSDT, kUSDC), "amountIn 2 kUSDT, amountOutMin 3 kUSDC, path , to , deadline 30 Dec 2026, 08:00:00 UTC"},
		{router, calling(swapForTokens, 5000000000000000000, 0, 160, someone, maxUint256, 2, someone, kUSDC), "amountIn , amountOutMin 0 kUSDC, path , to , deadline "},
		{router, calling(addLiquidity, kUSDT, 5000000000000000000, 0, 1000000000000000000, someone, 0), "token , amountTokenDesired 5 kUSDT, amountTokenMin 0 kUSDT, amountETHMin 1 QMS, to , deadline 1 Jan 1970, 00:00:00 UTC"},
		{kUSDT, calling("approve(address,uint256)", router, maxUint256), "spender , value "},
		{kUSDT, calling("set(uint256)", 5), " "},
	} {
		call := asked{To: c.to, Data: c.data}
		var got []string
		for i, a := range call.Args() {
			got = append(got, a.Name+" "+string(p.Reads(call, call.Args(), i)))
		}
		if strings.Join(got, ", ") != c.want {
			t.Errorf("got  %s\nwant %s", strings.Join(got, ", "), c.want)
		}
	}

	data := eth.Hex(batchOf(asked{To: kUSDT, Data: calling("approve(address,uint256)", router, 5)}, asked{To: router, Data: calling(swapForTokens, 5, 5, 160, someone, 9, 2, kUSDT, kUSDC)}))
	s, _ := newServer(t, accept)
	s.handler()
	page := drawn(t, s, "op", opOf(store.Op{Sender: someone, Outcome: aa.Failed, Call: &aa.Call{Kind: "batch", Count: 2, Failed: 2}}, map[string]string{"callData": data}))
	if strings.Count(page, `<span class="bad">Failed</span>`) != 2 || !strings.Contains(page, `<dt>Call 2</dt><dd><span class="bad">Failed</span></dd>`) ||
		!strings.Contains(page, `<span class="nth">2</span> <span class="mono" translate="no">swapExactTokensForTokens</span>`) || !strings.Contains(page, `<dt class="mono" translate="no" data-tip="uint256">amountOutMin</dt>`) {
		t.Errorf("the failed call is not marked in %s", page)
	}
}

// The preview of a link says what the page does, and nothing before the block
// is final.
func TestDescription(t *testing.T) {
	const paymaster, verifier = "0xfb18d10d985d634d2a539144eab7348ed030843e", "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	recover := []aa.CallStat{{To: "0x0000000000000000000000000000000000000001", Name: "ecrecover"}}
	none := &aa.Call{Kind: "none"}
	swap := &aa.Call{Kind: "batch", To: []string{router, someone}, Count: 3, Main: router, Selector: "0x38ed1739"}
	for want, o := range map[string]store.Op{
		"Success. swapExactTokensForTokens on UniswapV2Router02 +2 calls, ML-DSA-44 and ECDSA signature of 2,485 bytes, 1,241,109 validation gas, fee paid by SponsorPaymaster 843e.": {
			Outcome: aa.Success, Call: swap, Scheme: aa.MLDSA44, Verifier: verifier, ValidationCalls: recover, SignatureBytes: 2485, ValidationGas: 1241109, Paymaster: paymaster, GasUsed: 9, GasCost: "7"},
		"Success. Empty call to itself, account created, signature of 65 bytes.": {
			Outcome: aa.Success, Call: &aa.Call{Kind: "send", To: []string{someone}, Value: "0"}, Factory: router, ValidationCalls: recover, SignatureBytes: 65, GasUsed: 9, GasCost: "0"},
		"Failed: \"low\" <b>ratio. No call, WOTS signature of 1 byte, fee paid by the account.": {
			Outcome: aa.Failed, Reason: `Vault: "low" <b>ratio.`, Call: none, Scheme: aa.WOTS, SignatureBytes: 1, GasUsed: 9, GasCost: "7"},
		"Bundle reverted: AA25 Invalid nonce. No call, signature of 65 bytes. Operation 1 of this bundle caused the revert. State changes were rolled back. The bundler paid the transaction fee.": {
			Outcome: aa.Reverted, Reason: "AA25 invalid account nonce", Call: none, Factory: router, Index: 1, BundleOps: 2, SignatureBytes: 65},
		"Bundle reverted: Another operation failed. No call, signature of 65 bytes. Operation 1 of this bundle caused the revert. State changes were rolled back. The bundler paid the transaction fee.": {
			Outcome: aa.Reverted, Call: none, Index: 1, BundleOps: 2, SignatureBytes: 65},
		"Not executed. No call, signature of 0 bytes.": {Outcome: aa.NotExecuted, Call: none},
		"": {Outcome: aa.Success, Call: none, Block: 6},
	} {
		o.Sender = someone
		if got := (opPage{Op: o, finalized: 5}).Description(); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

// A shared link names the function that was called, and nothing a contract or an
// account has written.
func TestPreview(t *testing.T) {
	const evil = `"><script>x</script>`
	s, _ := newServer(t, accept)
	s.handler()
	for name, c := range map[string]struct {
		call  *aa.Call
		block int64
		want  string
	}{
		"one call":         {&aa.Call{Kind: "call", To: []string{kUSDT}, Selector: "0xa9059cbb"}, 5, "transfer 0x1111…1111 · Opermit"},
		"several calls":    {&aa.Call{Kind: "batch", To: []string{kUSDT, router}, Count: 2, Main: router, Selector: "0x38ed1739"}, 5, "swapExactTokensForTokens 0x1111…1111 · Opermit"},
		"own function":     {&aa.Call{Kind: "own", Selector: "0xb67c23c3"}, 5, "replaceKeys 0x1111…1111 · Opermit"},
		"an amount sent":   {&aa.Call{Kind: "send", To: []string{router}, Value: "5"}, 5, ""},
		"last one sends":   {&aa.Call{Kind: "batch", To: []string{kUSDT, router}, Count: 2, Value: "5"}, 5, ""},
		"unknown selector": {&aa.Call{Kind: "call", To: []string{router}, Selector: "0x12345678"}, 5, ""},
		"no call":          {&aa.Call{Kind: "none"}, 5, ""},
		"a message":        {&aa.Call{Kind: "call", To: []string{identity}, Selector: "0x5369676e"}, 5, ""},
		"call not known":   {nil, 5, ""},
		"not final":        {&aa.Call{Kind: "call", To: []string{kUSDT}, Selector: "0xa9059cbb"}, 6, ""},
		"markup":           {&aa.Call{Kind: "call", To: []string{evil}, Selector: evil}, 5, ""},
	} {
		p := opPage{Op: store.Op{Hash: "0x" + strings.Repeat("1", 64), Sender: someone, Block: c.block, Call: c.call}, finalized: 5}
		if got := p.Preview(); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	for want, p := range map[string]page{
		`<meta property="og:title" content="Operation 0x1 · Opermit">`:                 {Title: "Operation 0x1 · Opermit"},
		`<meta property="og:title" content="transfer 0x1 · Opermit">`:                  {Title: "Operation 0x1 · Opermit", Preview: "transfer 0x1 · Opermit"},
		`<meta property="og:title" content="&#34;&gt;&lt;script&gt;x&lt;/script&gt;">`: {Title: "a", Preview: evil},
	} {
		p.Data, p.Status = waitPage{Hash: "0x1"}, store.Status{Head: 9, Time: time.Now()}
		rec := httptest.NewRecorder()
		s.render(rec, httptest.NewRequest("GET", "/op/0x1", nil), 200, "pending", p)
		if body := rec.Body.String(); !strings.Contains(body, want) || !strings.Contains(body, "<title>"+p.Title+"</title>") {
			t.Errorf("no %s", want)
		}
	}
}

// A whole hash leads to the page of its kind, whichever address it was put
// into, in one step.
func TestHashes(t *testing.T) {
	ctx, db := context.Background(), openTest(t)
	hash := func(digit string) string { return "0x" + strings.Repeat(digit, 64) }
	tx, op, accepted, nobody := hash("a"), hash("b"), hash("c"), hash("d")
	if err := db.Save(ctx, []store.Block{{Number: 7, Time: time.Now(), Bundles: []store.Bundle{{
		TxHash: tx, EntryPoint: bundle.EntryPoint, GasPrice: new(big.Int), Receipt: json.RawMessage("null"),
		Result: &aa.Result{Success: true, FailedOp: -1, Ops: []aa.OpResult{{Op: aa.Op{Sender: someone, Nonce: new(big.Int)}, Hash: op, Outcome: aa.Success}}},
	}}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPoolOp(ctx, store.PoolOp{Hash: accepted, Sender: someone, Nonce: "1", UserOp: json.RawMessage("{}")}, ""); err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, rpcDB: db}
	h := s.handler()
	for path, want := range map[string]struct {
		to   string // or the page itself
		code int
		has  string
	}{
		"/op/" + op:       {"", 200, "Succeeded"},
		"/tx/" + op:       {"/op/" + op, 200, "Succeeded"},
		"/tx/" + tx:       {"", 200, "Bundle transaction"},
		"/op/" + tx:       {"/tx/" + tx, 200, "Bundle transaction"},
		"/op/" + accepted: {"", 200, "Pending"},
		"/tx/" + accepted: {"/op/" + accepted, 200, "Pending"},
		"/op/" + nobody:   {"", 404, `<a class="btn" href="/operations">All user operations</a>`},
		"/tx/" + nobody:   {"", 404, "No user operations with this hash"},

		"/op/0x" + strings.ToUpper(tx[2:]):           {"/tx/" + tx, 200, "Bundle transaction"},
		"/search?q=" + tx:                            {"/tx/" + tx, 200, "Bundle transaction"},
		"/search?q=" + accepted:                      {"/op/" + accepted, 200, "Pending"},
		"/search?q=" + nobody:                        {"/op/" + nobody, 404, "with this hash yet"},
		"/search?q=+" + strings.ToUpper(nobody[2:]):  {"/op/" + nobody, 404, "with this hash yet"},
		"/search?q=https://example.org/op/" + nobody: {"/op/" + nobody, 404, "with this hash yet"},
		"/search?part=matches&q=" + nobody:           {"", 200, "No match"},
		"/search?q=" + nobody[:65]:                   {"", 404, "No match"},
		"/search?q=" + nobody + "d":                  {"", 404, "No match"},
	} {
		got := get(h, path)
		if to := got.Header().Get("Location"); to != want.to || to != "" && (got.Code != 302 || got.Header().Get("Cache-Control") != "no-cache") {
			t.Errorf("%s: %d to %q, %v", path, got.Code, to, got.Header())
		}
		if want.to != "" {
			got = get(h, want.to)
		}
		if got.Code != want.code || !strings.Contains(got.Body.String(), want.has) {
			t.Errorf("%s ends at %d without %q", path, got.Code, want.has)
		}
	}
}

func TestGasShare(t *testing.T) {
	for used, want := range map[int64]string{0: "0.0%", 216: "<0.1%", 500: "0.1%", 250_000: "25.0%"} {
		if got := (gasRow{Used: used, Of: 1_000_000}).Share(); got != want {
			t.Errorf("%d: %s, want %s", used, got, want)
		}
	}
}
