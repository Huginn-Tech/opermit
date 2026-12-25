package store

import (
	"context"
	"reflect"
	"testing"
)

// Anybody can name an address in a bundle that reverts, or send one to any
// contract. Neither changes what the address is.
func TestRole(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "e", sender: "a", outcome: "success"},
		testOp{entryPoint: "x", sender: "m", outcome: "reverted"},
		testOp{entryPoint: "e", sender: "m", factory: "x", paymaster: "a", outcome: "reverted"},
		testOp{entryPoint: "e", sender: "x", outcome: "reverted"})
	if _, err := db.pool.Exec(ctx, `update bundles set success = tx_hash = '0x0'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `update ops set call = '{"kind": "call", "to": ["x"]}' where tx_hash = '0x0'`); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{"e": "entrypoint", "a": "account", "m": "account", "x": "contract", "nobody": ""} {
		if got, err := db.Role(ctx, address); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", address, got, err, want)
		}
	}
	if got, err := db.EntryPoints(ctx); err != nil || !reflect.DeepEqual(got, []string{"e"}) {
		t.Errorf("EntryPoints: %v, %v", got, err)
	}
	for role, want := range map[string]int{"paymaster": 0, "factory": 0, "account": 1} {
		if got, err := db.Rank(ctx, role); err != nil || len(got) != want {
			t.Errorf("%s: %+v, %v", role, got, err)
		}
	}
	if s, err := db.Status(ctx); err != nil || s.Accounts != 1 {
		t.Errorf("status: %+v, %v", s, err)
	}
}

// The hash of an operation can be emitted by any contract.
func TestOpsByHash(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "f", sender: "m", outcome: "failed"},
		testOp{entryPoint: "e", sender: "a", outcome: "reverted"},
		testOp{entryPoint: "e", sender: "a", outcome: "success"})
	if _, err := db.pool.Exec(ctx, `update ops set hash = 'h', standard = sender = 'a'`); err != nil {
		t.Fatal(err)
	}
	if got, err := db.OpsByHash(ctx, "h"); err != nil || places(got) != "21" {
		t.Errorf("got %s, %v", places(got), err)
	}
}
