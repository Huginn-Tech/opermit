package web

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// addressRole is what a role of store.Role means for the page.
type addressRole struct {
	Word, Menu string
	Field      string // name of the filter that lists its operations
	Columns    string // of that list
}

// Without the fee: nearly every one is below what a column can show.
const allColumns = "op account call status sig vgas payer age"

var addressRoles = map[string]addressRole{
	"account":    {"Account", "Accounts", "sender", "op block call status sig vgas payer age"},
	"paymaster":  {"Paymaster", "Paymasters", "paymaster", "op account call status sig vgas fee age"},
	"bundler":    {"Bundler", "Bundlers", "bundler", allColumns},
	"entrypoint": {"EntryPoint", "EntryPoints", "entryPoint", allColumns},
	"factory":    {"Factory", "Accounts", "factory", allColumns},
	"verifier":   {"Verifier", "Validation", "verifier", allColumns},
	"contract":   {"Contract", "", "target", allColumns},
}

const (
	addressOps    = 25  // operations in the list
	longSignature = 200 // a longer signature is drawn as a field, a shorter one as a line
	keyEvents     = 5   // changes of its keys above the list
	accountSizes  = 2   // signature sizes in the table of an account
)

// address serves /address/{address} for an address in any role.
func (s *server) address(w http.ResponseWriter, r *http.Request) {
	given := r.PathValue("address")
	a, fits := readAddress(given)
	if a == "" {
		s.missing(w, r, "Address", given, "An address is 0x and 40 characters.")
		return
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	role, err := s.db.Role(r.Context(), a)
	if err != nil {
		s.fail(w, err)
		return
	}
	if role == "" && !fits {
		s.missing(w, r, "Address", given, "The checksum of this address is wrong.")
		return
	}
	if given != a {
		moved(w, r, "/address/"+a)
		return
	}
	p := &addressPage{Address: a, Status: status}
	if role != "" { // a stranger can ask for any number of unknown ones
		kept, err := kept(r.Context(), s.cache.visitors(), status, "address "+a, func(ctx context.Context) (addressPage, error) {
			return s.loadAddress(ctx, status, a, role)
		})
		if err != nil {
			s.fail(w, err)
			return
		}
		p = &kept
	}
	ctx, cancel := context.WithTimeout(r.Context(), stateWait)
	defer cancel()
	switch p.Word() {
	case "Account", "Bundler":
		p.State = s.accountState(ctx, a, bundle.EntryPoint)
	case "Paymaster":
		p.State = s.accountState(ctx, a, p.EntryPoint())
		p.Budget = s.sponsorship(ctx, a)
	case "Contract":
		st := s.accountState(ctx, a, bundle.EntryPoint)
		p.NoCode = st != nil && st.Code == 0
	}
	s.render(w, r, http.StatusOK, "address", page{
		Title: cmp.Or(p.Name(), p.Word()) + " " + short(a) + " · Opermit", Heading: p.Word(), Menu: addressRoles[role].Menu, Status: showing(status, p.Status), Data: p,
		Description: p.Description(),
	})
}

// Description is for the preview of a link.
func (p *addressPage) Description() string {
	if p.Total() == 0 {
		return ""
	}
	said := p.Word() + " on QMS Testnet, " + plural(p.Total(), "user operation")
	if p.Account() && p.Drawn.Included() {
		said += ", " + signed(p.Drawn)
	}
	return said + "."
}

// readAddress returns an address in lower case, as the index has it, or "". It
// reports false when it has capital letters that are not those of EIP-55.
func readAddress(s string) (string, bool) {
	digits := s
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		digits = s[2:]
	}
	a := "0x" + strings.ToLower(digits)
	if !isAddress.MatchString(a) {
		return "", false
	}
	return a, digits == a[2:] || digits == strings.ToUpper(digits) || "0x"+digits == aa.Checksum(a)
}

