package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// A change of keys is one that the account logged in the operation, whoever sent it.
func TestKeyEvents(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	own := testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65}
	other := testOp{entryPoint: "e", sender: "b", outcome: "success", size: 65}
	db.insert(t, own, other, other, other)
	verifier := strings.Repeat("ab", 20)
	word := strings.Repeat("0", 24) + verifier
	log := func(address, event, data string) string {
		return `{"address":"` + address + `","data":"0x` + data + `","topics":["` + event + `"]}`
	}
	for tx, logs := range map[string]string{
		"0x0": log("a", evReplaced, word),
		"0x1": log("A", evStarted, strings.Repeat("0", 64)+word),
		"0x2": log("b", evReplaced, word) + "," + log("a", evReplaced, word), // the second is of the next operation
		"0x3": log("a", evReplaced, word),
	} {
		if _, err := db.pool.Exec(ctx, `update bundles set receipt = $2::text::jsonb where tx_hash = $1`, tx, `{"logs":[`+logs+`]}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `update ops set log_start = 0, log_end = 1, call = '{"kind": "call", "to": ["a"]}'`); err != nil {
		t.Fatal(err)
	}
	all, total, err := db.KeyEvents(ctx, "a", 2)
	var got []string
	for _, e := range all {
		got = append(got, e.Op.TxHash+" "+e.Op.Sender+" "+e.Event+" "+e.Verifier)
	}
	if want := []string{"0x3 b replaced 0x" + verifier, "0x1 b started 0x" + verifier}; err != nil || total != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("%d: %v, %v", total, got, err)
	}
}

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

	// However many reverted operations name it, values of included ones come first.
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
