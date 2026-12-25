package bundle

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func round(t *testing.T, b *Bundler) {
	t.Helper()
	if _, err := b.round(context.Background()); err != nil {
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
	gas, err := transactionGas(input, best)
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
	db.find(old).Received = time.Now().Add(-PoolLife - time.Second)
	db.find(expiring).ValidUntil = uint64(time.Now().Unix()) + 10
	db.find(cheap).Fees = eth.Fees{Max: 1e8, Tip: 1e8} // the price has risen
	round(t, b)
	db.checkState(t, old, store.Dropped, "not included within 30 minutes")
	db.checkState(t, expiring, store.Dropped, "expires too soon")
	db.checkState(t, cheap, store.Pending, "")
	if len(n.got) != 0 || len(n.dryRuns) != 0 {
		t.Errorf("%d broadcasts, %d dry runs", len(n.got), len(n.dryRuns))
	}
}

func TestRoundPriceTooHigh(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 5e9))
	n.tip = maxFee
	round(t, b)
	db.checkState(t, hash, store.Pending, "")
	if len(n.got) != 0 || len(n.dryRuns) != 0 {
		t.Errorf("%d broadcasts, %d dry runs", len(n.got), len(n.dryRuns))
	}
	n.tip = maxFee / 2
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

func TestRoundUnderpaid(t *testing.T) {
	// 1,000 gas less than the 100,000 used, at the tip and a base fee of 7 wei.
	const least = 99_000 * 100_000_013
	b, n, db := newBundler(t)
	n.paid = least - 1
	op := testOp(t, alice, 0, firstFees.Max)
	op.MaxPriorityFeePerGas = new(big.Int).SetUint64(firstFees.Tip) // no lower price helps
	hash := add(t, b, op)
	round(t, b)
	db.checkState(t, hash, store.Dropped, underpaid)
	if len(n.got) != 0 || len(db.blamed) != 0 {
		t.Errorf("%d broadcasts, blamed %v", len(n.got), db.blamed)
	}
	n.paid = least
	add(t, b, op)
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

// An operation the node cannot run does not hold up the others.
func TestRoundNodeGivesUp(t *testing.T) {
	b, n, db := newBundler(t)
	bad := add(t, b, testOp(t, alice, 0, 3e8))
	good := add(t, b, testOp(t, bob, 0, 2e8))
	n.failing = map[string]bool{alice: true}
	round(t, b)
	db.checkState(t, bad, store.Dropped, "the node could not run its bundle")
	db.checkState(t, good, store.Sent, "")

	b, n, _ = newBundler(t)
	n.failing = map[string]bool{alice: true, bob: true, carol: true}
	for i := range int64(MaxPerSender) {
		for _, sender := range []string{alice, bob, carol} {
			add(t, b, testOp(t, sender, i, 2e8))
		}
	}
	round(t, b)
	if len(n.dryRuns) != maxChecks {
		t.Errorf("%d dry runs", len(n.dryRuns))
	}
}

func TestRoundReverted(t *testing.T) {
	b, n, db := newBundler(t)
	n.charged = `,"gasUsed":"0x186a0","effectiveGasPrice":"0x5f5e10d"`
	hash := add(t, b, testOp(t, alice, 0, 3e8))
	other := add(t, b, testOp(t, alice, 1, 2e8))
	round(t, b)
	n.output = failedOp("AA23 reverted")
	settled(t, b, n, "0x0")
	db.checkState(t, hash, store.Failed, "AA23 reverted")
	db.checkState(t, other, store.Dropped, alice+" is banned")
	if !slices.Equal(db.blamed, []string{alice}) || db.lost != 100_000*100_000_013 {
		t.Errorf("blamed %v, lost %d", db.blamed, db.lost)
	}
	refused(t, b, testOp(t, alice, 2, 3e8), -32504)
}

func TestRoundBansPaymaster(t *testing.T) {
	const paymaster = "0xda5e000000000000000000000000000000000004"
	b, n, db := newBundler(t)
	n.output = failedOp("AA33 reverted")
	sponsored := func(nonce int64) aa.Op {
		op := testOp(t, alice, nonce, 2e8)
		withPaymaster(&op, paymaster)
		return op
	}
	for nonce := range int64(3) {
		add(t, b, sponsored(nonce))
		round(t, b)
		settled(t, b, n, "0x0")
	}
	if r := refused(t, b, sponsored(3), -32504); r.Data["paymaster"] != paymaster {
		t.Errorf("data %v", r.Data)
	}
	add(t, b, testOp(t, alice, 3, 2e8)) // the sender was not to blame
	// For a paymaster that works for many others three are too few.
	db.included = map[string]int{paymaster: 30}
	add(t, b, sponsored(4))
}

// Operations that pass the simulation and fail in the dry run cost their
// sender nothing. They must not hold up the others.
func TestRoundStarvation(t *testing.T) {
	b, n, db := newBundler(t)
	oldest := add(t, b, testOp(t, alice, 0, 2e8))
	for i := range 2 * maxChecks {
		sender := fmt.Sprintf("0xbad%037x", i)
		n.invalid[sender] = "AA23 reverted"
		add(t, b, testOp(t, sender, 0, 2e8+1))
	}
	round(t, b)
	db.checkState(t, oldest, store.Sent, "")

	b, n, _ = newBundler(t)
	for i := range maxChecks + 1 {
		sender := fmt.Sprintf("0xbad%037x", i)
		n.invalid[sender] = "AA23 reverted"
		add(t, b, testOp(t, sender, 0, 2e8))
	}
	for _, want := range []bool{true, false} {
		if again, err := b.round(context.Background()); again != want || err != nil {
			t.Errorf("again %t, %v after %d dry runs", again, err, len(n.dryRuns))
		}
	}
}

func TestBlame(t *testing.T) {
	op := testOp(t, alice, 0, 2e8)
	op.InitCode, op.PaymasterAndData = eth.Bytes(bob), append(eth.Bytes(carol), make([]byte, 32)...)
	for reason, want := range map[string]string{
		"AA13 initCode failed or OOG":     bob,
		"AA10 sender already constructed": "",
		"AA22 expired or not due":         alice, // it had no time limit when it was accepted
		"AA25 invalid account nonce":      alice,
		"AA31 paymaster deposit too low":  carol,
		"AA32 paymaster expired":          carol,
		"AA33 reverted: deposit":          carol,
		"AA36 over paymaster gas limit":   alice,
		"AA95 out of gas":                 carol,
		"AA91 failed send to beneficiary": "",
		"out of gas":                      carol,
		"execution reverted":              alice, // it may have answered nothing
		"":                                "",
	} {
		if got := blame(op, reason, false); got != want {
			t.Errorf("%q: blamed %q", reason, got)
		}
	}
	if got := blame(testOp(t, alice, 0, 2e8), "out of gas", false); got != alice {
		t.Errorf("without a paymaster: blamed %q", got)
	}
	if got := blame(op, "AA22 expired or not due", true) + blame(op, "AA32 paymaster expired", true); got != "" {
		t.Errorf("after its time limit: blamed %q", got)
	}
}

// What an operation fails with after its time limit is nobody's fault, and
// only then.
func TestRoundExpired(t *testing.T) {
	for left, want := range map[int64][]string{-1: nil, 60: {alice}} {
		b, n, db := newBundler(t)
		hash := add(t, b, testOp(t, alice, 0, 2e8))
		round(t, b)
		db.find(hash).ValidUntil = uint64(time.Now().Unix() + left)
		n.output = failedOp("AA22 expired or not due")
		settled(t, b, n, "0x0")
		if !slices.Equal(db.blamed, want) {
			t.Errorf("%d seconds left: blamed %v", left, db.blamed)
		}
	}
}

// indexed is an operation somebody else included.
func indexed(hash string) []store.Op {
	return []store.Op{{Hash: hash, EntryPoint: EntryPoint, Outcome: aa.Success}}
}

func TestRoundIncludedElsewhere(t *testing.T) {
	const reason = "AA25 invalid account nonce"

	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.output = failedOp(reason)
	db.indexed = indexed(hash)
	settled(t, b, n, "0x0") // while it was on its way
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
	b = New(n.client, db, n.open(), nil)
	n.broadcasts(2) // the first transaction again
	round(t, b)
	db.checkState(t, first, store.Included, "")
	db.checkState(t, second, store.Sent, "")
	if tx := n.broadcasts(3); tx.Nonce != testNonce+1 {
		t.Errorf("nonce %d", tx.Nonce)
	}

	// Here it stops after the transaction was mined and before that is recorded.
	n.mine(b.wallet.last().Hash, "0x1")
	b = New(n.client, db, n.open(), nil)
	round(t, b)
	db.checkState(t, second, store.Included, "")
}

func TestRoundKeepsOutcome(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	n.mine(b.wallet.last().Hash, "0x1")
	db.fail = errors.New("no database")
	if _, err := b.round(context.Background()); !errors.Is(err, db.fail) {
		t.Errorf("got %v", err)
	}
	db.fail = nil
	round(t, b)
	db.checkState(t, hash, store.Included, "")
}

func TestRoundSendRefused(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.refuse = "tx fee exceeds the configured cap"
	round(t, b)
	db.checkState(t, hash, store.Dropped, "the node rejected its transaction")

	n.refuse = ""
	hash = add(t, b, testOp(t, bob, 0, 2e8))
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

func TestRoundEmptyWallet(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.balance = "0x773593ffffffff" // one wei short of 2^24 gas at 2 gwei
	if _, err := b.round(context.Background()); err == nil || !strings.HasSuffix(err.Error(), "wallet balance too low") {
		t.Errorf("got %v", err)
	}
	db.checkState(t, hash, store.Pending, "")
	refused(t, b, testOp(t, bob, 0, 2e8), -32603)
	n.balance = "0x77359400000000"
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
	add(t, b, testOp(t, bob, 0, 2e8))
}

func TestRoundStopsAfterLosses(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	db.lost = maxLost
	if _, err := b.round(context.Background()); err == nil || !strings.HasSuffix(err.Error(), "losses of the last day") {
		t.Errorf("got %v", err)
	}
	db.checkState(t, hash, store.Pending, "")
	if len(n.got) != 0 {
		t.Error("sent an operation")
	}
}

// Once ten operations were dropped the next are looked at in the same block.
func TestTickAgain(t *testing.T) {
	b, n, db := newBundler(t)
	for i := range maxChecks + 1 {
		sender := fmt.Sprintf("0xbad%037x", i)
		n.invalid[sender] = "AA23 reverted"
		add(t, b, testOp(t, sender, 0, 2e8))
	}
	good := add(t, b, testOp(t, alice, 0, 2e8))
	tick(t, b)
	db.checkState(t, good, store.Pending, "")
	tick(t, b)
	db.checkState(t, good, store.Sent, "")
}

// The payment is among the calls a trace leaves out.
func TestRoundTraceCut(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.bundle = []byte(`{"output":"0x","gasUsed":"0x1","truncated":true}`)
	round(t, b)
	db.checkState(t, hash, store.Dropped, tooManyCalls.Message)
}

// A node that fails before it gets the transaction has refused nothing.
func TestRoundSendFails(t *testing.T) {
	b, n, db := newBundler(t)
	hash := add(t, b, testOp(t, alice, 0, 2e8))
	n.broken = "eth_getTransactionCount"
	round(t, b)
	db.checkState(t, hash, store.Pending, "")
	n.broken = ""
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

// The loop learns of a reorg when it sends the next bundle. It follows the old
// one first.
func TestRoundReorg(t *testing.T) {
	b, n, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 0, 2e8))
	round(t, b)
	old := b.wallet.last().Hash
	settled(t, b, n, "0x1")
	db.checkState(t, first, store.Included, "")

	n.latest--
	n.receipts[old] = ""
	next := add(t, b, testOp(t, bob, 0, 2e8))
	if _, err := b.round(context.Background()); err == nil || !b.wallet.Outstanding() {
		t.Fatalf("got %v", err)
	}
	db.checkState(t, next, store.Pending, "")
	n.broadcasts(1)

	settled(t, b, n, "0x1")
	db.checkState(t, first, store.Included, "")
	db.checkState(t, next, store.Sent, "")
	if tx := n.broadcasts(2); tx.Nonce != testNonce+1 {
		t.Errorf("nonce %d", tx.Nonce)
	}
}

// Once raised, a transaction can cost more than its operation pays.
func TestRoundRaisedUnderpaid(t *testing.T) {
	b, n, db := newBundler(t)
	n.paid = 100_000 * (firstFees.Tip + 7)
	hash := add(t, b, testOp(t, alice, 0, 3e8))
	round(t, b)
	n.block += replaceAfter
	round(t, b)
	if tx := n.broadcasts(3); !tx.Cancel {
		t.Fatalf("left at %+v", tx.Fees)
	}
	settled(t, b, n, "0x1")
	db.checkState(t, hash, store.Sent, "") // at the network's price again
}

// An operation whose price made up for low preVerificationGas waits when the
// network's price rises, as any other does.
func TestRoundPriceMakesUp(t *testing.T) {
	b, n, db := newBundler(t)
	op := testOp(t, alice, 0, firstFees.Max*5/4)
	op.PreVerificationGas = big.NewInt(60_000)
	hash := add(t, b, op)
	n.paid = 90_000 * op.MaxFeePerGas.Uint64() // of the 100,000 used
	n.tip = 120_000_000
	round(t, b)
	db.checkState(t, hash, store.Pending, "")
	n.tip = firstFees.Tip
	n.block++
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
}

// What the node refuses because its own pool is full is no fault of the
// operations.
func TestRoundNodeFull(t *testing.T) {
	for _, refusal := range []string{"txpool is full", "transaction underpriced"} {
		b, n, db := newSponsor(t)
		cheap := add(t, b, sponsored(t, b, alice, 0))
		n.refuse = refusal
		if again, err := b.round(context.Background()); !again || err != nil || !b.sponsorFrom.After(time.Now()) {
			t.Errorf("%s: again %t, %v", refusal, again, err)
		}
		paying := add(t, b, testOp(t, bob, 0, 2e8))
		if err := b.tick(context.Background()); err == nil || b.failing.Load() == 0 {
			t.Errorf("%s: the loop does not count as failing", refusal)
		}
		db.checkState(t, cheap, store.Pending, "")
		db.checkState(t, paying, store.Pending, "")
		n.refuse = ""
		n.block++
		round(t, b)
		db.checkState(t, cheap, store.Pending, "")
		db.checkState(t, paying, store.Sent, "")
	}
}