// addressPage is an address with the operations that name it in its role, or
// for a contract that no operation calls, with those whose validation did.
type addressPage struct {
	Address, Role string              // the role as store.Role has it
	Status        store.Status        // that all of this was loaded with
	Validates     bool                // only validations called it
	NoCode        bool                // the chain has none there, whatever it was sent
	List          string              // path of the list of its operations
	State         *bundle.Account     // nil when it is not known
	Budget        *bundle.Sponsorship // of the paymaster that the bundler has, or nil

	Ops      []store.Op // the latest
	First    store.Op
	Counts   store.Counts
	Figures  store.AddressFigures
	Sizes    []store.Size // of its included operations, in the order of the page
	Everyone []store.Size // of all addresses
	Called   int          // operations that call it, 0 for an account that only calls itself
	Drawn    store.Op     // the one whose signature an account shows
	Activity *activityChart
	Keys     []store.KeyEvent // the latest
	KeyTotal int
}

func (s *server) loadAddress(ctx context.Context, status store.Status, a, role string) (p addressPage, err error) {
	p = addressPage{Address: a, Role: role, Status: status}
	field := addressRoles[role].Field
	f, _ := filter(url.Values{field: {a}})
	if p.Counts, err = s.db.Count(ctx, f); err != nil {
		return p, err
	}
	if role != "contract" {
		if p.Called, err = s.called(ctx, a, role); err != nil {
			return p, err
		}
	} else if p.Called = p.Total(); p.Called == 0 {
		p.Validates, field, f = true, "validationCall", store.Filter{ValidationCall: a}
		if p.Counts, err = s.db.Count(ctx, f); err != nil {
			return p, err
		}
	}
	p.List = "/operations?" + field + "=" + a
	if p.Ops, err = s.db.List(ctx, f, addressOps); err != nil || len(p.Ops) == 0 {
		return p, err
	}
	first, err := s.db.First(ctx, f)
	if err != nil {
		return p, err
	}
	p.First = *first
	if p.Figures, err = s.db.Address(ctx, f); err != nil {
		return p, err
	}
	if p.Sizes, err = s.db.Sizes(ctx, f); err != nil {
		return p, err
	}
	if p.Everyone, err = s.sizes(ctx, status); err != nil {
		return p, err
	}
	p.order()
	if role == "account" {
		whole, err := s.db.OpAt(ctx, p.Drawn.TxHash, int32(p.Drawn.Index)) // with its signature
		if err != nil {
			return p, err
		}
		if len(whole) > 0 {
			p.Drawn = whole[0]
		}
		if p.Keys, p.KeyTotal, err = s.db.KeyEvents(ctx, a, keyEvents); err != nil {
			return p, err
		}
	}
	p.Activity, err = s.addressActivity(ctx, f, &p)
	return p, err
}

// order puts the most used size first, so that a new operation hardly moves a
// row, and picks the signature to draw: the latest, whose size has a row.
func (p *addressPage) order() {
	slices.SortFunc(p.Sizes, func(x, y store.Size) int { return cmp.Or(y.Ops-x.Ops, x.Bytes-y.Bytes) })
	for _, z := range p.Sizes {
		slices.SortStableFunc(z.Parts, func(x, y store.Cost) int { return y.Ops - x.Ops })
	}
	p.Drawn = p.Ops[0]
	if len(p.Sizes) == 0 {
		return
	}
	drawn := slices.MaxFunc(p.Sizes, func(x, y store.Size) int { return x.Latest.Time.Compare(y.Latest.Time) })
	p.Drawn = drawn.Latest
	if i := slices.IndexFunc(p.Sizes, func(z store.Size) bool { return z.Bytes == drawn.Bytes }); p.Account() && i >= accountSizes {
		p.Sizes = slices.Insert(slices.Delete(p.Sizes, i, i+1), accountSizes-1, drawn)
	}
}

