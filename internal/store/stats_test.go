package store

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
)

func TestStats(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "e", sender: "a", factory: "m", outcome: "success", size: 65, gas: 10, cost: 5, hoursAgo: 24 * 20},
		testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65, gas: 40, cost: 5, hoursAgo: 1},
		testOp{entryPoint: "e", sender: "b", paymaster: "p", outcome: "failed", size: 65, gas: 21, cost: 7, hoursAgo: 1},
		testOp{entryPoint: "f", sender: "a", outcome: "success", size: 2420, gas: 129, cost: 5, hoursAgo: 0},
		testOp{entryPoint: "f", sender: "c", paymaster: "p", outcome: "reverted", size: 2420, gas: 900, hoursAgo: 0},
	)
	for _, q := range []string{
		`update ops set gas_used = 2 * validation_gas where outcome <> 'reverted'`,
		`update ops set validation_calls = '[{"to": "0x01", "name": "ecrecover", "count": 1, "gas": 3}]' where tx_hash in ('0x0', '0x1')`,
		`update ops set validation_calls = '[{"to": "0x01", "name": "ecrecover", "count": 4, "gas": 3}, {"to": "x", "count": 1, "gas": 3}]' where tx_hash = '0x2'`,
		`update ops set verifier = 'v', scheme = 'ML-DSA-44',
			validation_calls = '[{"to": "v", "count": 1, "gas": 100}, {"to": "key", "count": 1, "gas": 30}]' where tx_hash = '0x3'`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	v, err := db.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Ops != 5 || v.OpsToday != 4 || v.Accounts != 2 || v.AccountsToday != 2 || v.ByAccount != 3 || v.ByPaymaster != 1 || v.NotCharged != 1 || v.PostQuantum != 1 || Share(v.ValidationGas, v.GasUsed) != 50 {
		t.Errorf("overview: %+v", v)
	}
	inDays, first, postQuantum := 0, 0, 0
	for _, d := range v.Days {
		inDays += d.Ops
		first += d.Accounts
		postQuantum += d.PostQuantum
	}
	if len(v.Days) != Days || inDays != 4 || first != 1 || postQuantum != 1 {
		t.Errorf("%d days with %d operations, %d new accounts and %d post-quantum signatures", len(v.Days), inDays, first, postQuantum)
	}

	sizes, err := db.Sizes(ctx, Filter{})
	if err != nil || len(sizes) != 2 {
		t.Fatalf("sizes: %+v, %v", sizes, err)
	}
	if s := sizes[0]; s.Bytes != 2420 || s.Ops != 1 || s.Median != 129 || s.Verifier != "v" || s.Scheme != aa.MLDSA44 || s.Share != 64.5 || s.InVerifier != 100 || s.InAccount != 29 || s.ECDSA {
		t.Errorf("2,420 bytes: %+v", s)
	}
	s := sizes[1]
	if s.Ops != 3 || s.Accounts != 2 || !s.ECDSA || s.Low != 10 || s.Median != 21 || s.High != 40 || s.OwnCode ||
		s.InVerifier != 0 || s.InAccount != 0 || s.Latest.TxHash != "0x2" ||
		!reflect.DeepEqual(s.Precompiles, []Precompile{{"ecrecover", 1, 4}}) {
		t.Errorf("65 bytes: %+v", s)
	}
	if of, err := db.Sizes(ctx, Filter{EntryPoint: "e", Sender: "a"}); err != nil || len(of) != 1 || of[0].Median != 25 || !of[0].OwnCode || of[0].InAccount != 25 || of[0].Share != 100 {
		t.Errorf("sizes of an account: %+v, %v", of, err)
	}
	for _, calls := range []string{`'[{"to": "x", "count": 1, "gas": 3}]'`, `null`} {
		if _, err := db.pool.Exec(ctx, `update ops set validation_calls = `+calls+` where tx_hash = '0x0'`); err != nil {
			t.Fatal(err)
		}
		if of, err := db.Sizes(ctx, Filter{EntryPoint: "e"}); err != nil || len(of) != 1 || of[0].ECDSA {
			t.Errorf("not all are ECDSA, one has the calls %s: %+v, %v", calls, of, err)
		}
	}
	if none, err := db.Sizes(ctx, Filter{Sender: "nobody"}); err != nil || len(none) != 0 {
		t.Errorf("sizes of nobody: %+v, %v", none, err)
	}

	if got, err := db.Totals(ctx); err != nil || got != (Totals{Accounts: 2, Sizes: 2, Median: 31}) {
		t.Errorf("totals: %+v, %v", got, err)
	}
	if got, err := db.Schemes(ctx); err != nil || len(got) != 2 || got[0].Ops != 1 || got[1].Name != aa.MLDSA44 || got[1].Share != 64.5 || got[1].Low != 2420 || got[1].High != 2420 {
		t.Errorf("schemes: %+v, %v", got, err)
	}

	accounts, err := db.Rank(ctx, "account")
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts: %+v, %v", accounts, err)
	}
	a := accounts[0]
	if a.Address != "a" || a.Ops != 3 || a.Fees != "15" || a.Created != 1 || a.Latest.TxHash != "0x3" ||
		!reflect.DeepEqual(a.Sizes, []int{65, 2420}) || !reflect.DeepEqual(a.EntryPoints, []string{"e", "f"}) {
		t.Errorf("busiest account: %+v", a)
	}
	if p, err := db.Rank(ctx, "paymaster"); err != nil || len(p) != 1 || p[0].Ops != 2 || p[0].Fees != "7" || p[0].Median != 21 {
		t.Errorf("paymasters: %+v, %v", p, err)
	}

	reasons, err := db.Reasons(ctx)
	if err != nil || len(reasons) != 1 || reasons[0].Raw != "" || reasons[0].Ops != 2 || !reflect.DeepEqual(reasons[0].Outcomes, []string{"failed", "reverted"}) {
		t.Errorf("reasons: %+v, %v", reasons, err)
	}
	hours, err := db.Hours(ctx)
	var sum Hour
	for _, h := range hours {
		sum.Add(h)
	}
	if want := (Hour{Outcomes: Outcomes{Ops: 4, Failed: 1, Reverted: 1}, PostQuantum: 1}); err != nil || sum != want {
		t.Errorf("hours: %+v, %v", hours, err)
	}

	for _, set := range []string{`signature_bytes = 700`, `signature_bytes = 65, validation_calls = null`} { // long, checked by nothing
		if _, err := db.pool.Exec(ctx, `update ops set `+set+` where tx_hash = '0x1'`); err != nil {
			t.Fatal(err)
		}
		if hours, err = db.Hours(ctx); err != nil || !slices.ContainsFunc(hours, func(h Hour) bool { return h.Unnamed }) {
			t.Errorf("a signature without a known scheme, %s: %+v, %v", set, hours, err)
		}
	}

	// Reported gas does not bend the figures: one operation says it used a
	// thousand times what a transaction can, another less than its validation.
	db.insert(t,
		testOp{entryPoint: "x", sender: "x", outcome: "success", size: 1, gas: 16_777_216, cost: 1, hoursAgo: 0},
		testOp{entryPoint: "x", sender: "x", outcome: "success", size: 1, gas: 50_000_000, cost: 1, hoursAgo: 0})
	if _, err := db.pool.Exec(ctx, `update ops set gas_used = case tx_hash when '0x5' then 16777216000 else 1 end where sender = 'x'`); err != nil {
		t.Fatal(err)
	}
	bent, err := db.Overview(ctx)
	if err != nil || bent.ValidationGas != v.ValidationGas+16_777_216 || bent.GasUsed != v.GasUsed+16_777_216 {
		t.Errorf("reported gas: %+v, %v", bent, err)
	}
	// Nor does a reported fee.
	if _, err := db.pool.Exec(ctx, `update ops set gas_cost = 1e70 where tx_hash = '0x5'`); err != nil {
		t.Fatal(err)
	}
	const most = "167772160000000001" // a whole transaction at 10 gwei, and the other operation
	if p, err := db.Rank(ctx, "account"); err != nil || !slices.ContainsFunc(p, func(p Party) bool { return p.Address == "x" && p.Fees == most }) {
		t.Errorf("rank with a reported fee: %+v, %v", p, err)
	}
	if v, err := db.Address(ctx, Filter{Sender: "x"}); err != nil || v.Fees != most {
		t.Errorf("address with a reported fee: %s, %v", v.Fees, err)
	}
	if of, err := db.Sizes(ctx, Filter{Sender: "x"}); err != nil || of[0].Median != 16_777_216 || of[0].Gas != 2*16_777_216 {
		t.Errorf("sizes with reported gas: %+v, %v", of, err)
	}

	// The gas of a verifier is unknown when the list of calls ends before it.
	if _, err := db.pool.Exec(ctx, `update ops set verifier = 'v', validation_calls = case tx_hash
		when '0x5' then '[{"to": "v", "count": 1, "gas": 100}]' else '[{"to": "", "name": "Other calls", "count": 1, "gas": 400}]' end::jsonb where sender = 'x'`); err != nil {
		t.Fatal(err)
	}
	if of, err := db.Sizes(ctx, Filter{Sender: "x"}); err != nil || of[0].InVerifier != 0 || of[0].InAccount != 0 {
		t.Errorf("sizes with a verifier not in the list: %+v, %v", of, err)
	}
}
