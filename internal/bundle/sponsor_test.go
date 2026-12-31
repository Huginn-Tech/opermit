package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

const (
	ourPaymaster = "0xda5e000000000000000000000000000000000004"
	ourFactory   = account.Factory
)

// newSponsor has a sponsor. The base fee is 7 wei.
func newSponsor(t *testing.T) (*Bundler, *walletNode, *memoryPool) {
	b, n, db := newBundler(t)
	b.sponsor = &Sponsor{Paymaster: ourPaymaster, key: walletKey}
	return b, n, db
}

// sponsored is an operation of testOp's with the paymaster's approval.
func sponsored(t *testing.T, b *Bundler, sender string, nonce int64) aa.Op {
	op := testOp(t, sender, nonce, 15)
	op.MaxPriorityFeePerGas = big.NewInt(1)
	withPaymaster(&op, ourPaymaster)
	b.sponsor.approve(&op, 19480, uint64(time.Now().Add(SponsorLife).Unix()), true)
	return op
}

// The digest is what viem makes of the fields SponsorPaymaster.approvalHash
// encodes.
func TestApprove(t *testing.T) {
	op := aa.Op{
		Sender: alice, Nonce: big.NewInt(7), InitCode: eth.Bytes("0xfac70000000000000000000000000000000000040102"), CallData: eth.Bytes("0xb61d27f6"),
		VerificationGasLimit: big.NewInt(1_500_000), CallGasLimit: big.NewInt(40_000), PreVerificationGas: big.NewInt(120_000),
		MaxPriorityFeePerGas: big.NewInt(1), MaxFeePerGas: big.NewInt(11),
	}
	withPaymaster(&op, ourPaymaster)
	op.PaymasterAndData[33], op.PaymasterAndData[34], op.PaymasterAndData[35] = 1, 0x86, 0xa0
	limits := string(op.PaymasterAndData)
	(&Sponsor{key: walletKey}).approve(&op, 19480, 1_766_500_000, true)
	p := op.PaymasterAndData
	if len(p) != 123 || string(p[:52]) != limits || eth.Hex(p[52:58]) != "0x0000694aa6a0" {
		t.Fatalf("got %x", p)
	}
	hash := approvalHash(op, 19480, p[:58])
	if got := eth.Hex(hash); got != "0xf867075574c5d46ba479bfb5f1286d620617b8f1f5bec73a88ff369b3169f6ee" {
		t.Errorf("digest %s", got)
	}
	key, _, err := ecdsa.RecoverCompact(append(p[122:123:123], p[58:122]...), hash)
	if err != nil || eth.Address(key) != eth.Address(walletKey.PubKey()) {
		t.Errorf("signed by %v, %v", key, err)
	}
}

