package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

var _ poolStorage = (*store.DB)(nil)

// memoryPool does in memory what store.DB does in PostgreSQL. Its index holds
// what a test puts in.
type memoryPool struct {
	ops    []store.PoolOp
	fail   error // answer to every change of state, after as many as failAfter
	lost   uint64
	blamed []string // once for every bundle

	included  map[string]int // operations of a factory or a paymaster in the last day
	failAfter int
	losses    map[string]bool // by transaction

	known   uint64
	own     bool
	asked   string // what KnownGas was asked for
	indexed []store.Op

	spent     uint64 // by the sponsor's paymaster
	sponsored int    // operations of every account that asks
	nonces    []store.Nonce

	approving sync.Mutex
	approvals map[store.Nonce]approval
	unwritten error // answer to an approval

	genesis string
}

type approval struct {
	cost uint64
	ends time.Time
}

func (p *memoryPool) LivePool(context.Context) ([]store.PoolOp, error) {
	var live []store.PoolOp
	for _, o := range p.ops {
		if o.State == store.Pending || o.State == store.Sent {
			o.UserOp = nil
			live = append(live, o)
		}
	}
	return live, nil
}

func (p *memoryPool) find(hash string) *store.PoolOp {
	for i := range p.ops {
		if p.ops[i].Hash == hash {
			return &p.ops[i]
		}
	}
	return nil
}

func (p *memoryPool) PoolOp(_ context.Context, hash string) (*store.PoolOp, error) {
	return p.find(hash), nil
}

func (p *memoryPool) AddPoolOp(ctx context.Context, op store.PoolOp, replaces string) error {
	if replaces != "" {
		p.MovePoolOp(ctx, replaces, store.Pending, store.Dropped, "replaced by "+op.Hash)
	}
	p.ops = slices.DeleteFunc(p.ops, func(o store.PoolOp) bool { return o.Hash == op.Hash })
	p.ops = append(p.ops, op)
	return nil
}

func (p *memoryPool) MovePoolOp(_ context.Context, hash, from, to, reason string) (bool, error) {
	if p.failAfter--; p.fail != nil && p.failAfter < 0 {
		return false, p.fail
	}
	o := p.find(hash)
	if o == nil || o.State != from {
		return false, nil
	}
	o.State, o.Reason = to, reason
	if to == store.Failed || to == store.Dropped {
		o.UserOp = json.RawMessage("null")
	}
	return true, nil
}

func (p *memoryPool) PrunePool(context.Context) error { return nil }

func (p *memoryPool) AddApproval(_ context.Context, of store.Nonce, cost uint64, ends time.Time) error {
	p.approving.Lock()
	defer p.approving.Unlock()
	if p.unwritten != nil {
		return p.unwritten
	}
	if a := p.approvals[of]; a.ends.After(time.Now()) {
		cost = max(cost, a.cost)
	}
	if p.approvals == nil {
		p.approvals = map[store.Nonce]approval{}
	}
	p.approvals[of] = approval{cost, ends}
	return nil
}

func (p *memoryPool) Approvals(context.Context) (map[store.Nonce]uint64, error) {
	p.approving.Lock()
	defer p.approving.Unlock()
	open := map[store.Nonce]uint64{}
	for of, a := range p.approvals {
		if a.ends.After(time.Now()) {
			open[of] = a.cost
		}
	}
	return open, nil
}

func (p *memoryPool) AddLoss(_ context.Context, tx string, wei uint64, blamed string) error {
	if p.losses[tx] {
		return nil
	}
	if p.losses == nil {
		p.losses = map[string]bool{}
	}
	p.losses[tx] = true
	p.lost += wei
	if blamed != "" {
		p.blamed = append(p.blamed, blamed)
	}
	return nil
}

func (p *memoryPool) Lost(context.Context) (uint64, error) { return p.lost, nil }

func (p *memoryPool) Banned(_ context.Context, _, sender, factory, paymaster string) (string, error) {
	times := map[string]int{}
	for _, a := range p.blamed {
		times[a]++
	}
	for _, a := range []string{sender, factory, paymaster} {
		if times[a] >= 3 && times[a]*10 > p.included[a] || a == sender && times[a] > 0 {
			return a, nil
		}
	}
	return "", nil
}

