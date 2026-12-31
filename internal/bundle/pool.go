package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

const (
	maxPool      = 1000 // operations in the pool
	MaxPerSender = 4    // of them from one sender, each with its own nonce key
	MaxPerStaked = 10   // the same for a sender with a stake in the EntryPoint
	MaxPerEntity = 10   // of them with one factory, or one paymaster

	// MaxOpSize is in bytes. An operation that publishes an ML-DSA-44 key and
	// creates its account has 23,364. In hex the largest one is 57,344
	// characters, which leaves room for its other fields in maxBody.
	MaxOpSize = 28_672

	// MaxTransactionGas is the most one transaction may ask for (EIP-7825). A
	// simulation does not enforce it.
	MaxTransactionGas = 1 << 24

	// maxLost is the loss in a day, in wei, that stops the bundler: 5 QMS.
	maxLost = 5_000_000_000_000_000_000
)

// poolStorage is the part of *store.DB the pool and the loop need.
type poolStorage interface {
	LivePool(ctx context.Context) ([]store.PoolOp, error)
	PoolOp(ctx context.Context, hash string) (*store.PoolOp, error)
	AddPoolOp(ctx context.Context, op store.PoolOp, replaces string) error
	MovePoolOp(ctx context.Context, hash, from, to, reason string) (bool, error)
	PrunePool(ctx context.Context) error
	AddApproval(ctx context.Context, of store.Nonce, cost uint64, ends time.Time) error
	Approvals(ctx context.Context) (map[store.Nonce]uint64, error)
	AddLoss(ctx context.Context, tx string, wei uint64, blamed string) error
	Lost(ctx context.Context) (uint64, error)
	Banned(ctx context.Context, entryPoint, sender, factory, paymaster string) (string, error)

	// The index.
	KnownGas(ctx context.Context, entryPoint, sender, factory string, signatureBytes int) (gas uint64, own bool, err error)
	SponsorSpent(ctx context.Context, entryPoint, paymaster string) (uint64, error)
	SponsoredOps(ctx context.Context, entryPoint, paymaster, sender string) (int, error)
	SponsoredNonces(ctx context.Context, entryPoint, paymaster string) ([]store.Nonce, error)
	OpsByHash(ctx context.Context, hash string) ([]store.Op, error)
	Meta(ctx context.Context, key string) (string, error)
}

// Bundler keeps a pool of operations and sends them, one bundle at a time.
type Bundler struct {
	node    *eth.Client
	db      poolStorage
	wallet  *Wallet     // used by the loop alone, except its address and chain
	sponsor *Sponsor    // nil without one
	outcome *Outcome    // returned by the wallet and not yet recorded
	mu      sync.Mutex  // held while an operation enters the pool, is approved or is marked sent
	broke   atomic.Bool // the wallet could not pay for a bundle when the loop last looked
	added   atomic.Bool // an operation entered the pool since the last round
	head    eth.Uint    // the block of that round, 0 to run another in it
	moved   time.Time   // when that block was first seen
	genesis string      // hash of block 0 of the chain the loop runs on

	failing atomic.Int64 // unix time since when no round has succeeded, or 0
	stands  atomic.Bool  // that is because the chain has no new block

	most        int               // operations in one bundle
	sent        int               // bundles since the start
	alone       map[string]bool   // operations of the pool that failed in company
	apartUntil  time.Time         // no bundle is shared before
	dear        map[string]uint64 // the price at which an operation paid less than its bundle cost
	recalled    bool              // the outstanding bundle was cancelled because it would revert
	sponsorFrom time.Time         // when the loop sends sponsored operations again

	verifiers map[string]aa.Verifier // with the code they are known by
	minStake  aa.Stake               // what ERC-7562 asks of staked contracts
}

func New(node *eth.Client, db poolStorage, wallet *Wallet, sponsor *Sponsor) *Bundler {
	return &Bundler{
		node: node, db: db, wallet: wallet, sponsor: sponsor,
		most: MaxBundle, alone: map[string]bool{}, dear: map[string]uint64{}, minStake: aa.DefaultStake,
	}
}

