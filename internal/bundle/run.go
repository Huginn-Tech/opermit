package bundle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

const (
	// PoolLife is how long an operation may stay pending. One signed with a
	// one-time key cannot be signed again at a higher fee, so it gets time for
	// the price to come down.
	PoolLife = 30 * time.Minute

	// sendBefore is how long, in seconds, an operation must stay valid to be
	// sent: long enough for the next two blocks.
	sendBefore = 30

	maxChecks = 10 // of operations in one round

	// MaxBundle is how many operations one bundle holds. A shared one may ask
	// for as much gas as a single operation, so that sharing does not raise the
	// most a bundle can lose. Two that create an ML-DSA-44 account take 16.4M of
	// the 16.8M. It stays well below the 128 KB a node takes.
	MaxBundle     = 10
	maxSharedSize = 100_000 // bytes of calldata

	// apartTime is how long every operation is sent alone after a shared bundle
	// reverted: whoever brought that about finds only his own operation in it.
	apartTime = time.Hour

	// chainStands is how long the loop waits for a block, which usually takes 10
	// seconds, before that counts as a failure.
	chainStands = 2 * time.Minute
)

// Why an operation is dropped, where the EntryPoint does not say it.
const (
	notRun    = "the node could not run its bundle"
	underpaid = "the operation pays less than its bundle costs"
)

var (
	tooOld = fmt.Sprintf("not included within %d minutes", int(PoolLife.Minutes()))

	errChainStands = errors.New("no new block for two minutes")
)

// Run answers requests on addr and sends operations until ctx is cancelled.
// Errors of the loop are logged and retried.
func (b *Bundler) Run(ctx context.Context, addr string) error {
	if err := b.checkTracer(ctx); err != nil {
		return err
	}
	if err := b.checkVerifiers(ctx); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", b.rpc)
	mux.HandleFunc("GET /account/{address}", b.account)
	mux.HandleFunc("POST /contract/{address}", b.contract)
	mux.HandleFunc("POST /contract/{address}/key", b.compareKey)
	mux.HandleFunc("GET /token/{address}", b.token)
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		s, err := b.status(r.Context())
		reply(w, s, err)
	})
	mux.HandleFunc("GET /sponsorship/{sender}", func(w http.ResponseWriter, r *http.Request) {
		d, err := b.decide(r.Context(), r.PathValue("sender"), r.URL.Query().Get("factory"))
		reply(w, d, err)
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	defer srv.Shutdown(context.Background())
	slog.Info("bundler started", "wallet", b.wallet.Address, "addr", addr)

	var pruned time.Time
	for {
		if time.Since(pruned) > time.Hour {
			pruned = time.Now()
			if err := b.db.PrunePool(ctx); err != nil && ctx.Err() == nil {
				slog.Error("prune the pool", "err", err)
			}
		}
		if err := b.sameChain(ctx); err != nil {
			return err
		}
		wait := time.Second
		if err := b.tick(ctx); err != nil && ctx.Err() == nil {
			slog.Error("bundle", "err", err)
			wait = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-time.After(wait):
		}
	}
}

// sameChain fails once the index has begun again on another chain, where the
// wallet has other nonces and the contracts may be others. The next start reads
// both.
func (b *Bundler) sameChain(ctx context.Context) error {
	genesis, err := b.db.Meta(ctx, store.Genesis)
	if err != nil || genesis == "" {
		return nil // the loop reports what is wrong with the database
	}
	if b.genesis == "" {
		b.genesis = genesis
	}
	if genesis != b.genesis {
		return errors.New("the chain has a new genesis, starting again")
	}
	return nil
}

// tick runs a round for a new block. An operation that was accepted while
// nothing was outstanding gets one without waiting for a block. It notes since
// when rounds fail or blocks are missing; a round that is not run says nothing.
func (b *Bundler) tick(ctx context.Context) error {
	var head eth.Uint
	err := b.node.Call(ctx, &head, "eth_blockNumber")
	if err == nil {
		idle := b.outcome == nil && !b.wallet.Outstanding()
		switch {
		case head != b.head || idle && b.added.Load():
			if head != b.head {
				b.moved = time.Now()
			}
			b.head = head
			b.added.Store(false) // before the pool is read, to miss none
			var again bool
			if again, err = b.round(ctx); again {
				b.head = 0
			}
		case time.Since(b.moved) > chainStands:
			err = cmp.Or(b.dropOld(ctx), errChainStands)
		default:
			return nil
		}
	}
	b.stands.Store(errors.Is(err, errChainStands))
	if err == nil || errors.Is(err, bundlerPaused) {
		b.failing.Store(0)
	} else {
		b.failing.CompareAndSwap(0, time.Now().Unix())
	}
	return err
}

// round follows the outstanding transaction or, when there is none, sends
// the next bundle. It asks to be run again in the same block when sendNext does.
func (b *Bundler) round(ctx context.Context) (again bool, err error) {
	if err := b.dropOld(ctx); err != nil {
		return false, err
	}
	if settled, err := b.settle(ctx); err != nil || !settled {
		return false, err
	}
	return b.sendNext(ctx)
}

// dropOld drops what has been pending too long, also while nothing can be sent.
func (b *Bundler) dropOld(ctx context.Context) error {
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return err
	}
	for _, o := range live {
		if o.State == store.Pending && time.Since(o.Received) > PoolLife {
			if err := b.drop(ctx, o.Hash, tooOld); err != nil {
				return err
			}
		}
	}
	return nil
}

