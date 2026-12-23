package web

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/bundle"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// homePage is what home.html shows. All but the block and the addresses of the
// API is loaded at once, so its figures agree with each other.
type homePage struct {
	*homeData
	Block latestBlock
	Host  string
	Calls []apiCall
}

type homeData struct {
	store.Overview
	Status    store.Status // that all of this was loaded with
	Sponsored string       // percent of all operations
	Gas       gasShare
	Trends    struct{ Ops, Accounts, Sponsored, Share template.HTML }

	Signatures  []written
	Sizes       []sizeRow // the five used most, the most expensive first
	SizeCount   int
	Latest      opTable
	Days, Hours activityChart
	Week        activityChart // the days on a phone
	Reasons     []reasonRow
	ReasonCount int
	Payers      template.HTML
	Roles       []roleRow
	receipt     string // hash of an operation that has one
}

type example struct{ Name, Href string }

// written is a signature drawn from its bytes.
type written struct {
	store.Op
	Long       bool
	Bytes      string // base64
	Checked    template.HTML
	Precompile string // called beside a verifier contract, or by a named scheme
}

type reasonRow struct {
	*aa.Reason
	Ops  int
	Last time.Time
	Href string
}

type roleRow struct {
	Name, Href, Role string
	Total            int    // addresses
	Address          string // the one with most operations
	Ops              int
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	data, err := kept(ctx, &s.cache, status, "home", func(ctx context.Context) (*homeData, error) { return s.loadHome(ctx, status) })
	if err != nil {
		s.fail(w, err)
		return
	}
	blocks, err := cached(ctx, &s.cache, fmt.Sprint("blocks ", status.Head), func(ctx context.Context) ([]store.RecentBlock, error) { return s.db.Blocks(ctx, 14) })
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", page{
		Title: "Cupel · ERC-4337 smart accounts on QMS Testnet", Heading: "Smart accounts on QMS Testnet", Status: showing(status, data.Status),
		Data: homePage{data, latest(blocks, status.Finalized), r.Host, apiCalls("https://"+r.Host, data.receipt)},
	})
}

func (s *server) loadHome(ctx context.Context, status store.Status) (*homeData, error) {
	d, now := &homeData{Status: status}, time.Now().UTC()
	var err error
	if d.Overview, err = s.overview(ctx, status); err != nil {
		return nil, err
	}
	d.Sponsored = pct(float64(d.ByPaymaster), float64(d.Ops))
	d.Gas = gasShareOf(d.Overview)
	d.drawTrends()
	d.drawPayers()

	ops, err := s.db.List(ctx, store.Filter{}, maxDots+1)
	if err != nil {
		return nil, err
	}
	d.Latest = opTable{Ops: ops[:min(6, len(ops))], Columns: "op account call status sig vgas fee payer age"}
	if i := slices.IndexFunc(ops, func(o store.Op) bool { return o.Included() && o.Hash != "" }); i >= 0 {
		d.receipt = ops[i].Hash
	}
	if err := s.drawActivity(ctx, d, ops, now); err != nil {
		return nil, err
	}

	sizes, err := s.sizes(ctx, status)
	if err != nil {
		return nil, err
	}
	totals, err := s.totals(ctx, status)
	if err != nil {
		return nil, err
	}
	d.SizeCount = totals.Sizes
	if d.Signatures, err = s.latestSignatures(ctx, ops, sizes); err != nil {
		return nil, err
	}
	d.Sizes = mostUsed(sizes, d.Signatures)

	reasons, err := s.failures(ctx, status)
	if err != nil {
		return nil, err
	}
	d.ReasonCount = len(reasons)
	d.Reasons = knownReasons(reasons)

	d.Roles = []roleRow{
		{Name: "Paymasters", Href: "/paymasters", Role: "paymaster"}, {Name: "Bundlers", Href: "/bundlers", Role: "bundler"},
		{Name: "EntryPoints", Href: "/entrypoints", Role: "entrypoint"}, {Name: "Factories", Href: "/factories", Role: "factory"},
	}
	for i := range d.Roles {
		r := &d.Roles[i]
		all, err := s.rank(ctx, status, r.Role)
		if err != nil {
			return nil, err
		}
		if r.Total = len(all); r.Total > 0 {
			r.Address, r.Ops = all[0].Address, all[0].Ops
		}
	}
	return d, nil
}

