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

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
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
	Status store.Status // that all of this was loaded with
	Totals []total

	Signatures  []written
	Sizes       []sizeRow // the five used most, the most expensive first
	SizeCount   int
	Latest      opTable
	Days, Hours activityChart
	Reasons     []reasonRow
	ReasonCount int
	Payers      template.HTML
	Roles       []roleRow
	receipt     string // hash of an operation that has one
}

// total is a figure at the top, with how it grew over the last days.
type total struct {
	ID, Name, Tip, Href string
	N                   int
	Note                string
	Trend               template.HTML
}

// written is a signature drawn from its bytes.
type written struct {
	store.Op
	Kind    string // of the signature: post-quantum, or ECDSA
	Long    bool
	Bytes   string // base64
	Checked template.HTML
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
	blocks, err := cached(ctx, &s.cache, fmt.Sprint("blocks ", status.Head), func(ctx context.Context) ([]store.RecentBlock, error) { return s.db.Blocks(ctx, status.Head, 14) })
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", page{
		Title: "Opermit · ERC-4337 smart accounts on QMS Network", Heading: "Smart accounts on QMS Network", Status: showing(status, data.Status),
		Data: homePage{data, latest(blocks, status.Finalized), r.Host, apiCalls("https://"+r.Host, data.receipt)},
	})
}

func (s *server) loadHome(ctx context.Context, status store.Status) (*homeData, error) {
	d, now := &homeData{Status: status}, time.Now().UTC()
	var err error
	if d.Overview, err = s.overview(ctx, status); err != nil {
		return nil, err
	}
	d.Totals = totals(d.Overview)
	d.drawPayers()

	ops, err := s.db.List(ctx, store.Filter{}, 100)
	if err != nil {
		return nil, err
	}
	for i, o := range ops {
		ops[i].Reason = ownWords(o)
	}
	d.Latest = opTable{Ops: ops[:min(6, len(ops))], Columns: "op account call status sig vgas payer age"} // nearly every fee is below what a column can show
	if i := slices.IndexFunc(ops, func(o store.Op) bool { return o.Included() && o.Hash != "" }); i >= 0 {
		d.receipt = ops[i].Hash
	}
	hours, err := s.db.Hours(ctx)
	if err != nil {
		return nil, err
	}
	d.Days, d.Hours = drawFlow(hours, now, store.Days), drawFlow(hours, now, 0)

	sizes, err := s.sizes(ctx, status)
	if err != nil {
		return nil, err
	}
	included, err := s.totals(ctx, status)
	if err != nil {
		return nil, err
	}
	d.SizeCount = included.Sizes
	if d.Signatures, err = s.latestSignatures(ctx, ops, sizes); err != nil {
		return nil, err
	}
	d.Sizes = mostUsed(sizes)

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

// totals are the figures of the whole index. The columns beside each are the
// same figure at the end of each of the last days, so that today's column is
// the figure itself.
func totals(v store.Overview) []total {
	const n = 7 // over more days the first ones are too low to see
	share := func(part int) string { return pct(float64(part), float64(max(v.Ops, 1))) + " of all" }
	draw := func(now int, noun string, added func(store.DayFigures) int) template.HTML {
		values, tips, label := make([]float64, n), make([]string, n), make([]string, n)
		at := now
		for i := n - 1; i >= 0; i-- {
			d := v.Days[store.Days-n+i]
			values[i], label[i] = float64(at), num(at)
			tips[i] = day(d.Date) + "\n" + plural(at, noun) + "\n+" + num(added(d)) + " that day"
			at -= added(d)
		}
		return drawColumns(values, tips, float64(now), "Last "+num(n)+" days: "+strings.Join(label, "; "))
	}
	return []total{
		{"operations", "User operations", "A signed call from a smart account, sent by a bundler\nAn operation sent in two bundles counts twice", "/operations", v.Ops, num(v.OpsToday) + " in 24h",
			draw(v.Ops, "operation", func(d store.DayFigures) int { return d.Ops })},
		{"accounts", "Accounts", "Smart accounts that have sent a user operation\nIn 24h: those that sent one in the last 24 hours", "/accounts", v.Accounts, num(v.AccountsToday) + " in 24h",
			draw(v.Accounts, "account", func(d store.DayFigures) int { return d.Accounts })},
		{"sponsored", "Sponsored operations", "Fee paid by a paymaster", "/operations?payer=" + store.PaidByPaymaster, v.ByPaymaster, share(v.ByPaymaster),
			draw(v.ByPaymaster, "sponsored operation", func(d store.DayFigures) int { return d.Sponsored })},
		{"post-quantum", "Post-quantum operations", "With an accepted " + aa.MLDSA44 + ", " + aa.LMS + ", " + aa.WOTS + " or " + aa.SPHINCS + " signature", "/operations?scheme=any", v.PostQuantum, share(v.PostQuantum),
			draw(v.PostQuantum, "post-quantum operation", func(d store.DayFigures) int { return d.PostQuantum })},
	}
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

// shortSignature is the most bytes of one that is not post-quantum.
const shortSignature = 200

// latestSignatures are the newest included operation with a long signature,
// and the newest with a short one, as every classical signature is. When the
// newest operations have none, the sizes know it. The page carries every byte,
// so one that is too large to be drawn is passed over.
func (s *server) latestSignatures(ctx context.Context, ops []store.Op, sizes []store.Size) ([]written, error) {
	var newest [2]store.Op
	take := func(o store.Op) {
		i := 0
		if o.SignatureBytes <= shortSignature {
			i = 1
		}
		if o.Included() && o.SignatureBytes > 0 && o.SignatureBytes < drawnBytes && cmp.Or(cmp.Compare(o.Block, newest[i].Block), strings.Compare(o.TxHash, newest[i].TxHash), cmp.Compare(o.Index, newest[i].Index)) > 0 {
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
			o := found[0]
			w := written{Op: o, Kind: kind(o), Long: i == 0, Bytes: base64.StdEncoding.EncodeToString(o.Signature()), Checked: signedWith(o.Scheme, o)}
			if o.Scheme == "" && o.OwnCode() {
				w.Checked = draw("own code", nil) // the kind says what the precompile would
			}
			out = append(out, w)
		}
	}
	return out, nil
}

// kind says in a word what a signature is. A long one without a known scheme
// may have an ECDSA signature inside, which does not make it one.
func kind(o store.Op) string {
	switch signing, _ := precompiled(o); {
	case o.Scheme != "":
		return "Post-quantum"
	case o.SignatureBytes <= shortSignature && (strings.Contains(signing, "ecrecover") || strings.Contains(signing, "p256verify")):
		return "ECDSA"
	}
	return "Signature"
}

// validationLimit says what the public endpoint accepts.
var validationLimit = "verificationGasLimit and paymasterVerificationGasLimit together, at most " + num(bundle.MaxValidationGas)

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
		{"Bundler API", "/api#bundler", gasName(bundle.MaxValidationGas) + " validation gas", validationLimit,
			"/rpc", read, post(read, params)},
		{"REST API", "/api#rest", "Operations, bundles", "", "/api/v1", "Latest user operation", "curl '" + base + "/api/v1/operations?limit=1'"},
		{"Account module", "/developers", "For viem", "", "/sdk/mldsa44.mjs", "Download", "curl -O " + base + "/sdk/mldsa44.mjs"},
	}
}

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
	Href    string
	Checked template.HTML // what checked the signatures
	Percent string
	Bar     template.HTML
	Also    template.HTML // the precompiles called
	Key     string        // where the public key is
	OwnKey  bool          // the row of the size does not say so for this part
}