func (p *memoryPool) KnownGas(_ context.Context, entryPoint, sender, factory string, signatureBytes int) (uint64, bool, error) {
	p.asked = fmt.Sprintln(entryPoint, sender, factory, signatureBytes)
	return p.known, p.own, nil
}

func (p *memoryPool) OpsByHash(_ context.Context, hash string) ([]store.Op, error) {
	var ops []store.Op
	for _, o := range p.indexed {
		if o.Hash == hash {
			ops = append(ops, o)
		}
	}
	return ops, nil
}

func (p *memoryPool) SponsorSpent(context.Context, string, string) (uint64, error) {
	return p.spent, nil
}

func (p *memoryPool) SponsoredOps(context.Context, string, string, string) (int, error) {
	return p.sponsored, nil
}

func (p *memoryPool) SponsoredNonces(context.Context, string, string) ([]store.Nonce, error) {
	return p.nonces, nil
}

func (p *memoryPool) Meta(_ context.Context, key string) (string, error) {
	if key == store.Genesis {
		return p.genesis, nil
	}
	return "1000", nil
}

// newBundler has a node on which every operation is valid.
func newBundler(t *testing.T) (*Bundler, *walletNode, *memoryPool) {
	t.Helper()
	w, n := newWallet(t)
	_, _, n.trace = recorded(t, "valid")
	n.invalid = map[string]string{}
	db := &memoryPool{}
	b := New(n.client, db, w, nil)
	b.verifiers, b.most = aa.Verifiers, 1
	return b, n, db
}

const (
	alice = "0xa11ce00000000000000000000000000000000001"
	bob   = "0xb0b0000000000000000000000000000000000002"
	carol = "0xca40100000000000000000000000000000000003"
)

// testOp is the recorded valid operation as another sender's, without a
// factory and with both fees the same.
func testOp(t *testing.T, sender string, nonce int64, fee uint64) aa.Op {
	t.Helper()
	op, _, _ := recorded(t, "valid")
	op.Sender, op.Nonce, op.InitCode = sender, big.NewInt(nonce), nil
	op.MaxFeePerGas = new(big.Int).SetUint64(fee)
	op.MaxPriorityFeePerGas = op.MaxFeePerGas
	return op
}

func add(t *testing.T, b *Bundler, op aa.Op) string {
	t.Helper()
	hash, err := b.Add(context.Background(), op)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// refused checks that an operation does not enter the pool.
func refused(t *testing.T, b *Bundler, op aa.Op, code int) *aa.Rejection {
	t.Helper()
	_, err := b.Add(context.Background(), op)
	var r *aa.Rejection
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want a rejection with %d", err, code)
	}
	if r.Code != code {
		t.Fatalf("got %d %q, want %d", r.Code, r.Message, code)
	}
	return r
}

// checkState checks where an operation stands in the pool.
func (p *memoryPool) checkState(t *testing.T, hash, state, reason string) {
	t.Helper()
	o := p.find(hash)
	if o == nil {
		t.Fatalf("%s is not in the pool", hash)
	}
	if o.State != state || o.Reason != reason {
		t.Fatalf("%s is %s, %q, want %s, %q", o.Sender, o.State, o.Reason, state, reason)
	}
}

