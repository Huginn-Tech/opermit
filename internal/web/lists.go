package web

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The lists: user operations with their filters, the addresses by role, the
// blocks that hold operations, and the reasons of failures. Filters, order and
// place are in the address, so a list can be sent to somebody.

const pageRows = 50

// tab is a list that shares its card with others, or stands alone in it.
type tab struct {
	ID, Href string
	Text     template.HTML
	Open     bool
}

// listLink returns the address of a list with one parameter changed, or removed
// when the value is empty. The changed list begins at its top.
func listLink(path string, q url.Values, key, value string) string {
	next := url.Values{}
	for k, v := range q {
		if k != key && k != "before" && k != "after" {
			next[k] = v
		}
	}
	if value != "" {
		next.Set(key, value)
	}
	if len(next) == 0 {
		return path
	}
	return path + "?" + next.Encode()
}

// unreadable answers an address with a value that no list has. The button
// leads to the list without it.
func (s *server) unreadable(w http.ResponseWriter, r *http.Request, p page, title, text, href, back string) {
	p.Data = map[string]string{"Title": title, "Text": text, "Href": href, "Back": back}
	s.render(w, r, http.StatusBadRequest, "missing", p)
}

// filterKind is a filter of the list of operations, under its name in the
// address. The REST API has the same ones.
type filterKind struct {
	Key, Name string
	Form      string // what a value looks like, said when one is wrong
	Role      string // of an address
}

const addressForm = "An address is 0x and 40 characters"

var filterKinds = []filterKind{
	{"scheme", "Signature scheme", "One of ML-DSA-44, WOTS, LMS, SPHINCS+ and any", ""},
	{"size", "Signature size", "A number of bytes, such as 2912", ""},
	{"payer", "Fee payer", "One of account, paymaster, none and unknown", ""},
	{"entryPoint", "EntryPoint", addressForm, "entrypoint"},
	{"reason", "Reason", "The message of the contract, or none", ""},
	{"outcome", "Status", "One of success, failed, reverted, not_executed and included", ""},
	{"verifier", "Verifier", "An address, or none", "contract"},
	{"sender", "Account", addressForm, "account"},
	{"paymaster", "Paymaster", addressForm, "paymaster"},
	{"bundler", "Bundler", addressForm, "bundler"},
	{"factory", "Factory", addressForm, "factory"},
	{"call", "Function", "A selector is 0x and 8 characters", ""},
	{"target", "Call target", addressForm, "contract"},
	{"validationCall", "Called in validation", addressForm, "contract"},
	{"day", "Day", "A date, such as 2026-12-22", ""},
	{"block", "Block", "A block number", ""},
	{"before", "Page", "The link is incomplete", ""},
}

const (
	picks    = 5  // so many of the filters have a menu, the first two the same
	menuRows = 20 // EntryPoints and reasons in a menu, the most frequent ones
	longText = 80 // characters of a message; all of it is in the tooltip
)

// brief cuts a message. Anybody can write a long one into the index.
func brief(message string) string {
	if r := []rune(message); len(r) > longText {
		return string(r[:longText-1]) + "…"
	}
	return message
}

// reasonLabel names a message as the list of reasons does. One that is not in
// it has no outcome to go by; the words for a reverted bundle come first.
func reasonLabel(raw string, reasons []store.Failure) string {
	f := store.Failure{Raw: raw, Outcomes: []string{aa.Reverted, aa.Failed}}
	if i := slices.IndexFunc(reasons, func(f store.Failure) bool { return f.Raw == raw }); i >= 0 {
		f = reasons[i]
	}
	return brief(f.Why().Label)
}

var payers = []option{{store.PaidByAccount, "Account"}, {store.PaidByPaymaster, "Paymaster"}, {store.NotCharged, "Not charged"}, {store.PayerUnknown, "Unknown"}}

// text writes a value of a filter as the pages do elsewhere. Only a reason needs
// the list of them.
func (k filterKind) text(value string, reasons []store.Failure) string {
	switch {
	case k.Key == "reason" && value == store.None:
		return "No reason given"
	case value == store.None && k.Key != "payer":
		return "None"
	case k.Role != "":
		return label(value, k.Role)
	}
	switch k.Key {
	case "reason":
		return reasonLabel(value, reasons)
	case "size":
		return num(value) + " bytes"
	case "payer":
		i := slices.IndexFunc(payers, func(p option) bool { return p.Value == value })
		return payers[i].Text
	case "outcome":
		if value == store.Included {
			return "Included"
		}
		return word(value)
	case "scheme":
		if value == store.AnyScheme {
			return "Post-quantum"
		}
	case "call":
		if name := aa.Function(value); name != "" {
			return name
		}
	case "block":
		return num(value)
	case "day":
		if t, err := time.Parse(time.DateOnly, value); err == nil {
			return day(t)
		}
	}
	return value
}

