package store

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// AddressFigures sums up the operations of one address.
type AddressFigures struct {
	Accounts      int   // that sent them
	Included      int   // of these, with an included operation
	Created       int   // included operations that created their account
	ValidationGas int64 // median
	PaymasterGas  int64 // median, of the paymaster's validation

	// Charged to the accounts themselves and to paymasters, in wei.
	Fees, Sponsored      string
	FeeOps, SponsoredOps int

	Days []Outcomes // of the last Days, those with operations

	// Common is what the operations share, by its key: "entrypoint",
	// "bundler", "paymaster", "factory", "account", "target" for an address
	// other than the account that it calls, "self" for the account when it
	// calls itself, and "function": a selector, or in place of one "send",
	// "empty" (nothing sent), "batch" (without a main call) or "none". Values of
	// included operations come first, and a factory counts only in them: anybody
	// can name an address in an operation that reverts.
	Common map[string]Common
}

// Common are the values most operations have, at most 9 of them.
type Common struct {
	Top []Shared
	All int // how many values there are
}

type Shared struct {
	Value   string
	Version string // of an EntryPoint
	Ops     int
}

// Address reads the figures of the operations a filter matches.
func (db *DB) Address(ctx context.Context, f Filter) (AddressFigures, error) {
	v := AddressFigures{Common: map[string]Common{}}
	where, args := f.where()
	err := db.pool.QueryRow(ctx, `
select count(distinct o.sender), count(distinct o.sender) filter (where `+included+`),
       count(*) filter (where `+included+` and o.factory is not null), `+median+`,
       coalesce(round((percentile_cont(0.5) within group (order by nullif(o.paymaster_validation_gas, 0))
           filter (where `+included+`))::numeric), 0)::bigint,
       coalesce(sum(`+fee+`) filter (where `+byAccount+`), 0)::text, count(*) filter (where `+byAccount+`),
       coalesce(sum(`+fee+`) filter (where `+byPaymaster+`), 0)::text, count(*) filter (where `+byPaymaster+`)
from ops o join bundles b using (tx_hash) `+where, args...).Scan(
		&v.Accounts, &v.Included, &v.Created, &v.ValidationGas, &v.PaymasterGas,
		&v.Fees, &v.FeeOps, &v.Sponsored, &v.SponsoredOps)
	if err != nil {
		return v, err
	}

	rows, err := db.pool.Query(ctx, `
select key, value, version, ops::int, total::int from (
	select key, value, min(version) version, count(*) ops, count(*) over (partition by key) total,
	       row_number() over (partition by key order by count(*) filter (where included) desc, count(*) desc, max(block) desc, value) place
	from (
		select b.block_number block, `+included+` included, case key when 'entrypoint' then b.version else '' end version, key, value
		from ops o join bundles b using (tx_hash) cross join lateral (
			values ('entrypoint', b.entry_point), ('bundler', b.bundler), ('paymaster', o.paymaster),
			       ('factory', case when `+included+` then o.factory end), ('account', o.sender),
			       ('self', case when o.call->>'kind' = 'own' or o.call->'to' ? o.sender then o.sender end),
			       ('function', case when o.call->>'kind' = 'send' and o.call->>'value' = '0' then 'empty'
			                    else coalesce(o.call->>'selector', o.call->>'kind') end)
			union all
			select 'target', t from jsonb_array_elements_text(o.call->'to') t where t <> o.sender
		) c (key, value) `+where+` and value is not null
	) x group by key, value
) x where place <= 9 order by key, place`, args...)
	if err != nil {
		return v, err
	}
	var key string
	var s Shared
	var all int
	_, err = pgx.ForEachRow(rows, []any{&key, &s.Value, &s.Version, &s.Ops, &all}, func() error {
		v.Common[key] = Common{append(v.Common[key].Top, s), all}
		return nil
	})
	if err != nil {
		return v, err
	}

	rows, err = db.pool.Query(ctx, `
select (b.block_time at time zone 'utc')::date, count(*)::int,
       count(*) filter (where o.outcome = 'failed')::int, count(*) filter (where o.outcome = 'reverted')::int
from ops o join bundles b using (tx_hash) `+where+` and b.block_time >= $`+strconv.Itoa(len(args)+1)+`
group by 1 order by 1`, append(args, db.firstDay())...)
	if err != nil {
		return v, err
	}
	v.Days, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Outcomes])
	return v, err
}

// The events of contracts/src/MLDSA44Account.sol.
const (
	evReplaced  = "0xed47aea8cff9a888c64c171e7c2a53ceaefad293b4b025bf280c4cc8e7181ddb" // SignerReplaced
	evStarted   = "0xca8726ebd59db9ac35faf9b663d77e93e4cbe299a77448ad7c353d5844b1da0b" // RecoveryStarted
	evCancelled = "0x915d67395c872643c398c551d0d2ed701f9936405d339650cda51ecd8c62eca4" // RecoveryCancelled
)

// KeyEvent is a change of who signs for an account.
type KeyEvent struct {
	Op       Op     // with what a line about it shows
	Event    string // "replaced", or "started" or "cancelled" for a recovery
	Verifier string // of the new key, if there is one
}

// KeyEvents returns the latest changes that an account has logged, and how many
// there are. The call alone proves none: an operation can succeed although a
// call it made did not.
func (db *DB) KeyEvents(ctx context.Context, account string, limit int) (all []KeyEvent, total int, err error) {
	rows, err := db.pool.Query(ctx, `
select o.tx_hash, o.op_index, coalesce(o.hash, ''), o.sender, b.block_number, b.block_time,
       case l->'topics'->>0 when $2 then 'replaced' when $3 then 'started' else 'cancelled' end,
       substr(l->>'data', case l->'topics'->>0 when $3 then 91 else 27 end, 40), count(*) over ()
from ops o join bundles b using (tx_hash), jsonb_array_elements(b.receipt->'logs') with ordinality x(l, n)
where ((case when `+included+` then o.call->'to' end) ? $1 or o.sender = $1 and o.call->>'kind' = 'own')
	and n > o.log_start and n <= o.log_end and lower(l->>'address') = $1 and l->'topics'->>0 in ($2, $3, $4)
`+newest+`, n desc limit $5`, account, evReplaced, evStarted, evCancelled, limit)
	if err != nil {
		return nil, 0, err
	}
	all, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (KeyEvent, error) {
		var e KeyEvent
		var verifier string
		err := row.Scan(&e.Op.TxHash, &e.Op.Index, &e.Op.Hash, &e.Op.Sender, &e.Op.Block, &e.Op.Time, &e.Event, &verifier, &total)
		if len(verifier) == 40 {
			e.Verifier = "0x" + verifier
		}
		return e, err
	})
	return all, total, err
}
