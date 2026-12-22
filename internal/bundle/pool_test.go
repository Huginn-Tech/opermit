package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

var _ poolStorage = (*store.DB)(nil)

// memoryPool does in memory what store.DB does in PostgreSQL. Its index holds
// what a test puts in.
type memoryPool struct {
	ops    []store.PoolOp
	fail   error // answer to every change of state
	lost   uint64
	blamed []string // once for every bundle

	known   uint64
	asked   string // what KnownGas was asked for
	indexed []store.Op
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
	if p.fail != nil {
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

func (p *memoryPool) AddLoss(_ context.Context, _ string, wei uint64, blamed string) error {
	p.lost += wei
	if blamed != "" {
		p.blamed = append(p.blamed, blamed)
	}
	return nil
}

func (p *memoryPool) Lost(context.Context) (uint64, error) { return p.lost, nil }

func (p *memoryPool) Banned(_ context.Context, sender, factory, paymaster string) (string, error) {
	times := map[string]int{}
	for _, a := range p.blamed {
		times[a]++
	}
	for _, a := range []string{sender, factory, paymaster} {
		if times[a] >= 3 || a == sender && times[a] > 0 {
			return a, nil
		}
	}
	return "", nil
}

func (p *memoryPool) KnownGas(_ context.Context, entryPoint, sender, factory string, signatureBytes int) (uint64, error) {
	p.asked = fmt.Sprintln(entryPoint, sender, factory, signatureBytes)
	return p.known, nil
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

func (p *memoryPool) Meta(context.Context, string) (string, error) { return "1000", nil }

// newBundler has a node on which every operation is valid.
func newBundler(t *testing.T) (*Bundler, *walletNode, *memoryPool) {
	t.Helper()
	w, n := newWallet(t)
	_, _, n.trace = recorded(t, "valid")
	n.invalid = map[string]string{}
	db := &memoryPool{}
	return New(n.client, db, w), n, db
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
	// Once dropped it may come back.
	db.ops[0].State = store.Dropped
	add(t, b, op)
	db.checkState(t, hash, store.Pending, "")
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
		}},
		{"high verification limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.VerificationGasLimit = big.NewInt(maxValidationGas + 1)
		}},
		{"high call limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallGasLimit = big.NewInt(10_000_000)
		}},
		{"huge call limit", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallGasLimit = new(big.Int).Lsh(big.NewInt(1), 100)
		}},
		{"too large", -32602, 0, func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.CallData = make([]byte, maxOpSize)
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
			for i := range maxPerEntity {
				db.ops = append(db.ops, store.PoolOp{Hash: fmt.Sprint(i), Sender: fmt.Sprint(i), Paymaster: bob, State: store.Pending})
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
			if c.code == aa.Throttled && r.Data["sender"] != alice && r.Data["paymaster"] != bob {
				t.Errorf("data %v", r.Data)
			}
		})
	}
}

func TestAddReplaces(t *testing.T) {
	b, _, db := newBundler(t)
	first := add(t, b, testOp(t, alice, 7, 200_000_000))

	refused(t, b, testOp(t, alice, 7, 219_999_999), -32602)
	onlyMax := testOp(t, alice, 7, 220_000_000)
	onlyMax.MaxPriorityFeePerGas = big.NewInt(200_000_000)
	refused(t, b, onlyMax, -32602)
	db.checkState(t, first, store.Pending, "")

	second := add(t, b, testOp(t, alice, 7, 220_000_000))
	db.checkState(t, first, store.Dropped, "replaced by "+second)
	db.checkState(t, second, store.Pending, "")
}

func TestAddSenderLimit(t *testing.T) {
	b, _, db := newBundler(t)
	for i := range int64(maxPerSender) {
		add(t, b, testOp(t, alice, i, 2e8))
	}
	if r := refused(t, b, testOp(t, alice, maxPerSender, 2e8), -32504); r.Data["sender"] != alice {
		t.Errorf("data %v", r.Data)
	}
	add(t, b, testOp(t, bob, 0, 2e8))
	add(t, b, testOp(t, alice, 0, 3e8)) // takes the place of the first
	if len(db.ops) != maxPerSender+2 {
		t.Errorf("%d operations", len(db.ops))
	}
}

func TestTransactionGas(t *testing.T) {
	// 66,612 for the calldata, 30,000 for the EntryPoint, 6,126,830 to verify
	// and 38,376 to call, which takes 49,144; then a twentieth more.
	op, input, _ := recorded(t, "valid")
	if gas, err := transactionGas(op, input); err != nil || gas != 6_586_215 {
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
	if gas, err := transactionGas(op, input); err != nil || gas != 21_000+10*tokens {
		t.Errorf("got %d, %v, want %d", gas, err, 21_000+10*tokens)
	}
}
