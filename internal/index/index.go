// Package index follows the chain and records every handleOps transaction.
package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

const (
	batch      = 100     // blocks per request while catching up
	maxReceipt = 1 << 20 // bytes of a receipt that is stored

	methodNotFound = -32601 // JSON-RPC error

	// rules is raised when a change to this program reads more from a bundle, or
	// something else. An index made by other rules is then read again.
	rules = "8"

	portion = 20 // bundles read again between two looks at the chain

	tries = 10 // to trace a bundle that was stored without one, a minute apart
)

type indexer struct {
	rpc   *eth.Client
	db    *store.DB
	chain *big.Int
	size  int // blocks per request; halved when a request fails, then grows by one

	old []store.Block // bundles still to read again, nil before and after that

	// EntryPoints seen to use the standard hash formula. For these, the
	// hash of an operation the chain never revealed can be computed.
	standard map[string]bool
	noTrace  map[string]int // failed trace requests by transaction, until a step is stored

	missed []missed // bundles that the node refused to trace
}

// missed is a bundle stored without a trace, or not at all because nothing else
// shows that it counts.
type missed struct {
	store.Block
	tries int
	next  time.Time
}

// Run indexes until ctx is cancelled. Errors are logged and retried.
func Run(ctx context.Context, rpc *eth.Client, db *store.DB) error {
	ix := &indexer{rpc: rpc, db: db, size: batch, noTrace: map[string]int{}}
	if err := ix.checkGenesis(ctx); err != nil {
		return err
	}
	// This also marks an empty index as read by the current rules.
	if err := ix.reread(ctx); err != nil {
		slog.Error("index", "err", err)
	}
	var pause time.Time // after an error in reread, which must not hold up the chain
	for ctx.Err() == nil {
		asked := ix.size
		n, err := ix.step(ctx)
		wait := time.Second
		switch {
		case err != nil:
			slog.Error("index", "err", err)
			wait = 5 * time.Second
		case n == asked:
			wait = 0
		case time.Now().After(pause):
			ix.retry(ctx)
			if err := ix.reread(ctx); err != nil {
				slog.Error("index", "err", err)
				pause = time.Now().Add(5 * time.Second)
			} else if ix.old != nil {
				wait = 0
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return nil
}

// checkGenesis clears the database when the node serves a different chain
// than the one indexed, as after a testnet reset.
func (ix *indexer) checkGenesis(ctx context.Context) error {
	var genesis eth.Header
	if err := ix.rpc.Call(ctx, &genesis, "eth_getBlockByNumber", "0x0", false); err != nil {
		return err
	}
	if genesis.Hash == "" {
		return errors.New("block 0: missing")
	}
	stored, err := ix.db.Meta(ctx, store.Genesis)
	if err != nil {
		return err
	}
	if stored != "" && stored != genesis.Hash {
		slog.Warn("genesis changed, reindexing", "was", stored, "now", genesis.Hash)
		if err := ix.db.Reset(ctx); err != nil {
			return err
		}
		if err := ix.db.SetMeta(ctx, store.Rules, rules); err != nil {
			return err
		}
		ix.old, ix.missed = nil, nil
	}
	var chain string
	if err := ix.rpc.Call(ctx, &chain, "eth_chainId"); err != nil {
		return err
	}
	ix.chain, _ = new(big.Int).SetString(strings.TrimPrefix(chain, "0x"), 16)
	if ix.chain == nil {
		return fmt.Errorf("chain id %q", chain)
	}
	if err := ix.db.SetMeta(ctx, store.Chain, chain); err != nil {
		return err
	}
	if err := ix.db.SetMeta(ctx, store.Genesis, genesis.Hash); err != nil {
		return err
	}
	known, err := ix.db.StandardEntryPoints(ctx)
	ix.standard = map[string]bool{}
	for _, e := range known {
		ix.standard[e] = true
	}
	return err
}

// reread brings the next stored bundles to the current rules, oldest first. After
// an error the others come before the one that failed. A restart begins again.
func (ix *indexer) reread(ctx context.Context) error {
	if ix.old == nil {
		v, err := ix.db.Meta(ctx, store.Rules)
		if err != nil || v == rules {
			return err
		}
		if ix.old, err = ix.db.Bundles(ctx); err != nil {
			return err
		}
		if len(ix.old) > 0 {
			slog.Info("reading stored bundles again", "bundles", len(ix.old))
		}
	}
	for range min(len(ix.old), portion) {
		b := ix.old[0]
		ix.old = ix.old[1:]
		if err := ix.replace(ctx, b); err != nil {
			ix.old = append(ix.old, b)
			return fmt.Errorf("tx %s: %w", b.Bundles[0].TxHash, err)
		}
	}
	if len(ix.old) > 0 {
		return nil
	}
	ix.old = nil
	return ix.db.SetMeta(ctx, store.Rules, rules)
}

// replace reads the bundle of b again and puts it in the place of the stored one,
// so the site can go on reading. One that does not count any more is removed, and
// one that the node cannot trace any more keeps what is stored.
func (ix *indexer) replace(ctx context.Context, b store.Block) error {
	hash := b.Bundles[0].TxHash
	var tx eth.Tx
	if err := ix.rpc.Call(ctx, &tx, "eth_getTransactionByHash", hash); err != nil {
		return err
	}
	bu, err := ix.bundle(ctx, b.Hash, tx)
	if err != nil || ix.noTrace[hash] >= 3 {
		return err
	}
	if bu != nil {
		b.Bundles[0] = *bu
	}
	return ix.db.Replace(ctx, b)
}

// retry traces one bundle again that the node refused to trace.
func (ix *indexer) retry(ctx context.Context) {
	i := slices.IndexFunc(ix.missed, func(m missed) bool { return !time.Now().Before(m.next) })
	if i < 0 {
		return
	}
	m := &ix.missed[i]
	hash := m.Bundles[0].TxHash
	delete(ix.noTrace, hash)
	err := ix.replace(ctx, m.Block)
	if m.tries++; err != nil || ix.noTrace[hash] >= 3 {
		if m.tries < tries {
			m.next = time.Now().Add(time.Minute)
			return
		}
		slog.Warn("no trace, given up", "tx", hash, "err", err)
	}
	ix.missed = slices.Delete(ix.missed, i, i+1)
}

// step indexes the next blocks and returns how many it stored.
func (ix *indexer) step(ctx context.Context) (int, error) {
	var head eth.Uint
	var finalized eth.Header
	if err := ix.rpc.Call(ctx, &head, "eth_blockNumber"); err != nil {
		return 0, err
	}
	if err := ix.rpc.Call(ctx, &finalized, "eth_getBlockByNumber", "finalized", false); err != nil {
		return 0, err
	}
	v, err := ix.db.Meta(ctx, store.Finalized)
	if err != nil {
		return 0, err
	}
	// A node that has just started can answer null.
	if before, _ := strconv.ParseUint(v, 10, 64); uint64(finalized.Number) > before {
		if err := ix.db.SetMeta(ctx, store.Finalized, strconv.FormatUint(uint64(finalized.Number), 10)); err != nil {
			return 0, err
		}
	}
	if v, err = ix.db.Meta(ctx, store.Next); err != nil {
		return 0, err
	}
	next, _ := strconv.ParseUint(v, 10, 64)
	if next > uint64(head) {
		if next > uint64(head)+1 {
			// The node is behind the index: it is syncing, or the chain restarted.
			return 0, ix.checkGenesis(ctx)
		}
		return 0, nil
	}
	last := min(next+uint64(ix.size)-1, uint64(head))

	reqs := make([]eth.Request, 0, batch)
	for n := next; n <= last; n++ {
		reqs = append(reqs, eth.Request{Method: "eth_getBlockByNumber", Params: []any{eth.Uint(n).String(), true}})
	}
	raw, err := ix.rpc.Batch(ctx, reqs)
	if err != nil {
		ix.size = max(ix.size/2, 1)
		return 0, err
	}
	ix.size = min(ix.size+1, batch)
	blocks := make([]store.Block, 0, len(raw))
	for i, r := range raw {
		var b eth.Block
		if err := json.Unmarshal(r, &b); err != nil || b.Hash == "" {
			return 0, fmt.Errorf("block %d: missing", next+uint64(i))
		}
		if i == 0 && next > 0 {
			parent, err := ix.db.BlockHash(ctx, next-1)
			if err != nil {
				return 0, err
			}
			if parent != "" && parent != b.ParentHash {
				return 0, ix.rewind(ctx, next-1)
			}
		} else if i > 0 && blocks[i-1].Hash != b.ParentHash {
			return 0, fmt.Errorf("block %d: chain moved during fetch", b.Number)
		}
		sb := store.Block{Number: uint64(b.Number), Hash: b.Hash, Time: time.Unix(int64(b.Time), 0).UTC()}
		for _, tx := range b.Txs {
			if tx.To == "" || !isHandleOps(tx.Input) {
				continue
			}
			bu, err := ix.bundle(ctx, b.Hash, tx)
			if err != nil {
				return 0, fmt.Errorf("tx %s: %w", tx.Hash, err)
			}
			if bu != nil {
				sb.Bundles = append(sb.Bundles, *bu)
			}
		}
		blocks = append(blocks, sb)
	}
	if err := ix.db.Save(ctx, blocks); err != nil {
		return 0, err
	}
	for _, b := range blocks {
		for _, bu := range b.Bundles {
			if ix.noTrace[bu.TxHash] >= 3 {
				b.Bundles = []store.Bundle{{TxHash: bu.TxHash}}
				ix.missed = append(ix.missed, missed{Block: b})
			}
		}
	}
	if ix.old == nil { // a bundle to read again may have failed once
		clear(ix.noTrace)
	}
	return len(blocks), nil
}

func isHandleOps(input string) bool {
	return strings.HasPrefix(input, aa.HandleOps07) || strings.HasPrefix(input, aa.HandleOps06)
}

// bundle reads the receipt and trace of a handleOps transaction. It returns
// nil for a call that carries the selector but is not a bundle.
func (ix *indexer) bundle(ctx context.Context, block string, tx eth.Tx) (*store.Bundle, error) {
	var receipt json.RawMessage
	var rc eth.Receipt
	if err := ix.rpc.Call(ctx, &receipt, "eth_getTransactionReceipt", tx.Hash); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(receipt, &rc); err != nil {
		return nil, err
	}
	if rc.BlockHash != block {
		return nil, errors.New("receipt is from another block")
	}
	// A trace the node cannot produce must not stop the index: the bundle is
	// read without one when the node refuses, as at the trace timeout, or after
	// three failed requests. Its operations then count only if it reverted, so a node
	// without the debug namespace does stop the index. The count is kept until
	// the step is stored, or each further such transaction in the step would
	// triple the attempts.
	var trace *eth.Call
	if ix.noTrace[tx.Hash] < 3 {
		if err := ix.rpc.Call(ctx, &trace, "debug_traceTransaction", tx.Hash, eth.Tracer); err != nil {
			var refused *eth.Error
			if errors.As(err, &refused) && refused.Code == methodNotFound {
				return nil, err
			}
			if ix.noTrace[tx.Hash]++; !errors.As(err, &refused) && ix.noTrace[tx.Hash] < 3 {
				return nil, err
			}
			ix.noTrace[tx.Hash] = 3
			slog.Warn("no trace", "tx", tx.Hash, "err", err)
			trace = nil
		}
	}

	result, err := aa.Analyze(tx.To, ix.chain, tx.Input, &rc, trace)
	if err != nil {
		slog.Warn("skipped", "tx", tx.Hash, "err", err)
		return nil, nil
	}
	for i := range result.Ops {
		o := &result.Ops[i]
		if o.Unproven {
			continue
		}
		if o.Standard {
			ix.standard[tx.To] = true
		} else if o.Hash == "" && ix.standard[tx.To] {
			o.Hash, o.Standard = o.Op.Hash(result.Version, tx.To, ix.chain), true
		}
	}
	if len(receipt) > maxReceipt {
		// Any request for one of its operations would return it. JSON null
		// tells the RPC that it was left out.
		receipt = json.RawMessage("null")
	}
	price, _ := new(big.Int).SetString(strings.TrimPrefix(rc.GasPrice, "0x"), 16)
	if price == nil {
		price = new(big.Int)
	}
	return &store.Bundle{
		TxHash:     tx.Hash,
		EntryPoint: tx.To,
		Bundler:    tx.From,
		GasUsed:    uint64(rc.GasUsed),
		GasPrice:   price,
		Receipt:    receipt,
		Result:     result,
	}, nil
}

// rewind walks back from block n to the last stored block the chain still
// has and drops everything above it.
func (ix *indexer) rewind(ctx context.Context, n uint64) error {
	for ; n > 0; n-- {
		stored, err := ix.db.BlockHash(ctx, n)
		if err != nil {
			return err
		}
		if stored == "" {
			break
		}
		var b eth.Header
		if err := ix.rpc.Call(ctx, &b, "eth_getBlockByNumber", eth.Uint(n).String(), false); err != nil {
			return err
		}
		if b.Hash == stored {
			break
		}
	}
	slog.Warn("reorg, rewinding", "to", n)
	ix.old = nil // one of them may be gone
	ix.missed = slices.DeleteFunc(ix.missed, func(m missed) bool { return m.Number > n })
	return ix.db.Rewind(ctx, n)
}