// settle reports whether nothing is outstanding, after it has recorded the
// outcome of the last transaction.
func (b *Bundler) settle(ctx context.Context) (bool, error) {
	if b.outcome == nil && b.wallet.Outstanding() {
		out, err := b.wallet.Check(ctx)
		if err != nil {
			return false, err
		}
		if out == nil {
			return false, b.recheck(ctx)
		}
		b.outcome = out
	}
	if b.outcome != nil {
		if err := b.record(ctx, b.outcome); err != nil {
			return false, err
		}
		b.outcome = nil
	}
	return true, nil
}

// ready is an operation that would succeed in a bundle of its own.
type ready struct {
	store.PoolOp
	op      aa.Op
	storage map[string]bool // contracts whose storage its validation uses
}

// sendNext sends one bundle at most. When nothing it looked at could be sent
// it asks to be run again: those operations cost their senders nothing, and
// must not cost the others a block.
func (b *Bundler) sendNext(ctx context.Context) (again bool, err error) {
	var balance string
	if err := b.node.Call(ctx, &balance, "eth_getBalance", b.wallet.Address, "latest"); err != nil {
		return false, err
	}
	// The floor is the most one bundle can cost, about 0.034 QMS.
	b.broke.Store(hexInt(balance).Cmp(big.NewInt(MaxTransactionGas*maxFee)) < 0)
	if err := b.checkFunds(ctx); err != nil {
		if errors.Is(err, bundlerPaused) { // the cause is for the log only
			cause := "losses of the last day"
			if b.broke.Load() {
				cause = "wallet balance too low"
			}
			err = fmt.Errorf("%w: %s", err, cause)
		}
		return false, err
	}
	oldest, err := b.db.LivePool(ctx)
	if err != nil {
		return false, err
	}
	gone := func(hash string) bool {
		return !slices.ContainsFunc(oldest, func(o store.PoolOp) bool { return o.Hash == hash })
	}
	maps.DeleteFunc(b.alone, func(hash string, _ bool) bool { return gone(hash) })
	maps.DeleteFunc(b.dear, func(hash string, _ uint64) bool { return gone(hash) })
	if len(oldest) == 0 {
		return false, nil
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return false, err
	}
	// The oldest comes first among those with the same tip.
	best := slices.Clone(oldest)
	slices.SortStableFunc(best, func(x, y store.PoolOp) int { return cmp.Compare(y.Tip, x.Tip) })

	most := b.most
	if time.Now().Before(b.apartUntil) {
		most = 1
	}
	var bundle []ready
	tried := map[string]bool{}
	for checks := 0; checks < maxChecks && len(bundle) < most; {
		// The best paying and the oldest take turns, whatever others offer. So
		// they do for the first place in a bundle, the only one for an
		// operation that has to go alone.
		queue := &best
		if (checks+b.sent)%2 == 1 {
			queue = &oldest
		}
		if len(*queue) == 0 {
			break
		}
		o := (*queue)[0]
		*queue = (*queue)[1:]
		if tried[o.Hash] {
			continue
		}
		tried[o.Hash] = true
		due, err := b.due(ctx, o, quote)
		if err != nil {
			return false, err
		}
		if !due || len(bundle) > 0 && !b.joins(o, bundle) {
			continue
		}
		c, err := b.read(ctx, o)
		if err != nil {
			return false, err
		}
		if c == nil || len(bundle) > 0 && !b.hasRoom(*c, bundle) {
			continue
		}
		checks++
		again = checks == maxChecks
		good, err := b.runAlone(ctx, c, quote)
		if err != nil {
			return false, err
		}
		if !good || c.shares(bundle) {
			continue
		}
		if bundle = append(bundle, *c); b.alone[o.Hash] {
			break
		}
	}
	if len(bundle) == 0 {
		return again, nil
	}
	return b.send(ctx, bundle, quote)
}

