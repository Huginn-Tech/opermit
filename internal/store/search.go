package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Starting returns what begins with a prefix, "0x" and hex digits: up to 20
// operations, by hash.
func (db *DB) Starting(ctx context.Context, prefix string) ([]Op, error) {
	return db.ops(ctx, noFields, `where (o.tx_hash, o.op_index) in (
		select tx_hash, op_index from ops where hash >= $1 and hash < $1 || 'g' order by hash, standard desc limit 20) order by o.hash, o.standard desc, b.block_number`, prefix)
}

// Named is an address or a transaction with its role in the index.
type Named struct{ Role, Hash string }

// StartingNames returns the bundle transactions, at most 5, and the first
// address in each role that begin with a prefix. Each is one step into an
// index, however many operations an address has.
func (db *DB) StartingNames(ctx context.Context, prefix string) ([]Named, error) {
	rows, err := db.pool.Query(ctx, `
(select 'transaction', tx_hash from bundles where tx_hash >= $1 and tx_hash < $1 || 'g' order by 2 limit 5)
union all select role, a from (values
	('entrypoint', (select min(entry_point) from bundles where entry_point >= $1 and entry_point < $1 || 'g')),
	('paymaster', (select min(paymaster) from ops where paymaster >= $1 and paymaster < $1 || 'g')),
	('bundler', (select min(bundler) from bundles where bundler >= $1 and bundler < $1 || 'g')),
	('factory', (select min(factory) from ops where factory >= $1 and factory < $1 || 'g')),
	('verifier', (select min(verifier) from ops where verifier >= $1 and verifier < $1 || 'g')),
	('account', (select min(sender) from ops where sender >= $1 and sender < $1 || 'g'))) r (role, a)
where a is not null`, prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Named])
}

// Term is a value that a filter takes, and how many operations have it.
type Term struct {
	Filter, Value string // size, reason or call
	Ops           int
}

// Terms lists the signature sizes, failure reasons and functions called, the
// most frequent first. Anybody can add one, so the list ends at 1,000.
func (db *DB) Terms(ctx context.Context) ([]Term, error) {
	rows, err := db.pool.Query(ctx, `
select 'size', signature_bytes::text, count(*)::int from ops group by 2
union all select 'reason', reason, count(*)::int from ops where reason is not null group by 2
union all select 'call', call->>'selector', count(*)::int from ops where call->>'selector' is not null group by 2
order by 3 desc, 1, 2 limit 1000`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Term])
}
