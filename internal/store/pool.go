package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Huginn-Tech/cupel/internal/eth"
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
	Received   time.Time
	State      string
	Reason     string          // why it failed or was dropped
	UserOp     json.RawMessage // as eth_sendUserOperation takes it; LivePool leaves it out
}

func (db *DB) poolOps(ctx context.Context, userop, where string, args ...any) ([]PoolOp, error) {
	rows, err := db.pool.Query(ctx, `
		select hash, sender, nonce::text, coalesce(factory, ''), coalesce(paymaster, ''), max_fee, tip,
		       valid_until, received, state, coalesce(reason, ''), `+userop+`
		from pool where `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PoolOp, error) {
		var o PoolOp
		err := row.Scan(&o.Hash, &o.Sender, &o.Nonce, &o.Factory, &o.Paymaster, &o.Max, &o.Tip,
			&o.ValidUntil, &o.Received, &o.State, &o.Reason, &o.UserOp)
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
		insert into pool (hash, sender, nonce, factory, paymaster, max_fee, tip, valid_until, received, state, userop)
		values ($1, $2, ($3::text)::numeric, $4, $5, $6, $7, $8, $9, 'pending', $10)`,
		o.Hash, o.Sender, o.Nonce, null(o.Factory), null(o.Paymaster), int64(o.Max), int64(o.Tip),
		int64(o.ValidUntil), o.Received, []byte(o.UserOp)); err != nil {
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

// PrunePool deletes operations that were finished three days ago, and losses
// of that age.
func (db *DB) PrunePool(ctx context.Context) error {
	_, err := db.pool.Exec(ctx, `
		delete from pool where state not in ('pending', 'sent') and updated < now() - interval '3 days'`)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `delete from losses where time < now() - interval '3 days'`)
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
// bundle within a day bans a sender. It takes three to ban a factory or a
// paymaster, which many senders share and one of them can make fail.
func (db *DB) Banned(ctx context.Context, sender, factory, paymaster string) (string, error) {
	var banned string
	err := db.pool.QueryRow(ctx, `
		select blamed from losses
		where blamed in ($1, $2, $3) and time > now() - interval '1 day'
		group by blamed having blamed = $1 or count(*) >= 3 limit 1`,
		sender, factory, paymaster).Scan(&banned)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return banned, err
}

// KnownGas returns the most gas validateUserOp used in an included operation
// of the sender. For a sender without any it looks at operations with the same
// factory and signature size. It returns 0 when there are none either.
func (db *DB) KnownGas(ctx context.Context, entryPoint, sender, factory string, signatureBytes int) (uint64, error) {
	var gas uint64
	err := db.pool.QueryRow(ctx, `
		with included as (
			select o.sender, o.factory, o.signature_bytes, o.validation_gas
			from ops o join bundles b using (tx_hash)
			where b.entry_point = $1 and o.outcome in ('success', 'failed') and (o.sender = $2 or o.factory = $3))
		select coalesce(
			(select max(validation_gas) from included where sender = $2),
			(select max(validation_gas) from included where factory = $3 and signature_bytes = $4),
			0)`, entryPoint, sender, factory, signatureBytes).Scan(&gas)
	return gas, err
}