// called counts the operations that call an address. The account of the live
// demo calls itself, which says nothing about it.
func (s *server) called(ctx context.Context, a, role string) (int, error) {
	all, err := s.db.Count(ctx, store.Filter{Target: a})
	if err != nil || role != "account" || all.Of("") == 0 {
		return all.Of(""), err
	}
	own, err := s.db.Count(ctx, store.Filter{Target: a, Sender: a})
	if err != nil || own.Of("") == all.Of("") {
		return 0, err
	}
	return all.Of(""), nil
}

// addressActivity draws the operations of the last days. A few are seen better
// in the list: it takes eight on three days, or 15 on two.
func (s *server) addressActivity(ctx context.Context, f store.Filter, p *addressPage) (*activityChart, error) {
	const day = 24 * time.Hour
	now := time.Now().UTC()
	today := now.Truncate(day)
	recent := 0
	days := p.Figures.Days
	for _, d := range days {
		recent += d.Ops
	}
	if !(recent > 7 && len(days) > 2 || recent > 14 && len(days) > 1) {
		return nil, nil
	}
	age := int(today.Sub(p.First.Time.UTC().Truncate(day)) / day)
	a := activity{Now: now, Days: min(store.Days, max(7, age+1)), Width: 354, Height: 140, Counts: days, List: p.List + "&day="}
	ops, err := s.db.Marks(ctx, f, today.AddDate(0, 0, 1-a.Days), maxDots+1)
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		a.Marks = append(a.Marks, activityMark(o))
	}
	chart := a.Draw()
	if age >= store.Days {
		chart.Note += fmt.Sprintf(", last %d days", store.Days)
	}
	return &chart, nil
}

func (p *addressPage) Total() int   { return p.Counts.Of("") }
func (p *addressPage) Name() string { return aa.Name(p.Address, p.Role) }

// EntryPoint is the one that most operations of a paymaster went to. It has the
// deposit that pays for them.
func (p *addressPage) EntryPoint() string {
	if all := p.Figures.Common["entrypoint"].Top; len(all) > 0 {
		return all[0].Value
	}
	return bundle.EntryPoint
}

func (addressPage) Explorer() string { return explorer }

// Word is the role as a word. A contract is an address with code: validation
// ran it and it is no precompile, or an operation called a function of it. One
// that was only sent something may have none.
func (p *addressPage) Word() string {
	code := true
	switch {
	case p.Role == "", p.NoCode:
		code = false
	case p.Validates:
		code = slices.ContainsFunc(p.Ops[0].ValidationCalls, func(c aa.CallStat) bool { return c.To == p.Address && c.Name == "" })
	case p.Role == "contract":
		code = slices.ContainsFunc(p.Figures.Common["function"].Top, isFunction)
	}
	if !code {
		return "Address"
	}
	return addressRoles[p.Role].Word
}

// KeyEvent names a change of its keys. Only the end of a recovery replaces them
// in an operation of another account.
func (p *addressPage) KeyEvent(e store.KeyEvent) string {
	switch {
	case e.Event == "started":
		return "Recovery started"
	case e.Event == "cancelled":
		return "Recovery cancelled"
	case e.Op.Sender != p.Address:
		return "Recovery finished"
	}
	return "Key replaced"
}

// KeyList is the list of the operations that replaced its keys. Where a recovery
// or a call that failed makes it differ from the changes, it is empty.
func (p *addressPage) KeyList() string {
	for _, f := range p.Figures.Common["function"].Top {
		if f.Value == replaceKeys && f.Ops == p.KeyTotal {
			return p.Where("call", replaceKeys)
		}
	}
	return ""
}

func (p *addressPage) IsFunction(s store.Shared) bool { return isFunction(s) }

func isFunction(s store.Shared) bool { return strings.HasPrefix(s.Value, "0x") }

// Where is the path of the list of its operations with one more filter.
func (p *addressPage) Where(filter, value string) string { return p.List + "&" + filter + "=" + value }

func (p *addressPage) Table() opTable {
	t := opTable{ID: "ops", Ops: p.Ops, Columns: addressRoles[p.Role].Columns}
	if p.Role == "contract" {
		t.Here = p.Address
	}
	return t
}

