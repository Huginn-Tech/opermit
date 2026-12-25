package store

import (
	"context"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
)

func TestFilter(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65, gas: 40, cost: 1, hoursAgo: 50},
		testOp{entryPoint: "e", sender: "a", paymaster: "p", outcome: "failed", size: 65, gas: 50, cost: 1},
		testOp{entryPoint: "e", sender: "b", paymaster: "p", outcome: "reverted", size: 2420},
		testOp{entryPoint: "f", sender: "b", factory: "m", outcome: "success", size: 2420, gas: 70},
		testOp{entryPoint: "f", sender: "c", outcome: "not_executed", size: 0},
		testOp{entryPoint: "g", sender: "d", outcome: "success", size: 1},
	)
	for _, q := range []string{
		`update ops set gas_used = 9 where tx_hash in ('0x0', '0x1', '0x5')`,
		`update ops set reason = 'AA25 invalid account nonce' where tx_hash = '0x2'`,
		`update ops set verifier = 'v', scheme = 'ML-DSA-44', validation_calls = '[{"to": "v", "count": 1, "gas": 5}]' where tx_hash = '0x3'`,
		`update ops set call = '{"kind": "call", "to": ["t"], "selector": "0xa9059cbb"}' where tx_hash = '0x1'`,
		`update ops set call = '{"kind": "batch", "to": ["s", "t"], "count": 2}' where tx_hash = '0x3'`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	day := db.now().UTC().Format("2006-01-02")
	for _, c := range []struct {
		name string
		f    Filter
		want string // the last digits of the transactions, newest first
	}{
		{"all", Filter{}, "543210"},
		{"sender", Filter{Sender: "a"}, "10"},
		{"EntryPoint", Filter{EntryPoint: "f"}, "43"},
		{"paymaster", Filter{Paymaster: "p"}, "21"},
		{"factory", Filter{Factory: "m"}, "3"},
		{"outcome", Filter{Outcome: aa.Failed}, "1"},
		{"included", Filter{Outcome: Included}, "5310"},
		{"paid by the account", Filter{Payer: PaidByAccount}, "0"},
		{"paid by the paymaster", Filter{Payer: PaidByPaymaster}, "1"},
		{"not charged", Filter{Payer: NotCharged}, "52"},
		{"payer unknown", Filter{Payer: PayerUnknown}, "43"},
		{"reason", Filter{Reason: "AA25 invalid account nonce"}, "2"},
		{"failed without a reason", Filter{Reason: None}, "1"},
		{"size", Filter{Size: "2420"}, "32"},
		{"size 0", Filter{Size: "0"}, "4"},
		{"verifier", Filter{Verifier: "v"}, "3"},
		{"no verifier", Filter{Verifier: None}, "54210"},
		{"scheme", Filter{Scheme: aa.MLDSA44}, "3"},
		{"any scheme", Filter{Scheme: AnyScheme}, "3"},
		{"target", Filter{Target: "t"}, "31"},
		{"target in a batch", Filter{Target: "s"}, "3"},
		{"function", Filter{Call: "0xa9059cbb"}, "1"},
		{"called in validation", Filter{ValidationCall: "v"}, "3"},
		{"block", Filter{Block: "2"}, "2"},
		{"day", Filter{Day: day}, "54321"},
		{"before", Filter{Before: "2.0x2.0"}, "10"},
		{"two conditions", Filter{Sender: "b", Outcome: Included}, "3"},
	} {
		ops, err := db.List(ctx, c.f, 10)
		got := ""
		for _, o := range ops {
			got += o.TxHash[2:]
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v, want %q", c.name, got, err, c.want)
		}
		if n, err := db.Count(ctx, c.f); err != nil || n.Of(c.f.Outcome) != len(c.want) {
			t.Errorf("%s: counted %+v, %v, want %d", c.name, n, err, len(c.want))
		}
		// The rules of Payer in Go and in SQL are the same.
		for _, o := range ops {
			if c.f.Payer != "" && o.Payer() != c.f.Payer {
				t.Errorf("%s: %s is paid by %s", c.name, o.TxHash, o.Payer())
			}
		}
	}
	if o, err := db.First(ctx, Filter{EntryPoint: "f"}); err != nil || o == nil || o.TxHash != "0x3" {
		t.Errorf("first: %+v, %v", o, err)
	}
	if o, err := db.First(ctx, Filter{Sender: "nobody"}); err != nil || o != nil {
		t.Errorf("first of nothing: %+v, %v", o, err)
	}
	if ops, err := db.Marks(ctx, Filter{Sender: "a"}, db.now().AddDate(0, 0, -14), 10); err != nil || len(ops) != 2 || ops[0].ValidationGas != 50 {
		t.Errorf("marks: %+v, %v", ops, err)
	}
}