type option struct {
	Value, Text string
}

type optionGroup struct {
	Name    string // empty when the menu has only one
	Options []option
}

// picker is a filter with the values it can have.
type picker struct {
	filterKind
	Value, Text string
	Groups      []optionGroup
	Full        string // the text of the value, not cut
}

// choice is a part of the switch for the status.
type choice struct {
	ID, Href, Text string
	N, Widest      int
	On             bool
}

type chip struct {
	Name, Text, Href string
	N                string // operations, where the switch does not say it
}

func (s *server) operations(w http.ResponseWriter, r *http.Request) {
	const path = "/operations"
	p := page{Title: "User operations · Opermit", Heading: "User operations", Menu: "User operations",
		Description: "User operations on QMS Testnet with account, call, outcome, signature, validation gas and fee payer."}
	asked, q, form := r.URL.Query(), url.Values{}, false
	for _, k := range filterKinds {
		v := asked.Get(k.Key)
		if k.Key != "reason" && strings.HasPrefix(v, "0x") {
			v = strings.ToLower(v)
		}
		if v != "" {
			q.Set(k.Key, v)
		} else if asked.Has(k.Key) {
			form = true
		}
	}
	if asked.Has("signature") { // the menu of schemes and sizes
		form = true
		if v := asked.Get("signature"); isNumber(v, 9) {
			q.Set("size", v)
		} else if v != "" {
			q.Set("scheme", v)
		}
	}
	if form { // which sends its empty fields too
		http.Redirect(w, r, listLink(path, q, "", ""), http.StatusSeeOther)
		return
	}
	f, wrong := filter(q)
	if wrong != "" {
		k := filterKinds[slices.IndexFunc(filterKinds, func(k filterKind) bool { return k.Key == wrong })]
		s.unreadable(w, r, p, "Invalid filter: "+k.Name, k.Form, listLink(path, q, k.Key, ""), "Show operations")
		return
	}

	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	reasons, err := s.failures(ctx, status)
	if err != nil {
		s.fail(w, err)
		return
	}
	p.Title = chosen(q, reasons) + p.Title
	if p.Data, p.Status, err = s.operationList(ctx, status, f, q); err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, http.StatusOK, "ops", p)
}

// occurs says whether an operation has the message of a link. Anybody can write a
// link, and any other text in it would read as if we had written it.
func occurs(message string, reasons []store.Failure) bool {
	return slices.ContainsFunc(reasons, func(f store.Failure) bool { return f.Key() == message })
}

// chosen is the part of the title that names the filters. A link's preview shows
// the title.
func chosen(q url.Values, reasons []store.Failure) (title string) {
	for _, k := range filterKinds {
		v := q.Get(k.Key)
		if v == "" || k.Key == "before" ||
			k.Key == "reason" && !occurs(v, reasons) {
			continue
		}
		title += k.Name + ": " + k.text(v, reasons) + " · "
	}
	return title
}

// dated is kept for the rows of a page, with the status to show beside them:
// they may be earlier ones.
func dated[T any](ctx context.Context, c *cache, status store.Status, name string, load func(context.Context) (T, error)) (T, store.Status, error) {
	type result struct {
		status store.Status
		value  T
	}
	r, err := kept(ctx, c, status, name, func(ctx context.Context) (result, error) {
		value, err := load(ctx)
		return result{status, value}, err
	})
	return r.value, showing(status, r.status), err
}

// filtered is the cache for what a filter finds. All visitors share the list
// without one.
func (s *server) filtered(f store.Filter) *cache {
	if f == (store.Filter{}) {
		return &s.cache
	}
	return s.cache.visitors()
}

type opList struct {
	Ops    []store.Op
	Counts store.Counts // of all pages, whatever the outcome
	Older  int          // operations after the last
}

