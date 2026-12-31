// Package store keeps indexed bundles and operations in PostgreSQL.
package store

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

// DB has two pools in the public web process and one otherwise. What a visitor
// asks for with an address, a filter or a place in a list goes through pool. The
// figures every page needs, the bundler's pool and lookups by a hash go through
// site, so that expensive requests of one visitor cannot hold them up.
type DB struct {
	pool, site *pgxpool.Pool
	now        func() time.Time
}

// of returns the pool for the operations a filter matches.
func (db *DB) of(f Filter) *pgxpool.Pool {
	if f == (Filter{}) {
		return db.site
	}
	return db.pool
}

// Open is for the processes that write. It brings the schema up to date.
func Open(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{pool, pool, time.Now}, nil
}

// OpenReader is for the public web process, whose login cannot change the
// schema. PostgreSQL stops its queries after five seconds and runs five at a
// time, two of them for what visitors choose.
func OpenReader(ctx context.Context, url string) (*DB, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.ConnConfig.RuntimeParams["statement_timeout"] = "5000" // ms
	// After five runs PostgreSQL plans a statement once for all values, and then
	// reads the whole table for an address that nobody has used.
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_custom_plan"
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	config = config.Copy()
	config.MaxConns = 3
	site, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{pool, site, time.Now}, nil
}

func (db *DB) Close() {
	db.pool.Close()
	db.site.Close()
}

// Block is one indexed block with the handleOps transactions found in it.
type Block struct {
	Number  uint64
	Hash    string
	Time    time.Time
	Bundles []Bundle
}

type Bundle struct {
	TxHash     string
	EntryPoint string
	Bundler    string
	GasUsed    uint64
	GasPrice   *big.Int
	Receipt    json.RawMessage
	*aa.Result
}

// Meta keys.
const (
	Chain     = "chain"     // chain id, as the node reports it
	Genesis   = "genesis"   // hash of block 0 the data belongs to
	Next      = "next"      // next block to index
	Finalized = "finalized" // latest finalized block number
	Rules     = "rules"     // version of the rules the bundles were read by
)

