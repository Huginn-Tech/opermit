package store

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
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

// atMost caps a column at TxGas. One that is null stays null, which least would
// turn into the cap.
func atMost(column string) string {
	most := strconv.Itoa(TxGas)
	return `case when ` + column + ` > ` + most + ` then ` + most + ` else ` + column + ` end`
}

// median is the median validation gas of the included operations of a group.
// One that was not measured is null, which percentile_cont leaves out.
var median = `coalesce(round((percentile_cont(0.5) within group (order by ` + validationGas + `) filter (where ` + included + `))::numeric), 0)::bigint`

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
	Date                             time.Time
	Ops, Sponsored, Failed, Reverted int
	ValidationGas, GasUsed           float64 // of the operations charged, see sumGas
	Accounts                         int     `db:"-"` // that sent their first operation
}

// Overview has the figures of the whole index.
type Overview struct {
	Ops, OpsToday           int // today is the last 24 hours
	Accounts, AccountsToday int
	Blocks                  int // that hold operations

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
       count(distinct o.sender), count(distinct o.sender) filter (where b.block_time > $1),
       count(distinct b.block_number),
       count(*) filter (where `+byAccount+`), count(*) filter (where `+byPaymaster+`),
       count(*) filter (where `+notCharged+`), count(*) filter (where `+unknown+`),`+sumGas+`
from ops o join bundles b using (tx_hash)`, db.now().Add(-24*time.Hour)).Scan(
		&v.Ops, &v.OpsToday, &v.Accounts, &v.AccountsToday, &v.Blocks,
		&v.ByAccount, &v.ByPaymaster, &v.NotCharged, &v.Unknown, &v.ValidationGas, &v.GasUsed)
	if err != nil {
		return v, err
	}
	for i := range v.Days {
		v.Days[i].Date = db.firstDay().AddDate(0, 0, i)
	}
	rows, err := db.site.Query(ctx, `
select (b.block_time at time zone 'utc')::date, count(*)::int,
       count(*) filter (where `+byPaymaster+`)::int,
       count(*) filter (where o.outcome = 'failed')::int, count(*) filter (where o.outcome = 'reverted')::int,`+sumGas+`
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
	select (min(b.block_time) at time zone 'utc')::date first from ops o join bundles b using (tx_hash) group by o.sender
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
	Ops, Accounts     int
	Low, Median, High int64
	Gas               float64 // sum of the validation gas
	Share             float64 // of the sum over all sizes, percent
	Precompiles       []Precompile

	// The latest operation, and those with the lowest and highest gas.
	Latest, Lowest, Highest Op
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
	       count(*) ops, count(distinct o.sender) accounts, `+median+` median,
	       coalesce(sum(`+validationGas+`), 0)::float8 gas, max(b.block_number) latest,
	       min(array[o.validation_gas, b.block_number]) filter (where o.validation_gas is not null) low,
	       max(array[o.validation_gas, b.block_number]) filter (where o.validation_gas is not null) high
	from ops o join bundles b using (tx_hash) `+where+`
	group by grouping sets ((o.signature_bytes), (o.signature_bytes, o.verifier))
), sized as (
	select *, max(ops) over (partition by bytes) used, sum(gas) filter (where whole) over () total from g
), ranked as (
	select *, dense_rank() over (order by used desc, bytes) place from sized
)
select bytes, whole, coalesce(verifier, ''), coalesce(scheme, ''), ops::int, accounts::int, median, gas,
       coalesce(100 * gas / nullif(total, 0), 0)::float8, coalesce(low[1], 0), coalesce(high[1], 0),
       array_remove(array[latest, low[2], high[2]], null)
from ranked where place <= 100 order by place, whole desc`, args...)
	if err != nil {
		return nil, err
	}
	var sizes []Size
	at := map[int]int{}    // place of a size in sizes
	var blocks, in []int64 // that hold the operations to load
	var bytes int
	var whole bool
	var c Cost
	_, err = pgx.ForEachRow(rows, []any{&bytes, &whole, &c.Verifier, &c.Scheme, &c.Ops, &c.Accounts, &c.Median, &c.Gas,
		&c.Share, &c.Low, &c.High, &in}, func() error {
		blocks = append(blocks, in...)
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
		each(o.SignatureBytes, o.Verifier, func(c *Cost) { c.note(o) })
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

// note keeps an operation if it is one of the three. They come newest first.
func (c *Cost) note(o Op) {
	if c.Latest.TxHash == "" {
		c.Latest, c.OwnCode = o, o.OwnCode()
	}
	if o.ValidationGas == c.Low && c.Lowest.TxHash == "" {
		c.Lowest = o
	}
	if o.ValidationGas == c.High && c.Highest.TxHash == "" {
		c.Highest = o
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
	Several  int   // of them, with signatures of more than one size
	Sizes    int   // how many there are
	Median   int64 // validation gas
}

func (db *DB) Totals(ctx context.Context) (Totals, error) {
	var t Totals
	err := db.site.QueryRow(ctx, `