// Smallest and Largest are its signature sizes.
func (p *addressPage) Smallest() int { return slices.MinFunc(p.Sizes, bySize).Bytes }
func (p *addressPage) Largest() int  { return slices.MaxFunc(p.Sizes, bySize).Bytes }

func bySize(x, y store.Size) int { return x.Bytes - y.Bytes }

// Its cards stand on lines of the same height and have as many of them as the
// overview: six on an account, five on others.

func (p *addressPage) Account() bool { return p.Role == "account" }

// Long reports whether the signature is drawn as a field.
func (p *addressPage) Long() bool { return p.Drawn.SignatureBytes > longSignature }

// Split is the class of the row: thirds, or for an account without activity
// two cards.
func (p *addressPage) Split() string {
	switch {
	case !p.Account() || p.Activity != nil:
		return "t3"
	case p.Long():
		return "l2"
	}
	return ""
}

// Shown are the sizes that have room in the table, Hidden the others.
func (p *addressPage) Shown() []store.Size  { return p.Sizes[:p.places()] }
func (p *addressPage) Hidden() []store.Size { return p.Sizes[p.places():] }

func (p *addressPage) places() int {
	if p.Account() {
		return min(len(p.Sizes), accountSizes)
	}
	return min(len(p.Sizes), 4)
}

// HiddenSizes names them for a tooltip.
func (p *addressPage) HiddenSizes() string {
	var lines []string
	for _, z := range p.Hidden() {
		lines = append(lines, num(z.Bytes)+" bytes, "+plural(z.Ops, "operation"))
		if len(lines) == 8 && len(p.Hidden()) > 8 {
			lines = append(lines, "and "+num(len(p.Hidden())-8)+" more")
			break
		}
	}
	return strings.Join(lines, "\n")
}

// Single reports whether no size has more than one operation.
func (p *addressPage) Single() bool {
	return !slices.ContainsFunc(p.Sizes, func(z store.Size) bool { return z.Ops > 1 })
}

// Accounts are those with room in a card, Unlisted is the number of others.
func (p *addressPage) Accounts() []store.Shared {
	all := p.Figures.Common["account"].Top
	return all[:min(4, len(all))]
}

func (p *addressPage) Unlisted() int { return p.Figures.Accounts - len(p.Accounts()) }

// Functions are listed under the accounts when all have room there, or two.
func (p *addressPage) Functions() []store.Shared {
	all := p.Figures.Common["function"].Top
	room := 3 - p.Figures.Accounts
	if room < min(2, len(all)) {
		return nil
	}
	return all[:min(room, len(all))]
}

func (p *addressPage) UnlistedFunctions() int {
	return p.Figures.Common["function"].All - len(p.Functions())
}

// addressFact is a line of a card. Of several values it shows the one most
// operations have, how many these are, and how many other values there are.
type addressFact struct {
	Label    string
	Value    template.HTML
	Note     string // behind the value
	Ops      int    // that have the value, 0 when all have it
	OpsLink  string
	More     int
	MoreLink string
	MoreTip  string
}

// addressValue is one of several values.
type addressValue struct {
	Value template.HTML
	Name  string // the same as text
	Ops   int
	Link  string // to these
}

// most makes a fact of the first of all values. total is the number of
// operations that could have it.
func (p *addressPage) most(one, many string, values []addressValue, all, total int) addressFact {
	if len(values) == 0 {
		return addressFact{Label: one}
	}
	first := values[0]
	f := addressFact{Label: one, Value: first.Value}
	if first.Ops > 0 && first.Ops < total {
		f.Ops, f.OpsLink = first.Ops, first.Link
	}
	if all > 1 {
		f.Label, f.More, f.MoreLink = many, all-1, p.List
		var lines []string
		for _, v := range values[1:min(len(values), 9)] {
			lines = append(lines, v.Name+", "+plural(v.Ops, "operation"))
		}
		if hidden := all - 1 - len(lines); hidden > 0 {
			lines = append(lines, "and "+num(hidden)+" more")
		}
		f.MoreTip = strings.Join(lines, "\n")
	}
	return f
}

