package bundle

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

const (
	maxPool      = 1000  // operations in the pool
	maxPerSender = 4     // of them from one sender, each with its own nonce key
	maxPerEntity = 10    // of them with one factory, or one paymaster
	maxOpSize    = 16384 // bytes

	// maxTransactionGas is the most one transaction may ask for (EIP-7825). A
	// simulation does not enforce it.
	maxTransactionGas = 1 << 24

	// maxLost is the loss in a day, in wei, that stops the bundler: 0.5 QMS.
	maxLost = 500_000_000_000_000_000
)

// poolStorage is the part of *store.DB the pool and the loop need.
type poolStorage interface {
	LivePool(ctx context.Context) ([]store.PoolOp, error)
	PoolOp(ctx context.Context, hash string) (*store.PoolOp, error)
	AddPoolOp(ctx context.Context, op store.PoolOp, replaces string) error
	MovePoolOp(ctx context.Context, hash, from, to, reason string) (bool, error)
	PrunePool(ctx context.Context) error
	AddLoss(ctx context.Context, tx string, wei uint64, blamed string) error
	Lost(ctx context.Context) (uint64, error)
	Banned(ctx context.Context, sender, factory, paymaster string) (string, error)

	// The index.
	KnownGas(ctx context.Context, entryPoint, sender, factory string, signatureBytes int) (uint64, error)
	OpsByHash(ctx context.Context, hash string) ([]store.Op, error)
	Meta(ctx context.Context, key string) (string, error)
}

// Bundler keeps a pool of operations and sends them one at a time.
type Bundler struct {
	node    *eth.Client
	db      poolStorage
	wallet  *Wallet     // for the loop only, but for its address and chain
	outcome *Outcome    // returned by the wallet and not yet recorded
	mu      sync.Mutex  // held while an operation enters the pool or is marked sent
	broke   atomic.Bool // the wallet could not pay for a bundle when the loop last looked
}

func New(node *eth.Client, db poolStorage, wallet *Wallet) *Bundler {
	return &Bundler{node: node, db: db, wallet: wallet}
}

// Add takes an operation into the pool and returns its hash. One that is
// refused is reported as an *aa.Rejection.
func (b *Bundler) Add(ctx context.Context, op aa.Op) (string, error) {
	// The simulation comes after everything that is cheaper.
	if err := checkSize(op); err != nil {
		return "", err
	}
	if _, err := transactionGas(op, b.input(op)); err != nil {
		return "", err
	}
	validation, _ := op.PaymasterGas()
	validation.Add(validation, op.VerificationGasLimit)
	if err := checkPreVerification(op, validation.Uint64()); err != nil {
		return "", err
	}
	if err := b.checkFunds(ctx); err != nil {
		return "", err
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return "", err
	}
	fees := feesOf(op)
	if !quote.Within(fees) {
		return "", refuse("maxFeePerGas must be at least %d and maxPriorityFeePerGas at least %d", quote.Max, quote.Tip)
	}
	fields, err := json.Marshal(op.Fields("0.7"))
	if err != nil {
		return "", err
	}
	entry := store.PoolOp{
		Hash:      b.hash(op),
		Sender:    op.Sender,
		Nonce:     op.Nonce.String(),
		Factory:   op.Factory(),
		Paymaster: op.Paymaster(),
		Fees:      fees,
		State:     store.Pending,
		UserOp:    fields,
	}
	if held, _, err := b.admit(ctx, entry); err != nil || held {
		return entry.Hash, err
	}

	v, err := Simulate(ctx, b.node, op)
	if err != nil {
		return "", err
	}
	if err := checkPreVerification(op, v.Gas); err != nil {
		return "", err
	}
	entry.ValidUntil = v.ValidUntil
	entry.Received = time.Now()

	// The pool may have changed since.
	b.mu.Lock()
	defer b.mu.Unlock()
	held, replaces, err := b.admit(ctx, entry)
	if err != nil || held {
		return entry.Hash, err
	}
	return entry.Hash, b.db.AddPoolOp(ctx, entry, replaces)
}

// admit checks an operation against the rest of the pool. It reports whether
// the pool holds it already, and else the hash of the one it replaces, if any.
func (b *Bundler) admit(ctx context.Context, op store.PoolOp) (held bool, replaces string, err error) {
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return false, "", err
	}
	var senders, factories, paymasters int
	for _, o := range live {
		if o.Hash == op.Hash {
			return true, "", nil
		}
		if o.Sender == op.Sender && o.Nonce == op.Nonce {
			if o.State == store.Sent {
				return false, "", refuse("an operation with this sender and nonce is already being included")
			}
			if least := raised(o.Fees, eth.Fees{}, 10); !least.Within(op.Fees) {
				return false, "", refuse("replacement underpriced: maxFeePerGas must be at least %d and maxPriorityFeePerGas at least %d", least.Max, least.Tip)
			}
			replaces = o.Hash
			continue
		}
		// An operation could make the other's validation fail.
		if op.Sender == o.Factory || op.Sender == o.Paymaster {
			return false, "", &aa.Rejection{Code: aa.RoleConflict, Message: fmt.Sprintf("sender %s is used as a different entity in another UserOperation currently in mempool", op.Sender)}
		}
		if o.Sender == op.Factory || o.Sender == op.Paymaster {
			return false, "", &aa.Rejection{Code: aa.RoleConflict, Message: fmt.Sprintf("%s is used as a sender entity in another UserOperation currently in mempool", o.Sender)}
		}
		if o.Sender == op.Sender {
			senders++
		}
		if op.Factory != "" && o.Factory == op.Factory {
			factories++
		}
		if op.Paymaster != "" && o.Paymaster == op.Paymaster {
			paymasters++
		}
	}
	if replaces == "" && len(live) >= maxPool {
		return false, "", &aa.Rejection{Code: internalError, Message: "the pool is full"}
	}

	banned, err := b.banned(ctx, op)
	if err != nil {
		return false, "", err
	}
	for _, e := range []struct {
		role, address string
		count, most   int
	}{
		{"sender", op.Sender, senders, maxPerSender},
		{"factory", op.Factory, factories, maxPerEntity},
		{"paymaster", op.Paymaster, paymasters, maxPerEntity},
	} {
		r := &aa.Rejection{Code: aa.Throttled, Data: map[string]string{e.role: e.address}}
		if banned != "" && e.address == banned {
			r.Message = fmt.Sprintf("%s %s is banned for a day after reverted bundles", e.role, e.address)
			return false, "", r
		}
		if e.count >= e.most {
			r.Message = fmt.Sprintf("%s %s already has %d operations in the pool", e.role, e.address, e.count)
			return false, "", r
		}
	}
	return false, replaces, nil
}