// A client asks for the stub, estimates, asks for the approval and sends.
func TestSponsored(t *testing.T) {
	b, n, db := newSponsor(t)
	op := testOp(t, alice, 0, 15)
	op.MaxPriorityFeePerGas = big.NewInt(1)
	fields := op.Fields("0.7")
	ask7677 := func(method string, context ...any) map[string]any {
		t.Helper()
		res := ask(t, b, rpcBody(t, method, append([]any{fields, EntryPoint, "0x4c18"}, context...)...))
		var got map[string]any
		if json.Unmarshal(res.Result, &got); got["paymaster"] != ourPaymaster {
			t.Fatalf("%s: %s %+v", method, res.Result, res.Error)
		}
		return got
	}
	delete(fields, "signature")
	fields["paymasterPostOpGasLimit"] = "0x5000"
	stub := ask7677("pm_getPaymasterStubData")
	delete(fields, "paymasterPostOpGasLimit")
	if stub["paymasterPostOpGasLimit"] != "0x0" {
		t.Errorf("stub with %v for postOp", stub["paymasterPostOpGasLimit"])
	}
	if name, _ := stub["sponsor"].(map[string]any); name["name"] != "Opermit" {
		t.Errorf("stub %v", stub)
	}
	for k, v := range stub {
		fields[k] = v
	}
	fields["signature"] = eth.Hex(op.Signature)
	res := ask(t, b, rpcBody(t, "eth_estimateUserOperationGas", fields, EntryPoint))
	var gas map[string]string
	if json.Unmarshal(res.Result, &gas); gas["paymasterPostOpGasLimit"] != "0x0" {
		t.Errorf("estimate %s, %+v", res.Result, res.Error)
	}
	delete(fields, "signature")
	final := ask7677("pm_getPaymasterData", map[string]any{})
	if len(final) != 4 || len(stub["paymasterData"].(string)) != 2+2*71 || len(final["paymasterData"].(string)) != 2+2*71 {
		t.Errorf("%v, %v", stub, final)
	}
	if !strings.HasPrefix(stub["paymasterData"].(string), "0xffffffffffff55") {
		t.Errorf("the stub is %v", stub["paymasterData"])
	}
	if len(db.ops) != 0 {
		t.Error("an approval is in the pool")
	}

	for k, v := range final {
		fields[k] = v
	}
	fields["signature"] = eth.Hex(op.Signature)
	var hash string
	res = ask(t, b, rpcBody(t, "eth_sendUserOperation", fields, EntryPoint))
	if json.Unmarshal(res.Result, &hash); hash == "" {
		t.Fatalf("not taken: %+v", res.Error)
	}
	n.paid = 100_000 * 8
	round(t, b)
	db.checkState(t, hash, store.Sent, "")
	if tx := n.broadcasts(1); tx.Fees != (eth.Fees{Max: 10, Tip: 1}) || tx.Ceiling != (eth.Fees{Max: 15, Tip: 1}) {
		t.Errorf("sent at %+v up to %+v", tx.Fees, tx.Ceiling)
	}
}

