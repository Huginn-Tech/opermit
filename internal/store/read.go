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
select o.tx_hash, o.op_index, coalesce(o.hash, '') hash, o.sender, o.nonce::text nonce,
       coalesce(o.paymaster, '') paymaster, coalesce(o.factory, '') factory,
       o.outcome, coalesce(o.reason, '') reason,
       coalesce(o.gas_cost, 0)::text gas_cost, coalesce(o.gas_used, 0)::bigint gas_used,
       coalesce(o.validation_gas, 0) validation_gas,
       coalesce(o.paymaster_validation_gas, 0) paymaster_validation_gas,
       o.validation_calls, o.signature_bytes, o.userop,
       coalesce(o.log_start, 0) log_start, coalesce(o.log_end, 0) log_end,
       b.block_number, b.block_hash, b.block_time, b.entry_point, b.version, b.bundler, b.beneficiary,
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

// Cursor marks this operation's place in a list.
func (o Op) Cursor() string {
	return fmt.Sprintf("%d.%s.%d", o.Block, o.TxHash, o.Index)
}

// Filter narrows a list. Empty fields match everything; Before is the
// cursor of the last operation already shown.
type Filter struct {
	Sender, EntryPoint, Outcome, Before string
}

// List returns operations, newest first.
func (db *DB) List(ctx context.Context, f Filter, limit int) ([]Op, error) {
	where := "where ($1 = '' or o.sender = $1) and ($2 = '' or o.outcome = $2) and ($4 = '' or b.entry_point = $4)"
	args := []any{f.Sender, f.Outcome, limit, f.EntryPoint}
	if c := strings.Split(f.Before, "."); len(c) == 3 {
		block, err1 := strconv.ParseInt(c[0], 10, 64)
		index, err2 := strconv.Atoi(c[2])
		if err1 == nil && err2 == nil {
			where += " and (b.block_number, o.tx_hash, o.op_index) < ($5, $6, $7)"
			args = append(args, block, c[1], index)
		}
	}
	return db.ops(ctx, where+" order by b.block_number desc, o.tx_hash desc, o.op_index desc limit $3", args...)
}

// Receipt returns the node's receipt of a bundle transaction.
func (db *DB) Receipt(ctx context.Context, tx string) (json.RawMessage, error) {
	var receipt json.RawMessage
	err := db.pool.QueryRow(ctx, `select receipt from bundles where tx_hash = $1`, tx).Scan(&receipt)
	return receipt, err
}

func (db *DB) EntryPoints(ctx context.Context) ([]string, error) {
	rows, err := db.pool.Query(ctx, `select entry_point from bundles group by 1 order by min(block_number)`)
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
from ops o join bundles b using (tx_hash) group by 1 order by ops desc, last desc`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[EntryPoint])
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
group by 1 having count(*) >= $1 order by gas desc`, min)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Signature])
}

// Totals sums up the operations of one sender or one EntryPoint.
type Totals struct {
	Ops      int       `db:"ops"`
	Success  int       `db:"success"`
	Accounts int       `db:"accounts"`
	Fees     string    `db:"fees"`
	Last     time.Time `db:"last"`
}

func (db *DB) Totals(ctx context.Context, f Filter) (Totals, error) {
	rows, err := db.pool.Query(ctx, `
select count(*)::int as ops, count(*) filter (where o.outcome = 'success')::int as success,
       count(distinct o.sender)::int as accounts, coalesce(sum(o.gas_cost), 0)::text as fees,
       coalesce(max(b.block_time), now()) as last
from ops o join bundles b using (tx_hash)
where ($1 = '' or o.sender = $1) and ($2 = '' or b.entry_point = $2)`, f.Sender, f.EntryPoint)
	if err != nil {
		return Totals{}, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByName[Totals])
}

// Usage is the traffic of the last days. The operator's own requests are
// left out of every figure except TeamRequests.
type Usage struct {
	Days       int        `json:"days"`
	Visitors   int        `json:"visitors"`   // distinct clients of the pages
	APIClients int        `json:"apiClients"` // distinct clients of the API
	Daily      []UsageDay `json:"daily"`
}

type UsageDay struct {
	Date         string `db:"date" json:"date"`
	Visitors     int    `db:"visitors" json:"visitors"`
	APIClients   int    `db:"api_clients" json:"apiClients"`
	Requests     int64  `db:"requests" json:"requests"`
	TeamRequests int64  `db:"team_requests" json:"teamRequests"`
}

func (db *DB) Usage(ctx context.Context, days int) (Usage, error) {
	u := Usage{Days: days}
	err := db.pool.QueryRow(ctx, `
select count(distinct client) filter (where not api), count(distinct client) filter (where api)
from usage where not team and day > current_date - $1::int`, days).Scan(&u.Visitors, &u.APIClients)
	if err != nil {
		return u, err
	}
	rows, err := db.pool.Query(ctx, `
select day::text as date,
       count(*) filter (where not api and not team)::int as visitors,
       count(*) filter (where api and not team)::int as api_clients,
       coalesce(sum(hits) filter (where not team), 0)::bigint as requests,
       coalesce(sum(hits) filter (where team), 0)::bigint as team_requests
from usage where day > current_date - $1::int group by day order by day desc`, days)
	if err != nil {
		return u, err
	}
	u.Daily, err = pgx.CollectRows(rows, pgx.RowToStructByName[UsageDay])
	return u, err
}
