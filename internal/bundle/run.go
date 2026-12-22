package bundle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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

	if err := b.checkLosses(ctx); err != nil {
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
	for _, o := range live {
		if sent, err := b.try(ctx, o, quote); err != nil || sent {
			return err
		}
	}
	return nil
}

// recheck cancels the outstanding bundle once it would revert.
func (b *Bundler) recheck(ctx context.Context) error {
	last := b.wallet.last()
	if last.Cancel {
		return nil
	}
	reason, err := b.dryRun(ctx, eth.Hex(last.Input), last.Gas, last.Fees)
	if err != nil || reason == "" {
		return err
	}
	// It may also have been mined a moment ago. Then the cancellation comes
	// too late and changes nothing.
	slog.Warn("cancelling a bundle that would revert", "tx", last.Hash, "reason", reason)
	return b.wallet.Cancel(ctx)
}

// record notes what became of the wallet's last bundle. A wallet can return
// an outcome again after a restart: by then the operation is no longer marked
// as sent, and nothing changes.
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
		elsewhere, err := b.includedElsewhere(ctx, hash, out.Reason)
		if err != nil {
			return err
		}
		if !elsewhere {
			to, reason, blamed = store.Failed, out.Reason, blame(op, out.Reason)
		}
	}
	changed, err := b.db.MovePoolOp(ctx, hash, store.Sent, to, reason, blamed)
	if err != nil || !changed {
		return err
	}
	if out.Status == Reverted {
		slog.Error("bundle reverted", "tx", out.Hash, "op", hash, "reason", out.Reason, "blamed", blamed)
	} else {
		slog.Info("bundle settled", "tx", out.Hash, "op", hash, "status", out.Status)
	}
	return nil
}

// blame returns the address at fault for a reverted bundle, or "" when the
// operation is not to blame, as for AA95: the transaction had too little gas.
func blame(op aa.Op, reason string) string {
	switch {
	case strings.HasPrefix(reason, "AA10"), strings.HasPrefix(reason, "AA2"):
		// AA10: the account was created by other means, not the factory's doing.
		return op.Sender
	case strings.HasPrefix(reason, "AA1"):
		return op.Factory()
	case strings.HasPrefix(reason, "AA3"):
		return op.Paymaster()
	}
	return ""
}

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
			return false, errors.New("the index is behind the chain")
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

// try sends an operation if it is still good, and reports whether it did.
func (b *Bundler) try(ctx context.Context, o store.PoolOp, quote *eth.Quote) (bool, error) {
	if o.State == store.Sent {
		// The wallet has nothing outstanding, so the process stopped before
		// this one was signed.
		if _, err := b.db.MovePoolOp(ctx, o.Hash, store.Sent, store.Pending, "", ""); err != nil {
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
	if !quote.Within(o.Fees) {
		return false, nil // the price may come down again
	}
	banned, err := b.banned(ctx, o)
	if err != nil {
		return false, err
	}
	if banned != "" {
		return false, b.drop(ctx, o.Hash, banned+" is banned")
	}

	full, err := b.db.PoolOp(ctx, o.Hash)
	if err != nil || full == nil {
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
	reason, err := b.dryRun(ctx, input, gas, quote.Fees)
	if err != nil {
		return false, err
	}
	if reason != "" {
		elsewhere, err := b.includedElsewhere(ctx, o.Hash, reason)
		if err != nil {
			return false, err
		}
		if elsewhere {
			_, err = b.db.MovePoolOp(ctx, o.Hash, store.Pending, store.Included, "", "")
			return false, err
		}
		return false, b.drop(ctx, o.Hash, reason)
	}

	// Marked first. If the process stops before the wallet stores the
	// transaction, the next run tries the operation again; if it stops after,
	// the wallet still knows about it.
	b.mu.Lock()
	marked, err := b.db.MovePoolOp(ctx, o.Hash, store.Pending, store.Sent, "", "")
	b.mu.Unlock()
	if err != nil || !marked { // not marked if it was replaced meanwhile
		return false, err
	}
	tx, err := b.wallet.Send(ctx, input, gas, o.Fees)
	if err != nil {
		_, undo := b.db.MovePoolOp(ctx, o.Hash, store.Sent, store.Pending, "", "")
		return false, errors.Join(err, undo)
	}
	slog.Info("operation sent", "op", o.Hash, "tx", tx)
	return true, nil
}

func (b *Bundler) drop(ctx context.Context, hash, reason string) error {
	slog.Info("operation dropped", "op", hash, "reason", reason)
	_, err := b.db.MovePoolOp(ctx, hash, store.Pending, store.Dropped, reason, "")
	return err
}

// dryRun runs a bundle on the latest state exactly as its transaction would
// run. It returns why the bundle reverts, or "" when it succeeds.
func (b *Bundler) dryRun(ctx context.Context, input string, gas uint64, fees eth.Fees) (string, error) {
	var call eth.Call
	err := b.node.Call(ctx, &call, "debug_traceCall", map[string]string{
		"from":                 b.wallet.Address,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  hexGas(gas),
		"maxFeePerGas":         hexGas(fees.Max),
		"maxPriorityFeePerGas": hexGas(fees.Tip),
	}, "latest", map[string]any{"tracer": "callTracer", "tracerConfig": map[string]bool{"onlyTopCall": true}})
	if err != nil || call.Error == "" {
		return "", err
	}
	return whyReverted(&call), nil
}