// joins reports whether an operation may go into a bundle that has others.
// Each sender has one there: the second could depend on what the first does.
// All pay the network's price or all are sponsored, as the lowest fees among
// them are the bundle's.
func (b *Bundler) joins(o store.PoolOp, bundle []ready) bool {
	return !b.alone[o.Hash] && b.sponsor.pays(o.Paymaster) == b.sponsor.pays(bundle[0].Paymaster) &&
		!slices.ContainsFunc(bundle, func(c ready) bool { return c.Sender == o.Sender })
}

// shares reports whether an operation uses the storage of the account of one in
// a bundle, or the other way round.
func (c *ready) shares(bundle []ready) bool {
	return slices.ContainsFunc(bundle, func(other ready) bool {
		return c.storage[other.Sender] || other.storage[c.Sender]
	})
}

// hasRoom reports whether an operation fits into a bundle that has others.
func (b *Bundler) hasRoom(c ready, bundle []ready) bool {
	input, _, err := b.encode(append(slices.Clone(bundle), c))
	return err == nil && len(input)/2 <= maxSharedSize
}

// encode returns the calldata and the gas limit of a bundle.
func (b *Bundler) encode(bundle []ready) (input string, gas uint64, err error) {
	ops := make([]aa.Op, len(bundle))
	for i, c := range bundle {
		ops[i] = c.op
	}
	input = b.input(ops...)
	gas, err = transactionGas(input, ops...)
	return input, gas, err
}

// recheck cancels the outstanding bundle once it would revert or be underpaid.
func (b *Bundler) recheck(ctx context.Context) error {
	last := b.wallet.last()
	if last.Cancel {
		return nil
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return err
	}
	call, reason, err := b.dryRun(ctx, eth.Hex(last.Input), last.Gas, b.sender(), last.Fees, quote.Base, "latest")
	if err != nil || reason == "" {
		return err
	}
	// It may also have been mined a moment ago. Then the cancellation comes
	// too late and changes nothing.
	slog.Warn("cancelling a bundle", "tx", last.Hash, "reason", reason)
	bundle, err := aa.DecodeHandleOps(eth.Hex(last.Input))
	if err != nil {
		return err
	}
	failed := failingOp(call)
	for i, op := range bundle.Ops {
		if i == failed || failed < 0 { // it must not hold up others again
			b.alone[b.hash(op)] = true
		}
	}
	b.recalled = true
	return b.wallet.Cancel(ctx)
}

