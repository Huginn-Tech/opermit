// Package store keeps indexed bundles and operations in PostgreSQL.
package store

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

type DB struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, err
	}
	return &DB{pool}, nil
}

func (db *DB) Close() { db.pool.Close() }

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
	Salt      = "salt"      // salt of the client hashes in the usage table
)

func (db *DB) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.pool.QueryRow(ctx, `select value from meta where key = $1`, key).Scan(&v)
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

// Reset drops all indexed data, for a chain that restarted from a new genesis.
func (db *DB) Reset(ctx context.Context) error {
	if _, err := db.pool.Exec(ctx, `truncate blocks, bundles, ops`); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `delete from meta where key <> $1`, Salt)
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
		if _, err := tx.Exec(ctx, `insert into blocks values ($1, $2)
			on conflict (number) do update set hash = excluded.hash`, int64(b.Number), b.Hash); err != nil {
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

func saveBundle(ctx context.Context, tx pgx.Tx, b Block, bu Bundle) error {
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
	for i, o := range bu.Ops {
		userop, _ := json.Marshal(o.Fields(bu.Version))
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
			 ($11::text)::numeric, $12, $13, $14, $15, $16, $17, $18)
			on conflict (tx_hash, op_index) do nothing`,
			bu.TxHash, i, null(o.Hash), o.Sender, o.Nonce.String(), null(o.Paymaster()),
			null(o.Factory()), o.Outcome, null(o.Reason), number(o.GasCost), number(o.GasUsed),
			gas(o.ValidationGas), gas(o.PaymasterValidationGas), calls, len(o.Signature),
			logStart, logEnd, userop); err != nil {
			return err
		}
	}
	return nil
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

// Hit is a client's requests on one day, to the pages or to the API.
type Hit struct {
	Day    time.Time
	Client string
	API    bool
	Team   bool
}

// AddUsage adds request counts to the usage table.
func (db *DB) AddUsage(ctx context.Context, hits map[Hit]int) error {
	b := &pgx.Batch{}
	for h, n := range hits {
		b.Queue(`insert into usage values ($1, $2, $3, $4, $5)
			on conflict (day, client, api) do update set hits = usage.hits + excluded.hits`,
			h.Day, h.Client, h.API, h.Team, n)
	}
	return db.pool.SendBatch(ctx, b).Close()
}
