package store

import (
	"context"
	"reflect"
	"testing"
)

func TestSearch(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "0xe1", sender: "0xab01", paymaster: "0xab77", outcome: "success", size: 65},
		testOp{entryPoint: "0xe1", sender: "0xab02", factory: "0xf1", outcome: "success", size: 65},
		testOp{entryPoint: "0xe1", sender: "0xac", outcome: "failed", size: 2912})
	if _, err := db.pool.Exec(ctx, `
		update ops set hash = '0xab' || tx_hash, verifier = case sender when '0xab02' then '0xabff' end, reason = case outcome when 'failed' then 'out of gas' end,
			call = case sender when '0xac' then '{"kind": "own", "selector": "0x12345678"}'::jsonb end`); err != nil {
		t.Fatal(err)
	}
	ops, err := db.Starting(ctx, "0xab0x1")
	if err != nil || len(ops) != 1 || ops[0].Sender != "0xab02" {
		t.Errorf("got %+v, %v", ops, err)
	}
	for start, want := range map[string][]Named{
		"0xab": {{"paymaster", "0xab77"}, {"verifier", "0xabff"}, {"account", "0xab01"}},
		"0xe":  {{"entrypoint", "0xe1"}},
		"0x2":  {{"transaction", "0x2"}},
		"0xf2": {},
	} {
		if got, err := db.StartingNames(ctx, start); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v", start, got, err)
		}
	}
	want := []Term{{"size", "65", 2}, {"call", "0x12345678", 1}, {"reason", "out of gas", 1}, {"size", "2912", 1}}
	if got, err := db.Terms(ctx); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v", got, err)
	}
}