func TestSponsorRefuses(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(op *aa.Op, n *walletNode, db *memoryPool)
		want   string
	}{
		{"dear tip", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.MaxPriorityFeePerGas = big.NewInt(2) }, "maxPriorityFeePerGas 1 wei and maxFeePerGas from 10 to 22 wei"},
		{"no tip", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.MaxPriorityFeePerGas = new(big.Int) }, "maxPriorityFeePerGas 1 wei and"},
		{"high maximum", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.MaxFeePerGas = big.NewInt(23) }, "from 10 to 22"},
		{"low maximum", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.MaxFeePerGas = big.NewInt(9) }, "from 10 to 22"},
		{"dear network", func(_ *aa.Op, n *walletNode, _ *memoryPool) { n.base = maxSponsorFee }, "above what is sponsored"},
		{"no account", func(op *aa.Op, n *walletNode, _ *memoryPool) {
			n.empty, op.MaxPriorityFeePerGas = alice, big.NewInt(2) // named before the fees
		}, "needs factory and factoryData"},
		{"enough for a day", func(_ *aa.Op, _ *walletNode, db *memoryPool) { db.sponsored = SponsorOps }, "has used its 30"},
		{"with one waiting", func(op *aa.Op, _ *walletNode, db *memoryPool) {
			db.sponsored = SponsorOps - 1
			db.ops = []store.PoolOp{{Hash: "0x01", Sender: alice, Paymaster: ourPaymaster, State: store.Pending}}
		}, "has used its 30"},
		{"banned", func(_ *aa.Op, _ *walletNode, db *memoryPool) { db.blamed = []string{alice} }, "is banned"},
		{"budget", func(_ *aa.Op, _ *walletNode, db *memoryPool) { db.spent = SponsorBudget - 1_000 }, "used up"},
		{"much gas", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.CallGasLimit = big.NewInt(8_000_000) }, "at most 10000000 are sponsored"},
		{"postOp gas", func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			withPaymaster(op, ourPaymaster)
			op.PaymasterAndData[51] = 1
		}, "paymasterPostOpGasLimit of a sponsored"},
		{"padding", func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.PreVerificationGas = big.NewInt(1_000_000) }, "preVerificationGas of a sponsored"},
	} {
		b, n, db := newSponsor(t)
		op := testOp(t, alice, 0, 15)
		op.MaxPriorityFeePerGas = big.NewInt(1)
		c.change(&op, n, db)
		raw, _ := json.Marshal(op.Fields("0.7"))
		got, err := b.sponsorData(context.Background(), raw, true)
		var r *aa.Rejection
		if !errors.As(err, &r) || !strings.Contains(r.Message, c.want) || got != nil {
			t.Errorf("%s: got %v, %v", c.name, got, err)
		}
	}

	// Only the stub is given for a placeholder price.
	b, _, _ := newSponsor(t)
	for _, c := range []struct {
		tip, max int64
		final    bool
		want     bool
	}{{1, 1, false, true}, {1, 1, true, false}, {2, 15, false, false}, {1, 23, false, false}} {
		op := testOp(t, alice, 0, uint64(c.max))
		op.MaxPriorityFeePerGas = big.NewInt(c.tip)
		raw, _ := json.Marshal(op.Fields("0.7"))
		if _, err := b.sponsorData(context.Background(), raw, c.final); (err == nil) != c.want {
			t.Errorf("fees %d and %d, final %t: %v", c.max, c.tip, c.final, err)
		}
	}

	// A new account, of any factory, with the maximum proposed at a base fee of 8.
	b, n, _ := newSponsor(t)
	n.empty = bob
	op := testOp(t, bob, 0, 17)
	op.InitCode, op.MaxPriorityFeePerGas = eth.Bytes(carol), big.NewInt(1)
	raw, _ := json.Marshal(op.Fields("0.7"))
	if _, err := b.sponsorData(context.Background(), raw, true); err != nil {
		t.Error(err)
	}

	for body, want := range map[string]string{
		rpcBody(t, "pm_getPaymasterData", map[string]any{}, EntryPoint, "0x1", nil): "the chain ID must be 0x4c18",
		rpcBody(t, "pm_getPaymasterData", map[string]any{}, EntryPoint):             "a chain ID and optionally a context",
		rpcBody(t, "pm_getPaymasterData", nil, EntryPoint, "0x4c18", nil):           "expected a user operation object",
	} {
		if res := ask(t, b, body); res.Error == nil || !strings.Contains(res.Error.Message, want) {
			t.Errorf("%s: %+v", want, res)
		}
	}
	b.sponsor = nil
	if res := ask(t, b, rpcBody(t, "pm_getPaymasterData", map[string]any{}, EntryPoint, "0x4c18", nil)); res.Error == nil || res.Error.Code != -32601 {
		t.Errorf("without a sponsor: %+v", res)
	}
}

// The low price is for our paymaster alone, whose signature the simulation
// checks.
func TestAddSponsored(t *testing.T) {
	b, _, db := newSponsor(t)
	other := sponsored(t, b, alice, 0)
	copy(other.PaymasterAndData, eth.Bytes(bob))
	refused(t, b, other, -32602)

	for i := range MaxOwn {
		add(t, b, sponsored(t, b, fmt.Sprintf("0xb0b%037x", i), 0))
	}
	refused(t, b, sponsored(t, b, alice, 0), -32504)
	add(t, b, testOp(t, alice, 0, 2e8)) // there is room for the others

	// The budget is counted again when an approval is used.
	b, _, db = newSponsor(t)
	db.spent = SponsorBudget - 2*MaxSponsorGas*15
	add(t, b, sponsored(t, b, alice, 0))
	add(t, b, sponsored(t, b, alice, 1))
	if r := refused(t, b, sponsored(t, b, alice, 2), -32504); r != budgetSpent {
		t.Errorf("got %v", r)
	}
	db.spent = SponsorBudget
	if s := simulate(t, b, sponsored(t, b, alice, 2), "latest"); s.Reason != budgetSpent.Message {
		t.Errorf("simulated: %q", s.Reason)
	}
	if s := simulate(t, b, sponsored(t, b, alice, 2), past); s.Reason == budgetSpent.Message {
		t.Error("the budget of today refuses an operation on an earlier block")
	}
	round(t, b)
	for _, o := range db.ops {
		db.checkState(t, o.Hash, store.Pending, "")
	}

	// Nobody can close our factory and paymaster by making them fail.
	b, _, db = newSponsor(t)
	db.blamed = []string{ourPaymaster, ourPaymaster, ourPaymaster, ourFactory, ourFactory, ourFactory}
	op := sponsored(t, b, alice, 0)
	op.InitCode = eth.Bytes(ourFactory)
	add(t, b, op)
}