// parties is the fact about the addresses in another role.
func (p *addressPage) parties(role, one, many string) addressFact {
	common, field := p.Figures.Common[role], addressRoles[role].Field
	if role == "target" {
		field, role = "target", "contract"
	}
	var values []addressValue
	for _, c := range common.Top {
		var also []string
		if c.Version != "" {
			also = append(also, "Version "+c.Version)
		}
		if c.Ops < p.Total() || field == "target" {
			also = append(also, plural(c.Ops, "operation"))
		}
		values = append(values, addressValue{
			drawAddress(c.Value, role, strings.Join(also, "\n")), label(c.Value, role), c.Ops, p.Where(field, c.Value)})
	}
	return p.most(one, many, values, common.All, p.Total())
}

// Overview has the same facts in the same order for every address of a role.
func (p *addressPage) Overview() []addressFact {
	at, made := p.First.Time.UTC(), p.Account() && p.First.Factory != "" && p.First.Included()
	first := addressFact{Label: "First operation"}
	if made {
		first.Value, first.Note = link(path(p.First), at.Format("2 Jan, 15:04 UTC"), utc(at)+"\nAccount created"), "account created"
	} else {
		first.Value = link(path(p.First), at.Format("2 Jan, 15:04 UTC"), "")
	}
	entry := p.parties("entrypoint", "EntryPoint", "EntryPoints")
	bundler := p.parties("bundler", "Bundler", "Bundlers")
	paymaster := p.parties("paymaster", "Paymaster", "Paymasters")
	factory := p.parties("factory", "Factory", "Factories")
	sponsored := addressFact{Label: "Sponsored"}
	if n := p.Figures.SponsoredOps; n > 0 {
		sponsored.Value = link(p.Where("payer", store.PaidByPaymaster), plural(n, "operation"), "")
	}
	switch p.Role {
	case "account":
		if made := p.Figures.Common["factory"].Top; len(made) > 0 {
			factory.Value, factory.Ops = address(made[0].Value, "factory"), 0 // one operation creates the account
		} else {
			factory.Value = `<span class="dim" data-tip="Not created by a user operation">–</span>`
		}
		called := p.parties("target", "Call target", "Call targets")
		if self := p.Figures.Common["self"]; called.Value == "" && self.All > 0 {
			called = p.most("Call target", "", []addressValue{{Value: "<span>Itself</span>", Ops: self.Top[0].Ops}}, 1, p.Total())
		}
		return []addressFact{first, entry, bundler, paymaster, factory, called}
	case "paymaster":
		gas := addressFact{Label: "Paymaster gas", Value: dash}
		if n := p.Figures.PaymasterGas; n > 0 {
			gas.Value = template.HTML(`<span data-tip="Gas of the validatePaymasterUserOp call">` + num(n) + `</span><span class="dim">validation, median</span>`)
		}
		if b := p.Budget; b != nil { // whether it can still pay says more
			left := strings.TrimSuffix(coinText(b.Left), " QMS")
			gas = addressFact{Label: "Daily budget", Value: coin(b.Budget) + template.HTML(`<span class="dim">`+left+" left today</span>")}
		}
		return []addressFact{first, gas, entry, bundler, factory}
	case "bundler":
		return []addressFact{first, entry, paymaster, factory, sponsored}
	case "entrypoint":
		version := addressFact{Label: "Version", Value: template.HTML(escaped(p.Ops[0].Version))}
		return []addressFact{first, version, bundler, paymaster, factory}
	case "factory":
		return []addressFact{first, entry, bundler, paymaster, sponsored}
	}
	return []addressFact{first, entry, bundler, paymaster, factory}
}

func link(href, text, tip string) template.HTML {
	if tip != "" {
		tip = `" data-tip="` + escaped(tip)
	}
	return template.HTML(`<a class="lk" href="` + escaped(href) + tip + `">` + escaped(text) + "</a>")
}