// drawTrends draws the figures as they stood at the end of each of the last
// days, so that today's column is the figure beside it.
func (d *homeData) drawTrends() {
	const n = 7 // over more days the first ones are too low to see
	added := d.Overview.Days[store.Days-n:]
	so := make([]store.DayFigures, n)
	sum := store.DayFigures{Ops: d.Ops, Accounts: d.Accounts, Sponsored: d.ByPaymaster, ValidationGas: d.ValidationGas, GasUsed: d.GasUsed}
	for i := n - 1; i >= 0; i-- {
		so[i] = sum
		sum.Ops -= added[i].Ops
		sum.Accounts -= added[i].Accounts
		sum.Sponsored -= added[i].Sponsored
		sum.ValidationGas -= added[i].ValidationGas
		sum.GasUsed -= added[i].GasUsed
	}
	draw := func(top float64, column func(so, added store.DayFigures) (float64, string)) template.HTML {
		values, tips := make([]float64, n), make([]string, n)
		for i := range values {
			value, tip := column(so[i], added[i])
			values[i], tips[i] = value, day(added[i].Date)+"\n"+tip
		}
		return drawColumns(values, tips, top, "The figure on each of the last "+num(n)+" days")
	}
	count := func(noun string, of func(store.DayFigures) int) template.HTML {
		return draw(float64(of(so[n-1])), func(so, added store.DayFigures) (float64, string) {
			return float64(of(so)), plural(of(so), noun) + "\n" + num(of(added)) + " that day"
		})
	}
	d.Trends.Ops = count("operation", func(f store.DayFigures) int { return f.Ops })
	d.Trends.Accounts = count("account", func(f store.DayFigures) int { return f.Accounts })
	d.Trends.Sponsored = count("sponsored operation", func(f store.DayFigures) int { return f.Sponsored })
	d.Trends.Share = draw(100, func(so, added store.DayFigures) (float64, string) {
		share := store.Share(so.ValidationGas, so.GasUsed)
		tip := pct(share, 100) + " of gas"
		if added.GasUsed > 0 {
			tip += "\n" + pct(added.ValidationGas, added.GasUsed) + " that day"
		}
		return share, tip
	})
}

func (d *homeData) drawPayers() {
	parts := []ringPart{
		{"Account", d.ByAccount, "s1", "/operations?payer=" + store.PaidByAccount},
		{"Paymaster", d.ByPaymaster, "s2", "/operations?payer=" + store.PaidByPaymaster},
		{"Not charged", d.NotCharged, "hol", "/operations?payer=" + store.NotCharged},
	}
	if d.Unknown > 0 {
		parts = append(parts, ringPart{"Unknown", d.Unknown, "unk", "/operations?payer=" + store.PayerUnknown})
	}
	label := "operations"
	if d.Ops == 1 {
		label = "operation"
	}
	d.Payers = drawRing(112, 12, label, parts)
}

// drawActivity draws both periods. ops are the newest ones; when a period has
// more of them than a chart has dots, it is drawn from counts.
func (s *server) drawActivity(ctx context.Context, d *homeData, ops []store.Op, now time.Time) error {
	marks := make([]activityOp, len(ops))
	for i, o := range ops {
		result := word(o.Outcome)
		if why := o.Why(); why != nil && why.Label != "" {
			result += ", " + why.Label
		}
		tip := fmt.Sprintf("%s, %s\n%s\n%s-byte signature", short(cmp.Or(o.Hash, o.TxHash)), utc(o.Time), result, num(o.SignatureBytes))
		if o.ValidationGas > 0 {
			tip += "\n" + num(o.ValidationGas) + " validation gas"
		}
		marks[i] = activityOp{ID: o.TxHash[:18] + "-" + strconv.Itoa(o.Index), Time: o.Time, Gas: o.ValidationGas, Outcome: o.Outcome, Link: path(o), Tip: tip}
	}
	since := func(t time.Time) []activityOp {
		n := slices.IndexFunc(marks, func(m activityOp) bool { return m.Time.Before(t) })
		if n < 0 {
			n = len(marks)
		}
		return marks[:n]
	}
	a := activity{Now: now, Width: 770, Height: 198, List: "/operations?day=", Days: store.Days}
	a.Marks = since(now.Truncate(24*time.Hour).AddDate(0, 0, 1-store.Days))
	if len(a.Marks) > maxDots {
		var err error
		if a.Counts, err = s.db.Hours(ctx); err != nil {
			return err
		}
	}
	d.Days = a.Draw()
	phone := a // it has no room for more days
	phone.Days, phone.Width = 7, 308
	d.Week = phone.Draw()
	a.Days, a.Marks = 0, since(now.Add(-24*time.Hour))
	d.Hours = a.Draw()
	return nil
}