func TestAdd(t *testing.T) {
	b, n, db := newBundler(t)
	op, _, _ := recorded(t, "valid")
	op.MaxFeePerGas, op.MaxPriorityFeePerGas = big.NewInt(3e8), big.NewInt(2e8)
	hash := add(t, b, op)
	if want := op.Hash("0.7", EntryPoint, big.NewInt(19480)); hash != want {
		t.Errorf("hash %s, want %s", hash, want)
	}
	db.checkState(t, hash, store.Pending, "")
	o := db.ops[0]
	if o.Sender != op.Sender || o.Nonce != "0" || o.Factory != op.Factory() || o.Paymaster != "" ||
		o.Fees != (eth.Fees{Max: 3e8, Tip: 2e8}) || o.ValidUntil != 0 || time.Since(o.Received) > time.Minute {
		t.Errorf("stored %+v", o)
	}
	stored, err := aa.ParseOp(o.UserOp)
	if err != nil || b.hash(stored) != hash || !bytes.Equal(stored.Signature, op.Signature) {
		t.Errorf("stored another operation, %v", err)
	}

	// Sent again, it is only looked up.
	if again := add(t, b, op); again != hash || len(db.ops) != 1 || n.simulations != 1 {
		t.Errorf("%d operations after %d simulations", len(db.ops), n.simulations)
	}
	// It ran as its bundle will.
	if n.simulated["from"] != b.wallet.Address || n.simulated["maxFeePerGas"] != hexGas(firstFees.Max) {
		t.Errorf("simulated in %v", n.simulated)
	}
	// Once dropped it may come back, and after a reorg.
	for _, state := range []string{store.Dropped, store.Included} {
		db.ops[0].State = state
		add(t, b, op)
		db.checkState(t, hash, store.Pending, "")
	}
	// Sent again after its block, it is known although its nonce is used.
	db.ops[0].State = store.Included
	n.trace, err = json.Marshal(eth.Call{Output: failedOp("AA25 invalid account nonce"), Error: "execution reverted"})
	if err != nil {
		t.Fatal(err)
	}
	if again := add(t, b, op); again != hash {
		t.Errorf("sent again after its block: %s", again)
	}
	db.checkState(t, hash, store.Included, "")
}

// Fees of operations that were mined on 22 December, with the base fee at 7
// wei and a suggested tip of 100,000,006.
func TestAddMinedFees(t *testing.T) {
	for _, fees := range []eth.Fees{
		{Max: 100_000_014, Tip: 100_000_006}, // an LMS account, 0x13a13711…
		{Max: 100_000_000, Tip: 100_000_000}, // the creation of one, 0xc35475ff…
		{Max: 1_000_000_000, Tip: 100_000_000},
	} {
		b, n, _ := newBundler(t)
		n.tip = 100_000_006 * 9 / 10
		op := testOp(t, alice, 0, fees.Max)
		op.MaxPriorityFeePerGas = new(big.Int).SetUint64(fees.Tip)
		add(t, b, op)
	}
}

// The largest operation fits a request as the public side passes it on.
func TestLargestOperationFits(t *testing.T) {
	op := testOp(t, alice, 0, 2e8)
	withPaymaster(&op, bob)
	op.InitCode = eth.Bytes(carol)
	op.Nonce = new(big.Int).Lsh(big.NewInt(1), 255)
	op.CallData = make([]byte, MaxOpSize-len(op.InitCode)-len(op.PaymasterAndData)-len(op.Signature))
	if err := checkSize(op); err != nil {
		t.Fatal(err)
	}
	if n := len(rpcBody(t, "eth_sendUserOperation", op.Fields("0.7"), EntryPoint)); n < 2*MaxOpSize || n > maxBody-4096 {
		t.Errorf("a request of %d bytes", n)
	}
}

// An estimate says before the account signs what a send would say after.
func TestEstimateFees(t *testing.T) {
	b, _, _ := newBundler(t)
	op := testOp(t, alice, 0, 1e8)
	_, estimated := b.Estimate(context.Background(), op, nil)
	_, sent := b.Add(context.Background(), op)
	var r *aa.Rejection
	if !errors.As(estimated, &r) || sent == nil || estimated.Error() != sent.Error() {
		t.Errorf("estimate: %v, send: %v", estimated, sent)
	}
	op.MaxPriorityFeePerGas = new(big.Int) // not filled in yet
	if _, err := b.Estimate(context.Background(), op, nil); !errors.As(err, &r) {
		t.Errorf("low maximum alone: %v", err)
	}
	op.MaxFeePerGas = big.NewInt(2e8)
	if _, err := b.Estimate(context.Background(), op, nil); err != nil {
		t.Errorf("maximum alone: %v", err)
	}
}

