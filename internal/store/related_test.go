package store

import (
	"cmp"
	"context"
	"strconv"
	"testing"
)

// places writes the transactions of a list, without "0x".
func places(ops []Op) string {
	s := ""
	for _, o := range ops {
		s += o.TxHash[2:]
	}
	return s
}

// The median is of one verifier: another may cost five times as much.
func TestSizeMedian(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	o := testOp{entryPoint: "e", sender: "a", outcome: "success", size: 2485}
	var ops []testOp
	for _, o.gas = range []int{10, 50, 52, 54, 7, 90} {
		ops = append(ops, o)
	}
	ops[5].size = 2420
	db.insert(t, ops...)
	if _, err := db.pool.Exec(ctx, `update ops set verifier = case when tx_hash = '0x0' then 'v' else 'w' end where tx_hash <> '0x4'`); err != nil {
		t.Fatal(err)
	}
	for tx, want := range map[string][2]int64{"0x0": {10, 1}, "0x2": {52, 3}, "0x4": {7, 1}} {
		found, err := db.OpAt(ctx, tx, 0)
		if err != nil || len(found) != 1 {
			t.Fatalf("%s: %+v, %v", tx, found, err)
		}
		r, err := db.Related(ctx, found[0])
		if err != nil || r.SizeMedian != want[0] || r.SizeOps != int(want[1]) {
			t.Errorf("%s: %d of %d, %v, want %v", tx, r.SizeMedian, r.SizeOps, err, want)
		}
		if n, err := db.Count(ctx, Filter{Size: "2485", Verifier: cmp.Or(found[0].Verifier, None)}); err != nil || n.Of(Included) != r.SizeOps {
			t.Errorf("%s: the list has %d, the page says %d, %v", tx, n.Of(Included), r.SizeOps, err)
		}
	}
}

func TestRelated(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	a := testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65, gas: 40}
	created, reverted, other, elsewhere := a, a, a, a
	created.factory = "m"
	reverted.outcome = "reverted"
	other.sender, other.gas = "b", 61
	elsewhere.entryPoint, elsewhere.outcome = "f", "reverted"
	db.insert(t, created, a, a, reverted, a, a, a, elsewhere, other)
	for _, q := range []string{
		// Key 1 in all: 2^64 and the sequence. Operation 3 came with a used one.
		`update ops set nonce = 18446744073709551616 + op_index + right(tx_hash, 1)::int`,
		`update ops set nonce = 18446744073709551616 + 1, reason = 'AA25 invalid account nonce' where tx_hash = '0x3'`,
		`update ops set verifier = 'v' where tx_hash = '0x1'`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	at := func(tx string) Related {
		t.Helper()
		ops, err := db.OpAt(ctx, tx, 0)
		if err != nil || len(ops) != 1 {
			t.Fatalf("%s: %+v, %v", tx, ops, err)
		}
		r, err := db.Related(ctx, ops[0])
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		tx, neighbours string
		position       int
	}{{"0x0", "43210", 1}, {"0x1", "43210", 2}, {"0x3", "54321", 4}, {"0x7", "76543", 8}, {"0x8", "8", 1}} {
		if r := at(c.tx); r.Position != c.position || places(r.Neighbours) != c.neighbours {
			t.Errorf("%s: %d of %d, %s", c.tx, r.Position, r.Total, places(r.Neighbours))
		}
	}
	r := at("0x3")
	if r.Newer.TxHash != "0x4" || r.Older.TxHash != "0x2" || r.Total != 8 || r.SizeMedian != 40 || r.SizeOps != 6 {
		t.Errorf("beside: %+v", r)
	}
	if r.NonceUsed == nil || r.NonceUsed.TxHash != "0x1" || r.LastNonce != "2" || r.Created == nil || r.Created.TxHash != "0x0" ||
		!r.VerifierElsewhere || r.Alike != 0 {
		t.Errorf("used nonce: %+v", r)
	}
	if r := at("0x1"); r.SizeMedian != 40 || r.SizeOps != 1 {
		t.Errorf("another verifier with this size: %+v", r)
	}
	if r := at("0x7"); r.LastNonce != "" || r.NonceUsed != nil {
		t.Errorf("other EntryPoint: %+v", r)
	}
	if r := at("0x4"); r.Created != nil || r.VerifierElsewhere {
		t.Errorf("success: %+v", r)
	}

	if _, err := db.pool.Exec(ctx, `insert into blocks values (3, 'h', now()), (4, 'i', now()), (9, 'j', now())`); err != nil {
		t.Fatal(err)
	}
	if b, err := db.Block(ctx, 4); err != nil || b.Time.IsZero() || b.Before.IsZero() {
		t.Errorf("block: %+v, %v", b, err)
	}
	if b, err := db.Block(ctx, 2); err != nil || b.Time.IsZero() || !b.Before.IsZero() {
		t.Errorf("old block with an operation: %+v, %v", b, err)
	}
	if b, err := db.Block(ctx, 100); err != nil || b != (BlockInfo{}) {
		t.Errorf("unknown block: %+v, %v", b, err)
	}
	for number, want := range map[int64]string{4: "765321", 0: "654321", 1: "654320", 100: "876543"} {
		if ops, err := db.Near(ctx, number); err != nil || places(ops) != want {
			t.Errorf("near %d: %s, %v, want %s", number, places(ops), err, want)
		}
	}
	if _, err := db.pool.Exec(ctx, `update ops set validation_gas = null where tx_hash = '0x5'`); err != nil {
		t.Fatal(err)
	}
	if sizes, err := db.Sizes(ctx, Filter{Block: "5"}); err != nil || len(sizes) != 1 || sizes[0].Median != 0 || sizes[0].Gas != 0 {
		t.Errorf("validation not measured: %+v, %v", sizes, err)
	}
	for _, c := range []struct {
		before int64
		want   string
		older  int
	}{{0, "876", 6}, {6, "543", 3}, {2, "10", 0}, {1, "0", 0}} {
		rows, older, err := db.BlockRows(ctx, c.before, 3)
		got := ""
		for _, r := range rows {
			f := Filter{Block: strconv.FormatInt(r.Number, 10)}
			ops, err := db.List(ctx, f, 100)
			if err != nil {
				t.Fatal(err)
			}
			got += places(ops[:1])
			sum := BlockRow{Number: ops[0].Block, Time: ops[0].Time, TxHash: ops[0].TxHash, Index: int(ops[0].Index), Hash: ops[0].Hash, Bundler: ops[0].Bundler}
			bundles, bundlers := map[string]bool{}, map[string]bool{}
			for _, o := range ops {
				bundles[o.TxHash], bundlers[o.Bundler] = true, true
				sum.ValidationGas += min(o.ValidationGas, TxGas)
				sum.GasUsed += min(o.GasUsed, TxGas)
			}
			sum.Bundles, sum.Bundlers = len(bundles), len(bundlers)
			if sum.Counts, err = db.Count(ctx, f); err != nil || r != sum {
				t.Errorf("block row %+v, want %+v, %v", r, sum, err)
			}
		}
		if err != nil || got != c.want || older != c.older {
			t.Errorf("block rows before %d: %s, %d, %v", c.before, got, older, err)
		}
	}
}