func (s *server) loadOps(ctx context.Context, status store.Status, f store.Filter) (l opList, err error) {
	whole := f
	whole.Before = ""
	if l.Counts, err = s.count(ctx, status, whole); err != nil {
		return l, err
	}
	if l.Ops, err = s.db.List(ctx, f, pageRows); err != nil || len(l.Ops) == 0 {
		return l, err
	}
	f.Before = l.Ops[len(l.Ops)-1].Cursor()
	older, err := s.count(ctx, status, f)
	l.Older = older.Of(f.Outcome)
	return l, err
}

// operationList is the data of ops.html, and the status it was loaded with.
func (s *server) operationList(ctx context.Context, status store.Status, f store.Filter, q url.Values) (map[string]any, store.Status, error) {
	const path = "/operations"
	all, err := s.count(ctx, status, store.Filter{})
	if err != nil {
		return nil, status, err
	}
	l, shown, err := dated(ctx, s.filtered(f), status, fmt.Sprintf("operations %q", f), func(ctx context.Context) (opList, error) {
		return s.loadOps(ctx, status, f)
	})
	if err != nil {
		return nil, status, err
	}
	tabs, err := s.operationTabs(ctx, status, "operations")
	if err != nil {
		return nil, status, err
	}
	pickers, err := s.pickers(ctx, status, q)
	if err != nil {
		return nil, status, err
	}

	on := url.Values{}
	for k, v := range q {
		if k != "before" {
			on[k] = v
		}
	}
	total := l.Counts.Of(f.Outcome)
	var switched []choice
	for _, outcome := range []string{"", aa.Success, aa.Failed, aa.Reverted} {
		c := choice{ID: outcome, Text: "All", Href: listLink(path, q, "outcome", outcome),
			N: l.Counts.Of(outcome), Widest: all.Of(outcome), On: f.Outcome == outcome}
		if outcome != "" {
			c.Text = word(outcome)
		}
		switched = append(switched, c)
	}
	var chips []chip
	var hidden []option
	for i, k := range filterKinds {
		if i < picks && (k.Key != "size" || !q.Has("scheme")) { // the menu shows the scheme of the two
			continue
		}
		v := q.Get(k.Key)
		inSwitch := slices.ContainsFunc(switched, func(c choice) bool { return k.Key == "outcome" && c.ID == v })
		if v != "" && k.Key != "before" && !inSwitch {
			c := chip{Name: k.Name, Text: k.text(v, nil), Href: listLink(path, q, k.Key, "")}
			if k.Key == "outcome" {
				c.N = num(total)
			}
			chips = append(chips, c)
		}
		if v != "" && k.Key != "before" {
			hidden = append(hidden, option{k.Key, v})
		}
	}

	next := more{Total: total}
	if l.Older > 0 {
		next.Shown = total - l.Older
		next.First = next.Shown - len(l.Ops) + 1
		next.Href = path + "?" + with(on, "before", l.Ops[len(l.Ops)-1].Cursor()).Encode()
	}
	return map[string]any{
		"Tabs": tabs, "Status": switched, "Pickers": pickers, "Chips": chips,
		"Hidden": hidden, "Filtered": len(on) > 0,
		"JSON":  "/api/v1/operations?" + with(on, "limit", "100").Encode(),
		"Table": opTable{Ops: l.Ops, Columns: allColumns, Empty: "No user operations with these filters"},
		"More":  next,
	}, shown, nil
}

// with is a copy of parameters with one more.
func with(q url.Values, key, value string) url.Values {
	next := maps.Clone(q)
	next.Set(key, value)
	return next
}

// count may be called with a filter only inside a load, see visitors: there it
// runs in the slot that the load already has.
func (s *server) count(ctx context.Context, status store.Status, f store.Filter) (store.Counts, error) {
	f.Outcome = ""
	return kept(ctx, s.filtered(f), status, fmt.Sprintf("count %q", f), func(ctx context.Context) (store.Counts, error) {
		return s.db.Count(ctx, f)
	})
}

func (s *server) failures(ctx context.Context, status store.Status) ([]store.Failure, error) {
	return kept(ctx, &s.cache, status, "reasons", s.db.Reasons)
}

