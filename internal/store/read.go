package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/jackc/pgx/v5"
)

// Op is one user operation together with the bundle that carried it.
type Op struct {
	TxHash                 string          `db:"tx_hash"`
	Index                  int             `db:"op_index"`
	Hash                   string          `db:"hash"`
	Sender                 string          `db:"sender"`
	Nonce                  string          `db:"nonce"`
	Paymaster              string          `db:"paymaster"`
	Factory                string          `db:"factory"`
	Outcome                string          `db:"outcome"`
	Reason                 string          `db:"reason"`
	GasCost                string          `db:"gas_cost"`
	GasUsed                int64           `db:"gas_used"`
	ValidationGas          int64           `db:"validation_gas"`
	PaymasterValidationGas int64           `db:"paymaster_validation_gas"`
	ValidationCalls        []aa.CallStat   `db:"validation_calls"`
	SignatureBytes         int             `db:"signature_bytes"`
	UserOp                 json.RawMessage `db:"userop"`

	Block        int64     `db:"block_number"`
	Time         time.Time `db:"block_time"`
	EntryPoint   string    `db:"entry_point"`
	Version      string    `db:"version"`
	Bundler      string    `db:"bundler"`
	Beneficiary  string    `db:"beneficiary"`
	BundleOK     bool      `db:"bundle_ok"`
	BundleGas    int64     `db:"bundle_gas"`
	GasPrice     string    `db:"gas_price"`
	FailedOp     int       `db:"failed_op"`
	BundleReason string    `db:"bundle_reason"`
	BundleOps    int       `db:"bundle_ops"`
}

const selectOps = `
select o.tx_hash, o.op_index, coalesce(o.hash, '') hash, o.sender, o.nonce::text nonce,
       coalesce(o.paymaster, '') paymaster, coalesce(o.factory, '') factory,
       o.outcome, coalesce(o.reason, '') reason,
       coalesce(o.gas_cost, 0)::text gas_cost, coalesce(o.gas_used, 0)::bigint gas_used,
       coalesce(o.validation_gas, 0) validation_gas,
       coalesce(o.paymaster_validation_gas, 0) paymaster_validation_gas,
       o.validation_calls, o.signature_bytes, o.userop,
       b.block_number, b.block_time, b.entry_point, b.version, b.bundler, b.beneficiary,
       b.success bundle_ok, b.gas_used bundle_gas, b.gas_price::text gas_price,
       coalesce(b.failed_op, -1) failed_op, coalesce(b.reason, '') bundle_reason,
       (select count(*) from ops x where x.tx_hash = o.tx_hash)::int bundle_ops
from ops o join bundles b using (tx_hash) `

func (db *DB) ops(ctx context.Context, rest string, args ...any) ([]Op, error) {
	rows, err := db.pool.Query(ctx, selectOps+rest, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Op])
}

// OpsByHash returns every inclusion of a user operation. The one that was
// not rolled back, if any, comes first.
func (db *DB) OpsByHash(ctx context.Context, hash string) ([]Op, error) {
	return db.ops(ctx, `where o.hash = $1 order by o.outcome = 'reverted', b.block_number desc`, hash)
}

func (db *DB) OpsByTx(ctx context.Context, tx string) ([]Op, error) {
	return db.ops(ctx, `where o.tx_hash = $1 order by o.op_index`, tx)
}

func (db *DB) OpsBySender(ctx context.Context, sender string, limit int) ([]Op, error) {
	return db.ops(ctx, `where o.sender = $1 order by b.block_number desc, o.op_index limit $2`, sender, limit)
}

func (db *DB) LatestOps(ctx context.Context, limit int) ([]Op, error) {
	return db.ops(ctx, `order by b.block_number desc, o.tx_hash, o.op_index limit $1`, limit)
}

// Example returns the most recent operation with the given outcome.
func (db *DB) Example(ctx context.Context, outcome string) ([]Op, error) {
	return db.ops(ctx, `where o.outcome = $1 order by b.block_number desc limit 1`, outcome)
}

// Status is where the index stands.
type Status struct {
	Head, Finalized            int64
	Ops, Accounts, EntryPoints int
}

func (db *DB) Status(ctx context.Context) (Status, error) {
	var s Status
	next, err := db.Meta(ctx, Next)
	if err != nil {
		return s, err
	}
	finalized, err := db.Meta(ctx, Finalized)
	if err != nil {
		return s, err
	}
	s.Head, _ = strconv.ParseInt(next, 10, 64)
	s.Head--
	s.Finalized, _ = strconv.ParseInt(finalized, 10, 64)
	err = db.pool.QueryRow(ctx, `select (select count(*) from ops),
		(select count(distinct sender) from ops),
		(select count(distinct entry_point) from bundles)`).Scan(&s.Ops, &s.Accounts, &s.EntryPoints)
	return s, err
}
