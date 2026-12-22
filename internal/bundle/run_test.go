package bundle

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func round(t *testing.T, b *Bundler) {
	t.Helper()
	if err := b.round(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// settled mines the wallet's last transaction and lets the loop see it.
func settled(t *testing.T, b *Bundler, n *walletNode, status string) {
	t.Helper()
	n.mine(b.wallet.last().Hash, status)
	round(t, b)
}

func TestRoundSendsBestPaying(t *testing.T) {
	b, n, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 0, 200_000_000))
	add(t, b, testOp(t, carol, 0, 200_000_000))
	best := testOp(t, bob, 0, 300_000_000)
	hash := add(t, b, best)

	round(t, b)
	db.checkState(t, hash, store.Sent, "")
	db.checkState(t, first, store.Pending, "")
	tx := n.broadcasts(1)
	input := aa.EncodeHandleOps([]aa.Op{best}, b.wallet.Address)
	gas, err := transactionGas(best, input)
	if err != nil {
		t.Fatal(err)
	}
	if eth.Hex(tx.Input) != input || tx.Gas != gas || tx.Fees != firstFees || tx.Ceiling != (eth.Fees{Max: 3e8, Tip: 3e8}) {
		t.Errorf("sent %d gas at %+v up to %+v", tx.Gas, tx.Fees, tx.Ceiling)
	}
	want := map[string]string{
		"from":                 b.wallet.Address,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  hexGas(gas),
		"maxFeePerGas":         hexGas(firstFees.Max),
		"maxPriorityFeePerGas": hexGas(firstFees.Tip),
	}
	if len(n.dryRuns) != 1 {
		t.Fatalf("%d dry runs", len(n.dryRuns))
	}
	for k, v := range want {
		if n.dryRuns[0][k] != v {
			t.Errorf("dry run with %s %s", k, n.dryRuns[0][k])
		}
	}

	// Nothing else is sent until that one is mined.
	n.block++
	round(t, b)
	n.broadcasts(1)
	db.checkState(t, first, store.Pending, "")

	settled(t, b, n, "0x1")
	db.checkState(t, hash, store.Included, "")
	db.checkState(t, first, store.Sent, "") // the older of the two left
	n.broadcasts(2)
}

func TestRoundDropsInvalid(t *testing.T) {
	b, n, db := newBundler(t)
	bad := add(t, b, testOp(t, alice, 0, 3e8))
	good := add(t, b, testOp(t, bob, 0, 2e8))
	n.invalid[alice] = "AA23 reverted"
	round(t, b)
	db.checkState(t, bad, store.Dropped, "AA23 reverted")
	db.checkState(t, good, store.Sent, "")
	n.broadcasts(1)
}

func TestRoundPassesOver(t *testing.T) {
	b, n, db := newBundler(t)
	old := add(t, b, testOp(t, alice, 0, 4e8))
	expiring := add(t, b, testOp(t, alice, 1, 3e8))
	cheap := add(t, b, testOp(t, bob, 0, 2e8))
	db.find(old).Received = time.Now().Add(-poolLife - time.Second)
	db.find(expiring).ValidUntil = uint64(time.Now().Unix()) + 10
	db.find(cheap).Fees = eth.Fees{Max: 1e8, Tip: 1e8} // the price has risen
	round(t, b)
	db.checkState(t, old, store.Dropped, "not included within 10m0s")
	db.checkState(t, expiring, store.Dropped, "expires too soon")
	db.checkState(t, cheap, store.Pending, "")
	if len(n.got) != 0 || len(n.dryRuns) != 0 {
		t.Errorf("%d broadcasts, %d dry runs", len(n.got), len(n.dryRuns))
	}
}

func TestRoundReverted(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 3e8))
	other := add(t, b, testOp(t, alice, 1, 2e8))
	round(t, b)
	n.output = failedOp("AA23 reverted")
	settled(t, b, n, "0x0")
	db.checkState(t, hash, store.Failed, "AA23 reverted")
	db.checkState(t, other, store.Dropped, alice+" is banned")
	if !slices.Equal(db.blamed, []string{alice}) {
		t.Errorf("blamed %v", db.blamed)
	}
	refused(t, b, testOp(t, alice, 2, 3e8), -32504)
}