// operationTabs are the lists of operations, blocks and failure reasons.
func (s *server) operationTabs(ctx context.Context, status store.Status, open string) ([]tab, error) {
	v, err := s.overview(ctx, status)
	if err != nil {
		return nil, err
	}
	reasons, err := s.failures(ctx, status)
	if err != nil {
		return nil, err
	}
	// A phone has no room for the word "failure".
	failures := strings.Replace(plural(len(reasons), "failure reason"), "failure ", `<span class="long">failure </span>`, 1)
	return []tab{
		{"operations", "/operations", template.HTML(plural(v.Ops, "operation")), open == "operations"},
		{"blocks", "/blocks", template.HTML(plural(v.Blocks, "block")), open == "blocks"},
		{"reasons", "/reasons", template.HTML(failures), open == "reasons"},
	}, nil
}

// signaturePicker is the menu for the scheme of a signature and for its size.
// ECDSA is no scheme in the data: it stands beside them with each size that has
// no other signature.
func signaturePicker(q url.Values, schemes []store.Scheme, sizes []store.Size) picker {
	schemeKind, sizeKind := filterKinds[0], filterKinds[1]
	var types, others []option
	for _, x := range schemes { // all of them, then the most used first
		if x.Ops > 0 {
			name := cmp.Or(x.Name, store.AnyScheme)
			types = append(types, option{name, schemeKind.text(name, nil)})
		}
	}
	sizes = slices.SortedFunc(slices.Values(sizes), func(a, b store.Size) int { return a.Bytes - b.Bytes })
	for _, z := range sizes {
		o := option{strconv.Itoa(z.Bytes), num(z.Bytes) + " bytes"}
		if z.ECDSA && z.Bytes <= shortSignature {
			o.Text = "ECDSA, " + o.Text
			types = append(types, o)
		} else {
			others = append(others, o)
		}
	}
	p := picker{filterKind: filterKind{Key: "signature", Name: "Signature"}, Value: cmp.Or(q.Get("scheme"), q.Get("size"))}
	is := func(o option) bool { return o.Value == p.Value }
	if i := slices.IndexFunc(slices.Concat(types, others), is); i >= 0 {
		p.Text = slices.Concat(types, others)[i].Text
	} else if q.Has("scheme") {
		p.Text = schemeKind.text(p.Value, nil)
		types = append(types, option{p.Value, p.Text})
	} else if p.Value != "" {
		p.Text = sizeKind.text(p.Value, nil)
		others = append(others, option{p.Value, p.Text})
	}
	p.Full, p.Groups = p.Text, []optionGroup{{"Type", types}, {"Size", others}}
	return p
}

// pickers are the filters with a menu, with the values that occur.
func (s *server) pickers(ctx context.Context, status store.Status, q url.Values) ([]picker, error) {
	v, err := s.overview(ctx, status)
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
	entryPoints, err := s.rank(ctx, status, "entrypoint")
	if err != nil {
		return nil, err
	}
	reasons, err := s.failures(ctx, status)
	if err != nil {
		return nil, err
	}
	values := map[string][]string{}
	for _, p := range payers {
		if p.Value != store.PayerUnknown || v.Unknown > 0 {
			values["payer"] = append(values["payer"], p.Value)
		}
	}
	for _, e := range entryPoints[:min(menuRows, len(entryPoints))] {
		values["entryPoint"] = append(values["entryPoint"], e.Address)
	}
	for _, r := range reasons[:min(menuRows, len(reasons))] {
		values["reason"] = append(values["reason"], r.Key())
	}
	out := []picker{signaturePicker(q, schemes, sizes)}
	for _, k := range filterKinds[2:picks] {
		p := picker{filterKind: k, Value: q.Get(k.Key)}
		l := values[k.Key]
		if p.Value != "" {
			p.Text = k.text(p.Value, reasons)
			p.Full = p.Text
			if k.Key == "reason" && p.Value != store.None {
				p.Full = p.Value
			}
			if !slices.Contains(l, p.Value) {
				l = append(slices.Clone(l), p.Value)
			}
		}
		var options []option
		for _, v := range l {
			options = append(options, option{v, k.text(v, reasons)})
		}
		if k.Key == "reason" && p.Value != "" && p.Value != store.None && !occurs(p.Value, reasons) {
			p.Text, p.Full = "Unknown message", "Unknown message"
			options[len(options)-1].Text = p.Text
		}
		p.Groups = []optionGroup{{"", options}}
		out = append(out, p)
	}
	return out, nil
}

// rankList is the list of the addresses of one role. The five have one handler
// and one template.
type rankList struct {
	Role, Path      string
	Heading, Menu   string
	One, Many, Head string
	Filter          string // of the operations that name an address
	Columns         string
	Description     string
}

