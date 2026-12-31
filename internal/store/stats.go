package store

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/jackc/pgx/v5"
)

// TxGas is the most gas a transaction can use on the chain.
const TxGas = 16_777_216

// The queries of this file read many rows, so the web process keeps their
// results until another operation arrives.

// A contract can report any gas for an operation, and preVerificationGas can be
// any number for next to nothing. The figures count at most what a transaction
// can use, and leave an operation that was charged for less gas than its
// validation used out of the shares.
var (
	validationGas = atMost(`o.validation_gas`)
	gasUsed       = atMost(`o.gas_used`)

	// Sums over the operations charged: of the validation gas and of all gas.
	sumGas = `
       coalesce(sum(` + validationGas + `) filter (where ` + shared + `), 0)::float8,
       coalesce(sum(` + gasUsed + `) filter (where ` + shared + `), 0)::float8`

	shared = charged + ` and coalesce(o.validation_gas, 0) <= o.gas_used`
)

// fee is what an operation was charged, as its EntryPoint reports it. A contract
// can report any amount, so the sums count at most the gas of a transaction at
// the price of the bundle, or at 10 gwei: some bundles are sent for next to
// nothing and their operations pay more.
var fee = `least(o.gas_cost, ` + strconv.Itoa(TxGas) + ` * greatest(b.gas_price, 10000000000))`

// atMost caps a column at TxGas. One that is null stays null, which least would
// turn into the cap.
func atMost(column string) string {
	most := strconv.Itoa(TxGas)
	return `case when ` + column + ` > ` + most + ` then ` + most + ` else ` + column + ` end`
}

// medianOf is the median of an amount of gas over the included operations of a
// group. One that was not measured is null, which percentile_cont leaves out.
func medianOf(gas string) string {
	return `coalesce(round((percentile_cont(0.5) within group (order by ` + gas + `) filter (where ` + included + `))::numeric), 0)::bigint`
}

var median = medianOf(validationGas)

// ecdsa is true when a precompile for ECDSA checked a signature. The column is
// null when the validation made no calls.
const ecdsa = `coalesce(o.validation_calls @? '$[*] ? (@.name == "ecrecover" || @.name == "p256verify")', false)`

// Days is how many days the figures look back, today included.
const Days = 14

// firstDay is the start of the first of them.
func (db *DB) firstDay() time.Time {
	return db.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-Days)
}

// dayIndex is the place of a day in a list that begins with firstDay. A day in
// the future has none.
func (db *DB) dayIndex(day time.Time) (int, bool) {
	i := int(day.Sub(db.firstDay()) / (24 * time.Hour))
	return i, i >= 0 && i < Days
}

// DayFigures is one UTC day of the index.
type DayFigures struct {
	Date                        time.Time
	Ops, Sponsored, PostQuantum int
	Accounts                    int `db:"-"` // that sent their first operation
}

// Overview has the figures of the whole index.
type Overview struct {
	Ops, OpsToday           int // today is the last 24 hours
	Accounts, AccountsToday int
	Blocks                  int // that hold operations

	PostQuantum int // operations with an accepted signature of a known scheme

	// Operations by fee payer.
	ByAccount, ByPaymaster, NotCharged, Unknown int

	ValidationGas, GasUsed float64      // of the operations charged, see sumGas
	Days                   []DayFigures // the last 14, oldest first
}

// Share returns a part in percent.
func Share(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return part / whole * 100
}