func TestBlame(t *testing.T) {
	op := testOp(t, alice, 0, 2e8)
	op.InitCode, op.PaymasterAndData = eth.Bytes(bob), append(eth.Bytes(carol), make([]byte, 32)...)
	for reason, want := range map[string]string{
		"AA13 initCode failed or OOG":     bob,
		"AA10 sender already constructed": alice,
		"AA25 invalid account nonce":      alice,
		"AA33 reverted: deposit":          carol,
		"AA95 out of gas":                 "",
		"AA91 failed send to beneficiary": "",
		"out of gas":                      "",
		"":                                "",
	} {
		if got := blame(op, reason); got != want {
			t.Errorf("%q: blamed %q", reason, got)
		}
	}
}

// indexed is an operation somebody else included.
func indexed(hash string) []store.Op {
	return []store.Op{{Hash: hash, EntryPoint: EntryPoint, Outcome: aa.Success}}
}

func TestRoundIncludedElsewhere(t *testing.T) {
	const reason = "AA25 invalid account nonce"

	// Before it was sent.
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.invalid[alice] = reason
	db.indexed = indexed(hash)
	round(t, b)
	db.checkState(t, hash, store.Included, "")

	// While it was on its way.
	b, n, db = newBundler(t)
	hash = add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.output = failedOp(reason)
	db.indexed = indexed(hash)
	settled(t, b, n, "0x0")
	db.checkState(t, hash, store.Included, "")
	if len(db.blamed) != 0 {
		t.Errorf("blamed %v", db.blamed)
	}

	// The index holds only our own reverted bundle.
	b, n, db = newBundler(t)
	hash = add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.output = failedOp(reason)
	db.indexed = indexed(hash)
	db.indexed[0].Outcome = aa.Reverted
	settled(t, b, n, "0x0")
	db.checkState(t, hash, store.Failed, reason)
}

func TestRoundCancelsInvalid(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.block++
	n.invalid[alice] = "AA23 reverted"
	round(t, b)
	if tx := n.broadcasts(2); !tx.Cancel {
		t.Error("not cancelled")
	}
	db.checkState(t, hash, store.Sent, "")
	n.block++
	round(t, b) // nothing left to check
	n.broadcasts(2)

	settled(t, b, n, "0x1")
	db.checkState(t, hash, store.Dropped, "AA23 reverted")
	n.broadcasts(2)
}

// The wallet returns the outcome of its last nonce again after a restart.
func TestRoundRestart(t *testing.T) {
	b, n, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 0, 3e8))
	round(t, b)
	settled(t, b, n, "0x1")
	db.checkState(t, first, store.Included, "")

	// The process stops after the next one is marked and before it is signed.
	second := add(t, b, testOp(t, bob, 0, 2e8))
	db.find(second).State = store.Sent
	b = New(n.client, db, n.open())
	n.broadcasts(2) // the first transaction again
	round(t, b)
	db.checkState(t, first, store.Included, "")
	db.checkState(t, second, store.Sent, "")
	if tx := n.broadcasts(3); tx.Nonce != testNonce+1 {
		t.Errorf("nonce %d", tx.Nonce)
	}

	// Here it stops after the transaction was mined and before that is recorded.
	n.mine(b.wallet.last().Hash, "0x1")
	b = New(n.client, db, n.open())
	round(t, b)
	db.checkState(t, second, store.Included, "")
}

func TestRoundKeepsOutcome(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.mine(b.wallet.last().Hash, "0x1")
	db.fail = errors.New("no database")
	if err := b.round(context.Background()); !errors.Is(err, db.fail) {
		t.Errorf("got %v", err)
	}
	db.fail = nil
	round(t, b)
	db.checkState(t, hash, store.Included, "")
}

func TestRoundSendRefused(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.refuse = "insufficient funds for gas * price + value: have 0 want 1"
	if err := b.round(context.Background()); err == nil {
		t.Error("no error")
	}
	db.checkState(t, hash, store.Pending, "")
	n.refuse = ""
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

func TestRoundStopsAfterLosses(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	db.lost = maxGasLost
	if err := b.round(context.Background()); err == nil {
		t.Error("no error")
	}
	db.checkState(t, hash, store.Pending, "")
	if len(n.got) != 0 {
		t.Error("sent an operation")
	}
}