var (
	accounts = rankList{"account", "/accounts", "Accounts", "Accounts", "account", "accounts", "Account", "sender", "name ops days sig gas fees last",
		"ERC-4337 accounts on QMS Testnet with operations, signature size, validation gas and fees."}
	factories = rankList{"factory", "/factories", "Factories", "Accounts", "factory", "factories", "Factory", "factory", "name ops days created point first last",
		"Account factories on QMS Testnet with operations and accounts created."}
	paymasters = rankList{"paymaster", "/paymasters", "Paymasters", "Paymasters", "paymaster", "paymasters", "Paymaster", "paymaster", "name ops days accounts fees point first last",
		"Paymasters on QMS Testnet with operations, accounts and fees paid."}
	bundlers = rankList{"bundler", "/bundlers", "Bundlers", "Bundlers", "bundler", "bundlers", "Bundler", "bundler", "name ops days accounts point first last",
		"Bundlers on QMS Testnet with operations, accounts and EntryPoint."}
	entryPoints = rankList{"entrypoint", "/entrypoints", "EntryPoints", "EntryPoints", "EntryPoint", "EntryPoints", "EntryPoint", "entryPoint", "name version ops days accounts bundlers median last",
		"EntryPoint contracts on QMS Testnet with version, operations, accounts, bundlers and validation gas."}
)

func (s *server) accounts(w http.ResponseWriter, r *http.Request)    { s.ranks(w, r, accounts) }
func (s *server) factories(w http.ResponseWriter, r *http.Request)   { s.ranks(w, r, factories) }
func (s *server) paymasters(w http.ResponseWriter, r *http.Request)  { s.ranks(w, r, paymasters) }
func (s *server) bundlers(w http.ResponseWriter, r *http.Request)    { s.ranks(w, r, bundlers) }
func (s *server) entryPoints(w http.ResponseWriter, r *http.Request) { s.ranks(w, r, entryPoints) }

// rankColumn is a column of a ranked list. One with a value can order the
// list, under its name in the address.
type rankColumn struct {
	Key, Head, Tip string
	Class          string // e: at the right, g: a gap in front
	Sort           string
	value          func(store.Party) float64 // NaN when there is none
}

var rankColumns = []rankColumn{
	{Key: "name"},
	{Key: "version", Head: "Version"},
	{"ops", "Operations", "Included operations and those in reverted bundles", "e", "operations", func(p store.Party) float64 { return float64(p.Ops) }},
	{Key: "days", Head: "Last 14 days", Class: "g"},
	{"accounts", "Accounts", "", "e", "accounts", func(p store.Party) float64 { return float64(p.Accounts) }},
	{"bundlers", "Bundlers", "", "e", "bundlers", func(p store.Party) float64 { return float64(p.Bundlers) }},
	{"created", "Accounts created", "", "e", "created", func(p store.Party) float64 { return float64(p.Created) }},
	{"sig", "Latest signature, bytes", "Size of the signature of its latest included operation, with its scheme or verifier", "g", "signature",
		func(p store.Party) float64 { return float64(p.Latest.SignatureBytes) }},
	{"gas", "Latest validation gas", "Of its latest included operation", "e", "gas", func(p store.Party) float64 { return measured(p.Latest.ValidationGas) }},
	{"median", "Median validation gas", "", "e", "gas", func(p store.Party) float64 { return measured(p.Median) }},
	{"fees", "Fees paid, QMS", "", "e", "fees", func(p store.Party) float64 {
		wei, ok := new(big.Float).SetString(p.Fees)
		if !ok {
			return math.NaN()
		}
		f, _ := wei.Float64()
		return f
	}},
	{Key: "point", Head: "EntryPoint", Class: "g"},
	{"first", "First operation", "", "e", "first", func(p store.Party) float64 { return float64(p.First.Unix()) }},
	{"last", "Last operation", "", "e", "last", func(p store.Party) float64 { return float64(p.Last.Unix()) }},
}

// measured is an amount of gas, which is 0 when it was not measured.
func measured(gas int64) float64 {
	if gas == 0 {
		return math.NaN()
	}
	return float64(gas)
}

// rankRow is a row of a ranked list.
type rankRow struct {
	store.Party
	Role string
	List string // address of its operations
}

