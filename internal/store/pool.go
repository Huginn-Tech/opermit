package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/jackc/pgx/v5"
)

// States of an operation in the pool.
const (
	Pending  = "pending"
	Sent     = "sent" // in the wallet's outstanding transaction
	Included = "included"
	Failed   = "failed" // its bundle reverted
	Dropped  = "dropped"
)

// PoolOp is an operation the bundler accepted.
type PoolOp struct {
	Hash      string
	Sender    string
	Nonce     string // decimal
	Factory   string // empty without one
	Paymaster string // empty without one
	eth.Fees
	ValidUntil uint64 // unix time; 0 means no limit
	Prefund    uint64 // the most it can cost its sender or paymaster, in wei
	Received   time.Time
	Updated    time.Time // of the state
	State      string
	Reason     string          // why it failed or was dropped
	UserOp     json.RawMessage // as eth_sendUserOperation takes it; LivePool leaves it out
}

func (db *DB) poolOps(ctx context.Context, userop, where string, args ...any) ([]PoolOp, error) {
	rows, err := db.site.Query(ctx, `
		select hash, sender, nonce::text, coalesce(factory, ''), coalesce(paymaster, ''), max_fee, tip,
		       valid_until, received, updated, state, prefund, coalesce(reason, ''), `+userop+`
		from pool where `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PoolOp, error) {
		var o PoolOp
		err := row.Scan(&o.Hash, &o.Sender, &o.Nonce, &o.Factory, &o.Paymaster, &o.Max, &o.Tip,
			&o.ValidUntil, &o.Received, &o.Updated, &o.State, &o.Prefund, &o.Reason, &o.UserOp)
		return o, err
	})
}

// LivePool returns the pending and sent operations, oldest first.
func (db *DB) LivePool(ctx context.Context) ([]PoolOp, error) {
	return db.poolOps(ctx, `'null'::jsonb`, `state in ('pending', 'sent') order by received`)
}

// PoolOp returns nil for an operation the bundler never accepted.
func (db *DB) PoolOp(ctx context.Context, hash string) (*PoolOp, error) {
	ops, err := db.poolOps(ctx, "userop", "hash = $1", hash)
	if err != nil || len(ops) == 0 {
		return nil, err
	}
	return &ops[0], nil
}