// Add takes an operation into the pool and returns its hash. One that is
// refused is reported as an *aa.Rejection.
func (b *Bundler) Add(ctx context.Context, op aa.Op) (string, error) {
	entry, err := b.entry(op)
	if err != nil {
		return "", err
	}
	// A client that lost the answer sends the same again, and in the meantime
	// its nonce was used, or its sender's last place. After a reorg the operation
	// may no longer be included.
	included := func() bool {
		known, _ := b.db.PoolOp(ctx, entry.Hash)
		return known != nil && known.State == store.Included
	}
	if held, _, err := b.admit(ctx, entry); held || err != nil && included() {
		return entry.Hash, nil
	} else if err != nil {
		return "", err
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return "", err
	}
	c, err := b.check(ctx, op, quote, b.sender(), time.Now())
	if err != nil {
		if included() {
			return entry.Hash, nil
		}
		return "", b.explain(ctx, op, c.trace, err)
	}
	entry.ValidUntil, entry.Prefund = c.validation.ValidUntil, fit(c.validation.Prefund)
	entry.Received = time.Now()

	// The pool may have changed since.
	b.mu.Lock()
	defer b.mu.Unlock()
	held, replaces, err := b.admit(ctx, entry)
	if err != nil || held {
		return entry.Hash, err
	}
	if err := b.db.AddPoolOp(ctx, entry, replaces); err != nil {
		return "", err
	}
	b.added.Store(true)
	return entry.Hash, nil
}

// explain adds what a client needs to find its mistake to the EntryPoint's
// words. A simulation has the same in fields of its own. The trace is of the
// validation, or nil.
func (b *Bundler) explain(ctx context.Context, op aa.Op, trace *eth.Call, err error) error {
	var r *aa.Rejection
	if !errors.As(err, &r) {
		return err
	}
	explained := *r
	why, ranOut := "", false
	if trace != nil {
		s := aa.ReadReport(op, trace).Stopped
		ranOut = s != nil && s.Error == aa.OutOfGas
	}
	switch code := r.Message[:min(4, len(r.Message))]; {
	// An account can take a verifier without gas for a wrong signature.
	case ranOut && (code == "AA13" || code == "AA23" || code == "AA24"):
		why = ": a call ran out of gas, verificationGasLimit may be too low"
	case ranOut && (code == "AA33" || code == "AA34"):
		why = ": a call ran out of gas, paymasterVerificationGasLimit may be too low"
	case code == "AA10":
		why = ": leave out factory and factoryData"
	case code == "AA21":
		why = fmt.Sprintf(": %s wei from the account's balance and deposit", prefund(op))
	case code == "AA24":
		// Clients search the message for other codes, and hex digits can hold one.
		why = ": the account signs the userOpHash in data"
		explained.Data = map[string]string{"userOpHash": b.hash(op)}
	case code == "AA25":
		live, err := b.db.LivePool(ctx)
		if err != nil {
			return err
		}
		pending := func(nonce *big.Int) bool {
			return slices.ContainsFunc(live, func(o store.PoolOp) bool { return o.Sender == op.Sender && o.Nonce == nonce.String() })
		}
		if pending(new(big.Int).Sub(op.Nonce, big.NewInt(1))) {
			why = ": the nonce before it is pending, send this one after that or use another key"
		} else if next, err := b.nextNonce(ctx, op, "latest"); err == nil && !pending(hexInt(next)) {
			why = ": the next one with this key is " + next
		}
	case code == "AA32" && b.sponsor.pays(op.Paymaster()):
		why = ": the paymaster signature has expired or is about to, call pm_getPaymasterData again"
	case code == "AA34" && b.sponsor.pays(op.Paymaster()):
		why = ": the operation was changed after the paymaster signed it, call pm_getPaymasterData again"
	}
	if why == "" {
		return err
	}
	explained.Message += why
	return &explained
}