// Cell is what a row shows in a column.
func (r rankRow) Cell(key string) template.HTML {
	switch key {
	case "name":
		return address(r.Address, r.Role, "full")
	case "version":
		return template.HTML(escaped(r.Version))
	case "ops":
		return template.HTML(`<a class="lk" href="` + r.List + `">` + num(r.Ops) + `</a>`)
	case "days":
		return dailyOps(r.Days[:])
	case "accounts":
		return template.HTML(num(r.Accounts))
	case "bundlers":
		return template.HTML(num(r.Bundlers))
	case "created":
		return template.HTML(num(r.Created))
	case "sig":
		return signature(r.Latest) + r.sizes()
	case "gas":
		return vgas(r.Latest.ValidationGas)
	case "median":
		return vgas(r.Median)
	case "fees":
		if r.Fees == "" {
			return dash
		}
		return coinCell(r.Fees, num(r.Fees)+" wei")
	case "point":
		if len(r.EntryPoints) == 1 {
			return address(r.EntryPoints[0], "entrypoint")
		}
		names := make([]string, len(r.EntryPoints))
		for i, a := range r.EntryPoints {
			names[i] = label(a, "entrypoint")
		}
		return r.several(strings.Join(names, "\n"), template.HTML(plural(len(names), "EntryPoint")))
	case "first":
		return age(r.First, " ago")
	}
	return age(r.Last, " ago")
}

// several stands for more than one value. The tooltip names them, and the
// link opens the operations they were counted from.
func (r rankRow) several(tip string, text template.HTML) template.HTML {
	return template.HTML(`<a class="some" href="` + r.List + `" data-tip="` + escaped(tip) + `">` + string(text) + `</a>`)
}

// sizes tells that an account signs with other sizes than that of its latest
// operation.
func (r rankRow) sizes() template.HTML {
	var other []string
	for _, n := range r.Sizes {
		if n != r.Latest.SignatureBytes {
			other = append(other, num(n))
		}
	}
	if len(other) == 0 {
		return ""
	}
	unit := " size"
	if len(other) > 1 {
		unit = " sizes"
	}
	return " " + r.several("Other"+unit+"\n"+strings.Join(other, ", ")+" bytes",
		template.HTML("+"+num(len(other))+`<span class="opt">`+unit+`</span>`))
}