// A verifier counts only with the code its gas was measured on.
func TestCheckVerifiers(t *testing.T) {
	b, _, _ := newBundler(t)
	b.node, _ = fakeNode(t, `"result":"0x6001"`)
	if err := b.checkVerifiers(context.Background()); err != nil || len(b.verifiers) != 0 {
		t.Errorf("%d verifiers, %v", len(b.verifiers), err)
	}
	b.node, _ = fakeNode(t, `"error":{"code":-32000,"message":"busy"}`)
	if err := b.checkVerifiers(context.Background()); err == nil {
		t.Error("no error without an answer")
	}
}

func withPaymaster(op *aa.Op, address string) {
	op.PaymasterAndData = append(eth.Bytes(address), make([]byte, 32)...)
}

func TestAddRefused(t *testing.T) {
	cases := []struct {
		name      string
		code      int
		simulated int
		change    func(op *aa.Op, n *walletNode, db *memoryPool)
	}{
		{"low tip", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.MaxPriorityFeePerGas = big.NewInt(100_000_005)
		}},
		{"no room for the base fee", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.MaxFeePerGas = big.NewInt(100_000_014)
			op.MaxPriorityFeePerGas = big.NewInt(100_000_006)
		}},
		{"low preVerificationGas", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.PreVerificationGas = big.NewInt(50_000)
			op.MaxFeePerGas, op.MaxPriorityFeePerGas = big.NewInt(int64(firstFees.Max)), big.NewInt(int64(firstFees.Tip))
		}},
		{"high verification limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.VerificationGasLimit = big.NewInt(MaxValidationGas + 1)
		}},
		{"high call limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallGasLimit = big.NewInt(10_000_000)
		}},
		{"huge call limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallGasLimit = new(big.Int).Lsh(big.NewInt(1), 100)
		}},
		{"too large", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallData = make([]byte, MaxOpSize)
		}},
		{"nonce on its way", -32602, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) {
			db.ops = []store.PoolOp{{Hash: "0x01", Sender: op.Sender, Nonce: "0", State: store.Sent}}
		}},
		{"sender is a paymaster", -32502, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) {
			db.ops = []store.PoolOp{{Hash: "0x01", Sender: bob, Nonce: "0", Paymaster: op.Sender, State: store.Pending}}
		}},
		{"paymaster is a sender", -32502, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) {
			withPaymaster(op, bob)
			db.ops = []store.PoolOp{{Hash: "0x01", Sender: bob, Nonce: "0", State: store.Pending}}
		}},
		{"paymaster at its limit", -32504, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) {
			withPaymaster(op, bob)
			for i := range MaxPerEntity {
				db.ops = append(db.ops, store.PoolOp{Hash: fmt.Sprint(i), Sender: fmt.Sprint(i), Paymaster: bob, State: store.Pending})
			}
		}},
		{"factory at its limit", -32504, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) {
			op.InitCode = eth.Bytes(bob)
			for i := range MaxPerEntity {
				db.ops = append(db.ops, store.PoolOp{Hash: fmt.Sprint(i), Sender: fmt.Sprint(i), Factory: bob, State: store.Pending})
			}
		}},
		{"full pool", -32603, 0, func(_ *aa.Op, _ *walletNode, db *memoryPool) {
			for i := range maxPool {
				db.ops = append(db.ops, store.PoolOp{Hash: fmt.Sprint(i), Sender: fmt.Sprint(i), State: store.Pending})
			}
		}},
		{"losses", -32603, 0, func(_ *aa.Op, _ *walletNode, db *memoryPool) { db.lost = maxLost }},
		{"banned sender", -32504, 0, func(op *aa.Op, _ *walletNode, db *memoryPool) { db.blamed = []string{op.Sender} }},
		{"bad signature", -32507, 1, func(_ *aa.Op, n *walletNode, _ *memoryPool) {
			_, _, n.trace = recorded(n.t, "bad-signature")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, n, db := newBundler(t)
			op := testOp(t, alice, 0, 2e8)
			c.change(&op, n, db)
			before := len(db.ops)
			r := refused(t, b, op, c.code)
			if len(db.ops) != before || n.simulations != c.simulated {
				t.Errorf("%d operations after %d simulations", len(db.ops), n.simulations)
			}
			if c.code == aa.Throttled && r.Data["sender"] != alice && r.Data["paymaster"] != bob && r.Data["factory"] != bob {
				t.Errorf("data %v", r.Data)
			}
		})
	}
}

