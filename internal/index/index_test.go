package index

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
	"github.com/jackc/pgx/v5"
)

type fixture struct {
	EntryPoint, Input string
	Receipt           map[string]any
	Trace             json.RawMessage
	code              int               // of the error in place of a nil trace
	reverted          map[string]string // transactions that revert at another address
}

// open serves a recorded transaction as a node does. A nil trace is refused.
func open(t *testing.T) (*fixture, *indexer) {
	t.Helper()
	raw, err := os.ReadFile("../aa/testdata/154974.json")
	if err != nil {
		t.Fatal(err)
	}
	fx := &fixture{code: -32000}
	if err := json.Unmarshal(raw, fx); err != nil {
		t.Fatal(err)
	}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var calls []struct {
			Method string
			Params []any
		}
		if json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) != 1 {
			t.Errorf("%d calls", len(calls))
			return
		}
		hash, to, receipt := calls[0].Params[0], fx.EntryPoint, maps.Clone(fx.Receipt)
		if at := fx.reverted[hash.(string)]; at != "" {
			to, receipt["status"] = at, "0x0"
		}
		answer := map[string]any{"id": 0, "result": receipt}
		switch calls[0].Method {
		case "eth_getTransactionByHash":
			answer["result"] = map[string]any{"hash": hash, "to": to, "input": fx.Input}
		case "debug_traceTransaction":
			answer["result"] = fx.Trace
			if fx.Trace == nil {
				answer = map[string]any{"id": 0, "error": map[string]any{"code": fx.code, "message": "timeout"}}
			}
		}
		json.NewEncoder(w).Encode([]any{answer})
	}))
	t.Cleanup(node.Close)
	return fx, &indexer{rpc: eth.New(node.URL), chain: big.NewInt(19480), standard: map[string]bool{}, noTrace: map[string]int{}}
}

// A receipt that is too large is left out, and its operations are kept.
func TestLargeReceipt(t *testing.T) {
	fx, ix := open(t)
	for _, size := range []int{256, maxReceipt} {
		fx.Receipt["logsBloom"] = "0x" + strings.Repeat("0", size)
		b, err := ix.bundle(context.Background(), "", eth.Tx{Hash: "0x1", To: fx.EntryPoint, Input: fx.Input})
		if err != nil || b == nil {
			t.Fatalf("bloom of %d: %v, %v", size, b, err)
		}
		if kept := string(b.Receipt) != "null"; kept != (size < maxReceipt) || b.Ops[0].Outcome != aa.Failed {
			t.Errorf("bloom of %d: receipt kept %t, outcome %s", size, kept, b.Ops[0].Outcome)
		}
	}
}

// A bundle counts when the trace shows that an account accepted an operation. A
// node that cannot trace at all stops the index instead of emptying it.
func TestUnproven(t *testing.T) {
	fx, ix := open(t)
	tx := eth.Tx{Hash: "0x1", To: fx.EntryPoint, Input: fx.Input}
	fx.Trace = forged(fx.Trace)
	if b, err := ix.bundle(context.Background(), "", tx); err != nil || !b.Ops[0].Unproven {
		t.Errorf("claimed: %v, %v", b, err)
	}
	fx.Trace, fx.code = nil, methodNotFound
	if b, err := ix.bundle(context.Background(), "", tx); b != nil || err == nil {
		t.Errorf("no debug namespace: %v, %v", b, err)
	}
}

// forged is a trace in which the account's code runs for the caller.
func forged(trace json.RawMessage) json.RawMessage {
	return bytes.Replace(trace, []byte(`"type":"CALL"`), []byte(`"type":"DELEGATECALL"`), 1)
}

// openStore gives the indexer an empty database.
func openStore(t *testing.T, ix *indexer) context.Context {
	t.Helper()
	address, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil || address.Path == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	server, err := pgx.Connect(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%s_%d", strings.ToLower(t.Name()), rand.Uint64()) // checks can share a server
	if _, err := server.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	address.Path = "/" + name
	if ix.db, err = store.Open(ctx, address.String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ix.db.Close()
		server.Exec(ctx, "drop database "+name)
		server.Close(ctx)
	})
	return ctx
}

