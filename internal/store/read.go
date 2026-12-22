package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/jackc/pgx/v5"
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
	SignatureBytes         int             `db:"signature_bytes"`
	UserOp                 json.RawMessage `db:"userop"`

	LogStart int `db:"log_start"` // the operation's logs are receipt logs [LogStart, LogEnd)
	LogEnd   int `db:"log_end"`

	Block        int64     `db:"block_number"`
	BlockHash    string    `db:"block_hash"`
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
       o.signature_bytes,
       coalesce(o.log_start, 0) log_start, coalesce(o.log_end, 0) log_end,
       b.block_number, b.block_hash, b.block_time, b.entry_point, b.version, b.bundler, b.beneficiary,
       b.success bundle_ok, b.gas_used bundle_gas, b.gas_price::text gas_price,
       coalesce(b.failed_op, -1) failed_op, coalesce(b.reason, '') bundle_reason,
       (select max(x.op_index) + 1 from ops x where x.tx_hash = o.tx_hash) bundle_ops, `

// The columns of an operation that can be large. Lists leave them empty.
const (
	details   = `o.validation_calls, o.userop`
	noDetails = `null::jsonb validation_calls, 'null'::jsonb userop`
)

func (db *DB) ops(ctx context.Context, details, rest string, args ...any) ([]Op, error) {
	rows, err := db.pool.Query(ctx, selectOps+details+` from ops o join bundles b using (tx_hash) `+rest, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Op])
}

// OpsByHash returns the inclusions of a user operation, at most 50. One whose
// hash follows the standard formula comes first, so a contract that emits
// another operation's hash cannot take its place; then one that was not rolled
// back.
func (db *DB) OpsByHash(ctx context.Context, hash string) ([]Op, error) {
	return db.ops(ctx, details, `where o.hash = $1 order by o.standard desc, o.outcome = 'reverted', b.block_number limit 50`, hash)
}

// OpAt returns the operation at an index of a bundle, or none.
func (db *DB) OpAt(ctx context.Context, tx string, index int32) ([]Op, error) {
	return db.ops(ctx, details, `where o.tx_hash = $1 and o.op_index = $2`, tx, index)
}

// OpsByTx returns the operations of a bundle, without details.
func (db *DB) OpsByTx(ctx context.Context, tx string) ([]Op, error) {
	return db.ops(ctx, noDetails, `where o.tx_hash = $1 order by o.op_index`, tx)
}

// Cursor marks this operation's place in a list.
func (o Op) Cursor() string {
	return fmt.Sprintf("%d.%s.%d", o.Block, o.TxHash, o.Index)
}

// Filter narrows a list. Empty fields match everything; Before is the
// cursor of the last operation already shown.
type Filter struct {
	Sender, EntryPoint, Paymaster, Bundler, Outcome, Before string
}

// where has a condition for each field that is set, and none for the others:
// a condition that also allows an empty parameter can keep PostgreSQL from
// using the index.
func (f Filter) where() (string, []any) {
	where, args := "where true", []any{}
	for _, c := range []struct{ column, value string }{
		{"o.sender", f.Sender},
		{"b.entry_point", f.EntryPoint},
		{"o.paymaster", f.Paymaster},
		{"b.bundler", f.Bundler},
		{"o.outcome", f.Outcome},
	} {
		if c.value != "" {
			args = append(args, c.value)
			where += fmt.Sprintf(" and %s = $%d", c.column, len(args))
		}
	}
	return where, args
}

// List returns operations, newest first, without details.
func (db *DB) List(ctx context.Context, f Filter, limit int) ([]Op, error) {
	where, args := f.where()
	if c := strings.Split(f.Before, "."); len(c) == 3 {
		block, err1 := strconv.ParseInt(c[0], 10, 64)
		index, err2 := strconv.ParseInt(c[2], 10, 32)
		if err1 == nil && err2 == nil {
			// The first condition lets the scan begin at the cursor's block.
			n := len(args)
			where += fmt.Sprintf(" and b.block_number <= $%d and (b.block_number, o.tx_hash, o.op_index) < ($%d, $%d, $%d)", n+1, n+1, n+2, n+3)
			args = append(args, block, c[1], int32(index))
		}
	}
	args = append(args, limit)
	return db.ops(ctx, noDetails, fmt.Sprintf("%s order by b.block_number desc, o.tx_hash desc, o.op_index desc limit $%d", where, len(args)), args...)
}

// Receipt returns the node's receipt of a bundle transaction, or JSON null for
// one that was too large to store.
func (db *DB) Receipt(ctx context.Context, tx string) (json.RawMessage, error) {
	var receipt json.RawMessage
	err := db.pool.QueryRow(ctx, `select receipt from bundles where tx_hash = $1`, tx).Scan(&receipt)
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

// Role says what an address is in the index: "entrypoint", "account",
// "paymaster", "bundler", or "" when it does not appear.
func (db *DB) Role(ctx context.Context, address string) (string, error) {
	var role string
	err := db.pool.QueryRow(ctx, `select case
	when exists (select 1 from bundles where entry_point = $1) then 'entrypoint'
	when exists (select 1 from ops where sender = $1) then 'account'
	when exists (select 1 from ops where paymaster = $1) then 'paymaster'
	when exists (select 1 from bundles where bundler = $1) then 'bundler'
	else '' end`, address).Scan(&role)
	return role, err
}

// Party is a paymaster or a bundler with the operations that went through it.
type Party struct {
	Address     string    `db:"address"`
	Ops         int       `db:"ops"`
	Success     int       `db:"success"`
	Accounts    int       `db:"accounts"`
	EntryPoints int       `db:"entry_points"`
	Fees        string    `db:"fees"` // charged for these operations, in wei
	Last        time.Time `db:"last"`
}

func (db *DB) parties(ctx context.Context, column string, limit int) ([]Party, error) {
	rows, err := db.pool.Query(ctx, `