// Nothing bans our own paymaster, so a sender could go on for ever with what is
// blamed on it.
func TestSponsoredReverts(t *testing.T) {
	for reason, want := range map[string]string{
		"AA36 over paymasterVerificationGasLimit": alice,
		"AA33 reverted":                  alice,
		"AA95 out of gas":                alice,
		"AA31 paymaster deposit too low": ourPaymaster,
	} {
		b, n, db := newSponsor(t)
		add(t, b, sponsored(t, b, alice, 0))
		round(t, b)
		n.output = failedOp(reason)
		settled(t, b, n, "0x0")
		if len(db.blamed) != 1 || db.blamed[0] != want {
			t.Errorf("%s: blamed %v", reason, db.blamed)
		}
	}
}

// A sponsored operation the network leaves waiting holds up the others once.
func TestSponsoredWaits(t *testing.T) {
	b, n, db := newSponsor(t)
	n.paid = 100_000 * 8
	cheap := add(t, b, sponsored(t, b, alice, 0))
	round(t, b)
	n.paid = 1e18
	paying := add(t, b, testOp(t, bob, 0, 2e8))
	n.block += cancelAfter
	round(t, b)
	if tx := n.broadcasts(2); !tx.Cancel {
		t.Fatal("not cancelled")
	}
	settled(t, b, n, "0x1")
	db.checkState(t, cheap, store.Pending, "")
	db.checkState(t, paying, store.Sent, "")
	settled(t, b, n, "0x1")
	db.checkState(t, cheap, store.Pending, "") // not at once again
	b.sponsorFrom = time.Now()
	round(t, b)
	db.checkState(t, cheap, store.Sent, "")

	// One that its sender made invalid does not stop the others'.
	n.block++
	n.invalid[alice] = "AA23 reverted"
	round(t, b)
	next := add(t, b, sponsored(t, b, bob, 0))
	settled(t, b, n, "0x1")
	db.checkState(t, cheap, store.Dropped, "AA23 reverted")
	db.checkState(t, next, store.Sent, "")
}