func (db *DB) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.site.QueryRow(ctx, `select value from meta where key = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (db *DB) SetMeta(ctx context.Context, key, value string) error {
	_, err := db.pool.Exec(ctx, setMeta, key, value)
	return err
}

const setMeta = `insert into meta values ($1, $2) on conflict (key) do update set value = excluded.value`

// Reset drops all data, for a chain that restarted from a new genesis.
func (db *DB) Reset(ctx context.Context) error {
	_, err := db.pool.Exec(ctx, `truncate blocks, bundles, ops, meta, wallet_txs, pool, losses, approvals`)
	return err
}

func (db *DB) BlockHash(ctx context.Context, number uint64) (string, error) {
	var h string
	err := db.pool.QueryRow(ctx, `select hash from blocks where number = $1`, int64(number)).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return h, err
}

// Save stores consecutive blocks and moves the cursor past the last one.
func (db *DB) Save(ctx context.Context, blocks []Block) error {
	if len(blocks) == 0 {
		return nil
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	for _, b := range blocks {
		if _, err := tx.Exec(ctx, `insert into blocks values ($1, $2, $3)
			on conflict (number) do update set hash = excluded.hash, time = excluded.time`,
			int64(b.Number), b.Hash, b.Time); err != nil {
			return err
		}
		for _, bu := range b.Bundles {
			if err := saveBundle(ctx, tx, b, bu); err != nil {
				return err
			}
		}
	}
	last := blocks[len(blocks)-1].Number
	if _, err := tx.Exec(ctx, `delete from blocks where number < $1`, int64(last)-256); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, setMeta, Next, strconv.FormatUint(last+1, 10)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// saveBundle stores a bundle with those of its operations that count, each at its
// own index, or nothing when none does.
func saveBundle(ctx context.Context, tx pgx.Tx, b Block, bu Bundle) error {
	ops := slices.Clone(bu.Ops)
	if !bu.Success {
		if err := refuse(ctx, tx, b, bu.EntryPoint, ops); err != nil {
			return err
		}
	}
	unproven := 0
	for _, o := range ops {
		if o.Unproven {
			unproven++
		}
	}
	if unproven > 0 {
		slog.Warn("operations left out, nothing shows that they are their account's", "tx", bu.TxHash, "left out", unproven, "of", len(ops))
	}
	if unproven == len(ops) {
		return nil
	}
	var failedOp *int
	if bu.FailedOp >= 0 {
		failedOp = &bu.FailedOp
	}
	if _, err := tx.Exec(ctx, `insert into bundles values
		($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, ($11::text)::numeric, $12, $13, $14)
		on conflict (tx_hash) do nothing`,
		bu.TxHash, int64(b.Number), b.Hash, b.Time, bu.EntryPoint, bu.Version, bu.Bundler,
		bu.Beneficiary, bu.Success, int64(bu.GasUsed), bu.GasPrice.String(), failedOp,
		null(bu.Reason), []byte(bu.Receipt)); err != nil {
		return err
	}
	for i, o := range ops {
		if o.Unproven {
			continue
		}
		factory := o.Factory()
		if o.NoFactory {
			factory = ""
		}
		userop, _ := json.Marshal(o.Fields(bu.Version))
		asked := aa.DecodeCall(o.CallData)
		asked.Failed = o.FailedCall
		call, _ := json.Marshal(asked)
		var calls []byte
		if o.ValidationCalls != nil {
			calls, _ = json.Marshal(o.ValidationCalls)
		}
		var logStart, logEnd *int
		if o.LogEnd > 0 {
			logStart, logEnd = &o.LogStart, &o.LogEnd
		}
		if _, err := tx.Exec(ctx, `insert into ops values
			($1, $2, $3, $4, ($5::text)::numeric, $6, $7, $8, $9, ($10::text)::numeric,
			 ($11::text)::numeric, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)
			on conflict (tx_hash, op_index) do nothing`,
			bu.TxHash, i, null(o.Hash), o.Sender, o.Nonce.String(), null(o.Paymaster()),
			null(factory), o.Outcome, null(o.Reason), number(o.GasCost), number(o.GasUsed),
			gas(o.ValidationGas), gas(o.PaymasterValidationGas), calls, len(o.Signature),
			logStart, logEnd, userop, o.Standard, call, null(o.Verifier), null(o.Scheme)); err != nil {
			return err
		}
	}
	return nil
}

// refuse marks the operations of a reverted bundle that claim an account or a
// paymaster of another EntryPoint, and factories of another one. A revert undoes
// the proof of who took part, and any contract can revert with any text. An
// address that has included operations, none of them through this EntryPoint, is
// taken as a stranger to it. Only earlier blocks count, so that the answer is the
// same whenever the bundle is read.
func refuse(ctx context.Context, tx pgx.Tx, b Block, entryPoint string, ops []aa.OpResult) error {
	for role, address := range map[string]func(*aa.OpResult) string{
		"account":   func(o *aa.OpResult) string { return o.Sender },
		"paymaster": func(o *aa.OpResult) string { return o.Paymaster() },
		"factory":   func(o *aa.OpResult) string { return o.Factory() },
	} {
		named := make([]string, 0, len(ops))
		for i := range ops {
			named = append(named, address(&ops[i]))
		}
		history := `exists (select from ops o join bundles b using (tx_hash)
			where ` + roles[role] + ` = a and ` + included + ` and b.block_number < $2`
		var strangers []string
		if err := tx.QueryRow(ctx, `select array(select distinct a from unnest($1::text[]) a
			where `+history+`) and not `+history+` and b.entry_point = $3))`,
			named, int64(b.Number), entryPoint).Scan(&strangers); err != nil {
			return err
		}
		for i := range ops {
			if !slices.Contains(strangers, named[i]) {
				continue
			}
			if role == "factory" {
				ops[i].NoFactory = true
			} else {
				ops[i].Unproven = true
			}
		}
	}
	return nil
}

// Bundles returns every stored bundle, each in a block of its own, with no more
// than its hash.
func (db *DB) Bundles(ctx context.Context) ([]Block, error) {
	rows, err := db.pool.Query(ctx, `select tx_hash, block_number, block_hash, block_time from bundles order by block_number`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Block, error) {
		b := Block{Bundles: make([]Bundle, 1)}
		err := row.Scan(&b.Bundles[0].TxHash, &b.Number, &b.Hash, &b.Time)
		return b, err
	})
}

// Replace stores the bundles of a block again, in place of what was stored. One
// without a result is only removed.
func (db *DB) Replace(ctx context.Context, b Block) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, bu := range b.Bundles {
		if _, err := tx.Exec(ctx, `delete from bundles where tx_hash = $1`, bu.TxHash); err != nil {
			return err
		}
		if bu.Result == nil {
			continue
		}
		if err := saveBundle(ctx, tx, b, bu); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Rewind removes everything above block keep, after a reorg.
func (db *DB) Rewind(ctx context.Context, keep uint64) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from bundles where block_number > $1`, int64(keep)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from blocks where number > $1`, int64(keep)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, setMeta, Next, strconv.FormatUint(keep+1, 10)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func null(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func number(n *big.Int) *string {
	if n == nil {
		return nil
	}
	s := n.String()
	return &s
}

func gas(n uint64) *int64 {
	if n == 0 {
		return nil
	}
	v := int64(n)
	return &v
}