func (db *DB) Overview(ctx context.Context) (Overview, error) {
	v := Overview{Days: make([]DayFigures, Days)}
	err := db.site.QueryRow(ctx, `
select count(*), count(*) filter (where b.block_time > $1),
       count(distinct o.sender) filter (where `+included+`), count(distinct o.sender) filter (where `+included+` and b.block_time > $1),
       count(distinct b.block_number),
       count(*) filter (where `+byAccount+`), count(*) filter (where `+byPaymaster+`),
       count(*) filter (where `+notCharged+`), count(*) filter (where `+unknown+`), count(o.scheme),`+sumGas+`
from ops o join bundles b using (tx_hash)`, db.now().Add(-24*time.Hour)).Scan(
		&v.Ops, &v.OpsToday, &v.Accounts, &v.AccountsToday, &v.Blocks,
		&v.ByAccount, &v.ByPaymaster, &v.NotCharged, &v.Unknown, &v.PostQuantum, &v.ValidationGas, &v.GasUsed)
	if err != nil {
		return v, err
	}
	for i := range v.Days {
		v.Days[i].Date = db.firstDay().AddDate(0, 0, i)
	}
	rows, err := db.site.Query(ctx, `
select (b.block_time at time zone 'utc')::date, count(*)::int,
       count(*) filter (where `+byPaymaster+`)::int, count(o.scheme)::int
from ops o join bundles b using (tx_hash) where b.block_time >= $1 group by 1`, db.firstDay())
	if err != nil {
		return v, err
	}
	days, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DayFigures])
	if err != nil {
		return v, err
	}
	for _, d := range days {
		if i, ok := db.dayIndex(d.Date); ok {
			v.Days[i] = d
		}
	}
	rows, err = db.site.Query(ctx, `
select first, count(*)::int from (
	select (min(b.block_time) at time zone 'utc')::date first from ops o join bundles b using (tx_hash) where `+included+` group by o.sender
) a where first >= $1 group by 1`, db.firstDay())
	if err != nil {
		return v, err
	}
	var first time.Time
	var n int
	_, err = pgx.ForEachRow(rows, []any{&first, &n}, func() error {
		if i, ok := db.dayIndex(first); ok {
			v.Days[i].Accounts = n
		}
		return nil
	})
	return v, err
}

// Cost is what validation cost for a group of included operations.
type Cost struct {
	Verifier          string // empty when none or several checked the signatures
	Scheme            string // when it accepted all of them
	OwnCode           bool   // the accounts' own code checked all of them
	ECDSA             bool   // none has a scheme, and a precompile for ECDSA checked each
	Ops, Accounts     int
	Low, Median, High int64
	Gas               float64 // sum of the validation gas
	Share             float64 // of the sum over all sizes, percent
	Precompiles       []Precompile
	Latest            Op

	// Medians of the gas used inside the verifier contract, with all that it
	// calls, and outside of it. 0 when some of the group called none, unless
	// it was the accounts' own code.
	InVerifier, InAccount int64
}

// Precompile is one that a validation called, with the lowest and highest
// number of calls in one operation.
type Precompile struct {
	Name        string
	Least, Most int
}

// Size is the cost of one signature size. Its parts are by verifier: a single
// one when the same contract, or none, checked all signatures.
type Size struct {
	Bytes int
	Cost
	Parts []Cost
}