// A price above the least pays for what preVerificationGas lacks, but not the
// fixed one of a sponsored operation.
func TestAddLowPreVerificationGas(t *testing.T) {
	b, _, _ := newSponsor(t)
	with := func(op aa.Op, gas int64) aa.Op {
		op.PreVerificationGas = big.NewInt(gas)
		return op
	}
	least := firstFees.Max
	add(t, b, with(testOp(t, alice, 0, least*5/4), 60_000))
	fixed := with(sponsored(t, b, bob, 0), 60_000)
	fixed.MaxPriorityFeePerGas = big.NewInt(5)
	for name, op := range map[string]aa.Op{
		"at the least price": with(testOp(t, bob, 0, least), 60_000),
		"sponsored":          fixed,
	} {
		if r := refused(t, b, op, -32602); !strings.HasPrefix(r.Message, "preVerificationGas must be at least ") {
			t.Errorf("%s: %q", name, r.Message)
		}
	}
	huge := with(testOp(t, bob, 0, least), 60_000) // both fit 120 bits
	huge.MaxFeePerGas = new(big.Int).Lsh(big.NewInt(1), 119)
	huge.MaxPriorityFeePerGas = huge.MaxFeePerGas
	add(t, b, huge)
}

func TestAddReplaces(t *testing.T) {
	b, _, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 7, 200_000_000))

	if r := refused(t, b, testOp(t, alice, 7, 219_999_999), -32602); strings.Contains(r.Message, "2") {
		t.Errorf("%q tells the fees of a pending operation", r.Message)
	}
	onlyMax := testOp(t, alice, 7, 220_000_000)
	onlyMax.MaxPriorityFeePerGas = big.NewInt(200_000_000)
	refused(t, b, onlyMax, -32602)
	db.checkState(t, first, store.Pending, "")

	second := add(t, b, testOp(t, alice, 7, 220_000_000))
	db.checkState(t, first, store.Dropped, "replaced by "+second)
	db.checkState(t, second, store.Pending, "")

	// A sponsored one cannot raise its fees.
	b, _, _ = newSponsor(t)
	add(t, b, sponsored(t, b, alice, 0))
	again := sponsored(t, b, alice, 0)
	again.MaxFeePerGas = big.NewInt(14)
	if r := refused(t, b, again, -32602); !strings.Contains(r.Message, "use another nonce key") {
		t.Errorf("got %q", r.Message)
	}
}

func TestAddSenderLimit(t *testing.T) {
	b, _, db := newBundler(t)
	for i := range int64(MaxPerSender) {
		add(t, b, testOp(t, alice, i, 2e8))
	}
	if r := refused(t, b, testOp(t, alice, MaxPerSender, 2e8), -32504); r.Data["sender"] != alice {
		t.Errorf("data %v", r.Data)
	}
	add(t, b, testOp(t, bob, 0, 2e8))
	add(t, b, testOp(t, alice, 0, 3e8)) // takes the place of the first
	if len(db.ops) != MaxPerSender+2 {
		t.Errorf("%d operations", len(db.ops))
	}
}

// A full pool still takes a replacement, which needs no place.
func TestAddReplacesInFullPool(t *testing.T) {
	b, _, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 0, 2e8))
	for i := range maxPool - 1 {
		db.ops = append(db.ops, store.PoolOp{Hash: fmt.Sprint(i), Sender: fmt.Sprint(i), State: store.Pending})
	}
	refused(t, b, testOp(t, bob, 0, 3e8), -32603)
	second := add(t, b, testOp(t, alice, 0, 3e8))
	db.checkState(t, first, store.Dropped, "replaced by "+second)
}