// banned returns an address the operation uses that is banned, or "".
func (b *Bundler) banned(ctx context.Context, op store.PoolOp) (string, error) {
	return b.db.Banned(ctx, op.Sender, op.Factory, op.Paymaster)
}

// Estimate returns the gas fields for an operation, with what the index knows
// of operations like it.
func (b *Bundler) Estimate(ctx context.Context, op aa.Op) (*aa.Gas, error) {
	if err := checkSize(op); err != nil {
		return nil, err
	}
	known, err := b.db.KnownGas(ctx, EntryPoint, op.Sender, op.Factory(), len(op.Signature))
	if err != nil {
		return nil, err
	}
	return EstimateGas(ctx, b.node, op, known, "latest")
}

// checkFunds returns why the wallet should not send a bundle now, if so.
func (b *Bundler) checkFunds(ctx context.Context) error {
	if b.broke.Load() {
		return &aa.Rejection{Code: internalError, Message: "the bundler's wallet cannot pay for a bundle"}
	}
	lost, err := b.db.Lost(ctx)
	if err != nil {
		return err
	}
	if lost >= maxLost {
		return &aa.Rejection{Code: internalError, Message: "the bundler is paused after its losses of the last day"}
	}
	return nil
}

func (b *Bundler) hash(op aa.Op) string {
	return op.Hash("0.7", EntryPoint, new(big.Int).SetUint64(b.wallet.chain))
}

// input is the calldata of the operation's bundle, which pays the wallet.
func (b *Bundler) input(op aa.Op) string {
	return aa.EncodeHandleOps([]aa.Op{op}, b.wallet.Address)
}

func refuse(format string, args ...any) *aa.Rejection {
	return &aa.Rejection{Code: aa.InvalidFields, Message: fmt.Sprintf(format, args...)}
}

func checkSize(op aa.Op) error {
	if len(op.InitCode)+len(op.CallData)+len(op.PaymasterAndData)+len(op.Signature) > maxOpSize {
		return refuse("the operation is larger than %d bytes", maxOpSize)
	}
	return nil
}

// checkPreVerification takes the gas validation uses, or its limit when that
// is not known: the less it uses, the more preVerificationGas is needed.
func checkPreVerification(op aa.Op, validation uint64) error {
	least := op.MinPreVerificationGas(validation)
	if op.PreVerificationGas.Cmp(new(big.Int).SetUint64(least)) < 0 {
		return refuse("preVerificationGas must be at least %d", least)
	}
	return nil
}

// feesOf returns the operation's fees as far as they fit a column. No network
// price comes near.
func feesOf(op aa.Op) eth.Fees {
	fit := func(n *big.Int) uint64 {
		if !n.IsInt64() {
			return math.MaxInt64
		}
		return n.Uint64()
	}
	return eth.Fees{Max: fit(op.MaxFeePerGas), Tip: fit(op.MaxPriorityFeePerGas)}
}

// transactionGas returns the gas limit for the bundle of one operation. The
// EntryPoint wants the operation's limits to be available, whatever it uses,
// and reverts with AA95 otherwise.
func transactionGas(op aa.Op, input string) (uint64, error) {
	validation, execution := op.PaymasterGas()
	validation.Add(validation, op.VerificationGasLimit)
	execution.Add(execution, op.CallGasLimit)
	if validation.Cmp(big.NewInt(maxValidationGas)) > 0 {
		return 0, tooMuchValidation
	}
	tooMuch := refuse("the gas limits need a transaction of more than %d gas", maxTransactionGas)
	if execution.Cmp(big.NewInt(maxTransactionGas)) > 0 {
		return 0, tooMuch
	}
	intrinsic := aa.IntrinsicGas(eth.Bytes(input))
	inner := execution.Uint64() + 10_000 // what innerHandleOp keeps for itself
	gas := intrinsic + 30_000 + validation.Uint64() + inner + inner/63 + 1
	gas += gas / 20
	// The calldata alone costs 10 gas per token instead of 4 (EIP-7623).
	gas = max(gas, 21_000+(intrinsic-21_000)/4*10)
	if gas > maxTransactionGas {
		return 0, tooMuch
	}
	return gas, nil
}