// An index made by older rules is read again once. A bundle that the node
// cannot trace any more keeps what is stored, and one that does not count any
// more is removed.
func TestReread(t *testing.T) {
	fx, ix := open(t)
	ctx := openStore(t, ix)
	trace := fx.Trace
	b, err := ix.bundle(ctx, "", eth.Tx{Hash: "0x1", To: fx.EntryPoint, Input: fx.Input})
	if err != nil {
		t.Fatal(err)
	}
	b.Ops[0].ValidationGas = 0
	if err := ix.db.Save(ctx, []store.Block{{Number: 7, Bundles: []store.Bundle{*b}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		trace json.RawMessage
		ops   int
	}{{"traced", trace, 1}, {"not traced any more", nil, 1}, {"claimed", forged(trace), 0}} {
		fx.Trace = c.trace
		clear(ix.noTrace)
		if err := ix.db.SetMeta(ctx, store.Rules, "1"); err != nil {
			t.Fatal(err)
		}
		if err := ix.reread(ctx); err != nil {
			t.Fatal(err)
		}
		ops, err := ix.db.OpAt(ctx, "0x1", 0)
		if err != nil || len(ops) != c.ops || c.ops > 0 && (ops[0].ValidationGas == 0 || ops[0].Call == nil || ops[0].Block != 7) {
			t.Errorf("%s: %+v, %v", c.name, ops, err)
		}
		if v, err := ix.db.Meta(ctx, store.Rules); err != nil || v != rules {
			t.Errorf("%s: rules %q, %v", c.name, v, err)
		}
	}

	// An operation that does not count leaves the others at their place, and one
	// that its factory did not make is stored without it.
	claimed, plain := b.Ops[0], b.Ops[0]
	claimed.Unproven = true
	plain.InitCode, plain.NoFactory = make([]byte, 20), true
	b.TxHash, b.Ops = "0x2", []aa.OpResult{claimed, plain}
	if err := ix.db.Save(ctx, []store.Block{{Number: 8, Bundles: []store.Bundle{*b}}}); err != nil {
		t.Fatal(err)
	}
	if ops, err := ix.db.OpsByTx(ctx, "0x2"); err != nil || len(ops) != 1 || ops[0].Index != 1 || ops[0].Factory != "" {
		t.Errorf("one claimed of two: %+v, %v", ops, err)
	}
}

// A contract that reverts cannot name the account, the paymaster or the factory
// of another EntryPoint. Only earlier blocks count, so a second reading finds the
// same.
func TestStrangers(t *testing.T) {
	const other = "0x00000000000000000000000000000000000000e2"
	fx, ix := open(t)
	ctx := openStore(t, ix)
	fx.reverted = map[string]string{"0xa": other, "0xb": other, "0xc": other, "0xd": fx.EntryPoint}
	read := func(hash string) store.Bundle {
		to := fx.EntryPoint
		if at := fx.reverted[hash]; at != "" {
			to = at
		}
		b, err := ix.bundle(ctx, "", eth.Tx{Hash: hash, To: to, Input: fx.Input})
		if err != nil {
			t.Fatal(err)
		}
		return *b
	}
	stored := func(hashes ...string) (found string) {
		for _, hash := range hashes {
			ops, err := ix.db.OpsByTx(ctx, hash)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range ops {
				found += o.TxHash[2:] + " "
			}
		}
		return found
	}
	if err := ix.db.Save(ctx, []store.Block{
		{Number: 6, Bundles: []store.Bundle{read("0xa")}}, // before the account is known
		{Number: 7, Bundles: []store.Bundle{read("0x1"), read("0xb")}},
		{Number: 8, Bundles: []store.Bundle{read("0xc"), read("0xd")}},
	}); err != nil {
		t.Fatal(err)
	}
	const want = "a 1 b d "
	if got := stored("0xa", "0x1", "0xb", "0xc", "0xd"); got != want {
		t.Errorf("stored %s", got)
	}
	if err := ix.db.SetMeta(ctx, store.Rules, "1"); err != nil {
		t.Fatal(err)
	}
	if err := ix.reread(ctx); err != nil {
		t.Fatal(err)
	}
	if got := stored("0xa", "0x1", "0xb", "0xc", "0xd"); got != want {
		t.Errorf("read again: %s", got)
	}

	paymaster, factory := bytes.Repeat([]byte{7}, 20), bytes.Repeat([]byte{8}, 20)
	sender := 0
	// another is a recorded bundle with others taking part.
	another := func(like, hash string, paymaster, factory []byte) store.Bundle {
		b := read(like)
		b.TxHash = hash
		sender++
		o := &b.Ops[0]
		o.Sender, o.PaymasterAndData, o.InitCode, o.NoFactory = fmt.Sprintf("0x%040x", sender), paymaster, factory, false
		return b
	}
	if err := ix.db.Save(ctx, []store.Block{
		{Number: 9, Bundles: []store.Bundle{another("0x1", "0x2", paymaster, factory)}},
		{Number: 10, Bundles: []store.Bundle{
			another("0xc", "0x3", paymaster, nil),
			another("0xd", "0x4", paymaster, factory),
			another("0xc", "0x5", nil, factory),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := stored("0x2", "0x3", "0x4", "0x5"); got != "2 4 5 " {
		t.Errorf("foreign paymaster: %s", got)
	}
	for hash, kept := range map[string]bool{"0x4": true, "0x5": false} {
		if ops, err := ix.db.OpAt(ctx, hash, 0); err != nil || len(ops) != 1 || (ops[0].Factory != "") != kept {
			t.Errorf("factory of %s: %+v, %v", hash, ops, err)
		}
	}
}