// The client is told what to look for.
func TestAddExplains(t *testing.T) {
	b, n, db := newSponsor(t)
	why := func(reason string, op aa.Op) string {
		t.Helper()
		var err error
		n.trace, err = json.Marshal(eth.Call{Output: failedOp(reason), Error: "execution reverted"})
		if err != nil {
			t.Fatal(err)
		}
		var r *aa.Rejection
		if _, err = b.Add(context.Background(), op); !errors.As(err, &r) || r.Message[:4] != reason[:4] {
			t.Fatalf("got %v", err)
		}
		return r.Message
	}
	op := testOp(t, alice, 0, 2e8)
	n.trace, _ = json.Marshal(eth.Call{Output: failedOp("AA24 signature error"), Error: "execution reverted"})
	if r := refused(t, b, op, -32507); r.Message != "AA24 signature error: the account signs the userOpHash in data" || r.Data["userOpHash"] != b.hash(op) {
		t.Errorf("got %+v", r)
	}
	if got := why("AA21 didn't pay prefund", op); got != "AA21 didn't pay prefund: "+prefund(op).String()+" wei from the account's balance and deposit" {
		t.Errorf("got %q", got)
	}
	if got := why("AA34 signature error", sponsored(t, b, alice, 0)); !strings.Contains(got, "call pm_getPaymasterData again") {
		t.Errorf("got %q", got)
	}
	if got := why("AA32 paymaster expired or not due", sponsored(t, b, alice, 0)); !strings.Contains(got, "call pm_getPaymasterData again") {
		t.Errorf("got %q", got)
	}
	// Without gas the verifier said no, whatever the signature.
	op.VerificationGasLimit = big.NewInt(600_000)
	n.trace, _ = json.Marshal(eth.Call{Output: failedOp("AA24 signature error"), Error: "execution reverted", Calls: []eth.Call{{
		To: alice, Input: aa.Selector("validateUserOp((address,uint256,bytes,bytes,bytes32,uint256,bytes32,bytes,bytes),bytes32,uint256)"),
		Calls: []eth.Call{{To: bob, Error: "out of gas"}},
	}}})
	if r := refused(t, b, op, -32507); r.Message != "AA24 signature error: a call ran out of gas, verificationGasLimit may be too low" {
		t.Errorf("got %q", r.Message)
	}
	if got := why("AA10 sender already constructed", op); got != "AA10 sender already constructed: leave out factory and factoryData" {
		t.Errorf("got %q", got)
	}
	// A pending nonce counts for the next one with the same key.
	n.nonce = 7
	key := new(big.Int).Lsh(big.NewInt(5), 64)
	db.ops = []store.PoolOp{{Hash: "0x01", Sender: alice, Nonce: new(big.Int).Add(key, big.NewInt(1)).String(), State: store.Pending}}
	for nonce, want := range map[int64]string{
		0: ": the next one with this key is 0x7",
		2: ": the nonce before it is pending, send this one after that or use another key",
		3: ": the next one with this key is 0x7",
	} {
		op := testOp(t, alice, 0, 2e8)
		op.Nonce.Add(key, big.NewInt(nonce))
		if got := why("AA25 invalid account nonce", op); got != "AA25 invalid account nonce"+want {
			t.Errorf("nonce %d: %q", nonce, got)
		}
	}
	if got := why("AA25 invalid account nonce", testOp(t, alice, 2, 2e8)); got != "AA25 invalid account nonce: the next one with this key is 0x7" {
		t.Errorf("another key: %q", got)
	}
	// The node does not know of the pool: this nonce is taken there.
	db.ops[0].Nonce = "7"
	if got := why("AA25 invalid account nonce", testOp(t, alice, 2, 2e8)); got != "AA25 invalid account nonce" {
		t.Errorf("the next one is pending: %q", got)
	}
	withPaymaster(&op, bob)
	if got := why("AA34 signature error", op); got != "AA34 signature error" {
		t.Errorf("another paymaster: %q", got)
	}
}