// latestSignatures are the newest included operation with a long signature,
// and the newest with a short one, as every classical signature is. When the
// newest operations have none, the sizes know it.
func (s *server) latestSignatures(ctx context.Context, ops []store.Op, sizes []store.Size) ([]written, error) {
	const short = 200 // bytes
	var newest [2]store.Op
	take := func(o store.Op) {
		i := 0
		if o.SignatureBytes <= short {
			i = 1
		}
		if o.Included() && o.SignatureBytes > 0 && cmp.Or(cmp.Compare(o.Block, newest[i].Block), strings.Compare(o.TxHash, newest[i].TxHash), cmp.Compare(o.Index, newest[i].Index)) > 0 {
			newest[i] = o
		}
	}
	for _, o := range ops {
		take(o)
	}
	for _, size := range sizes {
		take(size.Latest)
	}
	var out []written
	for i, o := range newest {
		if o.TxHash == "" {
			continue
		}
		found, err := s.db.OpAt(ctx, o.TxHash, int32(o.Index))
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			w := written{Op: found[0], Long: i == 0, Bytes: base64.StdEncoding.EncodeToString(found[0].Signature()), Checked: signedWith(found[0].Scheme, found[0])}
			for _, c := range w.ValidationCalls {
				if w.Verifier != "" && (c.Name == "ecrecover" || c.Name == "p256verify") || w.Verifier == "" && w.Scheme != "" && c.Name != "" {
					w.Precompile = c.Name
				}
			}
			out = append(out, w)
		}
	}
	return out, nil
}

// apiCall is a way into the API with a call that can be run as it is.
type apiCall struct{ Name, Href, Text, Tip, Path, Call, Curl string }

func apiCalls(base, receipt string) []apiCall {
	post := func(method, params string) string {
		return fmt.Sprintf(`curl %s/rpc -H 'content-type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"%s","params":[%s]}'`, base, method, params)
	}
	read, params := "eth_getUserOperationReceipt", strconv.Quote(receipt)
	if receipt == "" {
		read, params = "eth_chainId", ""
	}
	return []apiCall{
		{"REST", "/api#rest", "Operations, bundles, blocks", "", "/api/v1", "Latest user operation", "curl '" + base + "/api/v1/operations?limit=1'"},
		{"Read RPC", "/api#rpc", "Operations, receipts", "", "/rpc", read, post(read, params)},
		{"Bundler", "/api#bundler", "Up to " + strconv.Itoa(bundle.MaxValidationGas/1_000_000) + "M validation gas",
			"verificationGasLimit and paymasterVerificationGasLimit together, at most " + num(bundle.MaxValidationGas),
			"/rpc", "eth_supportedEntryPoints", post("eth_supportedEntryPoints", "")},
	}
}

// ---------- validation gas ----------

// gasShare is the validation gas of all accounts beside all gas used.
type gasShare struct{ Percent, Validation, Used string }

func gasShareOf(v store.Overview) gasShare {
	return gasShare{pct(v.ValidationGas, v.GasUsed), millions(v.ValidationGas), millions(v.GasUsed)}
}

func millions(v float64) string {
	if v >= 1e9 {
		return fmt.Sprintf("%.1fB", v/1e9)
	}
	return fmt.Sprintf("%.1fM", v/1e6)
}

// sizeRow is a signature size, or on /validation also one verifier of it.
type sizeRow struct {
	Bytes int
	store.Cost
	Part    bool
	Drawn   bool // the home page draws a signature of this size
	Href    string
	Checked template.HTML // what checked the signatures
	Percent string
	Bar     template.HTML
	Also    template.HTML // the precompiles called
	Ends    [2]end        // lowest and highest
}

// end is an extreme value with its operation.
type end struct {
	Gas int64
	Op  store.Op
	Tip string
}

