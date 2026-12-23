package web

import (
	"html/template"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

const (
	hashBased1 = "0x23b23b34babd152fb4af9e4e83ebd1bbc62b02e5"
	hashBased2 = "0x8a7f64a8f3a9d78b06f1359bf1bc43504ffb4ad9"
	unnamed    = "0x40df7e23f0ff67f6819169c1e77e61bd4541e117"
	mldsa      = "0xdc1ccdcebaff06356563a85489f329dda01be18c"
)

func testCost(verifier string, ops int, median int64) store.Cost {
	return store.Cost{Verifier: verifier, Ops: ops, Median: median, Low: median, High: median, Gas: float64(median) * float64(ops), Share: 1}
}

func size(bytes int, parts ...store.Cost) store.Size {
	s := store.Size{Bytes: bytes, Parts: parts}
	if len(parts) == 1 {
		s.Cost = parts[0]
		return s
	}
	for _, p := range parts {
		s.Ops += p.Ops
		s.Median = max(s.Median, p.Median)
	}
	return s
}

func TestCheckers(t *testing.T) {
	own := testCost("", 3, 9)
	own.OwnCode = true
	for _, c := range []struct {
		parts []store.Cost
		text  string
	}{
		{[]store.Cost{testCost(hashBased1, 2, 1), testCost(hashBased2, 1, 1)}, "2 verifiers"},
		{[]store.Cost{testCost(hashBased1, 2, 1), testCost(unnamed, 1, 1)}, "2 verifiers"},
		{[]store.Cost{testCost(hashBased1, 2, 1), own}, "1 verifier, account code"},
		{[]store.Cost{testCost(hashBased1, 2, 1), testCost("", 1, 1)}, "1 verifier, others"},
	} {
		if text, _ := checkers(c.parts); text != c.text {
			t.Errorf("got %q, want %q", text, c.text)
		}
	}
}

func TestCostRows(t *testing.T) {
	rows := costRows([]store.Size{
		size(2912, testCost(mldsa, 28, 1_283_593)),
		size(65, testCost("", 9, 300), testCost(hashBased1, 5, 100)),
	})
	want := []struct {
		bytes int
		part  bool
		href  string
	}{
		{2912, false, "/operations?outcome=included&size=2912"},
		{65, false, "/operations?outcome=included&size=65"},
		{65, true, "/operations?outcome=included&size=65&verifier=none"},
		{65, true, "/operations?outcome=included&size=65&verifier=" + hashBased1},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows", len(rows))
	}
	for i, w := range want {
		if r := rows[i]; r.Bytes != w.bytes || r.Part != w.part || r.Href != w.href {
			t.Errorf("row %d: %d %v %s", i, r.Bytes, r.Part, r.Href)
		}
	}
}

func TestPrecompiles(t *testing.T) {
	called := store.Op{ValidationCalls: []aa.CallStat{{To: mldsa}}}
	hash := []store.Precompile{{Name: "sha256", Least: 388, Most: 568}}
	wots := template.HTML(`<a class="lk" href="/operations?scheme=WOTS">WOTS</a>`)
	for _, c := range []struct {
		cost store.Cost
		want template.HTML
	}{
		{store.Cost{}, ""},
		{store.Cost{Scheme: aa.WOTS}, wots},
		{store.Cost{Latest: called}, "No precompiles"},
		{store.Cost{Latest: called, Scheme: aa.WOTS}, wots + ", no precompiles"},
		{store.Cost{Latest: called, Precompiles: hash}, `<span class="mono">sha256</span>, 388 to 568 calls`},
	} {
		if got := precompiles(c.cost); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestSignedWith(t *testing.T) {
	for _, c := range []struct{ scheme, verifier, want string }{
		{aa.LMS, "", `href="/operations?scheme=LMS" data-tip="Checked by the account&#39;s own code">LMS</a>`},
		{aa.MLDSA44, mldsa, ">ML-DSA-44</a>"},
		{"", mldsa, "MLDSA44Verifier"},
	} {
		if got := string(signedWith(c.scheme, store.Op{Verifier: c.verifier})); !strings.Contains(got, c.want) {
			t.Errorf("got %q, want %q in it", got, c.want)
		}
	}
}

func TestKnownReasons(t *testing.T) {
	failed, reverted, both := []string{aa.Failed}, []string{aa.Reverted}, []string{aa.Failed, aa.Reverted}
	rows := knownReasons([]store.Failure{
		{Raw: "Visit example.org", Outcomes: reverted, Ops: 300},
		{Raw: "Visit example.org", Outcomes: failed, Ops: 200},
		{Raw: "AA23 reverted: Visit example.org", Outcomes: failed, Ops: 100},
		{Raw: "AA99 Visit example.org", Outcomes: reverted, Ops: 90},
		{Raw: "AA25 invalid account nonce", Outcomes: both, Ops: 9},
		{Raw: "AA23 reverted: account: prefund failed", Outcomes: reverted, Ops: 7},
		{Raw: "AA23 reverted: Visit example.org", Outcomes: reverted, Ops: 4},
		{Raw: "execution reverted", Outcomes: failed, Ops: 3},
		{Raw: "out of gas", Outcomes: failed, Ops: 2},
	})
	want := []struct {
		label string
		ops   int
		href  string
	}{
		{"AA23 Validation reverted", 11, "/reasons"},
		{"AA25 Invalid nonce", 9, "/operations?reason=AA25+invalid+account+nonce"},
		{"Call reverted", 3, "/operations?reason=execution+reverted"},
		{"Out of gas", 2, "/operations?reason=out+of+gas"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows", len(rows))
	}
	for i, w := range want {
		if r := rows[i]; r.Label != w.label || r.Ops != w.ops || r.Href != w.href {
			t.Errorf("row %d: %q %d %s", i, r.Label, r.Ops, r.Href)
		}
	}
}

func TestMostUsed(t *testing.T) {
	var sizes []store.Size
	for i := range 7 {
		sizes = append(sizes, size(100+i, testCost(unnamed, i+1, int64(1000-i))))
	}
	rows := mostUsed(sizes, []written{{Op: store.Op{SignatureBytes: 104}}})
	if len(rows) != 5 || rows[0].Bytes != 102 || rows[4].Bytes != 106 {
		t.Fatalf("got %v", rows)
	}
	for _, r := range rows {
		if r.Drawn != (r.Bytes == 104) {
			t.Errorf("%d bytes: drawn %v", r.Bytes, r.Drawn)
		}
	}
}

func TestPercentOfRow(t *testing.T) {
	for share, want := range map[float64]string{0.04: "<0.1%", 0.05: "0.1%", 12.34: "12.3%"} {
		c := testCost("", 1, 10)
		c.Share = share
		if got := newSizeRow(65, c, "").Percent; got != want {
			t.Errorf("%v: got %s, want %s", share, got, want)
		}
	}
	if got := newSizeRow(65, store.Cost{Ops: 1}, "").Percent; got != "–" {
		t.Errorf("not measured: got %s", got)
	}
}

func TestPickExamples(t *testing.T) {
	now := time.Now()
	ops := []store.Op{
		{TxHash: "0x3", Outcome: aa.Reverted, Sender: "0xa", Time: now},
		{TxHash: "0x2", Outcome: aa.Success, Hash: "0xh", Sender: "0xb", GasUsed: 1, Paymaster: "0xp", Time: now},
		{TxHash: "0x1", Outcome: aa.Failed, Hash: "0xi", Sender: "0xc", Time: now},
	}
	d := &homeData{}
	d.pickExamples(ops)
	want := []example{{"Failed operation", "/tx/0x1/0"}, {"Sponsored operation", "/tx/0x2/0"}, {"Account", "/address/0xb"}, {"Bundle", "/tx/0x2"}}
	if len(d.Examples) != len(want) {
		t.Fatalf("got %v", d.Examples)
	}
	for i := range want {
		if d.Examples[i] != want[i] {
			t.Errorf("got %v, want %v", d.Examples[i], want[i])
		}
	}
	if (&homeData{}).pickExamples(nil); d.receipt != "0xh" {
		t.Errorf("receipt of %q", d.receipt)
	}
}