select `+column+` as address, count(*)::int as ops,
       count(*) filter (where o.outcome = 'success')::int as success,
       count(distinct o.sender)::int as accounts, count(distinct b.entry_point)::int as entry_points,
       coalesce(sum(o.gas_cost), 0)::text as fees, max(b.block_time) as last
from ops o join bundles b using (tx_hash) where `+column+` is not null
group by 1 order by ops desc, last desc limit $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Party])
}

// Paymasters lists the paymasters, busiest first.
func (db *DB) Paymasters(ctx context.Context, limit int) ([]Party, error) {
	return db.parties(ctx, "o.paymaster", limit)
}

// Bundlers lists the bundlers, busiest first.
func (db *DB) Bundlers(ctx context.Context, limit int) ([]Party, error) {
	return db.parties(ctx, "b.bundler", limit)
}

// EntryPoints lists the EntryPoints, oldest first. Anybody can add one, so
// this and the lists below end at 100.
func (db *DB) EntryPoints(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `select entry_point from bundles group by 1 order by min(block_number) limit 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// EntryPoint sums up the operations sent to one EntryPoint.
type EntryPoint struct {
	Address  string    `db:"address"`
	Version  string    `db:"version"`
	Ops      int       `db:"ops"`
	Success  int       `db:"success"`
	Accounts int       `db:"accounts"`
	Gas      float64   `db:"gas"` // median validation gas
	Last     time.Time `db:"last"`
}

// EntryPointStats lists the EntryPoints, busiest first.
func (db *DB) EntryPointStats(ctx context.Context) ([]EntryPoint, error) {
	rows, err := db.pool.Query(ctx, `
select b.entry_point as address, min(b.version) as version, count(*)::int as ops,
       count(*) filter (where o.outcome = 'success')::int as success,
       count(distinct o.sender)::int as accounts,
       coalesce(percentile_cont(0.5) within group (order by o.validation_gas)
                filter (where o.validation_gas > 0), 0)::float8 as gas,
       max(b.block_time) as last
from ops o join bundles b using (tx_hash) group by 1 order by ops desc, last desc limit 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[EntryPoint])
}

