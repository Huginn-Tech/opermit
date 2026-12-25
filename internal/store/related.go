package store

import (
	"context"
	"math/big"
	"slices"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/jackc/pgx/v5"
)

// Related is what the index knows about one operation beside its own record.
type Related struct {
	Position, Total int  // among the operations of its account, oldest is 1
	Newer, Older    *Op  // next to it in the account's list
	Neighbours      []Op // five of that list with this one among them

	Alike      int   // records with the same reason, or 0 when all are this operation
	SizeMedian int64 // validation gas of included operations with this signature size and verifier
	SizeOps    int   // how many were measured

	// Only for one that was reverted.
	NonceUsed         *Op    // included operation with the same nonce
	LastNonce         string // sequence of the last included nonce before it, same key
	Created           *Op    // operation that had created the account
	VerifierElsewhere bool   // a verifier checked another signature of the account with this size
}

const neighbours = 5

func (db *DB) Related(ctx context.Context, op Op) (Related, error) {
	var r Related
	if err := db.beside(ctx, op, &r); err != nil {
		return r, err
	}
	err := db.pool.QueryRow(ctx, `
select coalesce(round((percentile_cont(0.5) within group (order by `+validationGas+`))::numeric), 0)::bigint, count(*)
from ops o where signature_bytes = $1 and o.verifier is not distinct from $2 and validation_gas > 0 and `+included, op.SignatureBytes, null(op.Verifier)).Scan(&r.SizeMedian, &r.SizeOps)
	if err != nil || op.Outcome != aa.Failed && op.Outcome != aa.Reverted {
		return r, err
	}
	reason := op.Reason
	if reason == "" {
		reason = None
	}
	where, args := Filter{Reason: reason}.where()
	var hashes int
	err = db.pool.QueryRow(ctx, `select count(*), count(distinct coalesce(o.hash, o.tx_hash || o.op_index)) from ops o `+where, args...).Scan(&r.Alike, &hashes)
	if hashes < 2 {
		r.Alike = 0
	}
	if err != nil || op.Outcome != aa.Reverted {
		return r, err
	}

	r.NonceUsed, err = first(db.ops(ctx, noFields, `where o.sender = $1 and b.entry_point = $2 and o.nonce = ($3::text)::numeric
		and `+included+` order by b.block_number limit 1`, op.Sender, op.EntryPoint, op.Nonce))
	if err != nil {
		return r, err
	}
	r.Created, err = first(db.ops(ctx, noFields, `where o.sender = $1 and o.factory is not null and b.block_number <= $2
		and `+included+` order by b.block_number limit 1`, op.Sender, op.Block))
	if err != nil {
		return r, err
	}
	nonce, _ := new(big.Int).SetString(op.Nonce, 10)
	if nonce == nil {
		nonce = new(big.Int)
	}
	from := new(big.Int).Lsh(new(big.Int).Rsh(nonce, 64), 64) // sequence 0 of its key
	to := new(big.Int).Add(from, new(big.Int).Lsh(big.NewInt(1), 64))
	var last string
	err = db.pool.QueryRow(ctx, `
select coalesce(max(o.nonce) filter (where b.entry_point = $2 and b.block_number < $3
           and o.nonce >= ($4::text)::numeric and o.nonce < ($5::text)::numeric)::text, ''),
       coalesce(bool_or(o.signature_bytes = $6 and o.verifier is not null), false)
from ops o join bundles b using (tx_hash) where o.sender = $1 and `+included,
		op.Sender, op.EntryPoint, op.Block, from.String(), to.String(), op.SignatureBytes).
		Scan(&last, &r.VerifierElsewhere)
	r.LastNonce = sequence(last)
	return r, err
}