select count(distinct o.sender), count(distinct o.signature_bytes), `+median+`,
       (select count(*) from (select from ops o where `+included+` group by o.sender having min(o.signature_bytes) < max(o.signature_bytes)) x)
from ops o where `+included).Scan(&t.Accounts, &t.Sizes, &t.Median, &t.Several)
	return t, err
}

// Scheme sums up the included operations whose signature it accepted.
type Scheme struct {
	Name          string // empty for the sum of all schemes
	Ops, Accounts int
	Median        int64
	Gas           float64
}

// Schemes returns the sum of all schemes, and then each, most used first.
func (db *DB) Schemes(ctx context.Context) ([]Scheme, error) {
	rows, err := db.site.Query(ctx, `
select coalesce(o.scheme, ''), count(*)::int, count(distinct o.sender)::int, `+median+`, coalesce(sum(`+validationGas+`), 0)::float8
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

	// For accounts: the latest included operation, or else the latest one, and
	// the signature sizes of all included ones, at most 8.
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
	where := " where " + column + " is not null"
	rows, err := db.site.Query(ctx, `
select `+column+`, count(*)::int ops, count(distinct o.sender)::int,
       count(distinct o.sender) filter (where o.factory is not null and `+included+`)::int,
       (array_agg(distinct b.entry_point))[1:8], count(distinct b.bundler)::int,
       coalesce(sum(o.gas_cost) filter (where `+paid+`)::text, ''),
       `+median+`, min(b.version), min(b.block_time), max(b.block_time) latest,
       (array_agg(distinct o.signature_bytes) filter (where `+included+`))[1:8]
from ops o join bundles b using (tx_hash) `+where+`
group by 1 order by ops desc, latest desc, 1 limit 1000`)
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
	select distinct on (o.sender) o.tx_hash, o.op_index from ops o join bundles b using (tx_hash) `+where+` and o.sender = any($1)
	order by o.sender, (`+included+`) desc, b.block_number desc, o.tx_hash desc, o.op_index desc)`, addresses)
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
	Hashes   int // different operations
	Accounts int
	Last     time.Time
	Days     [Days]int // operations a day, oldest first
}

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
	const failures = `where o.outcome in ('failed', 'reverted')`
	rows, err := db.site.Query(ctx, `
select coalesce(o.reason, ''), array_agg(distinct o.outcome), count(*)::int ops,
       count(distinct coalesce(o.hash, o.tx_hash || o.op_index))::int,
       count(distinct o.sender)::int, max(b.block_time) latest
from ops o join bundles b using (tx_hash) `+failures+`
group by 1 order by ops desc, latest desc, 1 limit 1000`)
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Failure, error) {
		var f Failure
		err := row.Scan(&f.Raw, &f.Outcomes, &f.Ops, &f.Hashes, &f.Accounts, &f.Last)
		at[f.Raw] = len(at)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	err = db.perDay(ctx, "coalesce(o.reason, '')", failures, func(reason string, day, n int) {
		if i, ok := at[reason]; ok {
			list[i].Days[day] = n
		}
	})
	return list, err
}

// Outcomes counts the operations of one hour or of one day, in UTC.
type Outcomes struct {
	Time                  time.Time
	Ops, Failed, Reverted int
}

func (o Outcomes) Bad() int { return o.Failed + o.Reverted }

// Hours returns the hours of the last days, oldest first, without empty ones.
func (db *DB) Hours(ctx context.Context) ([]Outcomes, error) {
	rows, err := db.site.Query(ctx, `
select date_trunc('hour', b.block_time, 'utc'), count(*)::int,
       count(*) filter (where o.outcome = 'failed')::int, count(*) filter (where o.outcome = 'reverted')::int
from ops o join bundles b using (tx_hash) where b.block_time >= $1 group by 1 order by 1`, db.firstDay())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Outcomes])
}