// record notes what became of the wallet's last bundle and what it lost. A
// wallet can return an outcome again after a restart: by then the loss is known
// and the operations no longer marked as sent, and nothing changes.
func (b *Bundler) record(ctx context.Context, out *Outcome) error {
	bundle, err := aa.DecodeHandleOps(eth.Hex(b.wallet.Input()))
	if err != nil {
		return err
	}
	if len(bundle.Ops) == 0 {
		return fmt.Errorf("transaction %s holds no operations", out.Hash)
	}

	to, reason, blamed := store.Included, "", ""
	switch {
	case out.Status == Cancelled:
		to = store.Pending // to be sent again, or dropped if it has become invalid
		if b.sponsor.pays(bundle.Ops[0].Paymaster()) && !b.recalled {
			b.sponsorFrom = time.Now().Add(sponsorPause)
		}
	case out.Status == Reverted && len(bundle.Ops) > 1:
		// Nobody is blamed for what one of them may have done to another. Each
		// is sent alone now, and if it is at fault that shows.
		to = store.Pending
		for _, op := range bundle.Ops {
			b.alone[b.hash(op)] = true
		}
		b.apartUntil = time.Now().Add(apartTime)
	case out.Status == Reverted:
		// With the index behind, nobody is blamed: the operation may have
		// been included elsewhere, and waiting longer would stop every bundle.
		op := bundle.Ops[0]
		hash := b.hash(op)
		elsewhere, err := b.includedElsewhere(ctx, hash, out.Reason)
		behind := errors.Is(err, errBehind)
		if err != nil && !behind {
			return err
		}
		if !elsewhere {
			to, reason = store.Failed, out.Reason
			if !behind {
				o, err := b.db.PoolOp(ctx, hash)
				if err != nil {
					return err
				}
				blamed = blame(op, out.Reason, o != nil && o.ValidUntil != 0 && o.ValidUntil <= uint64(time.Now().Unix()))
				if b.sponsor.pays(blamed) && !strings.HasPrefix(out.Reason, "AA31") {
					blamed = op.Sender // our paymaster does the same every time
				}
			}
		}
	}
	if out.Lost > 0 || blamed != "" {
		if err := b.db.AddLoss(ctx, out.Hash, out.Lost, blamed); err != nil {
			return err
		}
	}
	changed := 0
	for _, op := range bundle.Ops {
		moved, err := b.db.MovePoolOp(ctx, b.hash(op), store.Sent, to, reason)
		if err != nil {
			return err
		}
		if !moved && to != store.Included {
			// A reorg can take back what was recorded.
			if moved, err = b.db.MovePoolOp(ctx, b.hash(op), store.Included, to, reason); err != nil {
				slog.Error("operation not taken back", "op", b.hash(op), "err", err)
			}
		}
		if moved {
			changed++
		}
	}
	b.recalled = false
	if changed == 0 {
		return nil
	}
	if out.Status == Reverted {
		slog.Error("bundle reverted", "tx", out.Hash, "ops", changed, "reason", out.Reason, "blamed", blamed, "lost", out.Lost)
	} else {
		slog.Info("bundle settled", "tx", out.Hash, "ops", changed, "status", out.Status, "lost", out.Lost)
	}
	return nil
}

// blame returns the address at fault when a bundle of one operation reverts, or
// "" when that is unknown or somebody else can cause it: by creating the account
// first (AA10), or delaying the bundle past the time limit it was accepted with
// (AA22, AA32).
func blame(op aa.Op, reason string, expired bool) string {
	code := reason[:min(4, len(reason))]
	switch {
	case code == "AA10", expired && (code == "AA22" || code == "AA32"):
		return ""
	case strings.HasPrefix(reason, "AA1"):
		return op.Factory()
	case strings.HasPrefix(reason, "AA2"), code == "AA36":
		// The operation sets the paymaster's gas limit, and its account can make
		// the paymaster cheaper to call in the dry run than in the block.
		return op.Sender
	case strings.HasPrefix(reason, "AA3"):
		return op.Paymaster()
	case code == "AA95", strings.HasPrefix(reason, aa.OutOfGas):
		// The dry run had passed with this gas. No limit of the operation
		// covers the copying of what a paymaster returns.
		return cmp.Or(op.Paymaster(), op.Sender)
	case reason == "", strings.HasPrefix(reason, "AA9"):
		return ""
	}
	// The EntryPoint gives no reason when it cannot read an answer. An account
	// could have any paymaster blamed for its own.
	return op.Sender
}