// AddPoolOp stores a pending operation, in place of the pending one with the
// hash replaces unless that is empty.
func (db *DB) AddPoolOp(ctx context.Context, o PoolOp, replaces string) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if replaces != "" {
		if _, err := tx.Exec(ctx, `update pool set state = 'dropped', reason = 'replaced by ' || $2::text,
			updated = now(), userop = 'null'
			where hash = $1 and state = 'pending'`, replaces, o.Hash); err != nil {
			return err
		}
	}
	// The same operation may come back after it was dropped.
	if _, err := tx.Exec(ctx, `delete from pool where hash = $1 and state not in ('pending', 'sent')`, o.Hash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into pool (hash, sender, nonce, factory, paymaster, max_fee, tip, valid_until, received, state, userop, prefund)
		values ($1, $2, ($3::text)::numeric, $4, $5, $6, $7, $8, $9, 'pending', $10, $11)`,
		o.Hash, o.Sender, o.Nonce, null(o.Factory), null(o.Paymaster), int64(o.Max), int64(o.Tip),
		int64(o.ValidUntil), o.Received, []byte(o.UserOp), int64(o.Prefund)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MovePoolOp changes the state of an operation and reports whether it was in
// the state from. One that failed or was dropped is not read again, so its
// fields are removed.
func (db *DB) MovePoolOp(ctx context.Context, hash, from, to, reason string) (bool, error) {
	tag, err := db.pool.Exec(ctx, `
		update pool set state = $3, reason = $4, updated = now(),
			userop = case when $3 in ('failed', 'dropped') then 'null' else userop end
		where hash = $1 and state = $2`, hash, from, to, null(reason))
	return tag.RowsAffected() == 1, err
}

// Service is what the bundler did in the last day.
type Service struct {
	Ops    int // accepted and included
	Median int // seconds from one to the other
}

// Shows says whether there are enough operations for a median.
func (s Service) Shows() bool { return s.Ops >= 10 }

func (db *DB) Service(ctx context.Context, entryPoint string) (s Service, err error) {
	err = db.pool.QueryRow(ctx, `
		select count(*), coalesce(round(percentile_cont(0.5) within group (order by extract(epoch from b.block_time - p.received)))::int, 0)
		from pool p join ops o on o.hash = p.hash join bundles b on b.tx_hash = o.tx_hash
		where p.received > now() - interval '1 day' and p.state = 'included' and `+included+` and b.entry_point = $1`, entryPoint).Scan(&s.Ops, &s.Median)
	return s, err
}

// PrunePool deletes operations that were finished three days ago, losses of that
// age and approvals that ended.
func (db *DB) PrunePool(ctx context.Context) error {
	_, err := db.pool.Exec(ctx, `
		delete from pool where state not in ('pending', 'sent') and updated < now() - interval '3 days'`)
	if err != nil {
		return err
	}
	if _, err = db.pool.Exec(ctx, `delete from losses where time < now() - interval '3 days'`); err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `delete from approvals where ends < now()`)
	return err
}

// ClearPool forgets every operation, approval, loss and ban.
func (db *DB) ClearPool(ctx context.Context) error {
	_, err := db.pool.Exec(ctx, `truncate pool, losses, approvals`)
	return err
}

// AddLoss notes what a transaction cost the wallet and the address to blame,
// if any. A transaction counts once, however often it is noted.
func (db *DB) AddLoss(ctx context.Context, tx string, wei uint64, blamed string) error {
	_, err := db.pool.Exec(ctx, `
		insert into losses (tx_hash, wei, blamed) values ($1, $2, $3) on conflict do nothing`,
		tx, int64(wei), null(blamed))
	return err
}

// Lost returns what the wallet lost in the last day, in wei.
func (db *DB) Lost(ctx context.Context) (uint64, error) {
	var wei uint64
	err := db.pool.QueryRow(ctx, `
		select coalesce(sum(wei), 0)::bigint from losses where time > now() - interval '1 day'`).Scan(&wei)
	return wei, err
}

// Banned returns one of the addresses that is banned, or "". One reverted
// bundle within a day bans a sender. Many senders share a factory or a
// paymaster, and one of them can make it fail, so it takes three, and more than
// a tenth of its operations that were included that day.
func (db *DB) Banned(ctx context.Context, entryPoint, sender, factory, paymaster string) (string, error) {
	var banned string
	err := db.pool.QueryRow(ctx, `
		select blamed from losses
		where blamed in ($1, $2, $3) and time > now() - interval '1 day'
		group by blamed having blamed = $1 or count(*) >= 3 and count(*) * 10 > (
			select count(*) from ops o join bundles b using (tx_hash)
			where (o.factory = blamed or o.paymaster = blamed) and b.entry_point = $4
				and `+included+` and b.block_time > now() - interval '1 day')
		limit 1`,
		sender, factory, paymaster, entryPoint).Scan(&banned)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return banned, err
}

// Lock keeps a name for this process until ctx ends, and fails when another one
// has it.
func (db *DB) Lock(ctx context.Context, name string) error {
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, conn.Release)
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtextextended($1, 0))`, name).Scan(&held); err != nil {
		return err
	}
	if !held {
		return errors.New("another process uses " + name)
	}
	return nil
}

// SponsorSpent returns what a paymaster was charged in the last day, in wei.
func (db *DB) SponsorSpent(ctx context.Context, entryPoint, paymaster string) (uint64, error) {
	var wei uint64
	err := db.pool.QueryRow(ctx, `
		select least(coalesce(sum(o.gas_cost), 0), 9e18)::bigint
		from ops o join bundles b using (tx_hash)
		where o.paymaster = $2 and b.entry_point = $1 and `+included+`
			and b.block_time > now() - interval '1 day'`, entryPoint, paymaster).Scan(&wei)
	return wei, err
}

// SponsoredOps returns how many operations a paymaster paid for an account in
// the last day.
func (db *DB) SponsoredOps(ctx context.Context, entryPoint, paymaster, sender string) (int, error) {
	var ops int
	err := db.pool.QueryRow(ctx, `
		select count(*)
		from ops o join bundles b using (tx_hash)
		where o.sender = $3 and o.paymaster = $2 and b.entry_point = $1
			and b.block_time > now() - interval '1 day' and `+included, entryPoint, paymaster, sender).Scan(&ops)
	return ops, err
}