func newSizeRow(bytes int, c store.Cost, query string) sizeRow {
	r := sizeRow{Bytes: bytes, Cost: c, Href: fmt.Sprintf("/operations?outcome=included&size=%d%s", bytes, query), Percent: pct(c.Share, 100)}
	switch {
	case c.Gas == 0:
		r.Percent = "–"
	case c.Share < 0.05:
		r.Percent = "<0.1%"
	}
	for i, e := range []struct {
		side string
		gas  int64
		op   store.Op
	}{{"Lowest", c.Low, c.Lowest}, {"Highest", c.High, c.Highest}} {
		r.Ends[i] = end{e.gas, e.op, e.side + ", " + day(e.op.Time) + "\n" + short(cmp.Or(e.op.Hash, e.op.TxHash))}
	}
	return r
}

// checkedBy names what checked the signatures of a verifier's row.
func checkedBy(c store.Cost) template.HTML {
	switch {
	case c.Verifier != "":
		return address(c.Verifier, "contract", "mark")
	case c.OwnCode:
		return "Account code"
	}
	return dash
}

// knownReasons are the five most frequent reasons that Cupel has words for.
// Anybody can deploy a contract that fails with a text of its own, so none of
// that text is on the front page. Messages that read the same without it are
// one row, which leads to all reasons.
func knownReasons(all []store.Failure) []reasonRow {
	var rows []reasonRow
	for _, f := range all {
		r := known(f)
		if r == nil {
			continue
		}
		i := slices.IndexFunc(rows, func(row reasonRow) bool { return row.Label == r.Label })
		if i < 0 {
			rows = append(rows, reasonRow{r, f.Ops, f.Last, "/operations?reason=" + url.QueryEscape(f.Raw)})
			continue
		}
		rows[i].Ops += f.Ops
		rows[i].Href = "/reasons"
		if f.Last.After(rows[i].Last) {
			rows[i].Last = f.Last
		}
	}
	slices.SortStableFunc(rows, func(a, b reasonRow) int { return b.Ops - a.Ops })
	return rows[:min(5, len(rows))]
}

// known explains a message without the words a contract added, or returns nil
// when all of it is a contract's own.
func known(f store.Failure) *aa.Reason {
	const plain = "execution reverted"
	for _, outcome := range f.Outcomes {
		r := aa.ReasonOf(outcome, f.Raw)
		switch {
		case r == nil || r.Meaning == "":
		case r.Code != "":
			return aa.ReasonOf(outcome, r.Code)
		// every call that failed has at least the meaning of a plain one
		case outcome != aa.Failed || f.Raw == plain || r.Meaning != aa.ReasonOf(aa.Failed, plain).Meaning:
			return r
		}
	}
	return nil
}

// checkers sums up several verifiers in words, and lists them for the tooltip.
func checkers(parts []store.Cost) (text, list string) {
	var lines []string
	verifiers, others := 0, ""
	for _, p := range parts {
		name := "Account code"
		switch {
		case p.Verifier != "":
			verifiers++
			name = label(p.Verifier, "contract")
		case p.OwnCode:
			others = ", account code"
		default:
			name, others = "Others", ", others"
		}
		lines = append(lines, name+", "+plural(p.Ops, "operation"))
	}
	return plural(verifiers, "verifier") + others, strings.Join(lines, "\n")
}