// Function is the fact beside the activity of an account.
func (p *addressPage) Function() addressFact {
	common := p.Figures.Common["function"]
	var values []addressValue
	for _, c := range common.Top {
		v := addressValue{Value: p.FunctionName(c), Name: functionName(c.Value), Ops: c.Ops}
		if isFunction(c) {
			v.Link = p.Where("call", c.Value)
		}
		values = append(values, v)
	}
	return p.most("Function", "Functions", values, common.All, p.Total())
}

func functionName(value string) string {
	switch value {
	case "send":
		return "Send"
	case "empty":
		return "Empty call"
	case "batch":
		return "Batch"
	case "none":
		return "No call"
	}
	if name := aa.Function(value); name != "" {
		return name
	}
	return value
}

// FunctionName writes a function, with its selector in the tooltip.
func (p *addressPage) FunctionName(s store.Shared) template.HTML {
	name := escaped(functionName(s.Value))
	switch {
	case !isFunction(s):
		return template.HTML(name)
	case name == s.Value:
		return template.HTML(`<span class="mono cut">` + name + "</span>")
	}
	return template.HTML(`<span class="mono cut" data-tip="` + name + "\n" + escaped(s.Value) + "\n" + plural(s.Ops, "operation") + `">` + name + "</span>")
}

// SizeList is the list of its included operations with one size.
func (p *addressPage) SizeList(z store.Size) string {
	return p.Where("size", fmt.Sprint(z.Bytes)+"&outcome="+store.Included)
}

// The cells of the wide table.
func (p *addressPage) SizeAlone(z store.Size) template.HTML {
	var by template.HTML
	if z.Scheme != "" {
		by = schemeOf(z.Scheme, "", z.Latest)
	}
	return sized(sizeLink(z.Bytes, "", ""), by)
}
func (p *addressPage) Precompiles(z store.Size) template.HTML { return precompileList(z.Cost) }

// CheckedBy names the verifier of a size, or says how many there are.
func (p *addressPage) CheckedBy(z store.Size) template.HTML {
	if len(z.Parts) < 2 {
		return verifierFact(z.Cost)
	}
	text, list := checkers(z.Parts)
	return template.HTML(`<span data-tip="` + escaped(list) + `">` + escaped(text) + "</span>")
}

// Bytes is the signature that is drawn, for the script.
func (p *addressPage) Bytes() string { return base64.StdEncoding.EncodeToString(p.Drawn.Signature()) }

// Same are the included operations of all accounts with a signature size, when
// there are enough to compare with. Where one contract, or none, checked the
// signatures, it is those that the same one checked.
func (p *addressPage) Same(size store.Size) *store.Cost {
	i := slices.IndexFunc(p.Everyone, func(z store.Size) bool { return z.Bytes == size.Bytes })
	if i < 0 {
		return nil
	}
	same := p.Everyone[i].Cost
	if len(size.Parts) == 1 {
		parts := p.Everyone[i].Parts
		if i = slices.IndexFunc(parts, func(c store.Cost) bool { return c.Verifier == size.Parts[0].Verifier }); i < 0 {
			return nil
		}
		same = parts[i]
	}
	if same.Ops < 3 {
		return nil
	}
	return &same
}

// SizeCell is a size and its scheme, or what checked it, for the narrow table.
// The page of a verifier says the scheme alone.
func (p *addressPage) SizeCell(z store.Size) template.HTML {
	by, name := signedWith(z.Scheme, z.Latest), verifierName(z.Cost)
	switch {
	case p.Role == "verifier":
		by, name = "", z.Scheme
		if z.Scheme != "" {
			by = scheme(z.Scheme, "")
		}
	case len(z.Parts) > 1:
		var lines []string
		for _, c := range z.Parts {
			lines = append(lines, verifierName(c)+", "+plural(c.Ops, "operation"))
		}
		list := strings.Join(lines, "\n")
		name = plural(len(z.Parts), "verifier")
		by = template.HTML(`<span data-tip="` + escaped(list) + `">` + name + "</span>")
		if z.Scheme != "" {
			by = schemeOf(z.Scheme, list, z.Latest)
		}
	}
	return sized(sizeLink(z.Bytes, "", name), by)
}