// Nonce is that of an operation, with its account.
type Nonce struct{ Sender, Nonce string }

// SponsoredNonces returns those of the operations a paymaster paid for in the
// last hour, which is longer than an approval holds.
func (db *DB) SponsoredNonces(ctx context.Context, entryPoint, paymaster string) ([]Nonce, error) {
	rows, err := db.pool.Query(ctx, `
		select o.sender, o.nonce::text
		from ops o join bundles b using (tx_hash)
		where o.paymaster = $2 and b.entry_point = $1 and `+included+`
			and b.block_time > now() - interval '1 hour'`, entryPoint, paymaster)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Nonce])
}

// AddApproval notes an approval of the sponsor before it is given out. A nonce
// is good for one operation, and an earlier approval of it that has not ended may
// be the one that is used, so the higher cost stays.
func (db *DB) AddApproval(ctx context.Context, of Nonce, cost uint64, ends time.Time) error {
	_, err := db.pool.Exec(ctx, `
		insert into approvals values ($1, ($2::text)::numeric, $3, $4)
		on conflict (sender, nonce) do update set ends = greatest(approvals.ends, excluded.ends),
			cost = greatest(excluded.cost, case when approvals.ends > now() then approvals.cost end)`,
		of.Sender, of.Nonce, int64(cost), ends)
	return err
}

// Approvals returns what each approval that has not ended can cost, in wei.
func (db *DB) Approvals(ctx context.Context) (map[Nonce]uint64, error) {
	rows, err := db.pool.Query(ctx, `select sender, nonce::text, cost from approvals where ends > now()`)
	if err != nil {
		return nil, err
	}
	open := map[Nonce]uint64{}
	var of Nonce
	var cost uint64
	_, err = pgx.ForEachRow(rows, []any{&of.Sender, &of.Nonce, &cost}, func() error {
		open[of] = cost
		return nil
	})
	return open, err
}

// KnownGas returns the gas validateUserOp is known to use in operations like
// this one, or 0. It looks for included operations with, in this order, the
// same sender and signature size, the same factory and size, the same size
// alone when that is above 200 bytes, and the same sender. Only the canonical
// EntryPoint counts, as on another one operations can cost nothing. For the size
// alone the others count too where a known verifier accepted the signature, and
// the larger of the two is returned: a wallet that moves to the canonical
// EntryPoint with a new factory may use more than the first there with its size.
//
// Except for the sender's own, one of these can be built to use more than it
// has to, so the most any used counts only up to twice the median of their
// senders. own is set when the sender signed one of this size before.
func (db *DB) KnownGas(ctx context.Context, entryPoint, sender, factory string, signatureBytes int) (gas uint64, own bool, err error) {
	err = db.pool.QueryRow(ctx, `
		with canonical as (
			select o.sender, o.factory, o.signature_bytes as size, o.validation_gas as gas
			from ops o join bundles b using (tx_hash)
			where b.entry_point = $1 and `+included+` and (o.sender = $2 or o.factory = $3)
		), made as (
			select max(gas) as gas from canonical where factory = $3 and size = $4 group by sender
		), alike as (
			select max(gas) as gas from (
				select o.sender, o.validation_gas as gas from ops o join bundles b using (tx_hash)
				where o.signature_bytes = $4 and $4 > 200 and b.entry_point = $1
					and `+included+` limit 5000) o
			group by sender
		), elsewhere as (
			select max(gas) as gas from (
				select o.sender, o.validation_gas as gas from ops o
				where o.signature_bytes = $4 and $4 > 200 and o.scheme is not null
					and `+included+` limit 5000) o
			group by sender
		), known as (
			select 1 as place, max(gas) as gas from canonical where sender = $2 and size = $4
			union all select 2, least(max(gas), 2 * percentile_disc(0.5) within group (order by gas)) from made
			union all select 3, greatest(
				(select least(max(gas), 2 * percentile_disc(0.5) within group (order by gas)) from alike),
				(select least(max(gas), 2 * percentile_disc(0.5) within group (order by gas)) from elsewhere))
			union all select 4, max(gas) from canonical where sender = $2
		)
		select gas, place = 1 from known where gas > 0 order by place limit 1`,
		entryPoint, sender, factory, signatureBytes).Scan(&gas, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return gas, own, err
}