func newSizeRow(bytes int, c store.Cost, query string) sizeRow {
	r := sizeRow{Bytes: bytes, Cost: c, Href: fmt.Sprintf("/operations?outcome=included&size=%d%s", bytes, query), Percent: pct(c.Share, 100)}
	switch {
	case c.Gas == 0:
		r.Percent = "–"
	case c.Share < 0.05:
		r.Percent = "<0.1%"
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

// knownReasons are the five most frequent reasons that Opermit has words for.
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

// ownWords is the message of an operation as far as Opermit knows it, or empty:
// then only the outcome is on the front page.
func ownWords(o store.Op) string {
	if r := known(store.Failure{Raw: o.Reason, Outcomes: []string{o.Outcome}}); r != nil {
		return r.Raw
	}
	return ""
}

// known explains a message without the words a contract added, or returns nil
// when all of it is a contract's own.
func known(f store.Failure) *aa.Reason {
	const (
		plain = "execution reverted"
		// the one message behind a code whose cause was read in a trace: the
		// account had too little to pay the EntryPoint
		prefund = "AA23 reverted: account: prefund failed"
	)
	for _, outcome := range f.Outcomes {
		r := aa.ReasonOf(outcome, f.Raw)
		switch {
		case r == nil || r.Meaning == "":
		case r.Code != "" && f.Raw != prefund:
			bare := aa.ReasonOf(outcome, r.Code)
			bare.Meaning = r.Meaning
			return bare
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
func mostUsed(sizes []store.Size) []sizeRow {
	sizes = slices.Clone(sizes)
	slices.SortStableFunc(sizes, func(a, b store.Size) int { return b.Ops - a.Ops })
	sizes = sizes[:min(5, len(sizes))]
	slices.SortStableFunc(sizes, func(a, b store.Size) int { return cmp.Compare(b.Median, a.Median) })
	var rows []sizeRow
	for _, s := range sizes {
		r := newSizeRow(s.Bytes, s.Cost, "")
		r.Bar = drawBar(s.Median, sizes[0].Median, gasTone(s.Median))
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
	Status  store.Status // that all of this was loaded with
	Share   gasShare
	Schemes []schemeCost
	Listed  int // sizes, when not all of them are
	Rows    []sizeRow
	Scale   gasScale
	Key     template.HTML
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
	s.render(w, r, http.StatusOK, "validation", page{
		Title: "Validation · Opermit", Heading: "Validation", Menu: "Validation", Status: showing(status, data.Status), Data: data,
		Description: "Gas that signature checks take on QMS Testnet, by signature size, scheme and verifier.",
	})
}

func (s *server) loadValidation(ctx context.Context, status store.Status) (*validationPage, error) {
	all, err := s.overview(ctx, status)
	if err != nil {
		return nil, err
	}
	schemes, err := s.schemeSums(ctx, status)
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
	v := &validationPage{Status: status, Share: gasShareOf(all), Schemes: schemeCosts(schemes, sizes), Rows: costRows(sizes), Key: validationKey}
	if len(sizes) < totals.Sizes {
		v.Listed = len(sizes)
	}
	var ends []int64
	for _, size := range sizes {
		ends = append(ends, size.Low, size.High)
	}
	v.Scale = newGasScale(ends...)
	return v, nil
}

// schemeCost is the validation gas of a scheme. ECDSA is not one in the data: its
// row is the short signature size used most.
type schemeCost struct {
	Name, Bytes, Href string
	Ops               int
	Median            int64
}

// schemeCosts are the four schemes used most, the most expensive first, and
// then ECDSA.
func schemeCosts(schemes []store.Scheme, sizes []store.Size) []schemeCost {
	var rows []schemeCost
	for _, x := range schemes { // the most used first
		if x.Name != "" && len(rows) < 4 {
			rows = append(rows, schemeCost{x.Name, span(x.Low, x.High), "/operations?outcome=included&scheme=" + url.QueryEscape(x.Name), x.Ops, x.Median})
		}
	}
	slices.SortStableFunc(rows, func(a, b schemeCost) int { return cmp.Compare(b.Median, a.Median) })
	var short store.Size
	for _, z := range sizes {
		if z.Scheme == "" && z.Bytes <= shortSignature && z.Ops > short.Ops {
			short = z
		}
	}
	if short.Ops > 0 {
		row := schemeCost{"Other", num(short.Bytes), newSizeRow(short.Bytes, short.Cost, "").Href, short.Ops, short.Median}
		if short.ECDSA {
			row.Name = "ECDSA"
		}
		rows = append(rows, row)
	}
	return rows
}

// costRows are the sizes, each before its verifiers when it has several.
func costRows(sizes []store.Size) []sizeRow {
	var rows []sizeRow
	for _, s := range sizes {
		whole := newSizeRow(s.Bytes, s.Cost, "")
		whole.Also, whole.Key = precompiles(s.Cost), keyWords[keyOf(s.Parts...)]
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
			r.Part, r.Checked, r.Key = true, checkedBy(p), keyWords[keyOf(p)]
			r.OwnKey = r.Key != whole.Key
			rows = append(rows, r)
		}
	}
	return rows
}

// keyOf says where the public key was for a signature check: "call" when the
// account handed it to the verifier, "stored" when it was on the chain before,
// or "" when that is not known or not the same for all.
func keyOf(parts ...store.Cost) string {
	key := ""
	for i, p := range parts {
		of := ""
		if p.Scheme == aa.WOTS || p.Scheme == aa.LMS { // both keep a root
			of = "stored"
		}
		for _, c := range p.Latest.ValidationCalls {
			switch {
			case p.Verifier == "" || c.To != p.Verifier:
			case c.Selector == aa.VerifyWithKey, c.Selector == aa.VerifyHash:
				of = "call"
			case c.Selector == aa.Verify:
				of = "stored"
			}
		}
		if i > 0 && of != key {
			return ""
		}
		key = of
	}
	return key
}

var keyWords = map[string]string{"call": "In the call", "stored": "Stored"}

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
