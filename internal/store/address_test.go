package store

import (
	"context"
	"reflect"
	"testing"
)

func TestAddress(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "e", sender: "a", factory: "m", outcome: "success", size: 65, gas: 10, cost: 5, hoursAgo: 24 * 20},
		testOp{entryPoint: "e", sender: "a", paymaster: "p", outcome: "failed", size: 65, gas: 30, cost: 7, hoursAgo: 0},
		testOp{entryPoint: "f", sender: "a", outcome: "reverted", size: 65, gas: 900, hoursAgo: 0},
		testOp{entryPoint: "e", sender: "b", outcome: "success", size: 65, gas: 50, cost: 2, hoursAgo: 0},
	)
	if _, err := db.pool.Exec(ctx, `update ops set gas_used = 1 where outcome <> 'reverted'`); err != nil {
		t.Fatal(err)
	}
	for hash, call := range map[string]string{
		"0x0": `{"kind": "send", "value": "0", "to": ["x"]}`,
		"0x1": `{"kind": "batch", "to": ["x", "y", "a"]}`,
		"0x2": `{"kind": "call", "selector": "0xa9059cbb", "to": ["x"]}`,
	} {
		if _, err := db.pool.Exec(ctx, `update ops set call = $2 where tx_hash = $1`, hash, call); err != nil {
			t.Fatal(err)
		}
	}

	v, err := db.Address(ctx, Filter{Sender: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Accounts != 1 || v.Created != 1 || v.ValidationGas != 20 || v.Fees != "5" || v.FeeOps != 1 || v.Sponsored != "7" || v.SponsoredOps != 1 {
		t.Errorf("figures: %+v", v)
	}
	if len(v.Days) != 1 || v.Days[0].Ops != 2 || v.Days[0].Failed != 1 || v.Days[0].Reverted != 1 {
		t.Errorf("days: %+v", v.Days)
	}
	for key, want := range map[string]Common{
		"entrypoint": {[]Shared{{"e", "0.7", 2}, {"f", "0.7", 1}}, 2},
		"factory":    {[]Shared{{"m", "", 1}}, 1},
		"target":     {[]Shared{{"x", "", 3}, {"y", "", 1}}, 2},
		"self":       {[]Shared{{"a", "", 1}}, 1},
	} {
		if got := v.Common[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", key, got, want)
		}
	}
	functions := map[string]int{}
	for _, s := range v.Common["function"].Top {
		functions[s.Value] = s.Ops
	}
	if !reflect.DeepEqual(functions, map[string]int{"empty": 1, "batch": 1, "0xa9059cbb": 1}) {
		t.Errorf("functions: %v", functions)
	}

	// However many operations name it and revert, what its own share comes first.
	other := testOp{entryPoint: "f", sender: "b", factory: "n", paymaster: "q", outcome: "reverted", size: 65}
	db.insert(t, other, other)
	of, err := db.Address(ctx, Filter{Sender: "b"})
	if err != nil || of.Common["entrypoint"].Top[0].Value != "e" || of.Common["paymaster"].Top[0].Ops != 2 || of.Common["factory"].All != 0 {
		t.Errorf("named by others: %+v, %v", of, err)
	}

	if none, err := db.Address(ctx, Filter{Sender: "nobody"}); err != nil || none.Accounts != 0 || none.Fees != "0" || len(none.Common) != 0 {
		t.Errorf("nobody: %+v, %v", none, err)
	}
}