func (s *server) ranks(w http.ResponseWriter, r *http.Request, l rankList) {
	p := page{Title: l.Heading + " · Opermit", Heading: l.Heading, Menu: l.Menu, Description: l.Description}
	q := r.URL.Query()
	by, up, after := cmp.Or(q.Get("sort"), "operations"), q.Get("order") == "asc", strings.ToLower(q.Get("after"))
	var columns []rankColumn
	for _, key := range strings.Fields(l.Columns) {
		i := slices.IndexFunc(rankColumns, func(c rankColumn) bool { return c.Key == key })
		columns = append(columns, rankColumns[i])
	}
	columns[0].Head = l.Head
	at := slices.IndexFunc(columns, func(c rankColumn) bool { return c.Sort == by })
	if at < 0 || after != "" && !isAddress.MatchString(after) {
		s.unreadable(w, r, p, "Invalid order", "", l.Path, "All "+l.Many)
		return
	}

	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	all, loaded, err := dated(ctx, &s.cache, status, "list of "+l.Role, func(ctx context.Context) ([]store.Party, error) {
		return s.rank(ctx, status, l.Role)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if by != "operations" || up {
		all = order(all, columns[at].value, up)
	}
	v, err := s.overview(ctx, status)
	if err != nil {
		s.fail(w, err)
		return
	}
	tabs := []tab{{l.Role, l.Path, template.HTML(plural(len(all), l.One, l.Many)), true}}
	if l == accounts || l == factories {
		if tabs, err = s.accountTabs(ctx, status, v.Accounts, l); err != nil {
			s.fail(w, err)
			return
		}
	}
	var beside *tab // a link at the right of the head
	switch l {
	case paymasters:
		beside = &tab{ID: "sponsored", Href: "/operations?payer=" + store.PaidByPaymaster, Text: template.HTML(strings.Replace(plural(v.ByPaymaster, "sponsored operation"), " operation", `<span class="opt">&nbsp;operation`, 1) + "</span>")}
	case bundlers:
		beside = &tab{ID: "api", Href: "/api#bundler", Text: "Bundler API"}
	}

	rows, next := cutList(all, func(a store.Party) string { return a.Address }, after, func(last string) string {
		return l.Path + "?" + with(ordered(by, up), "after", last).Encode()
	})
	if l == accounts {
		next.Total = v.Accounts // the list ends at the busiest 1,000
	}
	shown := make([]rankRow, len(rows))
	for i, a := range rows {
		shown[i] = rankRow{a, l.Role, "/operations?" + l.Filter + "=" + a.Address}
	}
	p.Status, p.Data = loaded, map[string]any{"Kind": strings.TrimPrefix(l.Path, "/"), "Tabs": tabs, "Beside": beside, "Many": l.Many,
		"Columns": heads(l.Path, columns, by, up), "Rows": shown, "More": next}
	s.render(w, r, http.StatusOK, "ranks", p)
}

// ordered are the parameters of an order. The usual one has none.
func ordered(by string, up bool) url.Values {
	q := url.Values{}
	if by != "operations" {
		q.Set("sort", by)
	}
	if up {
		q.Set("order", "asc")
	}
	return q
}

// head is a column with the link that orders the list by it: the highest
// first, or turned around when it is in force already.
type head struct {
	rankColumn
	Href   string
	On, Up bool
}

func heads(path string, columns []rankColumn, by string, up bool) []head {
	out := make([]head, len(columns))
	for i, c := range columns {
		out[i] = head{rankColumn: c, On: c.Sort != "" && c.Sort == by, Up: up}
		if c.Sort != "" {
			out[i].Href = listLink(path, ordered(c.Sort, out[i].On && !up), "", "")
		}
	}
	return out
}

// cutList returns the rows after the one with a key, or the first ones, and
// what stands under them. Rows are found by their key and not by their number,
// which changes with every operation.
func cutList[T any](all []T, key func(T) string, after string, href func(last string) string) ([]T, more) {
	first := 1 + slices.IndexFunc(all, func(row T) bool { return after != "" && key(row) == after })
	end := min(first+pageRows, len(all))
	next := more{First: first + 1, Shown: end, Total: len(all)}
	if end < len(all) {
		next.Href = href(key(all[end-1]))
	}
	return all[first:end], next
}

// dailyOps draws the operations of the last days, the last of them today. Its
// busiest day has the full height: the number of operations stands beside it.
func dailyOps(days []int) template.HTML {
	today := time.Now().UTC()
	values, tips := make([]float64, len(days)), make([]string, len(days))
	peak, most := 0.0, ""
	for i, n := range days {
		on, count := day(today.AddDate(0, 0, i+1-len(days))), plural(n, "operation")
		values[i], tips[i] = float64(n), on+"\n"+count
		if values[i] > peak {
			peak, most = values[i], ", most on "+on+", "+count
		}
	}
	return drawColumns(values, tips, peak, fmt.Sprintf("Last %d days", len(days))+most)
}

// accountTabs are the lists of accounts, of which there are n, and factories.
func (s *server) accountTabs(ctx context.Context, status store.Status, n int, open rankList) ([]tab, error) {
	made, err := s.rank(ctx, status, factories.Role)
	if err != nil {
		return nil, err
	}
	return []tab{
		{accounts.Role, accounts.Path, template.HTML(plural(n, accounts.One)), open == accounts},
		{factories.Role, factories.Path, template.HTML(plural(len(made), factories.One, factories.Many)), open == factories},
	}, nil
}

// order sorts by a value, the highest first unless up. A row without one is
// last either way.
func order(rows []store.Party, value func(store.Party) float64, up bool) []store.Party {
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b store.Party) int {
		x, y := value(a), value(b)
		switch {
		case math.IsNaN(x) || math.IsNaN(y):
			return cmp.Compare(y, x) // NaN is below every number
		case up:
			return cmp.Compare(x, y)
		}
		return cmp.Compare(y, x)
	})
	return rows
}

// blockRow is a block with its operations summed up.
type blockRow struct{ store.BlockRow }

// First names the newest operation.
func (b blockRow) First() store.Op { return store.Op{TxHash: b.TxHash, Index: b.Index, Hash: b.Hash} }
func (b blockRow) Ops() int        { return b.Of("") }

