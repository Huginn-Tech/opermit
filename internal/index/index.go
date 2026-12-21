// Package index follows the chain and records every handleOps transaction.
package index

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
)

const batch = 100 // blocks per request while catching up

type indexer struct {
	rpc *eth.Client
	db  *store.DB
}

// Run indexes until ctx is cancelled. Errors are logged and retried.
func Run(ctx context.Context, rpc *eth.Client, db *store.DB) error {
	ix := &indexer{rpc, db}
	if err := ix.checkGenesis(ctx); err != nil {
		return err
	}
	for ctx.Err() == nil {
		n, err := ix.step(ctx)
		wait := 2 * time.Second
		switch {
		case err != nil:
			slog.Error("index", "err", err)
			wait = 5 * time.Second
		case n == batch:
			wait = 0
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
	stored, err := ix.db.Meta(ctx, store.Genesis)
	if err != nil {
		return err
	}
	if stored != "" && stored != genesis.Hash {
		slog.Warn("genesis changed, reindexing", "was", stored, "now", genesis.Hash)
		if err := ix.db.Reset(ctx); err != nil {
			return err
		}
	}
	var chain string
	if err := ix.rpc.Call(ctx, &chain, "eth_chainId"); err != nil {
		return err
	}
	if err := ix.db.SetMeta(ctx, store.Chain, chain); err != nil {
		return err
	}
	return ix.db.SetMeta(ctx, store.Genesis, genesis.Hash)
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
	if err := ix.db.SetMeta(ctx, store.Finalized, strconv.FormatUint(uint64(finalized.Number), 10)); err != nil {
		return 0, err
	}
	v, err := ix.db.Meta(ctx, store.Next)
	if err != nil {
		return 0, err
	}
	next, _ := strconv.ParseUint(v, 10, 64)
	if next > uint64(head) {
		return 0, nil
	}
	last := min(next+batch-1, uint64(head))

	reqs := make([]eth.Request, 0, batch)
	for n := next; n <= last; n++ {
		reqs = append(reqs, eth.Request{Method: "eth_getBlockByNumber", Params: []any{quantity(n), true}})
	}
	raw, err := ix.rpc.Batch(ctx, reqs)
	if err != nil {
		return 0, err
	}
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
			bu, err := ix.bundle(ctx, tx)
			if err != nil {
				return 0, fmt.Errorf("tx %s: %w", tx.Hash, err)
			}
			if bu != nil {
				sb.Bundles = append(sb.Bundles, *bu)
			}
		}
		blocks = append(blocks, sb)
	}
	return len(blocks), ix.db.Save(ctx, blocks)
}

func isHandleOps(input string) bool {
	return strings.HasPrefix(input, aa.HandleOps07) || strings.HasPrefix(input, aa.HandleOps06)
}

func quantity(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }

// bundle reads the receipt and trace of a handleOps transaction. It returns
// nil for a call that carries the selector but does not decode.
func (ix *indexer) bundle(ctx context.Context, tx eth.Tx) (*store.Bundle, error) {
	res, err := ix.rpc.Batch(ctx, []eth.Request{
		{Method: "eth_getTransactionReceipt", Params: []any{tx.Hash}},
		{Method: "debug_traceTransaction", Params: []any{tx.Hash, map[string]string{"tracer": "callTracer"}}},
	})
	if err != nil {
		return nil, err
	}
	var rc eth.Receipt
	var trace eth.Call
	if err := json.Unmarshal(res[0], &rc); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(res[1], &trace); err != nil {
		return nil, err
	}
	result, err := aa.Analyze(tx.To, tx.Input, &rc, &trace)
	if err != nil {
		slog.Warn("skipped", "tx", tx.Hash, "err", err)
		return nil, nil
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
		Receipt:    res[0],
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
		if err := ix.rpc.Call(ctx, &b, "eth_getBlockByNumber", quantity(n), false); err != nil {
			return err
		}
		if b.Hash == stored {
			break
		}
	}
	slog.Warn("reorg, rewinding", "to", n)
	return ix.db.Rewind(ctx, n)
}
