package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/jackc/pgx/v5"
)

// Filter narrows the operations a query reads. An empty field matches
// everything; the others hold a value that has the right form.
type Filter struct {
	Sender, EntryPoint, Paymaster, Bundler, Factory string // addresses

	Target         string // address the operation calls, alone or in a batch
	Call           string // selector of the function called
	ValidationCall string // address called during validation
	Outcome        string // or Included
	Payer          string // PaidByAccount and so on
	Reason         string // the exact message, or None for a failure without one
	Size           string // bytes of the signature
	Verifier       string // address, or None
	Scheme         string // or AnyScheme
	Day            string // UTC, as 2006-01-02
	Block          string
	Before         string // cursor of the last operation already shown
}

// Values of a filter that stand for more than one value of the column, beside
// Included.
const (
	None      = "none"
	AnyScheme = "any"
)

// Conditions on "ops o join bundles b", the same in every query.
const (
	included    = `o.outcome in ('success', 'failed')`
	charged     = included + ` and o.gas_used > 0`
	byAccount   = charged + ` and o.paymaster is null and o.gas_cost > 0`
	byPaymaster = charged + ` and o.paymaster is not null`
	notCharged  = `(o.outcome = 'reverted' or ` + charged + ` and o.paymaster is null and coalesce(o.gas_cost, 0) = 0)`
	unknown     = `o.outcome <> 'reverted' and (` + charged + `) is not true`
)

// where has a condition for each field that is set, and none for the others:
// a condition that also allows an empty parameter can keep PostgreSQL from
// using the index.
func (f Filter) where() (string, []any) {
	where, args := "where true", []any{}
	add := func(condition string, value ...any) { // the value belongs at its end
		where += " and " + condition
		if len(value) > 0 {
			args = append(args, value[0])
			where += " $" + strconv.Itoa(len(args))
		}
	}
	for _, c := range []struct{ value, condition string }{
		{f.Sender, "o.sender ="},
		{f.EntryPoint, "b.entry_point ="},
		{f.Paymaster, "o.paymaster ="},
		{f.Bundler, "b.bundler ="},
		{f.Factory, "o.factory ="},
		{f.Target, "o.call->'to' ?"},
		{f.Call, "o.call->>'selector' ="},
	} {
		if c.value != "" {
			add(c.condition, c.value)
		}
	}
	if f.ValidationCall != "" {
		add("o.validation_calls @>", []map[string]string{{"to": f.ValidationCall}})
	}
	switch f.Outcome {
	case "":
	case Included:
		add(included)
	default:
		add("o.outcome =", f.Outcome)
	}
	switch f.Payer {
	case PaidByAccount:
		add(byAccount)
	case PaidByPaymaster:
		add(byPaymaster)
	case NotCharged:
		add(notCharged)
	case PayerUnknown:
		add(unknown)
	}
	switch f.Reason {
	case "":
	case None:
		add("o.outcome in ('failed', 'reverted') and o.reason is null")
	default:
		add("o.reason =", f.Reason)
	}
	switch f.Verifier {
	case "":
	case None:
		add("o.verifier is null")
	default:
		add("o.verifier =", f.Verifier)
	}
	switch f.Scheme {
	case "":
	case AnyScheme:
		add("o.scheme is not null")
	default:
		add("o.scheme =", f.Scheme)
	}
	if n, err := strconv.ParseInt(f.Size, 10, 32); err == nil {
		add("o.signature_bytes =", n)
	}
	if n, err := strconv.ParseInt(f.Block, 10, 64); err == nil {
		add("b.block_number =", n)
	}
	if day, err := time.Parse(time.DateOnly, f.Day); err == nil {
		add("b.block_time >=", day)
		add("b.block_time <", day.AddDate(0, 0, 1))
	}
	if c := strings.Split(f.Before, "."); len(c) == 3 {
		block, err1 := strconv.ParseInt(c[0], 10, 64)
		index, err2 := strconv.ParseInt(c[2], 10, 32)
		if err1 == nil && err2 == nil {
			// The first condition lets the scan begin at the cursor's block.
			n := len(args) + 1
			// A bundle that is gone from the block since, after a reorg, is taken
			// as the last of it, so that nothing of the block is left out.
			where += fmt.Sprintf(` and b.block_number <= $%d and (b.block_number, b.tx_index, o.tx_hash, o.op_index)
				< ($%d, coalesce((select tx_index from bundles where tx_hash = $%d and block_number = $%d), 2147483647), $%d, $%d)`, n, n, n+1, n, n+1, n+2)
			args = append(args, block, c[1], int32(index))
		}
	}
	return where, args
}