// nextNonce asks the EntryPoint for the nonce after a block that an operation
// needs with the key it has.
func (b *Bundler) nextNonce(ctx context.Context, op aa.Op, block string) (string, error) {
	var next string
	err := b.node.Call(ctx, &next, "eth_call", map[string]string{"to": EntryPoint, "input": nonceQuery(op.Sender, op.Nonce)}, block)
	return "0x" + hexInt(next).Text(16), err
}

// entry is an operation as the pool keeps it.
func (b *Bundler) entry(op aa.Op) (store.PoolOp, error) {
	fields, err := json.Marshal(op.Fields("0.7"))
	return store.PoolOp{
		Hash:      b.hash(op),
		Sender:    op.Sender,
		Nonce:     op.Nonce.String(),
		Factory:   op.Factory(),
		Paymaster: op.Paymaster(),
		Fees:      feesOf(op),
		State:     store.Pending,
		UserOp:    fields,
	}, err
}

// Steps of a check, in their order. The last one is for the bundle.
const (
	StepFields     = "fields"
	StepValidation = "validation"
	StepRules      = "rules"
	StepExecution  = "execution"
)

// checked is how far an operation came.
type checked struct {
	step       string         // the one that refused it, or StepExecution
	trace      *eth.Call      // of the validation, if it ran
	validation *aa.Validation // if it passed
}

// check decides whether the bundler takes an operation, but for what the pool
// says of it, on the block of the quote and in a transaction from the given
// address. The simulation comes after everything that is cheaper.
func (b *Bundler) check(ctx context.Context, op aa.Op, quote *eth.Quote, from sender, now time.Time) (c checked, err error) {
	c.step = StepFields
	if err := checkSize(op); err != nil {
		return c, err
	}
	if _, err := transactionGas(b.input(op), op); err != nil {
		return c, err
	}
	if err := b.checkOpen(ctx); err != nil {
		return c, err
	}
	price, block := b.price(quote, op.Paymaster()), hexGas(quote.Block)
	if err := checkFees(feesOf(op), price); err != nil {
		return c, err
	}
	checkPaid := func(validation uint64, context int) error {
		err := checkPreVerification(op, validation, context)
		// The price of a sponsored operation is fixed, the paymaster pays it. Of
		// an earlier block only the base fee is known, not our price.
		if err != nil && !from.lent && !b.sponsor.pays(op.Paymaster()) && makesUp(op, validation, context, quote.Base, price) {
			return nil
		}
		return err
	}
	limit, _ := limits(op)
	if err := checkPaid(limit.Uint64(), 0); err != nil {
		return c, err
	}

	c.step = StepValidation
	if c.trace, c.validation, err = Simulate(ctx, b.node, op, block, from, price, now); err != nil {
		return c, err
	}
	if err := checkPaid(c.validation.Gas, c.validation.Context); err != nil {
		c.step = StepFields
		return c, err
	}
	c.step = StepRules
	if _, err := b.checkRules(ctx, op, block, from, price); err != nil {
		return c, err
	}
	c.step = StepExecution
	return c, nil
}

// admit checks an operation against the rest of the pool. It reports whether
// the pool holds it already, and else the hash of the one it replaces, if any.
func (b *Bundler) admit(ctx context.Context, op store.PoolOp) (held bool, replaces string, err error) {
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return false, "", err
	}
	return b.fits(ctx, op, live)
}

