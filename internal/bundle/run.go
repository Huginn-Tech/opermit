package bundle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

const (
	poolLife = 10 * time.Minute // after which an operation still pending is dropped

	// sendBefore is how long, in seconds, an operation must stay valid to be
	// sent: long enough for the next two blocks.
	sendBefore = 30

	maxDryRuns = 10 // in one round
)

// Run answers requests on addr and sends operations until ctx is cancelled.
// Errors of the loop are logged and retried.
func (b *Bundler) Run(ctx context.Context, addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /", b.rpc)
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

	var last eth.Uint
	var pruned time.Time
	for {
		if time.Since(pruned) > time.Hour {
			pruned = time.Now()
			if err := b.db.PrunePool(ctx); err != nil && ctx.Err() == nil {
				slog.Error("prune the pool", "err", err)
			}
		}
		wait := time.Second
		var head eth.Uint
		err := b.node.Call(ctx, &head, "eth_blockNumber")
		if err == nil && head != last {
			last = head
			err = b.round(ctx)
		}
		if err != nil && ctx.Err() == nil {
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

// round runs once per block. It follows the outstanding transaction or, when
// there is none, sends the operation that pays most.
func (b *Bundler) round(ctx context.Context) error {
	if b.outcome == nil && b.wallet.Outstanding() {
		out, err := b.wallet.Check(ctx)
		if err != nil {
			return err
		}
		if out == nil {
			return b.recheck(ctx)
		}
		b.outcome = out
	}
	if b.outcome != nil {
		if err := b.record(ctx, b.outcome); err != nil {
			return err
		}
		b.outcome = nil
	}

	var balance string
	if err := b.node.Call(ctx, &balance, "eth_getBalance", b.wallet.Address, "latest"); err != nil {
		return err
	}
	// The floor is the most one bundle can cost, about 0.034 QMS.
	b.broke.Store(hexInt(balance).Cmp(big.NewInt(maxTransactionGas*maxFee)) < 0)
	if err := b.checkFunds(ctx); err != nil {
		return err
	}
	live, err := b.db.LivePool(ctx)
	if err != nil || len(live) == 0 {
		return err
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return err
	}
	// The oldest comes first among those with the same tip.
	slices.SortStableFunc(live, func(x, y store.PoolOp) int { return cmp.Compare(y.Tip, x.Tip) })
	runs := 0
	for _, o := range live {
		due, err := b.due(ctx, o, quote)
		if err != nil {
			return err
		}
		if !due {
			continue
		}
		sent, err := b.send(ctx, o, quote)
		var e *eth.Error
		if errors.As(err, &e) {
			// The node answered, so the next operation may do better.
			slog.Warn("operation set aside", "op", o.Hash, "err", err)
			err = nil
		}
		if runs++; sent || err != nil || runs == maxDryRuns {
			return err
		}
	}
	return nil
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
	reason, err := b.dryRun(ctx, eth.Hex(last.Input), last.Gas, last.Fees, quote.Base)
	if err != nil || reason == "" {
		return err
	}
	// It may also have been mined a moment ago. Then the cancellation comes
	// too late and changes nothing.
	slog.Warn("cancelling a bundle", "tx", last.Hash, "reason", reason)
	return b.wallet.Cancel(ctx)
}

// record notes what became of the wallet's last bundle and what it lost. A
// wallet can return an outcome again after a restart: by then the loss is known
// and the operation no longer marked as sent, and nothing changes.
func (b *Bundler) record(ctx context.Context, out *Outcome) error {
	bundle, err := aa.DecodeHandleOps(eth.Hex(b.wallet.Input()))
	if err != nil {
		return err
	}
	if len(bundle.Ops) != 1 {
		return fmt.Errorf("transaction %s holds %d operations", out.Hash, len(bundle.Ops))
	}
	op := bundle.Ops[0]
	hash := b.hash(op)

	to, reason, blamed := store.Included, "", ""
	switch out.Status {
	case Cancelled:
		to = store.Pending // to be sent again, or dropped if it has become invalid
	case Reverted:
		// With the index behind, nobody is blamed: the operation may have
		// been included elsewhere, and waiting longer would stop every bundle.
		elsewhere, err := b.includedElsewhere(ctx, hash, out.Reason)
		behind := errors.Is(err, errBehind)
		if err != nil && !behind {
			return err
		}
		if !elsewhere {
			to, reason = store.Failed, out.Reason
			if !behind {
				blamed = blame(op, out.Reason)
			}
		}
	}
	if out.Lost > 0 || blamed != "" {
		if err := b.db.AddLoss(ctx, out.Hash, out.Lost, blamed); err != nil {
			return err
		}
	}
	changed, err := b.db.MovePoolOp(ctx, hash, store.Sent, to, reason)
	if err != nil || !changed {
		return err
	}
	if out.Status == Reverted {
		slog.Error("bundle reverted", "tx", out.Hash, "op", hash, "reason", out.Reason, "blamed", blamed, "lost", out.Lost)
	} else {
		slog.Info("bundle settled", "tx", out.Hash, "op", hash, "status", out.Status, "lost", out.Lost)
	}
	return nil
}

// blame returns the address at fault for a reverted bundle, or "" when somebody
// else can cause the failure: by creating the account first (AA10), delaying
// the bundle past a time limit (AA22, AA32) or using up the paymaster's deposit
// (AA31). AA95 is ours: the transaction had too little gas.
func blame(op aa.Op, reason string) string {
	switch reason[:min(4, len(reason))] {
	case "AA10", "AA22", "AA31", "AA32":
		return ""
	}
	switch {
	case strings.HasPrefix(reason, "AA1"):
		return op.Factory()
	case strings.HasPrefix(reason, "AA2"):
		return op.Sender
	case strings.HasPrefix(reason, "AA3"):
		return op.Paymaster()
	}
	return ""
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
		return o.EntryPoint == EntryPoint && (o.Outcome == aa.Success || o.Outcome == aa.Failed)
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
	if now.Sub(o.Received) > poolLife {
		return false, b.drop(ctx, o.Hash, fmt.Sprintf("not included within %s", poolLife))
	}
	if o.ValidUntil != 0 && o.ValidUntil < uint64(now.Unix())+sendBefore {
		return false, b.drop(ctx, o.Hash, "expires too soon")
	}
	if !quote.Within(o.Fees) || quote.Max > maxFee {
		return false, nil // the price may come down again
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

// send runs an operation's bundle and sends it if that succeeds. It reports
// whether it did.
func (b *Bundler) send(ctx context.Context, o store.PoolOp, quote *eth.Quote) (bool, error) {
	full, err := b.db.PoolOp(ctx, o.Hash)
	if err != nil || full == nil || full.State != store.Pending { // it may just have been replaced
		return false, err
	}
	op, err := aa.ParseOp(full.UserOp)
	if err != nil {
		return false, err
	}
	input := b.input(op)
	gas, err := transactionGas(op, input)
	if err != nil {
		return false, err
	}
	reason, err := b.dryRun(ctx, input, gas, quote.Fees, quote.Base)
	var gaveUp *eth.Error
	if errors.As(err, &gaveUp) {
		// As at the trace timeout. Kept, the operation would take one of
		// every round's dry runs until it expires.
		reason, err = "the node could not run its bundle: "+gaveUp.Message, nil
	}
	if err != nil {
		return false, err
	}
	if reason != "" { // AA25 too, if another bundle included it: the index will show that
		return false, b.drop(ctx, o.Hash, reason)
	}

	// Marked first. If the process stops before the wallet stores the
	// transaction, the next run tries the operation again; if it stops after,
	// the wallet still knows about it.
	b.mu.Lock()
	marked, err := b.db.MovePoolOp(ctx, o.Hash, store.Pending, store.Sent, "")
	b.mu.Unlock()
	if err != nil || !marked { // not marked if it was replaced meanwhile
		return false, err
	}
	tx, err := b.wallet.Send(ctx, input, gas, o.Fees)
	if err != nil {
		to, reason := store.Pending, ""
		var e *eth.Error
		if errors.As(err, &e) && e.Method == "eth_sendRawTransaction" {
			to, reason = store.Dropped, "the node refused its transaction: "+e.Message
		}
		_, undo := b.db.MovePoolOp(ctx, o.Hash, store.Sent, to, reason)
		return false, errors.Join(err, undo)
	}
	slog.Info("operation sent", "op", o.Hash, "tx", tx)
	return true, nil
}

func (b *Bundler) drop(ctx context.Context, hash, reason string) error {
	slog.Info("operation dropped", "op", hash, "reason", reason)
	_, err := b.db.MovePoolOp(ctx, hash, store.Pending, store.Dropped, reason)
	return err
}

// dryRun runs a bundle on the latest state exactly as its transaction would
// run. It returns why the bundle should not be sent, or "" when it succeeds and
// pays for itself.
func (b *Bundler) dryRun(ctx context.Context, input string, gas uint64, fees eth.Fees, base uint64) (string, error) {
	var call eth.Call
	err := b.node.Call(ctx, &call, "debug_traceCall", map[string]string{
		"from":                 b.wallet.Address,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  hexGas(gas),
		"maxFeePerGas":         hexGas(fees.Max),
		"maxPriorityFeePerGas": hexGas(fees.Tip),
	}, "latest", eth.Tracer)
	if err != nil {
		return "", err
	}
	if call.Error != "" {
		return whyReverted(&call), nil
	}
	if call.Truncated { // the payment is among the calls left out
		return tooManyCalls.Message, nil
	}
	// The EntryPoint's last call pays the wallet.
	paid := new(big.Int)
	if n := len(call.Calls); n > 0 && call.Calls[n-1].To == b.wallet.Address {
		paid = hexInt(call.Calls[n-1].Value)
	}
	price := min(base+fees.Tip, fees.Max)
	// An operation with the least preVerificationGas accepted can fall some 150
	// gas short.
	paid.Add(paid, new(big.Int).SetUint64(1_000*price))
	if paid.Cmp(new(big.Int).SetUint64(uint64(call.GasUsed)*price)) < 0 {
		return "the operation pays less than its bundle costs", nil
	}
	return "", nil
}