// Cursor marks this operation's place in a list.
func (o Op) Cursor() string {
	return fmt.Sprintf("%d.%s.%d", o.Block, o.TxHash, o.Index)
}

// The order of every list, newest first, and the other way round. It is that of
// the chain; the hash is for bundles whose place is not known.
const (
	newest = ` order by b.block_number desc, b.tx_index desc, o.tx_hash desc, o.op_index desc`
	oldest = ` order by b.block_number, b.tx_index, o.tx_hash, o.op_index`
)

// List returns operations, newest first, without their fields.
func (db *DB) List(ctx context.Context, f Filter, limit int) ([]Op, error) {
	where, args := f.where()
	args = append(args, limit)
	return opsFrom(ctx, db.of(f), noFields, fmt.Sprintf("%s"+newest+" limit $%d", where, len(args)), args...)
}

// Marks returns the operations a filter matches from a point in time on, newest
// first, with no more than a chart shows of each.
func (db *DB) Marks(ctx context.Context, f Filter, since time.Time, limit int) ([]Op, error) {
	where, args := f.where()
	rows, err := db.of(f).Query(ctx, fmt.Sprintf(`
select o.tx_hash, o.op_index, coalesce(o.hash, ''), b.block_number, b.block_time, o.outcome, coalesce(o.reason, ''),
       o.signature_bytes, coalesce(o.validation_gas, 0)
from ops o join bundles b using (tx_hash) %s and b.block_time >= $%d`+newest+` limit $%d`, where, len(args)+1, len(args)+2), append(args, since, limit)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Op, error) {
		var o Op
		err := row.Scan(&o.TxHash, &o.Index, &o.Hash, &o.Block, &o.Time, &o.Outcome, &o.Reason, &o.SignatureBytes, &o.ValidationGas)
		return o, err
	})
}

// First returns the oldest operation a filter matches, or nil.
func (db *DB) First(ctx context.Context, f Filter) (*Op, error) {
	where, args := f.where()
	return first(opsFrom(ctx, db.of(f), noFields, where+oldest+` limit 1`, args...))
}

func first(ops []Op, err error) (*Op, error) {
	if err != nil || len(ops) == 0 {
		return nil, err
	}
	return &ops[0], nil
}

// Counts are the operations a filter matches, by outcome.
type Counts struct{ Success, Failed, Reverted, NotExecuted int }

// countOutcomes selects the fields of Counts.
const countOutcomes = `count(*) filter (where o.outcome = 'success')::int, count(*) filter (where o.outcome = 'failed')::int,
       count(*) filter (where o.outcome = 'reverted')::int, count(*) filter (where o.outcome = 'not_executed')::int`

// Of returns the number with one outcome: any the filter takes, or "" for all.
func (c Counts) Of(outcome string) int {
	switch outcome {
	case aa.Success:
		return c.Success
	case aa.Failed:
		return c.Failed
	case aa.Reverted:
		return c.Reverted
	case aa.NotExecuted:
		return c.NotExecuted
	case Included:
		return c.Success + c.Failed
	}
	return c.Success + c.Failed + c.Reverted + c.NotExecuted
}

// Count counts what a filter matches with any outcome, so that a list can show
// how many there are of each.
func (db *DB) Count(ctx context.Context, f Filter) (Counts, error) {
	f.Outcome = ""
	where, args := f.where()
	rows, err := db.of(f).Query(ctx, `select `+countOutcomes+` from ops o join bundles b using (tx_hash) `+where, args...)
	if err != nil {
		return Counts{}, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByPos[Counts])
}
