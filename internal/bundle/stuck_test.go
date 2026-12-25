package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/store"
)

// A loop that has failed for two minutes takes no operations.
func TestLoopFails(t *testing.T) {
	b, n, db := newBundler(t)
	ctx := context.Background()
	paused := func(want bool) {
		t.Helper()
		if s, err := b.status(ctx); err != nil || (s.Paused != "") != want {
			t.Fatalf("got %+v, %v, want paused %t", s, err, want)
		}
	}
	add(t, b, testOp(t, alice, 0, 2e8))
	if err := b.tick(ctx); err != nil || b.failing.Load() != 0 {
		t.Fatalf("failing since %d, %v", b.failing.Load(), err)
	}
	n.mine("0x01", "0x1") // another program has the wallet's key
	if err := b.tick(ctx); !errors.Is(err, ErrForeign) {
		t.Fatalf("got %v", err)
	}
	paused(false)
	b.failing.Add(-121)
	since := b.failing.Load()
	if err := b.tick(ctx); err != nil { // the block is the same, so there is no round
		t.Fatal(err)
	}
	n.block++
	if err := b.tick(ctx); !errors.Is(err, ErrForeign) || b.failing.Load() != since {
		t.Fatalf("failing since %d, want %d, %v", b.failing.Load(), since, err)
	}
	paused(true)
	refused(t, b, testOp(t, bob, 0, 2e8), internalError)

	n.receipts[b.wallet.last().Hash] = "0x1"
	n.block++
	if err := b.tick(ctx); err != nil {
		t.Fatal(err)
	}
	paused(false)
	db.checkState(t, add(t, b, testOp(t, bob, 0, 2e8)), store.Pending, "")

	// So does one that cannot reach the node. The wallet's own reasons to stop
	// are no failure.
	node := b.node
	b.node, _ = fakeNode(t, `"error":{"code":-32000,"message":"busy"}`)
	if err := b.tick(ctx); err == nil || b.failing.Load() == 0 {
		t.Errorf("failing since %d, %v", b.failing.Load(), err)
	}
	b.node, n.balance = node, "0x1"
	n.block++
	if err := b.tick(ctx); !errors.Is(err, bundlerPaused) || b.failing.Load() != 0 {
		t.Errorf("failing since %d, %v", b.failing.Load(), err)
	}
}

// Nothing is measured or approved for an account to sign that would be refused
// afterwards.
func TestPausedBeforeSigning(t *testing.T) {
	b, n, _ := newSponsor(t)
	n.balance = "0x1"
	b.round(context.Background())
	op := testOp(t, alice, 0, 2e8)
	if _, err := b.Estimate(context.Background(), op, nil); !errors.Is(err, bundlerPaused) {
		t.Errorf("estimate: %v", err)
	}
	raw, _ := json.Marshal(op.Fields("0.7"))
	for _, final := range []bool{false, true} {
		if _, err := b.sponsorData(context.Background(), raw, final); !errors.Is(err, bundlerPaused) {
			t.Errorf("paymaster data, final %t: %v", final, err)
		}
	}
}

func TestOldOperationsEnd(t *testing.T) {
	const reason = "not included within 30 minutes"
	b, n, db := newBundler(t)
	age := func(hash string) { db.find(hash).Received = time.Now().Add(-PoolLife - time.Second) }
	old, young := add(t, b, testOp(t, alice, 0, 2e8)), add(t, b, testOp(t, bob, 0, 2e8))
	age(old)
	balance := n.balance
	n.balance = "0x1"
	if _, err := b.round(context.Background()); !errors.Is(err, bundlerPaused) {
		t.Fatalf("got %v", err)
	}
	db.checkState(t, old, store.Dropped, reason)
	db.checkState(t, young, store.Pending, "")

	// Behind a transaction that no block takes.
	n.balance = balance
	round(t, b)
	waiting := add(t, b, testOp(t, carol, 0, 2e8))
	age(young)
	age(waiting)
	n.block++
	round(t, b)
	db.checkState(t, young, store.Sent, "")
	db.checkState(t, waiting, store.Dropped, reason)

	// Once that is cancelled its operation is not sent again.
	n.block += cancelAfter
	round(t, b)
	if tx := n.broadcasts(2); !tx.Cancel {
		t.Fatal("not cancelled")
	}
	settled(t, b, n, "0x1")
	db.checkState(t, young, store.Dropped, reason)
	n.broadcasts(2)
}

// While the chain stands still, too, operations end after 30 minutes and none
// are taken.
func TestTickChainStands(t *testing.T) {
	b, n, db := newBundler(t)
	add(t, b, testOp(t, alice, 0, 2e8))
	tick(t, b)
	waiting := add(t, b, testOp(t, bob, 0, 2e8))
	db.find(waiting).Received = time.Now().Add(-PoolLife - time.Second)
	b.moved = b.moved.Add(-chainStands - time.Second)
	if err := b.tick(context.Background()); !errors.Is(err, errChainStands) || b.failing.Load() == 0 {
		t.Errorf("got %v", err)
	}
	if o := db.find(waiting); o.State != store.Dropped {
		t.Errorf("after 30 minutes in block %d: %s", n.block, o.State)
	}
	b.failing.Add(-121)
	if err := b.checkOpen(context.Background()); err != chainPaused {
		t.Errorf("got %v", err)
	}
	n.block++
	tick(t, b)
	if err := b.checkOpen(context.Background()); err != nil {
		t.Errorf("after a new block: %v", err)
	}
}

// After a reset of the chain the index empties the tables, and the bundler has
// to start again: the nonces it holds are those of the old chain.
func TestNewChain(t *testing.T) {
	b, n, db := newBundler(t)
	db.genesis = "0xa"
	n.latest, n.pending = 5, 5
	add(t, b, testOp(t, alice, 0, 3e8))
	round(t, b)
	settled(t, b, n, "0x1")
	if err := b.sameChain(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.db.txs, db.ops, n.latest, n.pending, n.block = nil, nil, 0, 0, 3
	hash := add(t, b, testOp(t, bob, 0, 3e8))
	for _, g := range []string{"", "0xb"} { // emptied, and begun again
		db.genesis = g
		if err := b.sameChain(t.Context()); (err != nil) != (g != "") {
			t.Errorf("genesis %q: %v", g, err)
		}
	}
	b.wallet = n.open()
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}