var errBehind = errors.New("the index is behind the chain")

// includedElsewhere reports whether an operation fails for this reason because
// another bundle already included it. It waits up to 10 seconds for the index
// to reach the latest block.
func (b *Bundler) includedElsewhere(ctx context.Context, hash, reason string) (bool, error) {
	if !strings.HasPrefix(reason, "AA25") && !strings.HasPrefix(reason, "AA10") {
		return false, nil
	}
	var head eth.Uint
	if err := b.node.Call(ctx, &head, "eth_blockNumber"); err != nil {
		return false, err
	}
	for try := 0; ; try++ {
		v, err := b.db.Meta(ctx, store.Next)
		if err != nil {
			return false, err
		}
		if next, _ := strconv.ParseUint(v, 10, 64); next > uint64(head) {
			break
		}
		if try == 10 {
			return false, errBehind
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	ops, err := b.db.OpsByHash(ctx, hash)
	return slices.ContainsFunc(ops, func(o store.Op) bool {
		return o.EntryPoint == EntryPoint && o.Included()
	}), err
}

// due reports whether an operation can be sent now. It drops one that never
// can again.
func (b *Bundler) due(ctx context.Context, o store.PoolOp, quote *eth.Quote) (bool, error) {
	if o.State == store.Sent {
		// The wallet has nothing outstanding, so the process stopped before
		// this one was signed.
		if _, err := b.db.MovePoolOp(ctx, o.Hash, store.Sent, store.Pending, ""); err != nil {
			return false, err
		}
	}
	now := time.Now()
	if now.Sub(o.Received) > PoolLife { // it was on its way when the round began
		return false, b.drop(ctx, o.Hash, tooOld)
	}
	if o.ValidUntil != 0 && o.ValidUntil < uint64(now.Unix())+sendBefore {
		return false, b.drop(ctx, o.Hash, "expires too soon")
	}
	dear, known := b.dear[o.Hash]
	if price := b.price(quote, o.Paymaster); !price.Within(o.Fees) || price.Max > maxFee || known && price.Max >= dear {
		return false, nil // the price may come down again
	}
	if b.sponsor.pays(o.Paymaster) {
		spent, err := b.db.SponsorSpent(ctx, EntryPoint, o.Paymaster)
		if err != nil || spent >= SponsorBudget || now.Before(b.sponsorFrom) {
			return false, err
		}
	}
	banned, err := b.banned(ctx, o)
	if err != nil {
		return false, err
	}
	if banned != "" {
		return false, b.drop(ctx, o.Hash, banned+" is banned")
	}
	return true, nil
}

// read returns a pending operation with all its fields, or nil if it was just
// replaced.
func (b *Bundler) read(ctx context.Context, o store.PoolOp) (*ready, error) {
	full, err := b.db.PoolOp(ctx, o.Hash)
	if err != nil || full == nil || full.State != store.Pending {
		return nil, err
	}
	op, err := aa.ParseOp(full.UserOp)
	if err != nil {
		return nil, err
	}
	return &ready{PoolOp: o, op: op}, nil
}

// runAlone runs an operation in a bundle of its own and reports whether it can
// be sent. It drops one that fails.
func (b *Bundler) runAlone(ctx context.Context, c *ready, quote *eth.Quote) (bool, error) {
	op := c.op
	input, gas, err := b.encode([]ready{*c})
	if err != nil {
		return false, err
	}
	var head eth.Uint
	if err := b.node.Call(ctx, &head, "eth_blockNumber"); err != nil {
		return false, err
	}
	block := hexGas(uint64(head))
	price := b.price(quote, c.Paymaster)
	_, reason, err := b.dryRun(ctx, input, gas, b.sender(), price, quote.Base, block)
	if err == nil && reason == "" {
		// The account may have changed since it was checked.
		if _, err = traceValidation(ctx, b.node, op, block, b.sender(), price); err == nil {
			c.storage, err = b.checkRules(ctx, op, block, b.sender(), price)
		}
		var broken *aa.Rejection
		if errors.As(err, &broken) {
			reason, err = broken.Message, nil
		}
	}
	var gaveUp *eth.Error
	if errors.As(err, &gaveUp) {
		// As at the trace timeout. Kept, the operation would take one of
		// every round's checks until it expires.
		slog.Warn("bundle not run", "op", c.Hash, "err", err)
		reason, err = notRun, nil
	}
	if err != nil {
		return false, err
	}
	if reason == underpaid && c.Tip > price.Tip {
		// Its price made up for low preVerificationGas, and will again.
		b.dear[c.Hash] = price.Max
		return false, nil
	}
	if reason != "" { // AA25 too, if another bundle included it: the index will show that
		return false, b.drop(ctx, c.Hash, reason)
	}
	return true, nil
}

// send sends a bundle of operations that were checked one by one, without those
// that fail in company. It asks for another round when there was nothing to
// send or the node refused the transaction, unless it would refuse any other.
func (b *Bundler) send(ctx context.Context, bundle []ready, quote *eth.Quote) (again bool, err error) {
	// Marked first: from here on none can be replaced. If the process stops
	// before the wallet stores the transaction, the next run tries them again;
	// if it stops after, the wallet still knows about them.
	bundle, err = b.mark(ctx, bundle)
	if err != nil || len(bundle) == 0 {
		return err == nil, err
	}
	to, reason := store.Pending, ""
	defer func() { // for all that is not sent
		for _, c := range bundle {
			_, undo := b.db.MovePoolOp(ctx, c.Hash, store.Sent, to, reason)
			err = errors.Join(err, undo)
		}
	}()

	n, err := b.together(ctx, bundle, quote)
	if err != nil {
		return false, err
	}
	input, gas, err := b.encode(bundle[:n])
	if err != nil {
		return false, err
	}
	ceiling := bundle[0].Fees
	for _, c := range bundle[:n] {
		ceiling.Max, ceiling.Tip = min(ceiling.Max, c.Max), min(ceiling.Tip, c.Tip)
	}
	tx, err := b.wallet.Send(ctx, input, gas, ceiling)
	if err == nil {
		b.sent++
		slog.Info("bundle sent", "tx", tx, "ops", n, "first", bundle[0].Hash)
		bundle = bundle[n:]
		return false, nil
	}
	full, sponsored := nodeFull(err), b.sponsor.pays(bundle[0].Paymaster)
	var e *eth.Error
	if !errors.As(err, &e) || full && !sponsored {
		return false, err
	}
	slog.Warn("bundle not sent", "ops", n, "first", bundle[0].Hash, "err", err)
	if e.Method != "eth_sendRawTransaction" {
		return false, nil
	}
	if full { // the others offer more
		b.sponsorFrom = time.Now().Add(sponsorPause)
		return true, nil
	}
	if len(bundle) == 1 {
		to, reason = store.Dropped, "the node rejected its transaction"
	}
	for _, c := range bundle[:n] {
		b.alone[c.Hash] = true
	}
	return true, nil
}

// nodeFull reports whether the node refused a transaction because its own pool
// is full, as it would any other at this price.
func nodeFull(err error) bool {
	return answered(err, "txpool is full") || answered(err, "transaction underpriced")
}

// mark notes the operations of a bundle as sent and returns them without those
// that were replaced meanwhile.
func (b *Bundler) mark(ctx context.Context, bundle []ready) (marked []ready, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range bundle {
		moved, err := b.db.MovePoolOp(ctx, c.Hash, store.Pending, store.Sent, "")
		if err != nil {
			return nil, err // the next round takes the others back
		}
		if moved {
			marked = append(marked, c)
		}
	}
	return marked, nil
}

// together puts the operations that succeed in one bundle first and returns how
// many they are.
func (b *Bundler) together(ctx context.Context, bundle []ready, quote *eth.Quote) (int, error) {
	n := len(bundle)
	for n > 1 {
		input, gas, err := b.encode(bundle[:n])
		if err != nil {
			return 0, err
		}
		call, reason, err := b.dryRun(ctx, input, gas, b.sender(), b.price(quote, bundle[0].Paymaster), quote.Base, "latest")
		var gaveUp *eth.Error
		if errors.As(err, &gaveUp) {
			reason, err = gaveUp.Message, nil
		}
		if err != nil || reason == "" {
			return n, err
		}
		failed := failingOp(call)
		slog.Warn("bundle taken apart", "ops", n, "failed", failed, "reason", reason)
		if failed < 0 || failed >= n {
			n /= 2
			continue
		}
		left := bundle[failed]
		b.alone[left.Hash] = true // or it could do this in every round
		copy(bundle[failed:], bundle[failed+1:n])
		n--
		bundle[n] = left
	}
	return n, nil
}

func (b *Bundler) drop(ctx context.Context, hash, reason string) error {
	slog.Info("operation dropped", "op", hash, "reason", reason)
	_, err := b.db.MovePoolOp(ctx, hash, store.Pending, store.Dropped, reason)
	return err
}

func (b *Bundler) sender() sender { return sender{address: b.wallet.Address} }

// dryRun runs a bundle on the state after a block exactly as its transaction
// from the wallet would run. It returns why the bundle should not be sent, or
// "" when it succeeds and pays for itself.
func (b *Bundler) dryRun(ctx context.Context, input string, gas uint64, from sender, fees eth.Fees, base uint64, block string) (*eth.Call, string, error) {
	call := &eth.Call{}
	err := b.node.Call(ctx, call, "debug_traceCall", map[string]string{
		"from":                 from.address,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  hexGas(gas),
		"maxFeePerGas":         hexGas(fees.Max),
		"maxPriorityFeePerGas": hexGas(fees.Tip),
	}, block, traceOptions(eth.Tracer, from.borrower(), nil))
	if err != nil {
		return nil, "", err
	}
	if call.Error != "" {
		return call, whyReverted(call), nil
	}
	if call.Truncated { // the payment is among the calls left out
		return call, tooManyCalls.Message, nil
	}
	price := min(base+fees.Tip, fees.Max)
	// MinPreVerificationGas leaves nothing to add. But validation can have come
	// to use a little less than on arrival, and so pay less of the calldata.
	paid := new(big.Int).Add(b.payment(call), new(big.Int).SetUint64(1_000*price))
	if paid.Cmp(new(big.Int).SetUint64(uint64(call.GasUsed)*price)) < 0 {
		return call, underpaid, nil
	}
	return call, "", nil
}

// failingOp returns which operation made a bundle revert, or -1 when that is
// not known.
func failingOp(bundle *eth.Call) int {
	if bundle == nil || bundle.Error == "" {
		return -1
	}
	i, _ := aa.DecodeRevert(eth.Bytes(bundle.Output))
	return i
}

// payment is what a bundle pays the wallet: the EntryPoint's last call.
func (b *Bundler) payment(bundle *eth.Call) *big.Int {
	if n := len(bundle.Calls); n > 0 && bundle.Calls[n-1].To == b.wallet.Address {
		return hexInt(bundle.Calls[n-1].Value)
	}
	return new(big.Int)
}