// A sender with a stake may have more waiting.
func TestAddStakedSender(t *testing.T) {
	b, n, _ := newBundler(t)
	n.stake = 1e17
	for i := range int64(MaxPerStaked) {
		add(t, b, testOp(t, alice, i, 2e8))
	}
	refused(t, b, testOp(t, alice, MaxPerStaked, 2e8), -32504)

	b, n, _ = newBundler(t)
	n.stake = 1e17 - 1
	for i := range int64(MaxPerSender) {
		add(t, b, testOp(t, alice, i, 2e8))
	}
	refused(t, b, testOp(t, alice, MaxPerSender, 2e8), -32504)
}

// A paymaster's deposit has to cover all that waits for it.
func TestAddPaymasterDeposit(t *testing.T) {
	b, n, db := newBundler(t)
	use := func(nonce int64) aa.Op {
		op := testOp(t, alice, nonce, 2e8)
		withPaymaster(&op, bob)
		return op
	}
	first := db.find(add(t, b, use(0)))
	if first.Prefund == 0 {
		t.Fatal("no prefund stored")
	}
	n.deposit = 3*int64(first.Prefund) - 1
	add(t, b, use(1))
	if r := refused(t, b, use(2), -32508); !strings.Contains(r.Message, "too low") || r.Data["paymaster"] != bob {
		t.Errorf("got %+v", r)
	}
	add(t, b, testOp(t, alice, 2, 2e8)) // which pays for itself
	n.deposit++
	add(t, b, use(3))
}

func TestTransactionGas(t *testing.T) {
	// 66,612 for the calldata, 30,000 for the EntryPoint, 6,126,830 to verify
	// and 38,376 to call, which takes 49,144; then a twentieth more.
	op, input, _ := recorded(t, "valid")
	if gas, err := transactionGas(input, op); err != nil || gas != 6_586_215 {
		t.Errorf("got %d, %v", gas, err)
	}

	// A lot of calldata that does little pays 40 gas a byte.
	op = op.WithGas(aa.Gas{})
	op.CallData = bytes.Repeat([]byte{1}, 12_000)
	input = aa.EncodeHandleOps([]aa.Op{op}, zeroAddress)
	var tokens uint64
	for _, x := range eth.Bytes(input) {
		if tokens++; x != 0 {
			tokens += 3
		}
	}
	if gas, err := transactionGas(input, op); err != nil || gas != 21_000+10*tokens {
		t.Errorf("got %d, %v, want %d", gas, err, 21_000+10*tokens)
	}
}

// Of the limit an operation sets for its validation less may be used, and then
// it pays less of its calldata.
func TestAddPreVerificationGasUsed(t *testing.T) {
	b, n, _ := newBundler(t)
	op := testOp(t, alice, 0, firstFees.Max)
	op.MaxPriorityFeePerGas = new(big.Int).SetUint64(firstFees.Tip)
	op.CallData, op.VerificationGasLimit = bytes.Repeat([]byte{1}, 12_000), big.NewInt(1_000_000)
	op.PreVerificationGas = new(big.Int).SetUint64(op.MinPreVerificationGas(1_000_000, 0))

	var trace eth.Call
	if err := json.Unmarshal(n.trace, &trace); err != nil {
		t.Fatal(err)
	}
	for i, c := range trace.Calls {
		if c.To == c.From { // innerHandleOp, with preVerificationGas in word 7 and preOpGas in word 14
			in := eth.Bytes(c.Input)
			word := func(i int) []byte { return in[4+32*i : 36+32*i] }
			new(big.Int).Add(new(big.Int).SetBytes(word(7)), big.NewInt(100_000)).FillBytes(word(14))
			trace.Calls[i].Input = eth.Hex(in)
		}
	}
	n.trace, _ = json.Marshal(trace)
	want := fmt.Sprintf("preVerificationGas must be at least %d", op.MinPreVerificationGas(100_000, 0))
	if r := refused(t, b, op, -32602); r.Message != want || n.simulations != 1 {
		t.Errorf("got %q after %d simulations, want %q", r.Message, n.simulations, want)
	}
}