// mostUsed are the five sizes with the most operations.
func mostUsed(sizes []store.Size, drawn []written) []sizeRow {
	sizes = slices.Clone(sizes)
	slices.SortStableFunc(sizes, func(a, b store.Size) int { return b.Ops - a.Ops })
	sizes = sizes[:min(5, len(sizes))]
	slices.SortStableFunc(sizes, func(a, b store.Size) int { return cmp.Compare(b.Median, a.Median) })
	var rows []sizeRow
	for _, s := range sizes {
		r := newSizeRow(s.Bytes, s.Cost, "")
		r.Bar = drawBar(s.Median, sizes[0].Median, gasTone(s.Median))
		r.Drawn = slices.ContainsFunc(drawn, func(w written) bool { return w.SignatureBytes == s.Bytes })
		if len(s.Parts) == 1 {
			r.Checked = cmp.Or(signedWith(s.Scheme, s.Latest), dash)
		} else {
			text, list := checkers(s.Parts)
			first := s.Parts[0].Verifier
			if name := aa.Name(first, "contract"); name != "" && !slices.ContainsFunc(s.Parts, func(c store.Cost) bool { return aa.Name(c.Verifier, "contract") != name }) {
				text = fmt.Sprintf("%d × %s", len(s.Parts), name)
			}
			r.Checked = template.HTML(fmt.Sprintf(`<a class="lk" href="/validation#%d" data-tip="%s">%s</a>`, s.Bytes, escaped(list), escaped(text)))
			if s.Scheme != "" {
				r.Checked = scheme(s.Scheme, list)
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// validationPage is what validation.html shows.
type validationPage struct {
	store.Totals
	Status              store.Status // that all of this was loaded with
	Share               gasShare
	Included, Reverted  int
	Low, High           int64
	Smallest, Largest   int
	Verifiers, Verified int // contracts, and the operations they checked
	Listed              int // sizes, when not all of them are
	Rows                []sizeRow
	Scale               gasScale
	Key                 template.HTML
}

func (s *server) validation(w http.ResponseWriter, r *http.Request) {
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	data, err := kept(r.Context(), &s.cache, status, "validation", func(ctx context.Context) (*validationPage, error) { return s.loadValidation(ctx, status) })
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "validation", page{Title: "Validation · Cupel", Heading: "Validation", Menu: "Validation", Status: showing(status, data.Status), Data: data})
}

func (s *server) loadValidation(ctx context.Context, status store.Status) (*validationPage, error) {
	all, err := s.overview(ctx, status)
	if err != nil {
		return nil, err
	}
	counts, err := s.db.Count(ctx, store.Filter{})
	if err != nil {
		return nil, err
	}
	sizes, err := s.sizes(ctx, status)
	if err != nil {
		return nil, err
	}
	totals, err := s.totals(ctx, status)
	if err != nil {
		return nil, err
	}
	v := &validationPage{Status: status, Totals: totals, Share: gasShareOf(all), Included: counts.Of(store.Included), Reverted: counts.Reverted, Rows: costRows(sizes), Key: validationKey}
	if len(sizes) < totals.Sizes {
		v.Listed = len(sizes)
	}
	verifiers := map[string]bool{}
	for i, size := range sizes {
		if i == 0 || size.Bytes < v.Smallest {
			v.Smallest = size.Bytes
		}
		v.Largest, v.High = max(v.Largest, size.Bytes), max(v.High, size.High)
		if size.Low > 0 && (v.Low == 0 || size.Low < v.Low) {
			v.Low = size.Low
		}
		for _, p := range size.Parts {
			if p.Verifier != "" {
				verifiers[p.Verifier] = true
				v.Verified += p.Ops
			}
		}
	}
	v.Verifiers, v.Scale = len(verifiers), newGasScale(v.Low, v.High)
	return v, nil
}

// costRows are the sizes, each before its verifiers when it has several.
func costRows(sizes []store.Size) []sizeRow {
	var rows []sizeRow
	for _, s := range sizes {
		whole := newSizeRow(s.Bytes, s.Cost, "")
		whole.Also = precompiles(s.Cost)
		if len(s.Parts) == 1 {
			whole.Checked = checkedBy(s.Parts[0])
			rows = append(rows, whole)
			continue
		}
		text, list := checkers(s.Parts)
		whole.Checked = template.HTML(fmt.Sprintf(`<span data-tip="%s">%s</span>`, escaped(list), escaped(text)))
		rows = append(rows, whole)
		for _, p := range s.Parts {
			r := newSizeRow(s.Bytes, p, "&verifier="+cmp.Or(p.Verifier, store.None))
			r.Part, r.Checked = true, checkedBy(p)
			rows = append(rows, r)
		}
	}
	return rows
}

// precompiles says which ones the validations called, and how often when that
// was more than a few times. The scheme stands before them.
func precompiles(c store.Cost) template.HTML {
	var all []string
	if c.Scheme != "" {
		all = append(all, string(scheme(c.Scheme, "")))
	}
	if len(c.Latest.ValidationCalls) == 0 {
		return template.HTML(strings.Join(all, ""))
	}
	for _, p := range c.Precompiles {
		text, calls := `<span class="mono">`+escaped(p.Name)+`</span>`, num(p.Most)+" calls"
		if p.Least < p.Most {
			calls = num(p.Least) + " to " + calls
		}
		if p.Most > 9 {
			text += ", " + calls
		}
		all = append(all, text)
	}
	switch {
	case len(c.Precompiles) == 0 && c.Scheme == "":
		return "No precompiles"
	case len(c.Precompiles) == 0:
		all = append(all, "no precompiles")
	}
	return template.HTML(strings.Join(all, ", "))
}
