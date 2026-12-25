package web

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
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
		{"new account", func(o *store.Op) { o.Factory = "0x03" }, "Account validation 40, 30, 3, Paymaster validation 5, Account creation, call and overhead 35, Pre-verification 20, Gas used 100"},
		{"reverted", func(o *store.Op) { o.Outcome, o.GasUsed = aa.Reverted, 0 }, "Account validation 40/100, 30, 3, Paymaster validation 5"},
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
		{"another one failed", func() store.Op { o := reverted("AA25 invalid account nonce"); o.Index = 1; return o }(), store.Related{}, []string{`href="/tx/0xaa/0"`, "Operation 1</a> of this bundle caused the revert."}},
	} {
		p := opOf(c.op, map[string]string{"callGasLimit": "0x32"})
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
}

// A signature that needs a second one beside it names both.
func TestChecked(t *testing.T) {
	const verifier = "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	for _, c := range []struct {
		op         store.Op
		precompile string
		want       string
	}{
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "ecrecover", `">ML-DSA-44</a> with ECDSA</span>`},
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "p256verify", `">ML-DSA-44</a> with ECDSA</span>`},
		{store.Op{Scheme: aa.MLDSA44, Verifier: verifier}, "", `scheme=ML-DSA-44">ML-DSA-44</a>, </span>`},
		{store.Op{Scheme: aa.WOTS, Verifier: someone}, "ecrecover", `">WOTS</a> with ECDSA</span>`},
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

// The preview of a link says what the page does, and nothing before the block
// is final.
func TestDescription(t *testing.T) {
	const router, paymaster, verifier = "0xb425a4454917be86c8799daa4101afa53a5fd237", "0xfb18d10d985d634d2a539144eab7348ed030843e", "0xdc1ccdcebaff06356563a85489f329dda01be18c"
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
		"Reverted: AA25 Invalid nonce. No call, signature of 65 bytes. Operation 1 of this bundle caused the revert. Bundle reverted. State changes were rolled back. The bundler paid the transaction fee.": {
			Outcome: aa.Reverted, Reason: "AA25 invalid account nonce", Call: none, Factory: router, Index: 1, BundleOps: 2, SignatureBytes: 65},
		"Reverted: Another operation failed. No call, signature of 65 bytes. Operation 1 of this bundle caused the revert. Bundle reverted. State changes were rolled back. The bundler paid the transaction fee.": {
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

func TestGasShare(t *testing.T) {
	for used, want := range map[int64]string{0: "0.0%", 216: "<0.1%", 500: "0.1%", 250_000: "25.0%"} {
		if got := (gasRow{Used: used, Of: 1_000_000}).Share(); got != want {
			t.Errorf("%d: %s, want %s", used, got, want)
		}
	}
}