// Sizes returns what validation cost the included operations that a filter
// matches, by signature size and highest median first. Anybody can add sizes,
// so only the 100 most used are in it.
func (db *DB) Sizes(ctx context.Context, f Filter) ([]Size, error) {
	where, args := f.where()
	where += " and " + included
	rows, err := db.of(f).Query(ctx, `
with g as (
	select grouping(o.verifier) = 1 whole, o.signature_bytes bytes, o.verifier,
	       case when count(o.scheme) = count(*) and min(o.scheme) = max(o.scheme) then min(o.scheme) end scheme,
	       coalesce(bool_and(o.scheme is null and `+ecdsa+`), false) ecdsa,
	       count(*) ops, count(distinct o.sender) accounts, `+median+` median,
	       count(v.gas) = count(*) checked, `+medianOf(`v.gas`)+` inside, `+medianOf(validationGas+` - v.gas`)+` outside,
	       coalesce(sum(`+validationGas+`), 0)::float8 gas, max(b.block_number) latest,
	       coalesce(min(o.validation_gas), 0) low, coalesce(max(o.validation_gas), 0) high
	from ops o join bundles b using (tx_hash), lateral (
		select case when s.gas > `+validationGas+` then `+validationGas+` else s.gas end gas
		from (select sum((c->>'gas')::bigint) gas from jsonb_array_elements(o.validation_calls) c where c->>'to' = o.verifier) s
	) v `+where+`
	group by grouping sets ((o.signature_bytes), (o.signature_bytes, o.verifier))
), sized as (
	select *, max(ops) over (partition by bytes) used, sum(gas) filter (where whole) over () total from g
), ranked as (
	select *, dense_rank() over (order by used desc, bytes) place from sized
)
select bytes, whole, coalesce(verifier, ''), coalesce(scheme, ''), ecdsa, ops::int, accounts::int, median,
       case when checked then inside else 0 end, case when checked then outside else 0 end,
       gas, coalesce(100 * gas / nullif(total, 0), 0)::float8, low, high, latest
from ranked where place <= 100 order by place, whole desc`, args...)
	if err != nil {
		return nil, err
	}
	var sizes []Size
	at := map[int]int{} // place of a size in sizes
	var blocks []int64  // that hold the latest operations
	var block int64
	var bytes int
	var whole bool
	var c Cost
	_, err = pgx.ForEachRow(rows, []any{&bytes, &whole, &c.Verifier, &c.Scheme, &c.ECDSA, &c.Ops, &c.Accounts, &c.Median,
		&c.InVerifier, &c.InAccount, &c.Gas, &c.Share, &c.Low, &c.High, &block}, func() error {
		blocks = append(blocks, block)
		if whole {
			at[bytes] = len(sizes)
			sizes = append(sizes, Size{Bytes: bytes, Cost: c})
		} else {
			s := &sizes[at[bytes]]
			s.Parts = append(s.Parts, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// each visits every group that an operation belongs to.
	each := func(bytes int, verifier string, visit func(*Cost)) {
		if i, ok := at[bytes]; ok {
			visit(&sizes[i].Cost)
			for j := range sizes[i].Parts {
				if p := &sizes[i].Parts[j]; p.Verifier == verifier {
					visit(p)
				}
			}
		}
	}
	ops, err := opsFrom(ctx, db.of(f), noFields, where+` and b.block_number = any($`+strconv.Itoa(len(args)+1)+`)`+newest, append(args, blocks)...)
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		each(o.SignatureBytes, o.Verifier, func(c *Cost) { // the newest comes first
			if c.Latest.TxHash == "" {
				c.Latest, c.OwnCode = o, o.OwnCode()
			}
		})
	}

	// What the validations called: the precompiles, and whether any other code
	// than the account's.
	rows, err = db.of(f).Query(ctx, `
select o.signature_bytes, coalesce(o.verifier, ''), coalesce(c->>'name', ''), min((c->>'count')::int), max((c->>'count')::int),
       bool_or(not c ? 'name' and c->>'to' not in (b.entry_point, o.sender, '`+delegate+`'))
from ops o join bundles b using (tx_hash), jsonb_array_elements(o.validation_calls) c `+where+`
group by 1, 2, 3 order by 1, 2, 3`, args...)
	if err != nil {
		return nil, err
	}
	var verifier string
	var p Precompile
	var foreign bool
	_, err = pgx.ForEachRow(rows, []any{&bytes, &verifier, &p.Name, &p.Least, &p.Most, &foreign}, func() error {
		each(bytes, verifier, func(c *Cost) {
			c.OwnCode = c.OwnCode && !foreign && verifier == ""
			if p.Name != "" {
				c.add(p)
			}
		})
		return nil
	})

	for i := range sizes {
		s := &sizes[i]
		if len(s.Parts) == 1 {
			s.Verifier = s.Parts[0].Verifier
		}
		slices.SortFunc(s.Parts, dearest)
		s.settle()
		for j := range s.Parts {
			s.Parts[j].settle()
		}
	}
	slices.SortFunc(sizes, func(x, y Size) int { return cmp.Or(dearest(x.Cost, y.Cost), x.Bytes-y.Bytes) })
	// Sizes of one verifier that cost the same within 1% stand by their
	// number of operations.
	for i, j := 0, 0; i < len(sizes); i = j {
		first := sizes[i]
		for j = i + 1; j < len(sizes) && first.Verifier != "" && sizes[j].Verifier == first.Verifier &&
			math.Abs(float64(first.Median)/float64(sizes[j].Median)-1) < 0.01; j++ {
		}
		slices.SortStableFunc(sizes[i:j], func(x, y Size) int { return y.Ops - x.Ops })
	}
	return sizes, err
}

func dearest(x, y Cost) int {
	return cmp.Or(cmp.Compare(y.Median, x.Median), y.Ops-x.Ops, cmp.Compare(x.Verifier, y.Verifier))
}

// settle counts all gas as the account's when its own code checked the signature.
func (c *Cost) settle() {
	if c.OwnCode {
		c.InAccount = c.Median
	}
}

// add widens the range of a precompile.
func (c *Cost) add(p Precompile) {
	for i := range c.Precompiles {
		if x := &c.Precompiles[i]; x.Name == p.Name {
			x.Least, x.Most = min(x.Least, p.Least), max(x.Most, p.Most)
			return
		}
	}
	c.Precompiles = append(c.Precompiles, p)
}

// Totals sums up the included operations over all signature sizes.
type Totals struct {
	Accounts int
	Sizes    int   // how many there are
	Median   int64 // validation gas
}

func (db *DB) Totals(ctx context.Context) (Totals, error) {
	var t Totals
	err := db.site.QueryRow(ctx, `
select count(distinct o.sender), count(distinct o.signature_bytes), `+median+`
from ops o where `+included).Scan(&t.Accounts, &t.Sizes, &t.Median)
	return t, err
}

// Scheme sums up the included operations whose signature it accepted.
type Scheme struct {
	Name          string // empty for the sum of all schemes
	Ops, Accounts int
	Median        int64
	Gas           float64
	Share         float64 // of the sum over all operations, percent
	Low, High     int     // signature bytes
}

// Schemes returns the sum of all schemes, and then each, most used first.
func (db *DB) Schemes(ctx context.Context) ([]Scheme, error) {
	rows, err := db.site.Query(ctx, `
select coalesce(o.scheme, ''), count(*)::int, count(distinct o.sender)::int, `+median+`, coalesce(sum(`+validationGas+`), 0)::float8,
       coalesce(100 * sum(`+validationGas+`) / nullif((select sum(`+validationGas+`) from ops o where `+included+`), 0), 0)::float8,
       coalesce(min(o.signature_bytes), 0), coalesce(max(o.signature_bytes), 0)
from ops o where o.scheme is not null and `+included+`
group by grouping sets ((), (o.scheme)) order by grouping(o.scheme) desc, 2 desc, 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Scheme])
}

// roles are those an address is ranked in, with the column that names it.
var roles = map[string]string{
	"account": "o.sender", "paymaster": "o.paymaster", "bundler": "b.bundler", "entrypoint": "b.entry_point", "factory": "o.factory",
}

// Party is an address in one role, with the operations that name it.
type Party struct {
	Address     string
	Ops         int
	Accounts    int
	Created     int      // accounts created by these operations
	EntryPoints []string // at most 8
	Bundlers    int
	Fees        string // charged to the account, or else to paymasters, in wei; empty when nothing was
	Median      int64  // validation gas
	Version     string // of the EntryPoint
	First, Last time.Time
	Days        [Days]int // operations a day, oldest first

	// For accounts: the latest included operation, and the signature sizes of
	// all included ones, at most 8.
	Latest Op
	Sizes  []int
}

// Rank returns the addresses of a role ("account", "paymaster", "bundler",
// "entrypoint" or "factory"), busiest first. Anybody can add addresses, so the
// list ends at 1,000.
func (db *DB) Rank(ctx context.Context, role string) ([]Party, error) {
	column, paid := roles[role], byPaymaster
	if role == "account" {
		paid = byAccount
	}
	where, having := " where "+column+" is not null", ""
	if role != "bundler" {
		having = ` having bool_or(` + included + `)` // anybody can name one in a bundle that reverts
	}
	rows, err := db.site.Query(ctx, `
select `+column+`, count(*)::int ops, count(distinct o.sender)::int,
       count(distinct o.sender) filter (where o.factory is not null and `+included+`)::int,
       (array_agg(distinct b.entry_point))[1:8], count(distinct b.bundler)::int,
       coalesce(sum(`+fee+`) filter (where `+paid+`)::text, ''),
       `+median+`, min(b.version), min(b.block_time), max(b.block_time) latest,
       (array_agg(distinct o.signature_bytes) filter (where `+included+`))[1:8]
from ops o join bundles b using (tx_hash) `+where+`
group by 1`+having+` order by ops desc, latest desc, 1 limit 1000`)
	if err != nil {
		return nil, err
	}
	at, addresses := map[string]int{}, []string{}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Party, error) {
		var p Party
		err := row.Scan(&p.Address, &p.Ops, &p.Accounts, &p.Created, &p.EntryPoints, &p.Bundlers,
			&p.Fees, &p.Median, &p.Version, &p.First, &p.Last, &p.Sizes)
		at[p.Address] = len(addresses)
		addresses = append(addresses, p.Address)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	err = db.perDay(ctx, column, where, func(address string, day, n int) {
		if i, ok := at[address]; ok {
			list[i].Days[day] = n
		}
	})
	if err != nil || role != "account" {
		return list, err
	}
	latest, err := opsFrom(ctx, db.site, noFields, `where (o.tx_hash, o.op_index) in (
	select distinct on (o.sender) o.tx_hash, o.op_index from ops o join bundles b using (tx_hash) `+where+` and `+included+` and o.sender = any($1)
	order by o.sender, b.block_number desc, b.tx_index desc, o.tx_hash desc, o.op_index desc)`, addresses)
	for _, o := range latest {
		if i, ok := at[o.Sender]; ok {
			list[i].Latest = o
		}
	}
	return list, err
}

// perDay counts operations by an expression on each of the last days.
func (db *DB) perDay(ctx context.Context, key, where string, count func(key string, day, n int)) error {
	rows, err := db.site.Query(ctx, `
select `+key+`, (b.block_time at time zone 'utc')::date, count(*)::int
from ops o join bundles b using (tx_hash) `+where+` and b.block_time >= $1 group by 1, 2`, db.firstDay())
	if err != nil {
		return err
	}
	var value string
	var day time.Time
	var n int
	_, err = pgx.ForEachRow(rows, []any{&value, &day, &n}, func() error {
		if i, ok := db.dayIndex(day); ok {
			count(value, i, n)
		}
		return nil
	})
	return err
}

// Failure is one message that operations failed with.
type Failure struct {
	Raw      string   // empty when there was none
	Outcomes []string // failed, reverted or both
	Ops      int
	Accounts int
	Last     time.Time
}

// Key is the message as the value of a Filter.
func (f Failure) Key() string { return cmp.Or(f.Raw, None) }

// Why explains the message.
func (f Failure) Why() *aa.Reason {
	var r *aa.Reason
	for _, outcome := range f.Outcomes {
		if r = aa.ReasonOf(outcome, f.Raw); r.Meaning != "" {
			break
		}
	}
	return r
}

// Reasons returns the messages, most frequent first. Anybody can add one, so
// the list ends at 1,000.
func (db *DB) Reasons(ctx context.Context) ([]Failure, error) {
	rows, err := db.site.Query(ctx, `
select coalesce(o.reason, ''), array_agg(distinct o.outcome), count(*)::int ops,
       count(distinct o.sender)::int, max(b.block_time) latest
from ops o join bundles b using (tx_hash) where o.outcome in ('failed', 'reverted')
group by 1 order by ops desc, latest desc, 1 limit 1000`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Failure])
}

// Outcomes counts the operations of one hour or of one day, in UTC.
type Outcomes struct {
	Time                  time.Time
	Ops, Failed, Reverted int
}

func (o Outcomes) Bad() int { return o.Failed + o.Reverted }

// Hour is one hour of the index. The one that began 24 hours ago comes twice,
// for its operations before and after that moment.
type Hour struct {
	Outcomes
	PostQuantum int  // of the successful ones: with a signature of a known scheme
	Unnamed     bool // one of the others is not known to be ECDSA
	Recent      bool
}

// Rest is the successful ones without a signature of a known scheme.
func (h Hour) Rest() int { return h.Ops - h.Bad() - h.PostQuantum }

// Add counts the operations of another hour with these.
func (h *Hour) Add(other Hour) {
	h.Ops += other.Ops
	h.Failed += other.Failed
	h.Reverted += other.Reverted
	h.PostQuantum += other.PostQuantum
	h.Unnamed = h.Unnamed || other.Unnamed
}

// Hours returns the hours of the last days, oldest first, without empty ones.
func (db *DB) Hours(ctx context.Context) ([]Hour, error) {
	rows, err := db.site.Query(ctx, `
select date_trunc('hour', b.block_time, 'utc'), count(*)::int,
       count(*) filter (where o.outcome = 'failed')::int, count(*) filter (where o.outcome = 'reverted')::int,
       count(o.scheme) filter (where o.outcome not in ('failed', 'reverted'))::int,
       coalesce(bool_or(o.scheme is null and (o.signature_bytes > 200 or not `+ecdsa+`))
         filter (where o.outcome not in ('failed', 'reverted')), false), b.block_time > $2
from ops o join bundles b using (tx_hash) where b.block_time >= $1 group by 1, 7 order by 1`, db.firstDay(), db.now().Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Hour])
}