func sized(size, by template.HTML) template.HTML {
	return `<span class="sig"><span>` + size + `</span> <span class="by">` + by + "</span></span>"
}

// verifierName names what checked the signatures, with their scheme, as text.
func verifierName(c store.Cost) string {
	name := ""
	if c.Scheme != "" {
		name = c.Scheme + ", "
	}
	switch {
	case c.Verifier != "":
		return name + label(c.Verifier, "contract")
	case c.OwnCode && name != "":
		return name + "account code"
	case c.OwnCode:
		return "Account code"
	}
	return "Unknown"
}

// sizeLink leads to a size on the page of all validation.
func sizeLink(bytes int, unit, also string) template.HTML {
	tip := num(bytes) + " bytes on the Validation page"
	if also != "" {
		tip += "\n" + also
	}
	to := link(fmt.Sprintf("/validation#%d", bytes), num(bytes), tip)
	if unit == "" {
		return to
	}
	return template.HTML(strings.TrimSuffix(string(to), "</a>") + `<span class="opt">` + unit + "</span></a>")
}

// SizeFacts describes one signature size: that of the signature drawn, or the
// only one there is. The median stands in the head of the page, so beside
// facts it comes again only with that of all accounts.
func (p *addressPage) SizeFacts() []addressFact {
	drawn := store.Cost{Verifier: p.Drawn.Verifier, Scheme: p.Drawn.Scheme, Latest: p.Drawn}
	z := store.Size{Bytes: p.Drawn.SignatureBytes, Cost: drawn, Parts: []store.Cost{drawn}}
	values := []addressValue{{Value: sizeLink(z.Bytes, " bytes", "")}}
	sizes := slices.Clone(p.Sizes) // that of the signature drawn comes first
	if i := slices.IndexFunc(sizes, func(x store.Size) bool { return x.Bytes == p.Drawn.SignatureBytes }); i > 0 {
		sizes = slices.Insert(slices.Delete(sizes, i, i+1), 0, p.Sizes[i])
	}
	if len(sizes) > 0 {
		z, values = sizes[0], nil
	}
	for _, x := range sizes {
		values = append(values, addressValue{sizeLink(x.Bytes, " bytes", ""), num(x.Bytes) + " bytes", x.Ops, p.SizeList(x)})
	}
	size := p.most("Signature size", "Signature size", values, len(values), p.Total())
	own := p.Role == "verifier"
	switch {
	case z.Scheme == "":
	case own: // it does not check the ECDSA key beside it
		size.Value += `<span class="by">` + scheme(z.Scheme, "") + "</span>"
	default:
		size.Value += `<span class="by">` + schemeOf(z.Scheme, "", z.Latest) + "</span>"
	}
	facts := []addressFact{size}

	if !own {
		var by []addressValue
		for _, c := range z.Parts {
			v := addressValue{verifierFact(c), verifierName(c), c.Ops, p.SizeList(z) + "&verifier=" + cmp.Or(c.Verifier, store.None)}
			by = append(by, v)
		}
		facts = append(facts, p.most("Verifier", "Verifiers", by, len(by), z.Ops))
	}
	facts = append(facts, addressFact{Label: "Precompiles", Value: "<span>" + precompileList(z.Cost) + "</span>"})
	same := p.Same(z)
	compare := p.Account() || !own && same != nil && same.Ops > z.Ops
	if own {
		all := 0.0
		for _, x := range p.Everyone {
			all += x.Gas
		}
		facts = append(facts, addressFact{Label: "Lowest gas", Value: gasAmount(z.Low)}, addressFact{Label: "Highest gas", Value: gasAmount(z.High)},
			addressFact{Label: "Share", Value: template.HTML(escaped(percentOf(z.Gas, 100*z.Gas/all)) + `<span class="dim">of all validation gas</span>`)})
	}
	if compare || p.Role == "paymaster" {
		name := "Median gas"
		if z.Ops < 2 {
			name = "Validation gas"
		}
		facts = append(facts, addressFact{Label: name, Value: gasAmount(z.Median)})
	}
	if compare {
		f := addressFact{Label: "All accounts", Value: dash}
		if same != nil {
			tip, list := "this signature size", fmt.Sprintf("/operations?size=%d&outcome=%s", z.Bytes, store.Included)
			if len(z.Parts) == 1 {
				tip, list = tip+" and verifier", list+"&verifier="+cmp.Or(same.Verifier, store.None)
			}
			f.Value = template.HTML(`<span data-tip="Median of all included operations with ` + tip + `">` + num(same.Median) + "</span>")
			f.Ops, f.OpsLink = same.Ops, list
		}
		facts = append(facts, f)
	}
	return facts
}

