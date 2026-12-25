package bundle

import (
	"bytes"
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

func newSharing(t *testing.T) (*Bundler, *walletNode, *memoryPool) {
	b, n, db := newBundler(t)
	b.most = MaxBundle
	return b, n, db
}

// smallOp is one of which several fit in a bundle.
func smallOp(t *testing.T, sender string, nonce int64, fee uint64) aa.Op {
	op := testOp(t, sender, nonce, fee)
	op.VerificationGasLimit, op.PreVerificationGas = big.NewInt(1_000_000), big.NewInt(200_000)
	return op
}

// bundled returns the senders in the wallet's last bundle.
func bundled(t *testing.T, b *Bundler) []string {
	t.Helper()
	bundle, err := aa.DecodeHandleOps(eth.Hex(b.wallet.last().Input))
	if err != nil {
		t.Fatal(err)
	}
	var senders []string
	for _, op := range bundle.Ops {
		senders = append(senders, op.Sender)
	}
	return senders
}

func checkBundled(t *testing.T, b *Bundler, want ...string) {
	t.Helper()
	if got := bundled(t, b); !slices.Equal(got, want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
}

func TestShare(t *testing.T) {
	b, n, db := newSharing(t)
	first := add(t, b, smallOp(t, alice, 0, 2e8))
	second := add(t, b, smallOp(t, alice, 1, 2e8)) // its sender has one already
	best := add(t, b, smallOp(t, bob, 0, 4e8))
	cheap := smallOp(t, carol, 0, 3e8)
	cheap.MaxPriorityFeePerGas = big.NewInt(1.5e8)
	third := add(t, b, cheap)
	round(t, b)
	checkBundled(t, b, bob, alice, carol)
	tx := n.broadcasts(1)
	ops, err := aa.DecodeHandleOps(eth.Hex(tx.Input))
	if err != nil {
		t.Fatal(err)
	}
	gas, err := transactionGas(eth.Hex(tx.Input), ops.Ops...)
	if err != nil || tx.Gas != gas || tx.Fees != firstFees || tx.Ceiling != (eth.Fees{Max: 2e8, Tip: 1.5e8}) {
		t.Errorf("sent %d gas at %+v up to %+v", tx.Gas, tx.Fees, tx.Ceiling)
	}
	if len(n.dryRuns) != 4 || n.dryRuns[3]["gas"] != hexGas(gas) || n.dryRuns[3]["input"] != eth.Hex(tx.Input) {
		t.Errorf("%d dry runs", len(n.dryRuns))
	}
	for _, hash := range []string{first, best, third} {
		db.checkState(t, hash, store.Sent, "")
	}
	db.checkState(t, second, store.Pending, "")

	settled(t, b, n, "0x1")
	for _, hash := range []string{first, best, third} {
		db.checkState(t, hash, store.Included, "")
	}
	checkBundled(t, b, alice)
}

func TestShareLimits(t *testing.T) {
	// Two new ML-DSA-44 accounts fit into a transaction, with the limits and the
	// size they have on the chain. A third does not.
	b, n, _ := newSharing(t)
	for _, sender := range []string{alice, bob, carol} {
		op := smallOp(t, sender, 0, 2e8)
		op.VerificationGasLimit, op.CallGasLimit = big.NewInt(7_346_687), big.NewInt(4_366)
		op.CallData, op.PreVerificationGas = bytes.Repeat([]byte{1}, 20_000), big.NewInt(500_000)
		add(t, b, op)
	}
	round(t, b)
	checkBundled(t, b, alice, bob)
	if gas := n.broadcasts(1).Gas; gas < 16_000_000 || gas > MaxTransactionGas {
		t.Errorf("a transaction of %d gas", gas)
	}

	b, _, _ = newSharing(t)
	for _, sender := range []string{alice, bob, carol, ourFactory} {
		op := smallOp(t, sender, 0, 2e8)
		op.CallData, op.PreVerificationGas = make([]byte, 25_000), big.NewInt(500_000)
		add(t, b, op)
	}
	round(t, b)
	checkBundled(t, b, alice, bob, carol)

	b, _, _ = newSharing(t)
	for i := range MaxBundle + 1 {
		op := smallOp(t, fmt.Sprintf("0xb0b%037x", i), 0, 2e8)
		op.VerificationGasLimit = big.NewInt(500_000)
		add(t, b, op)
	}
	round(t, b)
	if got := bundled(t, b); len(got) != MaxBundle {
		t.Errorf("%d operations", len(got))
	}
}

// An operation that has no room in a bundle costs no trace.
func TestShareNoRoom(t *testing.T) {
	b, n, db := newSharing(t)
	add(t, b, smallOp(t, alice, 0, 4e8))
	var large []string
	for i := range maxChecks {
		op := smallOp(t, fmt.Sprintf("0xb0b%037x", i), 0, 3e8)
		op.VerificationGasLimit, op.CallGasLimit = big.NewInt(11_000_000), big.NewInt(4_000_000)
		large = append(large, add(t, b, op))
	}
	add(t, b, smallOp(t, carol, 0, 2e8))
	n.dryRuns = nil
	round(t, b)
	checkBundled(t, b, alice, carol)
	if len(n.dryRuns) != 3 { // each alone, and both together
		t.Errorf("%d dry runs", len(n.dryRuns))
	}
	for _, hash := range large {
		db.checkState(t, hash, store.Pending, "")
	}
}

// A paymaster that makes the EntryPoint run out of gas after a dry run that
// passed is stopped after three bundles.
func TestOutOfGas(t *testing.T) {
	for _, output := range []string{"0x", failedOp("AA95 out of gas")} {
		b, n, db := newBundler(t)
		n.charged = `,"gasUsed":"0xb71b00","effectiveGasPrice":"0x5f5e10d"`
		n.output = output
		use := func(nonce int64) aa.Op {
			op := testOp(t, alice, nonce, 2e8)
			withPaymaster(&op, bob)
			return op
		}
		for i := range int64(3) {
			add(t, b, use(i))
			round(t, b)
			settled(t, b, n, "0x0")
		}
		if !slices.Equal(db.blamed, []string{bob, bob, bob}) {
			t.Errorf("%s: blamed %v", output, db.blamed)
		}
		if r := refused(t, b, use(3), -32504); !strings.Contains(r.Message, "banned for a day") {
			t.Errorf("got %+v", r)
		}
	}
}

// One that fails only in company is neither dropped nor blamed. It goes alone
// and cannot fail like that again.
func TestShareFailsInCompany(t *testing.T) {
	b, n, db := newSharing(t)
	add(t, b, smallOp(t, alice, 0, 2e8))
	bad := add(t, b, smallOp(t, bob, 0, 2e8))
	add(t, b, smallOp(t, carol, 0, 2e8))
	n.inCompany = map[string]string{bob: "AA23 reverted"}
	round(t, b)
	checkBundled(t, b, alice, carol)
	db.checkState(t, bad, store.Pending, "")
	late := add(t, b, smallOp(t, alice, 1, 9e8))
	settled(t, b, n, "0x1")
	checkBundled(t, b, bob) // the oldest has its turn, though another pays more
	db.checkState(t, late, store.Pending, "")
	settled(t, b, n, "0x1")
	db.checkState(t, bad, store.Included, "")
	if len(db.blamed) != 0 || db.lost != 0 {
		t.Errorf("blamed %v", db.blamed)
	}

	// Nothing says which one it is.
	b, n, db = newSharing(t)
	add(t, b, smallOp(t, alice, 0, 2e8))
	add(t, b, smallOp(t, bob, 0, 2e8))
	bad = add(t, b, smallOp(t, carol, 0, 2e8))
	n.inCompany = map[string]string{carol: ""}
	round(t, b)
	checkBundled(t, b, alice)
	settled(t, b, n, "0x1")
	checkBundled(t, b, bob)
	settled(t, b, n, "0x1")
	checkBundled(t, b, carol)
	settled(t, b, n, "0x1")
	db.checkState(t, bad, store.Included, "")
}

// A shared bundle that reverts costs once, is nobody's fault, and does not
// happen again: whoever is at fault finds himself alone in the next.
func TestShareReverts(t *testing.T) {
	b, n, db := newSharing(t)
	n.charged = `,"gasUsed":"0x186a0","effectiveGasPrice":"0x5f5e10d"`
	const cost = 100_000 * 100_000_013
	good := add(t, b, smallOp(t, alice, 0, 2e8))
	bad := add(t, b, smallOp(t, bob, 0, 2e8))
	round(t, b)
	checkBundled(t, b, alice, bob)
	n.output = failedAt(1, "AA23 reverted")

	// The process fails after the first of them is noted.
	n.mine(b.wallet.last().Hash, "0x0")
	db.fail, db.failAfter = errors.New("no database"), 1
	if _, err := b.round(context.Background()); !errors.Is(err, db.fail) {
		t.Errorf("got %v", err)
	}
	db.fail = nil
	round(t, b)
	if db.lost != cost || len(db.blamed) != 0 {
		t.Errorf("lost %d, blamed %v", db.lost, db.blamed)
	}
	db.checkState(t, bad, store.Pending, "")
	checkBundled(t, b, alice)
	settled(t, b, n, "0x1")
	db.checkState(t, good, store.Included, "")
	other := add(t, b, smallOp(t, carol, 0, 2e8))
	checkBundled(t, b, bob)
	settled(t, b, n, "0x0")
	db.checkState(t, bad, store.Failed, "AA23 reverted")
	// The fake's receipts have no events, so the one between lost its cost too.
	if !slices.Equal(db.blamed, []string{bob}) || db.lost != 3*cost {
		t.Errorf("lost %d, blamed %v", db.lost, db.blamed)
	}

	checkBundled(t, b, carol)
	settled(t, b, n, "0x1")
	db.checkState(t, other, store.Included, "")
	add(t, b, smallOp(t, alice, 1, 2e8))
	add(t, b, smallOp(t, carol, 1, 2e8))
	round(t, b)
	checkBundled(t, b, alice) // still apart
	b.apartUntil = time.Now()
	add(t, b, smallOp(t, ourFactory, 0, 2e8))
	settled(t, b, n, "0x1")
	checkBundled(t, b, carol, ourFactory)
}

// Someone else includes one of them first. The others lose nothing.
func TestShareIncludedElsewhere(t *testing.T) {
	b, n, db := newSharing(t)
	first := add(t, b, smallOp(t, alice, 0, 2e8))
	other := add(t, b, smallOp(t, bob, 0, 2e8))
	round(t, b)
	n.output = failedOp("AA25 invalid account nonce")
	n.invalid[alice] = "AA25 invalid account nonce"
	settled(t, b, n, "0x0")
	db.checkState(t, first, store.Dropped, "AA25 invalid account nonce")
	db.checkState(t, other, store.Sent, "")
	if len(db.blamed) != 0 {
		t.Errorf("blamed %v", db.blamed)
	}
}

// When one of them would make the bundle revert it is cancelled, and the
// others go without that one.
func TestShareCancelled(t *testing.T) {
	b, n, db := newSharing(t)
	good := add(t, b, smallOp(t, alice, 0, 2e8))
	bad := add(t, b, smallOp(t, bob, 0, 2e8))
	add(t, b, smallOp(t, carol, 0, 2e8))
	round(t, b)
	n.block++
	n.invalid[bob] = "AA23 reverted"
	round(t, b)
	if tx := n.broadcasts(2); !tx.Cancel {
		t.Fatal("not cancelled")
	}
	delete(n.invalid, bob) // as one that does this again and again
	settled(t, b, n, "0x1")
	db.checkState(t, good, store.Sent, "")
	db.checkState(t, bad, store.Pending, "")
	if got := bundled(t, b); slices.Contains(got, bob) || len(got) != 2 {
		t.Errorf("sent %v", got)
	}
}

// Replacing an operation while its bundle is made does not hold up the others.
func TestShareReplacedMeanwhile(t *testing.T) {
	b, n, db := newSharing(t)
	old := add(t, b, smallOp(t, alice, 0, 2e8))
	add(t, b, smallOp(t, bob, 0, 2e8))
	add(t, b, smallOp(t, carol, 0, 2e8))
	var next string
	n.meanwhile = func() {
		if len(n.dryRuns) == 3 {
			next = "0x02"
			db.AddPoolOp(context.Background(), store.PoolOp{Hash: next, Sender: alice, Nonce: "0", State: store.Pending}, old)
		}
	}
	round(t, b)
	checkBundled(t, b, bob, carol)
	db.checkState(t, old, store.Dropped, "replaced by "+next)
	db.checkState(t, next, store.Pending, "")
}

// An operation whose validation reads another one's account waits for the next
// bundle (STO-041).
func TestShareStorage(t *testing.T) {
	b, n, _ := newSharing(t)
	n.stake = 1e17
	n.rules = ruleTrace(`{"type":"CALL","to":"` + alice + `","accessedSlots":{"reads":{"0x03":["0x00"]}}}`)
	add(t, b, smallOp(t, alice, 0, 2e8))
	add(t, b, smallOp(t, bob, 0, 2e8))
	add(t, b, smallOp(t, carol, 0, 2e8))
	round(t, b)
	checkBundled(t, b, alice)
	settled(t, b, n, "0x1")
	checkBundled(t, b, bob, carol)
}

// The lowest fees in a bundle are its ceiling, so sponsored operations keep to
// themselves.
func TestShareSponsored(t *testing.T) {
	b, n, _ := newSponsor(t)
	b.most = MaxBundle
	cheap := func(sender string) aa.Op {
		op := smallOp(t, sender, 0, 15)
		op.MaxPriorityFeePerGas = big.NewInt(1)
		withPaymaster(&op, ourPaymaster)
		b.sponsor.approve(&op, 19480, uint64(time.Now().Add(SponsorLife).Unix()), true)
		return op
	}
	add(t, b, cheap(alice))
	add(t, b, cheap(bob))
	add(t, b, smallOp(t, carol, 0, 2e8))
	add(t, b, smallOp(t, ourFactory, 0, 2e8))
	round(t, b)
	checkBundled(t, b, carol, ourFactory)
	settled(t, b, n, "0x1")
	checkBundled(t, b, alice, bob)
	if tx := n.broadcasts(2); tx.Tip != 1 {
		t.Errorf("sent at %+v", tx.Fees)
	}
}

func TestShareRefused(t *testing.T) {
	b, n, db := newSharing(t)
	first := add(t, b, smallOp(t, alice, 0, 2e8))
	second := add(t, b, smallOp(t, bob, 0, 2e8))
	n.refuse = "transaction rejected"
	for _, want := range []string{store.Pending, store.Dropped} {
		if again, err := b.round(context.Background()); !again || err != nil {
			t.Errorf("again %t, %v", again, err)
		}
		if got := db.find(first).State; got != want {
			t.Errorf("the first is %s, want %s", got, want)
		}
	}
	n.refuse = ""
	round(t, b)
	db.checkState(t, second, store.Sent, "")
}

// A reorg takes a bundle out of its block, and its nonce ends in a cancellation.
func TestTakenBack(t *testing.T) {
	b, n, db := newSharing(t)
	hash := add(t, b, smallOp(t, alice, 0, 2e8))
	round(t, b)
	settled(t, b, n, "0x1")
	db.checkState(t, hash, store.Included, "")
	if err := b.record(context.Background(), &Outcome{Hash: "0x01", Status: Cancelled}); err != nil {
		t.Fatal(err)
	}
	db.checkState(t, hash, store.Pending, "")
}

func tick(t *testing.T, b *Bundler) {
	t.Helper()
	if err := b.tick(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Of a burst the first goes out in the block it came in. The others wait for
// its outcome and share what follows.
func TestSentWithinABlock(t *testing.T) {
	b, n, db := newSharing(t)
	tick(t, b)
	var hashes []string
	for i := range 20 {
		hashes = append(hashes, add(t, b, smallOp(t, fmt.Sprintf("0x900%037x", i), 0, 2e8)))
		tick(t, b)
	}
	if len(n.got) != 1 || len(bundled(t, b)) != 1 {
		t.Fatalf("%d transactions in the first block", len(n.got))
	}
	n.mine(b.wallet.last().Hash, "0x1")
	n.block--
	tick(t, b)
	if !b.wallet.Outstanding() {
		t.Error("the outcome was looked for before the next block")
	}
	n.block++
	tick(t, b)
	for b.wallet.Outstanding() {
		n.mine(b.wallet.last().Hash, "0x1")
		tick(t, b)
	}
	for _, h := range hashes {
		if s := db.find(h).State; s != store.Included {
			t.Errorf("%s is %s", h, s)
		}
	}
	if len(n.got) != 3 { // 1, 10 and 9
		t.Errorf("%d bundles", len(n.got))
	}
}

// An operation that cannot go now is looked at once in a block.
func TestNotDueWithinABlock(t *testing.T) {
	b, n, _ := newBundler(t)
	add(t, b, testOp(t, alice, 0, 2e8))
	base := n.base
	n.base = 3e8
	tick(t, b)
	n.base = base
	tick(t, b)
	if len(n.got) != 0 {
		t.Error("looked at twice")
	}
	n.block++
	tick(t, b)
	if len(n.got) != 1 {
		t.Error("not sent in the next block")
	}
}

// Bundles the node cannot run together are taken apart.
func TestShareNodeGivesUp(t *testing.T) {
	b, n, db := newSharing(t)
	add(t, b, smallOp(t, alice, 0, 2e8))
	other := add(t, b, smallOp(t, bob, 0, 2e8))
	n.meanwhile = func() {
		if len(n.dryRuns) == 2 { // each has run alone
			n.failing = map[string]bool{bob: true}
		}
	}
	round(t, b)
	checkBundled(t, b, alice)
	db.checkState(t, other, store.Pending, "")
}