// fits is admit for a pool with these operations.
func (b *Bundler) fits(ctx context.Context, op store.PoolOp, live []store.PoolOp) (held bool, replaces string, err error) {
	var senders, factories, paymasters int
	owed := new(big.Int).SetUint64(op.Prefund) // by the paymaster
	for _, o := range live {
		if o.Hash == op.Hash {
			return true, "", nil
		}
		if o.Sender == op.Sender && o.Nonce == op.Nonce {
			if o.State == store.Sent {
				return false, "", refuse("an operation with this sender and nonce is already being included")
			}
			if !raised(o.Fees, eth.Fees{}, 10).Within(op.Fees) {
				if b.sponsor.pays(op.Paymaster) { // its fees are fixed
					return false, "", refuse("replacement underpriced: a sponsored operation cannot replace a pending one, wait for that one or use another nonce key")
				}
				// The signature is not checked yet, so this does not say what
				// the fees are.
				return false, "", refuse("replacement underpriced: both fees must be 10%% higher")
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
			owed.Add(owed, new(big.Int).SetUint64(o.Prefund))
		}
	}
	if replaces == "" && len(live) >= maxPool {
		return false, "", &aa.Rejection{Code: internalError, Message: "the pool is full, try again later"}
	}

	if op.Prefund > 0 && paymasters > 0 { // for one alone the simulation knows
		deposit, err := b.deposit(ctx, op.Paymaster)
		if err != nil {
			return false, "", err
		}
		if deposit.Cmp(owed) < 0 {
			return false, "", &aa.Rejection{
				Code:    aa.PaymasterDepositLow,
				Message: "paymaster deposit too low for all its operations in the pool",
				Data:    map[string]string{"paymaster": op.Paymaster},
			}
		}
	}

	perSender, perFactory, perPaymaster := MaxPerSender, MaxPerEntity, MaxPerEntity
	if senders >= MaxPerSender {
		stakes, err := aa.ReadStakes(ctx, b.node, EntryPoint, "latest", op.Sender)
		if err != nil {
			return false, "", err
		}
		if stakes[op.Sender].Covers(b.minStake) {
			perSender = MaxPerStaked
		}
	}
	if b.sponsor.owns(op.Factory) {
		perFactory = MaxOwn
	}
	if b.sponsor.pays(op.Paymaster) {
		perPaymaster = MaxOwn
		// Counted here again: an approval takes from the budget, but not from its
		// account's operations.
		left, err := b.sponsorToday(ctx, store.Nonce{Sender: op.Sender, Nonce: op.Nonce}, live)
		if err == nil && left < sponsorCost(op.Fees) {
			err = budgetSpent
		}
		if err != nil {
			return false, "", err
		}
	}

	banned, err := b.banned(ctx, op)
	if err != nil {
		return false, "", err
	}
	for _, e := range []struct {
		role, address string
		count, most   int
	}{
		{"sender", op.Sender, senders, perSender},
		{"factory", op.Factory, factories, perFactory},
		{"paymaster", op.Paymaster, paymasters, perPaymaster},
	} {
		if banned != "" && e.address == banned {
			return false, "", throttled(e.role, e.address, afterReverts)
		}
		if e.count >= e.most {
			return false, "", throttled(e.role, e.address, fmt.Sprintf("already has %d operations in the pool", e.count))
		}
	}
	return false, replaces, nil
}

// deposit returns what an address has in the EntryPoint to pay with, in wei.
func (b *Bundler) deposit(ctx context.Context, address string) (*big.Int, error) {
	var info string
	call := map[string]string{"to": EntryPoint, "input": aa.StakeQuery(address)}
	if err := b.node.Call(ctx, &info, "eth_call", call, "latest"); err != nil {
		return nil, err
	}
	if len(info) != 2+5*64 {
		return nil, errors.New("unexpected deposit info")
	}
	return hexInt(info[:66]), nil
}

// banned returns an address the operation uses that is banned, or "". Our own
// factory and paymaster never are.
func (b *Bundler) banned(ctx context.Context, op store.PoolOp) (string, error) {
	if b.sponsor.owns(op.Factory) {
		op.Factory = ""
	}
	if b.sponsor.pays(op.Paymaster) {
		op.Paymaster = ""
	}
	return b.db.Banned(ctx, EntryPoint, op.Sender, op.Factory, op.Paymaster)
}

// Estimate returns the gas fields for an operation on the latest state, with
// overrides if there are any and with what the index knows of operations like
// it. Fees that Add would refuse are refused here, and so is everything while the
// bundler is paused, before the account signs: a one-time key would be spent.
func (b *Bundler) Estimate(ctx context.Context, op aa.Op, changed overrides) (*aa.Gas, error) {
	if err := b.checkOpen(ctx); err != nil {
		return nil, err
	}
	if err := checkSize(op); err != nil {
		return nil, err
	}
	if fees := feesOf(op); fees != (eth.Fees{}) {
		quote, err := b.node.Quote(ctx)
		if err != nil {
			return nil, err
		}
		least := b.price(quote, op.Paymaster())
		if fees.Max == 0 { // not filled in yet
			fees.Max = least.Max
		}
		if fees.Tip == 0 {
			fees.Tip = least.Tip
		}
		if err := checkFees(fees, least); err != nil {
			return nil, err
		}
	}
	return b.measure(ctx, op, state{"latest", changed})
}

// measure is Estimate on any state, whatever the fees.
func (b *Bundler) measure(ctx context.Context, op aa.Op, on state) (*aa.Gas, error) {
	known, own, err := b.db.KnownGas(ctx, EntryPoint, op.Sender, op.Factory(), len(op.Signature))
	if err != nil {
		return nil, err
	}
	gas, err := EstimateGas(ctx, b.node, op, func(used *aa.Usage) (gas, sure uint64) {
		gas, called := used.WithVerifiers(b.verifiers)
		switch {
		case own:
			return max(gas, known), max(gas, known)
		case called: // surer than the operations of strangers
			return gas, gas
		}
		return max(gas, known), gas
	}, on)
	if err == nil && b.sponsor.pays(op.Paymaster()) {
		gas.PostOp = 0 // sponsorData takes nothing else
	}
	return gas, err
}

// checkVerifiers takes the verifiers whose code on this chain is the one their
// gas was measured on.
func (b *Bundler) checkVerifiers(ctx context.Context) error {
	b.verifiers = map[string]aa.Verifier{}
	for address, v := range aa.Verifiers {
		if v.Gas == 0 {
			continue
		}
		var code string
		if err := b.node.Call(ctx, &code, "eth_getCode", address, "latest"); err != nil {
			return err
		}
		if hash := eth.Hex(eth.Keccak(eth.Bytes(code))); hash != v.CodeHash {
			slog.Warn("verifier with other code", "address", address, "name", v.Name, "code_hash", hash)
			continue
		}
		b.verifiers[address] = v
	}
	return nil
}

var (
	bundlerPaused = &aa.Rejection{Code: internalError, Message: "the bundler is paused, try again later"}
	chainPaused   = &aa.Rejection{Code: internalError, Message: "the network is producing no blocks, try again later"}
)

// checkOpen returns an error while the bundler should take no operations: the
// wallet should not send, or the loop has failed for two minutes.
func (b *Bundler) checkOpen(ctx context.Context) error {
	if since := b.failing.Load(); since != 0 && time.Now().Unix()-since > 120 {
		if b.stands.Load() {
			return chainPaused
		}
		return bundlerPaused
	}
	return b.checkFunds(ctx)
}

// checkFunds returns bundlerPaused while the wallet should not send a bundle.
func (b *Bundler) checkFunds(ctx context.Context) error {
	if b.broke.Load() {
		return bundlerPaused
	}
	lost, err := b.db.Lost(ctx)
	if err != nil {
		return err
	}
	if lost >= maxLost {
		return bundlerPaused
	}
	return nil
}

func (b *Bundler) hash(op aa.Op) string {
	return op.Hash("0.7", EntryPoint, new(big.Int).SetUint64(b.wallet.chain))
}

// input is the calldata of a bundle, which pays the wallet.
func (b *Bundler) input(ops ...aa.Op) string {
	return aa.EncodeHandleOps(ops, b.wallet.Address)
}

func refuse(format string, args ...any) *aa.Rejection {
	return &aa.Rejection{Code: aa.InvalidFields, Message: fmt.Sprintf(format, args...)}
}

const afterReverts = "is banned for a day after reverted bundles"

// throttled refuses an operation because of one of its addresses.
func throttled(role, address, why string) *aa.Rejection {
	return &aa.Rejection{Code: aa.Throttled, Message: role + " " + address + " " + why, Data: map[string]string{role: address}}
}

func checkSize(op aa.Op) error {
	if len(op.InitCode)+len(op.CallData)+len(op.PaymasterAndData)+len(op.Signature) > MaxOpSize {
		return refuse("the operation is larger than %d bytes", MaxOpSize)
	}
	return nil
}

func checkFees(fees, least eth.Fees) error {
	if !least.Within(fees) {
		return refuse("maxFeePerGas must be at least %d wei and maxPriorityFeePerGas at least %d wei", least.Max, least.Tip)
	}
	return nil
}

// checkPreVerification takes the gas validation uses, or its limit when that
// is not known: the less it uses, the more preVerificationGas is needed.
func checkPreVerification(op aa.Op, validation uint64, context int) error {
	least := op.MinPreVerificationGas(validation, context)
	if op.PreVerificationGas.Cmp(new(big.Int).SetUint64(least)) < 0 {
		return refuse("preVerificationGas must be at least %d", least)
	}
	return nil
}

// makesUp reports whether an operation with too little preVerificationGas still
// covers its bundle by the price it pays above ours, for the gas of its
// validation too. The account may have signed one that cannot be signed again.
func makesUp(op aa.Op, validation uint64, context int, base uint64, price eth.Fees) bool {
	n := func(x uint64) *big.Int { return new(big.Int).SetUint64(x) }
	cost := n(op.MinPreVerificationGas(validation, context))
	cost.Add(cost, n(validation)).Mul(cost, n(min(base+price.Tip, price.Max)))
	paid := n(base)
	if paid.Add(paid, op.MaxPriorityFeePerGas); paid.Cmp(op.MaxFeePerGas) > 0 {
		paid.Set(op.MaxFeePerGas)
	}
	return paid.Mul(paid, n(validation).Add(n(validation), op.PreVerificationGas)).Cmp(cost) >= 0
}

// feesOf returns the operation's fees as far as they fit a column. No network
// price comes near.
func feesOf(op aa.Op) eth.Fees {
	return eth.Fees{Max: fit(op.MaxFeePerGas), Tip: fit(op.MaxPriorityFeePerGas)}
}

func fit(n *big.Int) uint64 {
	if !n.IsInt64() {
		return math.MaxInt64
	}
	return n.Uint64()
}

// transactionGas returns the gas limit for a bundle. The EntryPoint wants the
// limits of each operation to be available, whatever it uses, and reverts with
// AA95 otherwise.
func transactionGas(input string, ops ...aa.Op) (uint64, error) {
	intrinsic := aa.IntrinsicGas(eth.Bytes(input))
	gas := intrinsic
	for _, op := range ops {
		own, err := operationGas(op)
		if err != nil {
			return 0, err
		}
		gas += own
	}
	gas += gas / 20
	// The calldata alone costs 10 gas per token instead of 4 (EIP-7623).
	gas = max(gas, 21_000+(intrinsic-21_000)/4*10)
	if gas > MaxTransactionGas {
		return 0, tooMuchGas
	}
	return gas, nil
}

// operationGas is what one operation needs available in its bundle, beside the
// transaction's own cost.
func operationGas(op aa.Op) (uint64, error) {
	validation, execution := limits(op)
	if validation.Cmp(big.NewInt(MaxValidationGas)) > 0 {
		return 0, tooMuchValidation
	}
	if execution.Cmp(big.NewInt(MaxTransactionGas)) > 0 {
		return 0, tooMuchGas
	}
	inner := execution.Uint64() + 10_000 // what innerHandleOp keeps for itself
	return 30_000 + validation.Uint64() + inner + inner/63 + 1, nil
}

// limits returns the gas an operation allows for its validation and for its
// execution, the paymaster's part included.
func limits(op aa.Op) (validation, execution *big.Int) {
	validation, execution = op.PaymasterGas()
	return validation.Add(validation, op.VerificationGasLimit), execution.Add(execution, op.CallGasLimit)
}

var tooMuchGas = refuse("the gas limits need a transaction of more than %d gas", MaxTransactionGas)