func gasAmount(gas int64) template.HTML {
	if gas == 0 {
		return dash
	}
	return "<span>" + od(gasTone(gas)) + template.HTML(num(gas)) + "</span>"
}

// verifierFact is checkedBy for a fact, which explains account code.
func verifierFact(c store.Cost) template.HTML {
	if c.OwnCode {
		return accountCode
	}
	return checkedBy(c)
}

// precompileList names those that validation called. Many calls of one are what
// the validation costs, so their number is said.
func precompileList(c store.Cost) template.HTML {
	var all []string
	for _, p := range c.Precompiles {
		calls := plural(p.Most, "call")
		if p.Least < p.Most {
			calls = num(p.Least) + " to " + calls
		}
		text := `<span class="mono">` + escaped(p.Name) + "</span>"
		if p.Most > 9 {
			text += `<span class="dim">, ` + calls + "</span>"
		}
		all = append(all, `<span data-tip="`+escaped(p.Name)+"\n"+calls+` per operation">`+text+"</span>")
	}
	switch {
	case len(all) > 0:
		return template.HTML(strings.Join(all, ", "))
	case len(c.Latest.ValidationCalls) > 0:
		return `<span class="dim">None</span>`
	}
	return dash
}

const (
	stateWait = 700 * time.Millisecond // a page is not held up for longer
	stateRuns = 4                      // questions to the bundle process at a time
)

var stateSlots = make(chan struct{}, stateRuns)

// accountState asks the bundle process, which has the node, for the state of an
// address: balance, code and so on, and the deposit it has in an EntryPoint.
// Visitors who ask for the same one share an answer. It is nil when there is none
// in time.
func (s *server) accountState(ctx context.Context, address, entryPoint string) *bundle.Account {
	if s.bundler == nil {
		return nil
	}
	a, err := cached(ctx, s.cache.visitors(), "state "+address+" "+entryPoint, func(ctx context.Context) (*bundle.Account, error) {
		select {
		case stateSlots <- struct{}{}:
			defer func() { <-stateSlots }()
		default:
			return nil, errors.New("too many questions")
		}
		ctx, cancel := context.WithTimeout(ctx, stateWait)
		defer cancel()
		a := &bundle.Account{}
		return a, s.bundler.get(ctx, "/account/"+address+"?entryPoint="+entryPoint, a)
	})
	if err != nil {
		return nil
	}
	return a
}

// sponsorship is what the bundler still pays today through a paymaster, or nil
// when it is not the bundler's or there is no answer in time.
func (s *server) sponsorship(ctx context.Context, paymaster string) *bundle.Sponsorship {
	if s.bundler == nil {
		return nil
	}
	status, err := s.bundlerStatus(ctx)
	if err != nil || status.Sponsorship == nil || status.Sponsorship.Paymaster != paymaster {
		return nil
	}
	return status.Sponsorship
}
