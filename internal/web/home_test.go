package web

import (
	"context"
	"encoding/json"
	"html/template"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

const (
	hashBased1 = "0x23b23b34babd152fb4af9e4e83ebd1bbc62b02e5"
	hashBased2 = "0x8a7f64a8f3a9d78b06f1359bf1bc43504ffb4ad9"
	unnamed    = "0x5afec0756e47697c6eae592debf44c4e67b0fd0a"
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

func TestSchemeCosts(t *testing.T) {
	schemes := []store.Scheme{{Ops: 60}, {Name: aa.MLDSA44, Ops: 40, Median: 900, Gas: 36_000, Share: 90, Low: 2420, High: 3040}, {Name: aa.LMS, Ops: 9, Median: 100, Low: 2508, High: 2508},
		{Name: aa.WOTS, Ops: 7, Median: 300}, {Name: aa.SPHINCS, Ops: 3, Median: 400}, {Name: "New", Ops: 1, Median: 999}}
	ecdsa := testCost(hashBased1, 5, 30)
	ecdsa.ECDSA = true
	sizes := []store.Size{size(2465, testCost("", 90, 800)), size(89, testCost("", 4, 70)), size(65, ecdsa)}
	names := func(rows []schemeCost) string {
		var all []string
		for _, r := range rows {
			all = append(all, r.Name)
		}
		return strings.Join(all, " ")
	}
	rows := schemeCosts(schemes, sizes)
	if got := names(rows); got != "ML-DSA-44 SPHINCS+ WOTS LMS ECDSA" {
		t.Fatalf("got %s", got)
	}
	if want := (schemeCost{aa.MLDSA44, "2,420 to 3,040", "/operations?outcome=included&scheme=ML-DSA-44", "90.0%", 40, 900, drawBar(900, 900, "v1")}); rows[0] != want {
		t.Errorf("got %+v, want %+v", rows[0], want)
	}
	if want := (schemeCost{"ECDSA", "65", "/operations?outcome=included&size=65", "1.0%", 5, 30, drawBar(30, 900, "v1")}); rows[4] != want {
		t.Errorf("got %+v, want %+v", rows[4], want)
	}
	if rows[1].Href != "/operations?outcome=included&scheme=SPHINCS%2B" {
		t.Errorf("link %s", rows[1].Href)
	}
	sizes[2].ECDSA = false
	if got := names(schemeCosts(schemes[:3], sizes)); got != "ML-DSA-44 LMS Other" {
		t.Errorf("got %s", got)
	}
	if got := schemeCosts(nil, nil); len(got) != 0 {
		t.Errorf("got %+v", got)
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
		{aa.SPHINCS, unnamed, `href="/operations?scheme=SPHINCS%2b" data-tip="Checked by ` + unnamed},
		{"", mldsa, "MLDSA44<wbr>Verifier"},
	} {
		if got := string(signedWith(c.scheme, store.Op{Verifier: c.verifier})); !strings.Contains(got, c.want) || strings.Contains(got, "ECDSA") {
			t.Errorf("got %q, want %q in it", got, c.want)
		}
	}
	both := store.Op{Scheme: aa.MLDSA44, Verifier: mldsa, ValidationCalls: []aa.CallStat{{To: "0x01", Name: "ecrecover"}}}
	if got := plain(signature(both)); got != "0 ML-DSA-44 + ECDSA" {
		t.Errorf("got %q", got)
	}
}

func TestKind(t *testing.T) {
	ecrecover := []aa.CallStat{{To: "0x01", Name: "ecrecover"}}
	for want, o := range map[string]store.Op{
		"Post-quantum": {Scheme: aa.MLDSA44, SignatureBytes: 2485, ValidationCalls: ecrecover},
		"ECDSA":        {SignatureBytes: 65, ValidationCalls: ecrecover},
		"Signature":    {SignatureBytes: 2485, ValidationCalls: ecrecover},
	} {
		if got := kind(o); got != want {
			t.Errorf("got %q, want %q", got, want)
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
		{Raw: "AA23 reverted: account: no", Outcomes: reverted, Ops: 1},
		{Raw: "execution reverted", Outcomes: failed, Ops: 3},
		{Raw: "out of gas", Outcomes: failed, Ops: 2},
	})
	want := []struct {
		label string
		ops   int
		href  string
	}{
		{"AA25 Invalid nonce", 9, "/operations?reason=AA25+invalid+account+nonce"},
		{"AA23 Prefund failed", 7, "/operations?reason=AA23+reverted%3A+account%3A+prefund+failed"},
		{"AA23 Validation reverted", 5, "/reasons"},
		{"Call reverted", 3, "/operations?reason=execution+reverted"},
		{"Out of gas", 2, "/operations?reason=out+of+gas"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows", len(rows))
	}
	if m := rows[2].Meaning; m != "The account's validation reverted" {
		t.Errorf("messages of accounts are explained as %q", m)
	}
	if name := reasonLabel(rows[1].Raw, nil); name != rows[1].Label {
		t.Errorf("the lists call %q %q", rows[1].Label, name)
	}
	for i, w := range want {
		if r := rows[i]; r.Label != w.label || r.Ops != w.ops || r.Href != w.href {
			t.Errorf("row %d: %q %d %s", i, r.Label, r.Ops, r.Href)
		}
	}
}

// Nobody makes the front page heavy with a signature that has no room there.
func TestLatestSignatures(t *testing.T) {
	ctx, db := context.Background(), openTest(t)
	for i, size := range []int{2420, 65, drawnBytes} {
		op := aa.OpResult{Op: aa.Op{Sender: someone, Nonce: big.NewInt(int64(i)), Signature: make([]byte, size)}, Outcome: aa.Success}
		if err := db.Save(ctx, []store.Block{{Number: uint64(i), Bundles: []store.Bundle{{
			TxHash: strconv.Itoa(i), EntryPoint: bundle.EntryPoint, GasPrice: new(big.Int), Receipt: json.RawMessage("null"),
			Result: &aa.Result{Success: true, FailedOp: -1, Ops: []aa.OpResult{op}},
		}}}}); err != nil {
			t.Fatal(err)
		}
	}
	ops, err := db.List(ctx, store.Filter{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&server{db: db}).latestSignatures(ctx, ops, nil)
	if err != nil || len(got) != 2 || got[0].SignatureBytes != 2420 || got[1].SignatureBytes != 65 {
		t.Errorf("%d signatures, %v: %+v", len(got), err, got)
	}
}

func TestTotals(t *testing.T) {
	v := store.Overview{Ops: 40, Accounts: 9, PostQuantum: 30, Days: make([]store.DayFigures, store.Days)}
	v.Days[store.Days-1] = store.DayFigures{Ops: 10, Accounts: 3, PostQuantum: 5}
	all := totals(v)
	for i, want := range [][]string{
		{"40 operations\n+10 that day", "30 operations\n+0 that day", `"Last 7 days: 30; 30; 30; 30; 30; 30; 40"`},
		{"6 accounts\n+0 that day"},
		{"0 sponsored operations"},
		{"30 post-quantum operations\n+5 that day"},
	} {
		for _, w := range want {
			if !strings.Contains(string(all[i].Trend), w) {
				t.Errorf("no %q in %s", w, all[i].Trend)
			}
		}
	}
	if all[3].Note != "75.0% of all" {
		t.Errorf("share: %s", all[3].Note)
	}
}

func TestKeyOf(t *testing.T) {
	checked := func(verifier, selector string) store.Cost {
		return store.Cost{Verifier: verifier, Latest: store.Op{ValidationCalls: []aa.CallStat{{To: "0x01"}, {To: verifier, Selector: selector}}}}
	}
	inCall, stored := checked(unnamed, "0x2f0853a3"), checked(mldsa, "0x5ade6633")
	for i, c := range []struct {
		parts []store.Cost
		want  string
	}{
		{[]store.Cost{inCall}, "call"},
		{[]store.Cost{stored, stored}, "stored"},
		{[]store.Cost{inCall, stored}, ""},
		{[]store.Cost{{Scheme: aa.LMS}}, "stored"},
		{[]store.Cost{checked(unnamed, aa.VerifyHash)}, "call"},
		{[]store.Cost{checked(hashBased1, "0x971604c6")}, ""},
	} {
		if got := keyOf(c.parts...); got != c.want {
			t.Errorf("%d: got %q, want %q", i, got, c.want)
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

func TestOwnWords(t *testing.T) {
	for _, c := range [][3]string{
		{aa.Failed, "Visit example.org", ""}, {aa.Failed, "AA23 reverted: Visit example.org", ""}, {aa.Failed, "out of gas", "out of gas"}, {aa.Failed, "execution reverted", "execution reverted"},
		{aa.Reverted, "Visit example.org", ""}, {aa.Reverted, "AA23 reverted: Visit example.org", "AA23"}, {aa.Reverted, "AA23 reverted: account: prefund failed", "AA23 reverted: account: prefund failed"}, {aa.Reverted, "EntryPoint: invalid nonce", "EntryPoint: invalid nonce"}, {aa.Success, "", ""}, {aa.Failed, "", ""},
	} {
		if got := ownWords(store.Op{Outcome: c[0], Reason: c[1]}); got != c[2] {
			t.Errorf("%s %q: %q", c[0], c[1], got)
		}
	}
}