func TestStatus(t *testing.T) {
	b, n, db := newSponsor(t)
	n.empty = bob
	db.spent = SponsorBudget / 5
	add(t, b, sponsored(t, b, alice, 0))
	s, err := b.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Paused != "" || s.Fees != (Fees{"100000015", "100000006"}) || s.Sponsorship.Fees != (Fees{"15", "1"}) ||
		s.Sponsorship.Budget != "40000000000000000" || s.Sponsorship.Left != "31999999850000000" {
		t.Errorf("got %+v, %+v", s, s.Sponsorship)
	}
	for _, c := range []struct {
		sender, factory string
		want            bool
	}{{alice, "", true}, {bob, "", false}, {bob, carol, true}} {
		if d, err := b.decide(context.Background(), c.sender, c.factory); err != nil || d.Sponsored != c.want || c.want != (d.Reason == "") {
			t.Errorf("%+v: %+v, %v", c, d, err)
		}
	}
	db.lost = maxLost
	b.sponsor = nil
	if s, err := b.status(context.Background()); err != nil || !strings.Contains(s.Paused, "paused") || s.Sponsorship != nil {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestLoadSponsor(t *testing.T) {
	t.Setenv("SPONSOR_KEY", "")
	t.Setenv("SPONSOR_PAYMASTER", "")
	if s, err := LoadSponsor(); s != nil || err != nil {
		t.Errorf("got %+v, %v", s, err)
	}
	t.Setenv("SPONSOR_PAYMASTER", strings.ToUpper(ourPaymaster[2:]))
	if _, err := LoadSponsor(); err == nil {
		t.Error("no error without a key")
	}
	t.Setenv("SPONSOR_KEY", strings.Repeat("01", 32))
	if _, err := LoadSponsor(); err == nil {
		t.Error("no error for an address without 0x")
	}
	t.Setenv("SPONSOR_PAYMASTER", "0x"+strings.ToUpper(ourPaymaster[2:]))
	if s, err := LoadSponsor(); err != nil || s.Paymaster != ourPaymaster {
		t.Errorf("got %+v, %v", s, err)
	}
}

// An account cannot collect approvals and pass its limit with them later.
func TestAccountLimit(t *testing.T) {
	b, n, db := newSponsor(t)
	var last aa.Op
	spent := fmt.Sprintf("sender %s has used its %d sponsored operations for today, more within 24 hours", alice, SponsorOps)
	for i := range SponsorOps {
		last = sponsored(t, b, alice, int64(i))
		add(t, b, last)
		db.ops[i].State = store.Included
		db.sponsored++
	}
	next := sponsored(t, b, alice, SponsorOps)
	if r := refused(t, b, next, aa.Throttled); r.Message != spent {
		t.Errorf("got %v", r)
	}
	if s := simulate(t, b, next, "latest"); s.Reason != spent {
		t.Errorf("simulated: %q", s.Reason)
	}
	if s := simulate(t, b, next, past); s.Reason == spent {
		t.Error("the limit of today refuses an operation on an earlier block")
	}
	n.invalid[alice] = "AA25 invalid account nonce"
	if hash, err := b.Add(context.Background(), last); err != nil || hash != b.hash(last) {
		t.Errorf("the last one sent again: %q, %v", hash, err)
	}
}

// No approval is given for an operation the pool would refuse.
func TestApprovedIsTaken(t *testing.T) {
	b, _, db := newSponsor(t)
	db.spent = SponsorBudget - MaxSponsorGas*15 + 1
	op := testOp(t, alice, 0, 15)
	op.MaxPriorityFeePerGas = big.NewInt(1)
	raw, _ := json.Marshal(op.Fields("0.7"))
	if _, err := b.sponsorData(context.Background(), raw, true); err != budgetSpent {
		t.Errorf("got %v", err)
	}
	refused(t, b, sponsored(t, b, alice, 0), aa.Throttled)
}

// The budget counts an approval until it ends, since its operation need not come to us.
func TestApprovalsCount(t *testing.T) {
	b, _, db := newSponsor(t)
	approve := func(sender string, nonce int64) error {
		t.Helper()
		_, err := approval7677(t, b, sender, nonce)
		return err
	}
	cost := func(n int) string { return fmt.Sprint(SponsorBudget - n*MaxSponsorGas*15) }
	for i := range int64(SponsorOps + 1) { // approvals in its name use up none of an account's operations
		for range 2 { // a nonce is good for one operation, however often it is approved
			if err := approve(alice, i); err != nil {
				t.Fatalf("approval %d: %v", i, err)
			}
		}
	}
	add(t, b, sponsored(t, b, alice, 0)) // one of those approved
	if got, want := left(t, b), cost(SponsorOps+1); got != want {
		t.Errorf("left %s, want %s", got, want)
	}

	// A restart forgets none, not even one that is given again.
	b = New(b.node, db, b.wallet, b.sponsor)
	if err := approve(alice, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := left(t, b), cost(SponsorOps+1); got != want {
		t.Errorf("left %s after a restart, want %s", got, want)
	}

	// What is in a block is counted by the index alone.
	db.ops, db.nonces = nil, []store.Nonce{{Sender: alice, Nonce: "0"}, {Sender: alice, Nonce: "1"}}
	if got, want := left(t, b), cost(SponsorOps-1); got != want {
		t.Errorf("left %s, want %s", got, want)
	}

	b, _, db = newSponsor(t)
	db.spent = SponsorBudget - 2*MaxSponsorGas*15
	for nonce, want := range []error{nil, nil, budgetSpent} {
		if err := approve(alice, int64(nonce)); err != want {
			t.Errorf("approval %d of a budget for two: %v", nonce, err)
		}
	}
	if left := left(t, b); left != "0" {
		t.Errorf("left %s", left)
	}
	add(t, b, sponsored(t, b, alice, 1))
	for u, a := range db.approvals {
		db.approvals[u] = approval{a.cost, time.Now().Add(-time.Second)}
	}
	if err := approve(alice, 2); err != nil {
		t.Errorf("after the others ended: %v", err)
	}
}

// approval7677 asks for the paymaster's signature, as a client does.
func approval7677(t *testing.T, b *Bundler, sender string, nonce int64) (any, error) {
	t.Helper()
	op := testOp(t, sender, nonce, 15)
	op.MaxPriorityFeePerGas = big.NewInt(1)
	raw, _ := json.Marshal(op.Fields("0.7"))
	return b.sponsorData(context.Background(), raw, true)
}

// An approval that cannot be written down is not given.
func TestApprovalNotWritten(t *testing.T) {
	b, _, db := newSponsor(t)
	db.unwritten = errors.New("no answer")
	if got, err := approval7677(t, b, alice, 0); got != nil || err != db.unwritten {
		t.Errorf("got %v, %v", got, err)
	}
}

// Requests that arrive together get no more than the budget holds.
func TestApprovalsAtOnce(t *testing.T) {
	b, _, db := newSponsor(t)
	db.spent = SponsorBudget - 3*MaxSponsorGas*15
	var given atomic.Int32
	var all sync.WaitGroup
	for i := range 20 {
		op := testOp(t, alice, int64(i/2), 15) // each twice
		op.MaxPriorityFeePerGas = big.NewInt(1)
		raw, _ := json.Marshal(op.Fields("0.7"))
		all.Go(func() {
			if _, err := b.sponsorData(context.Background(), raw, true); err == nil {
				given.Add(1)
			} else if err != budgetSpent {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if n := len(db.approvals); n != 3 || given.Load() < 3 || given.Load() > 6 {
		t.Errorf("%d approvals for %d nonces", given.Load(), n)
	}
}

func left(t *testing.T, b *Bundler) string {
	t.Helper()
	s, err := b.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s.Sponsorship.Left
}

// An account that collects approvals gets no more than one that does not.
func TestSponsorOpsHeld(t *testing.T) {
	b, _, db := newSponsor(t)
	op := sponsored(t, b, alice, 0) // approved before the others were included
	db.sponsored = SponsorOps
	if _, err := b.Add(context.Background(), op); err == nil {
		t.Errorf("operation %d of the day is taken", SponsorOps+1)
	}
	if s := simulate(t, b, op, "latest"); s.Outcome != Rejected {
		t.Errorf("simulated: %+v", s)
	}
	if s := simulate(t, b, op, past); s.Code == aa.Throttled {
		t.Error("the operations of today refuse one on an earlier block")
	}
}

// The last operation of the day, sent again after its block, is known.
func TestSponsorLastSentAgain(t *testing.T) {
	b, _, db := newSponsor(t)
	op := sponsored(t, b, alice, 0)
	hash := add(t, b, op)
	db.find(hash).State, db.sponsored = store.Included, SponsorOps
	if again := add(t, b, op); again != hash {
		t.Errorf("got %s", again)
	}
}
