package store

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

// places writes the transactions of a list, without "0x".
func places(ops []Op) string {
	s := ""
	for _, o := range ops {
		s += o.TxHash[2:]
	}
	return s
}

// Several bundles in one block stand in the order of the chain, not of their
// hashes, in every list and from page to page.
func TestBlockOrder(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	a := testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65}
	db.insert(t, a, a, a, a, a, a, a, a)
	// Block 5 has five bundles: 4, whose place is not known, 6 at 0, 3 with three
	// operations at 9, and 2 and 5 at the same place.
	for _, q := range []string{
		`update bundles set block_number = 5 where tx_hash in ('0x2', '0x3', '0x4', '0x5', '0x6')`,
		`update bundles set receipt = '{"transactionIndex": "0x0"}' where tx_hash = '0x6'`,
		`update bundles set receipt = '{"transactionIndex": "0x9"}' where tx_hash = '0x3'`,
		`update bundles set receipt = '{"transactionIndex": "0x1f"}' where tx_hash in ('0x2', '0x5')`,
		`insert into ops (tx_hash, op_index, sender, nonce, outcome, signature_bytes, userop, standard)
			select '0x3', i, 'a', i, 'reverted', 65, '{}', true from generate_series(1, 2) i`,
		`update ops set hash = '0xdd' where tx_hash in ('0x2', '0x5', '0x6')`,
		`insert into meta values ('next', '9')`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	const want = "7523336410"
	list := func(f Filter, limit int) []Op {
		t.Helper()
		ops, err := db.List(ctx, f, limit)
		if err != nil {
			t.Fatal(err)
		}
		return ops
	}
	all := list(Filter{Sender: "a"}, 100)
	if places(all) != want {
		t.Fatalf("got %s, want %s", places(all), want)
	}
	for _, f := range []Filter{{}, {Sender: "a"}, {EntryPoint: "e"}, {Size: "65"}} {
		for page := 1; page <= len(all); page++ {
			var got []Op
			for f.Before = ""; ; f.Before = got[len(got)-1].Cursor() {
				ops := list(f, page)
				if n, err := db.Count(ctx, f); err != nil || n.Of("") != len(all)-len(got) {
					t.Errorf("%+v: %d are left, %v", f, n.Of(""), err)
				}
				if len(ops) == 0 {
					break
				}
				got = append(got, ops...)
			}
			if !reflect.DeepEqual(got, all) {
				t.Errorf("pages of %d: %s", page, places(got))
			}
		}
	}
	for i, o := range all {
		r, err := db.Related(ctx, o)
		if err != nil || r.Position != len(all)-i || (r.Newer == nil) != (i == 0) || (r.Older == nil) != (i == len(all)-1) ||
			r.Newer != nil && !reflect.DeepEqual(*r.Newer, all[i-1]) || r.Older != nil && !reflect.DeepEqual(*r.Older, all[i+1]) {
			t.Errorf("%s.%d: %+v, %v", o.TxHash, o.Index, r, err)
		}
	}
	// Bundles that were in block 5 until a reorg. One of them is in block 7 now.
	for _, before := range []string{"5.0x55.0", "5.0x7.0"} {
		if ops := list(Filter{Before: before}, 100); places(ops) != want[1:] {
			t.Errorf("after %s, which is gone: %s", before, places(ops))
		}
	}
	if ops, err := db.Marks(ctx, Filter{}, db.now().AddDate(0, 0, -1), 100); err != nil || places(ops) != want {
		t.Errorf("marks: %s, %v", places(ops), err)
	}
	if o, err := db.First(ctx, Filter{Block: "5"}); err != nil || o.TxHash != "0x4" {
		t.Errorf("first: %+v, %v", o, err)
	}
	if ops, err := db.Near(ctx, 1); err != nil || places(ops) != "333640" {
		t.Errorf("near: %s, %v", places(ops), err)
	}
	if rows, _, err := db.BlockRows(ctx, 0, 2); err != nil || len(rows) != 2 || rows[1].TxHash != "0x5" {
		t.Errorf("block rows: %+v, %v", rows, err)
	}
	if ops, err := db.OpsByHash(ctx, "0xdd"); err != nil || places(ops) != "625" {
		t.Errorf("by hash: %s, %v", places(ops), err)
	}
	if s, err := db.Status(ctx); err != nil || s.LastOp != "0x7.0" {
		t.Errorf("status: %+v, %v", s, err)
	}
}

// The schema can be applied to a database of the version before, with data in
// it, and again while somebody reads.
func TestSchemaAgain(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t, testOp{}, testOp{}, testOp{}, testOp{})
	for _, q := range []string{
		`alter table bundles drop column tx_index`,
		`drop table approvals`,
		`update bundles set receipt = '{"transactionIndex": "0x1f"}' where tx_hash = '0x1'`,
		`update bundles set receipt = '{"transactionIndex": null}' where tx_hash = '0x2'`,
		`update bundles set receipt = '{}' where tx_hash = '0x3'`,
		schema,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(ctx)
	if _, err := reader.Exec(ctx, `select from bundles`); err != nil {
		t.Fatal(err)
	}
	soon, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if _, err := db.pool.Exec(soon, schema); err != nil {
		t.Fatal(err)
	}
	var got []int
	if err := db.pool.QueryRow(ctx, `select array_agg(tx_index order by tx_hash) from bundles`).Scan(&got); err != nil || !slices.Equal(got, []int{0, 31, 0, 0}) {
		t.Errorf("places %v, %v", got, err)
	}
	if err := db.AddApproval(ctx, Nonce{"a", "0"}, 1, db.now()); err != nil {
		t.Error(err)
	}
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
