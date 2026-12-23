package bundle

import (
	"context"
	"encoding/json"
	"testing"
)

var debugMethods = []string{
	"debug_bundler_clearState", "debug_bundler_dumpMempool", "debug_bundler_sendBundleNow",
	"debug_bundler_setBundlingMode", "debug_bundler_getStakeStatus",
}

// The listener that Run starts knows none of the debug methods, and theirs is
// never on an address others can reach.
func TestDebugIsSeparate(t *testing.T) {
	b, _, db := newBundler(t)
	add(t, b, testOp(t, alice, 0, 2e8))
	for _, m := range debugMethods {
		if a := ask(t, b, rpcBody(t, m, "manual")); a.Error == nil || a.Error.Code != -32601 || a.Result != nil {
			t.Errorf("%s: got %+v", m, a)
		}
	}
	if len(db.ops) != 1 {
		t.Error("the pool has changed")
	}
	for _, addr := range []string{":3000", "0.0.0.0:3000", "[::]:3000", "10.0.0.1:3000", "example.com:3000"} {
		if err := b.RunDebug(context.Background(), addr, "", nil); err == nil {
			t.Errorf("listened on %s", addr)
		}
	}
}

func TestDebugPool(t *testing.T) {
	b, _, db := newBundler(t)
	d := &debugger{b: b, clear: func(context.Context) error { db.ops = nil; return nil }}
	dump := func() (ops []json.RawMessage) {
		t.Helper()
		v, err := d.call(context.Background(), "debug_bundler_dumpMempool", json.RawMessage(`["`+EntryPoint+`"]`))
		if err != nil {
			t.Fatal(err)
		}
		return v.([]json.RawMessage)
	}
	first, second := testOp(t, alice, 0, 2e8), testOp(t, bob, 0, 3e8)
	add(t, b, first)
	add(t, b, second)
	want, _ := json.Marshal(first.Fields("0.7"))
	if ops := dump(); len(ops) != 2 || string(ops[0]) != string(want) {
		t.Errorf("dumped %s", ops)
	}
	if v, err := d.call(context.Background(), "debug_bundler_clearState", nil); v != "ok" || err != nil {
		t.Errorf("clearState: %v, %v", v, err)
	}
	if ops := dump(); len(ops) != 0 {
		t.Errorf("%d operations after clearState", len(ops))
	}
	if v, err := d.call(context.Background(), "debug_bundler_sendBundleNow", nil); v != "ok" || err != nil {
		t.Errorf("sendBundleNow of an empty pool: %v, %v", v, err)
	}
}
