package store

import (
	"context"

	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/jackc/pgx/v5"
)

// SentTx is one transaction the bundler's wallet signed.
type SentTx struct {
	Hash  string
	Nonce uint64
	Raw   []byte // signed, as it is broadcast
	Input []byte
	Gas   uint64
	eth.Fees
	Ceiling eth.Fees // a replacement may not pass it; unused for a cancellation
	Cancel  bool     // an empty transfer to the wallet itself
}

// Sent returns the transactions signed with the sender's last nonce, oldest
// first: each one pays more than the one before.
func (db *DB) Sent(ctx context.Context, sender string) ([]SentTx, error) {
	rows, err := db.pool.Query(ctx, `
		select hash, nonce, raw, input, gas, max_fee, tip, ceiling_max, ceiling_tip, cancel
		from wallet_txs where sender = $1 order by max_fee`, sender)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SentTx, error) {
		var t SentTx
		err := row.Scan(&t.Hash, &t.Nonce, &t.Raw, &t.Input, &t.Gas, &t.Max, &t.Tip,
			&t.Ceiling.Max, &t.Ceiling.Tip, &t.Cancel)
		return t, err
	})
}

// SaveSent stores a transaction and removes those with another nonce. One with
// this nonce and another input is left from a save that reported an error, and
// was never broadcast.
func (db *DB) SaveSent(ctx context.Context, sender string, t SentTx) error {
	_, err := db.pool.Exec(ctx, `
		with settled as (delete from wallet_txs where sender = $1 and (nonce <> $2 or input <> $5))
		insert into wallet_txs values ($3, $1, $2, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (hash) do nothing`,
		sender, int64(t.Nonce), t.Hash, t.Raw, t.Input, int64(t.Gas), int64(t.Max), int64(t.Tip),
		int64(t.Ceiling.Max), int64(t.Ceiling.Tip), t.Cancel)
	return err
}

// DropSent removes a transaction the node refused.
func (db *DB) DropSent(ctx context.Context, hash string) error {
	_, err := db.pool.Exec(ctx, `delete from wallet_txs where hash = $1`, hash)
	return err
}