// Status is the outcome of all operations, or when they differ the number of each
// except success.
func (b blockRow) Status() template.HTML {
	for _, outcome := range []string{aa.Success, aa.Failed, aa.Reverted, aa.NotExecuted} {
		if b.Of(outcome) == b.Ops() {
			return stat(outcome)
		}
	}
	worst, others := "", []string{}
	for _, outcome := range []string{aa.Failed, aa.Reverted, aa.NotExecuted} {
		if n := b.Of(outcome); n > 0 {
			worst = cmp.Or(worst, outcome)
			others = append(others, num(n)+" "+strings.ReplaceAll(outcome, "_", " "))
		}
	}
	return stat(worst, strings.Join(others, ", "))
}

// Plus stands behind the first of n values.
func (b blockRow) Plus(n int) template.HTML {
	if n < 2 {
		return ""
	}
	return template.HTML(fmt.Sprintf(` <span class="dim" data-tip="%d in this block">+%d</span>`, n, n-1))
}

// blockList is a page of the list of blocks.
type blockList struct {
	Rows  []blockRow
	Total int // blocks of all pages
	Older int // blocks after the last
}

func (s *server) blocks(w http.ResponseWriter, r *http.Request) {
	p := page{Title: "Blocks · Opermit", Heading: "Blocks", Note: "With user operations", Menu: "User operations",
		Description: "Blocks of QMS Testnet that hold user operations, with bundle transaction, bundler and gas."}
	before := int64(math.MaxInt64)
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.unreadable(w, r, p, "Invalid block", "A block number", "/blocks", "All blocks")
			return
		}
		before = n
	}
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	tabs, err := s.operationTabs(ctx, status, "blocks")
	if err != nil {
		s.fail(w, err)
		return
	}
	c := s.cache.visitors()
	if before > status.Head { // the first page, which all visitors share
		before, c = 0, &s.cache
	}
	list, loaded, err := dated(ctx, c, status, fmt.Sprint("blocks before ", before), func(ctx context.Context) (blockList, error) {
		v, err := s.overview(ctx, status)
		if err != nil {
			return blockList{}, err
		}
		blocks, older, err := s.db.BlockRows(ctx, before, pageRows)
		list := blockList{Total: v.Blocks, Older: older}
		for _, b := range blocks {
			list.Rows = append(list.Rows, blockRow{b})
		}
		return list, err
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	live := "ops" // and the blocks whose finality is still to come
	for _, b := range list.Rows {
		if b.Number > status.Finalized {
			live += " " + strconv.FormatInt(b.Number, 10)
		}
	}
	next := more{Total: list.Total}
	if list.Older > 0 {
		next.Shown = list.Total - list.Older
		next.First = next.Shown - len(list.Rows) + 1
		next.Href = "/blocks?before=" + strconv.FormatInt(list.Rows[len(list.Rows)-1].Number, 10)
	}
	p.Status, p.Data = loaded, map[string]any{"Tabs": tabs, "Rows": list.Rows, "Live": live, "Finalized": status.Finalized, "More": next}
	s.render(w, r, http.StatusOK, "blocks", p)
}

// failureRow is the message of a contract with how often it occurred. Reasons
// are counted by the exact message, which can be of any length.
type failureRow struct {
	store.Failure
	List string // address of its operations
}

func (r failureRow) Label() string   { return brief(r.Why().Label) }
func (r failureRow) Message() string { return brief(r.Raw) }

// Meaning says in a sentence what the message is about, or nothing.
func (r failureRow) Meaning() string {
	return r.Why().Meaning
}

func (s *server) reasons(w http.ResponseWriter, r *http.Request) {
	p := page{Title: "Failure reasons · Opermit", Heading: "Failure reasons", Menu: "User operations",
		Description: "Failure reasons of user operations on QMS Testnet with message, meaning and number of operations."}
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	tabs, err := s.operationTabs(ctx, status, "reasons")
	if err != nil {
		s.fail(w, err)
		return
	}
	all, loaded, err := dated(ctx, &s.cache, status, "list of reasons", func(ctx context.Context) ([]store.Failure, error) {
		return s.failures(ctx, status)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	list, next := cutList(all, store.Failure.Key, r.URL.Query().Get("after"), func(last string) string {
		return "/reasons?" + url.Values{"after": {last}}.Encode()
	})
	rows := make([]failureRow, len(list))
	for i, f := range list {
		rows[i] = failureRow{f, "/operations?" + url.Values{"reason": {f.Key()}}.Encode()}
	}
	p.Status, p.Data = loaded, map[string]any{"Tabs": tabs, "Rows": rows, "More": next}
	s.render(w, r, http.StatusOK, "reasons", p)
}
