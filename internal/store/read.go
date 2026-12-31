package store

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Op is one user operation together with the bundle that carried it.
type Op struct {
	TxHash                 string          `db:"tx_hash"`
	Index                  int             `db:"op_index"`
	Hash                   string          `db:"hash"`
	Standard               bool            `db:"standard"` // Hash follows the standard formula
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
	Call                   *aa.Call        `db:"call"`     // nil until the indexer has read the operation again
	Verifier               string          `db:"verifier"` // known contract that checked the signature
	Scheme                 string          `db:"scheme"`   // signature scheme it accepted
	SignatureBytes         int             `db:"signature_bytes"`
	UserOp                 json.RawMessage `db:"userop"` // null in a list

	LogStart int `db:"log_start"` // the operation's logs are receipt logs [LogStart, LogEnd)
	LogEnd   int `db:"log_end"`

	Block        int64     `db:"block_number"`
	BlockHash    string    `db:"block_hash"`
	TxIndex      int       `db:"tx_index"` // place of the bundle in the block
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
select o.tx_hash, o.op_index, coalesce(o.hash, '') hash, o.standard, o.sender, o.nonce::text nonce,
       coalesce(o.paymaster, '') paymaster, coalesce(o.factory, '') factory,
       o.outcome, coalesce(o.reason, '') reason,
       coalesce(o.gas_cost, 0)::text gas_cost, coalesce(o.gas_used, 0)::bigint gas_used,
       coalesce(o.validation_gas, 0) validation_gas,
       coalesce(o.paymaster_validation_gas, 0) paymaster_validation_gas,
       o.validation_calls, o.signature_bytes, o.call,
       coalesce(o.verifier, '') verifier, coalesce(o.scheme, '') scheme,
       coalesce(o.log_start, 0) log_start, coalesce(o.log_end, 0) log_end,
       b.block_number, b.block_hash, b.tx_index, b.block_time, b.entry_point, b.version, b.bundler, b.beneficiary,
       b.success bundle_ok, b.gas_used bundle_gas, b.gas_price::text gas_price,
       coalesce(b.failed_op, -1) failed_op, coalesce(b.reason, '') bundle_reason,
       (select max(x.op_index) + 1 from ops x where x.tx_hash = o.tx_hash) bundle_ops, `

// The fields of an operation can be large. Lists leave them out.
const (
	fields   = `o.userop`
	noFields = `'null'::jsonb userop`
)

func (db *DB) ops(ctx context.Context, fields, rest string, args ...any) ([]Op, error) {
	return opsFrom(ctx, db.pool, fields, rest, args...)
}

func opsFrom(ctx context.Context, pool *pgxpool.Pool, fields, rest string, args ...any) ([]Op, error) {
	rows, err := pool.Query(ctx, selectOps+fields+` from ops o join bundles b using (tx_hash) `+rest, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Op])
}

// OpsByHash returns the inclusions of a user operation, at most 10. One whose
// hash follows the standard formula comes first, so a contract that emits
// another operation's hash cannot take its place; then one that was not rolled
// back.
func (db *DB) OpsByHash(ctx context.Context, hash string) ([]Op, error) {
	// Anybody can emit one hash a hundred thousand times.
	ops, err := opsFrom(ctx, db.site, fields, `where (o.tx_hash, o.op_index) in (select tx_hash, op_index from ops where hash = $1
			order by standard desc, outcome = 'reverted' limit 100)
		order by o.standard desc, o.outcome = 'reverted', b.block_number, b.tx_index, o.tx_hash, o.op_index limit 10`, hash)
	return slices.DeleteFunc(ops, func(o Op) bool { return o.EntryPoint != ops[0].EntryPoint }), err
}

// OpAt returns the operation at an index of a bundle, or none.
func (db *DB) OpAt(ctx context.Context, tx string, index int32) ([]Op, error) {
	return opsFrom(ctx, db.site, fields, `where o.tx_hash = $1 and o.op_index = $2`, tx, index)
}

// OpsByTx returns the operations of a bundle, without their fields.
func (db *DB) OpsByTx(ctx context.Context, tx string) ([]Op, error) {
	return opsFrom(ctx, db.site, noFields, `where o.tx_hash = $1 order by o.op_index`, tx)
}

// Receipt returns the node's receipt of a bundle transaction, or JSON null for
// one that was too large to store.
func (db *DB) Receipt(ctx context.Context, tx string) (json.RawMessage, error) {
	var receipt json.RawMessage
	err := db.site.QueryRow(ctx, `select receipt from bundles where tx_hash = $1`, tx).Scan(&receipt)
	return receipt, err
}

// StandardEntryPoints lists the EntryPoints that have an operation whose
// hash follows the standard formula.
func (db *DB) StandardEntryPoints(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `select distinct b.entry_point from ops o join bundles b using (tx_hash) where o.standard`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Role says what an address is in the index: "verifier", "entrypoint",
// "paymaster", "bundler", "factory", "account", "contract" for one that is only
// called, or "" when it does not appear.
func (db *DB) Role(ctx context.Context, address string) (string, error) {
	if aa.IsVerifier(address) {
		return "verifier", nil
	}
	var role string
	err := db.pool.QueryRow(ctx, `select case
	when exists (select 1 from bundles where entry_point = $1 and success) then 'entrypoint'
	when exists (select 1 from ops o where paymaster = $1 and `+included+`) then 'paymaster'
	when exists (select 1 from bundles where bundler = $1) then 'bundler'
	when exists (select 1 from ops o where factory = $1 and `+included+`) then 'factory'
	when exists (select 1 from ops o where sender = $1 and `+included+`) then 'account'
	when exists (select 1 from ops o where (case when `+included+` then call->'to' end) ? $1) then 'contract'
	when exists (select 1 from ops where sender = $1) then 'account'
	when exists (select 1 from ops where call->'to' ? $1) then 'contract'
	when exists (select 1 from ops where validation_calls @> jsonb_build_array(jsonb_build_object('to', $1))) then 'contract'
	else '' end`, address).Scan(&role)
	return role, err
}

// EntryPoints lists the EntryPoints, oldest first. Anybody can add one, so
// the list ends at 100.
func (db *DB) EntryPoints(ctx context.Context) ([]string, error) {
	rows, err := db.site.Query(ctx, `select entry_point from bundles where success group by 1 order by min(block_number) limit 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RecentBlock is one of the latest blocks and how many user operations it holds.
type RecentBlock struct {
	Number int64     `db:"number"`
	Hash   string    `db:"hash"`
	Time   time.Time `db:"time"`
	Ops    int       `db:"ops"`
	Failed int       `db:"failed"` // of them, failed or reverted
	Gas    int64     `db:"gas"`    // highest validation gas
}

// Blocks returns the latest blocks up to head, newest first.
func (db *DB) Blocks(ctx context.Context, head int64, limit int) ([]RecentBlock, error) {
	rows, err := db.site.Query(ctx, `
select b.number, b.hash, b.time, count(o.tx_hash)::int ops,
       count(*) filter (where o.outcome in ('failed', 'reverted'))::int failed,
       coalesce(max(o.validation_gas), 0) gas
from (select * from blocks where number <= $1 order by number desc limit $2) b
left join bundles u on u.block_number = b.number left join ops o using (tx_hash)
group by 1, 2, 3 order by 1 desc`, head, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[RecentBlock])
}

// Status is where the index stands.
type Status struct {
	Head, Finalized            int64
	Time                       time.Time // of the last indexed block
	Ops, Accounts, EntryPoints int
	LastOp                     string // transaction hash and index of the newest operation
}

// Position changes with every block, and when more of them are final. Asking
// for it costs next to nothing.
func (db *DB) Position(ctx context.Context) (at string, err error) {
	err = db.site.QueryRow(ctx, `select coalesce(string_agg(value, ' ' order by key), '') from meta where key in ($1, $2)`, Next, Finalized).Scan(&at)
	return at, err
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
	err = db.site.QueryRow(ctx, `select (select count(*) from ops),
		(select count(distinct sender) from ops o where `+included+`),
		(select count(distinct entry_point) from bundles where success),
		coalesce((select max(time) from blocks), 'epoch'),
		coalesce((select o.tx_hash || '.' || o.op_index from ops o join bundles b using (tx_hash)`+newest+` limit 1), '')`).
		Scan(&s.Ops, &s.Accounts, &s.EntryPoints, &s.Time, &s.LastOp)
	return s, err
}