// RecentBlock is one of the latest blocks and how many user operations it holds.
type RecentBlock struct {
	Number int64     `db:"number"`
	Hash   string    `db:"hash"`
	Time   time.Time `db:"time"`
	Ops    int       `db:"ops"`
}

// Blocks returns the latest blocks, newest first.
func (db *DB) Blocks(ctx context.Context, limit int) ([]RecentBlock, error) {
	rows, err := db.pool.Query(ctx, `
select b.number, b.hash, b.time,
       (select count(*) from ops o join bundles u using (tx_hash) where u.block_number = b.number)::int as ops
from blocks b order by b.number desc limit $1`, limit)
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
		(select count(distinct entry_point) from bundles),
		coalesce((select max(time) from blocks), 'epoch')`).Scan(&s.Ops, &s.Accounts, &s.EntryPoints, &s.Time)
	return s, err
}

// Outcomes counts operations by outcome.
func (db *DB) Outcomes(ctx context.Context) (map[string]int, error) {
	rows, err := db.pool.Query(ctx, `select outcome, count(*)::int from ops group by 1`)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	var outcome string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&outcome, &n}, func() error {
		out[outcome] = n
		return nil
	})
	return out, err
}

// Day is the number of operations included on one UTC day.
type Day struct {
	Date    time.Time `db:"day"`
	Ops     int       `db:"ops"`
	Success int       `db:"success"`
}

// Daily returns the last n days, oldest first.
func (db *DB) Daily(ctx context.Context, n int) ([]Day, error) {
	rows, err := db.pool.Query(ctx, `
select d::date as day, count(o.tx_hash)::int as ops,
       count(o.tx_hash) filter (where o.outcome = 'success')::int as success
from generate_series((now() at time zone 'utc')::date - ($1::int - 1), (now() at time zone 'utc')::date, interval '1 day') d
left join bundles b on b.block_time >= d at time zone 'utc' and b.block_time < (d + interval '1 day') at time zone 'utc'
left join ops o using (tx_hash)
group by 1 order by 1`, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Day])
}

// Signature is what validation cost for operations with one signature size.
type Signature struct {
	Bytes    int     `db:"bytes"`
	Ops      int     `db:"ops"`
	Accounts int     `db:"accounts"`
	Gas      float64 `db:"gas"`   // median validation gas
	Share    float64 `db:"share"` // median share of the gas charged, percent
}

// Signatures returns validation cost by signature size, most expensive
// first, for sizes with at least min measured operations.
func (db *DB) Signatures(ctx context.Context, min int) ([]Signature, error) {
	rows, err := db.pool.Query(ctx, `
select signature_bytes as bytes, count(*)::int as ops, count(distinct sender)::int as accounts,
       percentile_cont(0.5) within group (order by validation_gas) as gas,
       coalesce(percentile_cont(0.5) within group (order by validation_gas::float8 / gas_used * 100)
                filter (where gas_used > 0), 0) as share
from ops where validation_gas > 0
group by 1 having count(*) >= $1 order by gas desc limit 100`, min)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Signature])
}

// Totals sums up the operations a filter matches.
type Totals struct {
	Ops       int       `db:"ops"`
	Success   int       `db:"success"`
	Accounts  int       `db:"accounts"`
	Fees      string    `db:"fees"`      // paid by the accounts themselves, in wei
	Sponsored string    `db:"sponsored"` // paid by paymasters, in wei
	Last      time.Time `db:"last"`
}

func (db *DB) Totals(ctx context.Context, f Filter) (Totals, error) {
	where, args := f.where()
	rows, err := db.pool.Query(ctx, `
select count(*)::int as ops, count(*) filter (where o.outcome = 'success')::int as success,
       count(distinct o.sender)::int as accounts,
       coalesce(sum(o.gas_cost) filter (where o.paymaster is null), 0)::text as fees,
       coalesce(sum(o.gas_cost) filter (where o.paymaster is not null), 0)::text as sponsored,
       coalesce(max(b.block_time), now()) as last
from ops o join bundles b using (tx_hash) `+where, args...)
	if err != nil {
		return Totals{}, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByName[Totals])
}