// beside finds the place of an operation in the list of its account.
func (db *DB) beside(ctx context.Context, op Op, r *Related) error {
	rows, err := db.pool.Query(ctx, `
with a as (
	select o.tx_hash, o.op_index, row_number() over (`+newest+`) n, count(*) over () total
	from ops o join bundles b using (tx_hash) where o.sender = $1
), me as (select n from a where tx_hash = $2 and op_index = $3)
select a.tx_hash, a.op_index, a.n::int, a.total::int, me.n::int from a, me
where a.n between me.n - 4 and me.n + 4 order by a.n`, op.Sender, op.TxHash, op.Index)
	if err != nil {
		return err
	}
	var txs []string
	var indexes []int
	var tx string
	var index, n, top, me int // top is the place of the first in txs
	if _, err = pgx.ForEachRow(rows, []any{&tx, &index, &n, &r.Total, &me}, func() error {
		if txs == nil {
			top = n
		}
		txs, indexes = append(txs, tx), append(indexes, index)
		return nil
	}); err != nil || txs == nil {
		return err
	}
	ops, err := db.ops(ctx, noFields, `where (o.tx_hash, o.op_index) in (select * from unnest($1::text[], $2::int[]))`+newest, txs, indexes)
	if err != nil {
		return err
	}
	r.Position = r.Total - me + 1
	from := max(1, min(me-neighbours/2, r.Total-neighbours+1))
	for i := range ops {
		switch top + i {
		case me - 1:
			r.Newer = &ops[i]
		case me + 1:
			r.Older = &ops[i]
		}
		if n := top + i; n >= from && n < from+neighbours {
			r.Neighbours = append(r.Neighbours, ops[i])
		}
	}
	return nil
}

// BlockInfo is what is known of a block.
type BlockInfo struct {
	Hash         string    // empty when it is not known
	Time, Before time.Time // of the block and of the one before it, or zero
}

// Block returns a block. Only recent ones are kept, and those with operations.
func (db *DB) Block(ctx context.Context, number int64) (BlockInfo, error) {
	var b BlockInfo
	rows, err := db.pool.Query(ctx, `
select number, hash, time from blocks where number in ($1::bigint - 1, $1)
union all (select block_number, block_hash, block_time from bundles where block_number = $1 limit 1)`, number)
	if err != nil {
		return b, err
	}
	var n int64
	var hash string
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&n, &hash, &at}, func() error {
		if n == number {
			b.Hash, b.Time = hash, at
		} else {
			b.Before = at
		}
		return nil
	})
	return b, err
}

// Near returns the six operations around a block, without its own, newest
// first: three on each side, or more where the other has fewer.
func (db *DB) Near(ctx context.Context, number int64) ([]Op, error) {
	const six = 6
	above, err := db.ops(ctx, noFields, `where b.block_number > $1 order by b.block_number, o.tx_hash, o.op_index limit $2`, number, six)
	if err != nil {
		return nil, err
	}
	below, err := db.ops(ctx, noFields, `where b.block_number < $1`+newest+` limit $2`, number, six)
	if err != nil {
		return nil, err
	}
	above = above[:min(len(above), max(six/2, six-len(below)))]
	slices.Reverse(above)
	return append(above, below[:min(len(below), six-len(above))]...), nil
}

// BlockRow is a block with what its operations come to.
type BlockRow struct {
	Number                 int64
	Time                   time.Time
	TxHash                 string // of the newest operation, as Index, Hash and Bundler
	Index                  int
	Hash                   string
	Bundler                string
	Counts                 // of the operations, by outcome
	Bundles, Bundlers      int
	ValidationGas, GasUsed int64 // of an operation at most TxGas counts
}

// BlockRows returns the latest blocks that hold operations, newest first, and
// how many such blocks are older. before is the number of the last block already
// shown, or 0.
func (db *DB) BlockRows(ctx context.Context, before int64, limit int) (blocks []BlockRow, older int, err error) {
	if before == 0 {
		before = 1 << 62
	}
	rows, err := db.pool.Query(ctx, `
select x.block_number, n.*, c.*
from (select distinct block_number from bundles where block_number < $1 order by 1 desc limit $2) x
cross join lateral (
	select b.block_time, o.tx_hash, o.op_index, coalesce(o.hash, ''), b.bundler
	from ops o join bundles b using (tx_hash) where b.block_number = x.block_number
	order by o.tx_hash desc, o.op_index desc limit 1) n
cross join lateral (
	select `+countOutcomes+`, count(distinct o.tx_hash)::int, count(distinct b.bundler)::int,
	       coalesce(sum(`+validationGas+`), 0)::bigint, coalesce(sum(`+gasUsed+`), 0)::bigint
	from ops o join bundles b using (tx_hash) where b.block_number = x.block_number) c
order by 1 desc`, before, limit)
	if err != nil {
		return nil, 0, err
	}
	blocks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[BlockRow])
	if err != nil || len(blocks) < limit {
		return blocks, 0, err
	}
	err = db.pool.QueryRow(ctx, `select count(distinct block_number) from bundles where block_number < $1`, blocks[len(blocks)-1].Number).Scan(&older)
	return blocks, older, err
}
