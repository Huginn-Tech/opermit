package web

import (
	"bytes"
	"fmt"
	"html/template"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The parts of a page. A function here says what a part takes and prepares it,
// the block of the same name in parts.html is its markup. Templates call them
// through funcs, handlers directly. Values come from the chain: only a block or
// a number becomes template.HTML.

// parts is set in init: its blocks call the functions that draw it.
var parts *template.Template

var funcs template.FuncMap

func init() {
	funcs = template.FuncMap{
		"asset": asset, "menu": func() []menuItem { return menu }, "tabs": func() []menuItem { return devTabs }, "apiGroups": apiGroups, "source": func() string { return source },
		"num": num, "plural": plural, "short": short, "utc": utc, "day": day, "ago": ago,
		"coin": coin, "coinText": coinText, "gwei": gwei, "dash": func() template.HTML { return dash },
		"icon": icon, "copy": copyButton, "address": address, "words": words, "label": label, "glyph": glyph,
		"path": path, "operation": operationLink, "transaction": transaction, "blockLink": block, "age": age,
		"mark": drawMark, "stat": stat, "badge": badge, "finality": finality, "states": states,
		"call": call, "vgas": vgas, "od": od, "dot": dot, "tone": gasTone, "bar": drawBar, "box": box, "empty": empty,
	}
	parts = template.Must(template.New("").Funcs(funcs).ParseFS(files, "templates/parts.html"))
}

func draw(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := parts.ExecuteTemplate(&b, name, data); err != nil {
		panic(err) // a mistake in parts.html; the page answers with an error
	}
	return template.HTML(b.String())
}

// dash stands for a value that does not exist.
const dash template.HTML = `<span class="dim">–</span>`

// num formats an integer with thousands separators.
func num(n any) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// plural writes a count with its word; many is for a word that takes no s.
func plural(n int, word string, many ...string) string {
	switch {
	case n == 1:
	case len(many) > 0:
		word = many[0]
	default:
		word += "s"
	}
	return num(n) + " " + word
}

func short(s string) string {
	if len(s) <= 13 {
		return s
	}
	return s[:6] + "…" + s[len(s)-4:]
}

func utc(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04:05 UTC") }
func day(t time.Time) string { return t.UTC().Format("2 Jan") }

// ago is the age of t, as site.js counts it on.
func ago(t time.Time) string {
	s := max(0, int(time.Since(t).Seconds()))
	switch h := s / 3600; {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60/5*5)
	case h == 0:
		return fmt.Sprintf("%dm", s/60)
	case h < 24:
		return fmt.Sprintf("%dh %02dm", h, s%3600/60)
	case h < 240:
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	default:
		return fmt.Sprintf("%dd", h/24)
	}
}

func pct(part, whole float64) string {
	if whole == 0 {
		return "–"
	}
	return strconv.FormatFloat(part/whole*100, 'f', 1, 64) + "%"
}

func trimZeros(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// inQMS is an amount of wei in QMS, 0 when it is none.
func inQMS(wei string) float64 {
	n, ok := new(big.Float).SetString(wei)
	if !ok || n.Sign() <= 0 {
		return 0
	}
	f, _ := n.Float64()
	return f / 1e18
}

// amount writes wei in QMS with at most four significant digits, and as wei
// below 0.000001 QMS. Gwei is for the price of gas only.
func amount(wei string) (number, unit string) {
	switch f := inQMS(wei); {
	case f == 0:
		return "0", "QMS"
	case f < 1e-6:
		return num(wei), "wei"
	case f >= 1000:
		return whole(f), "QMS"
	default:
		return trimZeros(strconv.FormatFloat(f, 'f', 3-int(math.Floor(math.Log10(f))), 64)), "QMS"
	}
}

// whole writes a number without decimals. A stranger's EntryPoint can report a
// fee of any size.
func whole(f float64) string {
	s, _ := shorten(num(strconv.FormatFloat(math.Round(f), 'f', 0, 64)))
	return s
}

// coin is an amount with its unit, in QMS with the exact one as a tooltip.
// coinText is one without markup.
func coin(wei string) template.HTML {
	number, unit := amount(wei)
	tip := ""
	if unit == "QMS" && number != "0" {
		tip = num(wei) + " wei"
	}
	return drawCoin(number, unit, tip)
}
func coinText(wei string) string {
	number, unit := amount(wei)
	return number + " " + unit
}

// coinCell is an amount in a column with QMS in its head: six decimals, so that
// the column can be compared.
func coinCell(wei, tip string) template.HTML {
	number, _ := amount(wei)
	switch f := inQMS(wei); {
	case f == 0 || f >= 1000:
	case f < 1e-6:
		number = "<0.000001"
	default:
		number = strconv.FormatFloat(f, 'f', 6, 64)
	}
	return drawCoin(number, "", tip)
}

var leadingZeros = regexp.MustCompile(`^(0\.0*|<.*)`)

// drawCoin sets the zeros in front quiet: the size of an amount is seen where
// the dark digits begin.
func drawCoin(number, unit, tip string) template.HTML {
	zeros := leadingZeros.FindString(number)
	return draw("coin", map[string]string{"Zeros": zeros, "Digits": number[len(zeros):], "Unit": unit, "Tip": tip})
}

// gwei writes a gas price with its unit, which is wei below 0.001 gwei.
func gwei(wei string) string {
	n, ok := new(big.Float).SetString(wei)
	if !ok {
		return "–"
	}
	if n.Cmp(big.NewFloat(1e6)) < 0 {
		return num(wei) + " wei"
	}
	g, _ := n.Quo(n, big.NewFloat(1e9)).Float64()
	if g >= 10 {
		return whole(g) + " gwei"
	}
	return trimZeros(strconv.FormatFloat(g, 'f', 3, 64)) + " gwei"
}

// icon refers to a sign of the sprite in layout.html.
func icon(name string) template.HTML {
	size := map[string][2]int{"copy": {14, 14}, "link": {14, 14}, "find": {16, 16}, "theme": {16, 16}, "menu": {16, 16},
		"ok": {11, 9}, "back": {10, 10}, "prev": {6, 10}, "next": {6, 10}, "x": {9, 9}, "none": {9, 9}}[name]
	return template.HTML(fmt.Sprintf(`<svg class="i" width="%d" height="%d" aria-hidden="true"><use href="#i-%s"/></svg>`, size[0], size[1], name))
}

// copyButton copies value; what names it for a screen reader. A word stands in
// the button when one thing can be copied in two forms.
func copyButton(value, what string, word ...string) template.HTML {
	return draw("copy", map[string]string{"Value": value, "What": what, "Word": strings.Join(word, " ")})
}

type addressPart struct {
	Address, Name, Tail string
	Also                string // one more line for the tooltip
	Full, Plain, Copy   bool
	Mark                template.HTML
}

// address writes an address in a role (see aa.Name): its name, with the last
// four characters when others share it, or else its short form. Options: full,
// copy, plain (no link), mark. An account has its mark without asking.
func address(a, role string, options ...string) template.HTML {
	return drawAddress(a, role, "", options...)
}

func drawAddress(a, role, also string, options ...string) template.HTML {
	if a == "" {
		return dash
	}
	has := func(o string) bool { return slices.Contains(options, o) }
	p := addressPart{Address: a, Name: aa.Name(a, role), Also: also, Full: has("full"), Plain: has("plain"), Copy: has("copy")}
	if p.Name != "" {
		p.Tail = aa.Tail(a)
	}
	if role == "account" || has("mark") {
		p.Mark = glyph(a, 16)
	}
	return draw("address", p)
}

var nextWord = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// words lets a name of a contract break between its words, where it has no room.
func words(name string) template.HTML {
	return template.HTML(nextWord.ReplaceAllString(template.HTMLEscapeString(name), "$1<wbr>$2"))
}

// label is the same as plain text.
func label(a, role string) string {
	name := aa.Name(a, role)
	if name == "" {
		return short(a)
	}
	return strings.TrimSpace(name + " " + aa.Tail(a))
}

var quarters = [4]string{"M0 0H7A7 7 0 0 1 0 7Z", "M7 0V7A7 7 0 0 1 0 0Z", "M7 7H0A7 7 0 0 1 7 0Z", "M0 7V0A7 7 0 0 1 7 7Z"}

// glyph is the mark of an address: four quarter discs, turned and toned by its
// bytes.
func glyph(a string, size int) template.HTML {
	at := func(i int) int {
		if len(a) < 4+2*i {
			return 0
		}
		n, _ := strconv.ParseUint(a[2+2*i:4+2*i], 16, 8)
		return int(n)
	}
	var tones [2]string
	tone := 1 + (at(18)+at(5))%14
	for i := range 4 {
		tones[tone>>i&1] += fmt.Sprintf(`<path transform="translate(%d %d)" d="%s"/>`, 1+i%2*7, 1+i/2*7, quarters[at(i*4+2)>>3%4])
	}
	return template.HTML(fmt.Sprintf(`<svg class="glyph" width="%d" height="%d" viewBox="0 0 16 16" aria-hidden="true"><rect width="16" height="16" rx="3"/><g>%s</g><g>%s</g></svg>`,
		size, size, tones[0], tones[1]))
}

// path is the page of an operation: of this inclusion of it.
func path(o store.Op) string { return "/tx/" + o.TxHash + "/" + strconv.Itoa(o.Index) }

// operationLink is the short hash of an operation. "dot" puts its dot in front.
func operationLink(o store.Op, options ...string) template.HTML {
	if o.Hash == "" {
		return dash
	}
	return draw("operation", map[string]any{"Op": o, "Dot": slices.Contains(options, "dot")})
}

// transaction links to a bundle. Options: full, copy.
func transaction(hash string, options ...string) template.HTML {
	return draw("transaction", map[string]any{"Hash": hash, "Full": slices.Contains(options, "full"), "Copy": slices.Contains(options, "copy")})
}

func block(n int64) template.HTML {
	return template.HTML(fmt.Sprintf(`<a class="lk" href="/block/%d">%s</a>`, n, num(n)))
}

// age counts on in the browser. tail is a word behind it, such as " ago".
func age(t time.Time, tail ...string) template.HTML { return drawAge(t, 0, tail...) }

func drawAge(t time.Time, block int64, tail ...string) template.HTML {
	return draw("age", map[string]any{"Time": t.UTC(), "Block": block, "Tail": strings.Join(tail, "")})
}

// word is an outcome in the words of the pages.
func word(outcome string) string {
	switch outcome {
	case aa.Success:
		return "Success"
	case aa.Failed:
		return "Failed"
	case aa.Reverted:
		return "Bundle reverted"
	}
	return "Not executed"
}

// sign is the icon of an outcome, or of the tone of a store.State.
func sign(state string) template.HTML {
	switch state {
	case aa.Success, "ok":
		return icon("ok")
	case aa.Failed, "bad":
		return icon("x")
	case aa.Reverted, "back":
		return icon("back")
	case "wait":
		return ""
	}
	return icon("none")
}

func drawMark(outcome string) template.HTML {
	return `<i class="mark ` + template.HTML(escaped(outcome)) + `">` + sign(outcome) + `</i>`
}

// stat is a mark with its word, or with another one.
func stat(outcome string, other ...string) template.HTML {
	w := word(outcome)
	if len(other) > 0 {
		w = other[0]
	}
	return draw("stat", map[string]any{"Outcome": outcome, "Word": w, "Bad": outcome == aa.Failed || outcome == aa.Reverted})
}

func badge(outcome string) template.HTML {
	return draw("badge", map[string]any{"Outcome": outcome, "Sign": sign(outcome), "Word": word(outcome)})
}

func finality(block, finalized int64) template.HTML {
	if block <= finalized {
		return stat(aa.Success, "Finalized")
	}
	return stat("wait", "Not finalized")
}

func states(o store.Op, finalized int64) template.HTML {
	type state struct {
		store.State
		Sign template.HTML
	}
	var all []state
	for _, s := range o.States(finalized) {
		all = append(all, state{s, sign(s.Tone)})
	}
	return draw("states", all)
}

// status is the cell of a table: for a failure its reason in place of the
// outcome, which stands in the tooltip.
func status(o store.Op) template.HTML {
	r := o.Why()
	if r == nil || r.Raw == "" {
		return stat(o.Outcome)
	}
	return draw("status", map[string]any{"Outcome": o.Outcome, "Word": word(o.Outcome), "Reason": r})
}

type callPart struct {
	Text     string // of a call without a function
	Function string // or selector
	Tip      string // the function and its selector
	Amount   string // QMS sent
	Exact    string // the amount, when it was rounded
	Word     string // before the target: to or on
	Quiet    bool   // the word can go in a narrow table
	Target   template.HTML
	More     int    // calls of a batch beside its main one
	All      string // all of its calls, in words
}

// call says what an operation asked its account to do, and where. The address
// of the page (here) is not repeated.
func call(o store.Op, here string) template.HTML {
	c := o.Call
	if c == nil {
		return dash
	}
	var p callPart
	to := c.To
	switch c.Kind {
	case "none":
		p.Text = "No call"
	case "send":
		if p.Amount, p.Exact = sent(c.Value); p.Amount == "0" {
			p.Amount, p.Text = "", "Empty call"
		}
	case "batch":
		if aa.Function(c.Selector) == "" {
			p.Text = plural(c.Count, "call")
			break
		}
		p.More, p.All = c.Count-1, plural(c.Count, "call")+" on "+plural(len(to), "address", "addresses")
		to = []string{c.Main}
		fallthrough
	case "call":
		if len(to) == 1 && (asked{To: to[0], Data: eth.Bytes(c.Selector)}).Message() != "" { // its first bytes are text
			p.Text = "Message"
			break
		}
		fallthrough
	default:
		if p.Function = aa.Function(c.Selector); p.Function == "" {
			p.Function = c.Selector
		} else {
			p.Tip = p.Function + "\n" + c.Selector
		}
		if c.Kind == "own" {
			to = []string{o.Sender}
		}
	}
	switch {
	case len(to) == 0, len(to) == 1 && to[0] == here && c.Kind != "send":
	case len(to) > 1:
		p.Word, p.Target = "on", template.HTML(plural(len(to), "address", "addresses"))
	case to[0] == o.Sender:
		p.Word, p.Target = "on", "itself"
	default:
		p.Word, p.Quiet, p.Target = "on", c.Kind != "send", drawAddress(to[0], "contract", aa.Name(to[0], "contract"))
	}
	if c.Kind == "send" || p.Text == "Message" {
		p.Word = "to"
	}
	return draw("call", p)
}

// sent writes a value with at most six decimals, and in full when that left
// something out.
func sent(wei string) (amount, exact string) { return units(wei, 18) }

// units does so for an amount in the smallest unit of a token.
func units(value string, decimals int) (amount, exact string) {
	n, ok := new(big.Int).SetString(value, 10)
	if !ok || n.Sign() <= 0 {
		return "0", ""
	}
	whole, rest := new(big.Int).QuoRem(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil), new(big.Int))
	part := fmt.Sprintf(".%0*d", decimals, rest)
	if decimals == 0 {
		part = ""
	}
	exact = trimZeros(num(whole) + part)
	amount = trimZeros(num(whole) + part[:min(7, len(part))])
	if amount == exact {
		return amount, ""
	}
	if amount == "0" {
		amount = "<0.000001"
	}
	return amount, exact
}

// checker says who checked the signature: a verifier contract, or the account's
// own code with the precompile it used. Empty when the operation never came so
// far.
func checker(o store.Op) template.HTML {
	signing, tip := precompiled(o)
	if o.Verifier != "" {
		return drawAddress(o.Verifier, "contract", tip)
	}
	if !o.OwnCode() {
		return ""
	}
	return draw("own code", map[string]string{"Tip": tip, "Precompiles": signing})
}

// precompiled names the precompiles that checked the signature, or else all
// that the validation called, and has a line for the tooltip with all of them.
func precompiled(o store.Op) (names, tip string) {
	var all, signing []string
	for _, c := range o.ValidationCalls {
		if c.Name == "" || c.To == "" || slices.Contains(all, c.Name) {
			continue
		}
		all = append(all, c.Name)
		if c.Name == "ecrecover" || c.Name == "p256verify" {
			signing = append(signing, c.Name)
		}
	}
	if len(all) > 0 {
		tip = "Precompiles: " + strings.Join(all, ", ")
	}
	if len(signing) == 0 {
		signing = all
	}
	return strings.Join(signing, ", "), tip
}

// scheme names a signature scheme and leads to its operations.
func scheme(name, tip string) template.HTML {
	return draw("scheme", map[string]string{"Name": name, "Tip": tip})
}

// signedWith names the scheme of a signature, with who checked it in the
// tooltip. When the scheme is not known, it says who did.
func signedWith(name string, o store.Op) template.HTML {
	if name == "" {
		return checker(o)
	}
	tip := "Checked by the account's own code"
	if o.Verifier != "" {
		tip = "Checked by " + strings.TrimSpace(aa.Name(o.Verifier, "contract")+"\n"+o.Verifier)
	}
	if _, precompiles := precompiled(o); precompiles != "" {
		tip += "\n" + precompiles
	}
	return schemeOf(name, tip, o)
}

// schemeOf names the scheme of a signature, and ECDSA beside it when that was
// checked too.
func schemeOf(name, tip string, o store.Op) template.HTML {
	if bothSigned(o) {
		return scheme(name, tip) + ` <span class="also">+ ECDSA</span>`
	}
	return scheme(name, tip)
}

func signature(o store.Op) template.HTML {
	return draw("signature", map[string]any{"Bytes": o.SignatureBytes, "By": signedWith(o.Scheme, o)})
}

func payer(o store.Op) template.HTML {
	switch o.Payer() {
	case store.PaidByPaymaster:
		return address(o.Paymaster, "paymaster")
	case store.PaidByAccount:
		return `<span class="dim">Account</span>`
	case store.NotCharged:
		return `<span class="dim">Not charged</span>`
	}
	return `<span class="dim">Unknown</span>`
}

// dot is the class of an operation's dot: the tone of its validation gas, and
// a red ring for a failure.
func dot(o store.Op) string {
	if o.Outcome == aa.Failed || o.Outcome == aa.Reverted {
		return "bad " + gasTone(o.ValidationGas)
	}
	return gasTone(o.ValidationGas)
}

func od(class string) template.HTML {
	return template.HTML(`<i class="od ` + escaped(class) + `"></i>`)
}

// vgas is an amount of validation gas in a column.
func vgas(gas int64) template.HTML {
	if gas == 0 {
		return dash
	}
	return `<span class="vgas">` + od(gasTone(gas)) + template.HTML(num(gas)) + `</span>`
}

// opTable is the one table of operations.
type opTable struct {
	ID      string // for the parts that stay current
	Ops     []store.Op
	Columns string // keys of columns, in order
	Here    string // address of the page, not repeated in Call
	Current string // path of the operation the page is about
	Empty   string // said without rows
}

type column struct {
	Key, Head, Tip string
	Right          bool
}

var columns = []column{
	{"op", "Operation", "", false},
	{"tx", "Transaction", "Bundle transaction", false},
	{"block", "Block", "", false},
	{"account", "Account", "", false},
	{"call", "Call", "", false},
	{"status", "Status", "", false},
	{"sig", "Signature, bytes", "Size of the signature, with its scheme or verifier", false},
	{"vgas", "Validation gas", "Gas of the account's validateUserOp call, the calls inside it included", true},
	{"fee", "Fee, QMS", "", true},
	{"payer", "Fee payer", "", false},
	{"age", "Age", "", true},
}

func (t opTable) Draw() template.HTML { return draw("ops", t) }

// Heads are the columns of the table.
func (t opTable) Heads() []column {
	var out []column
	for _, key := range strings.Fields(t.Columns) {
		i := slices.IndexFunc(columns, func(c column) bool { return c.Key == key })
		out = append(out, columns[i])
	}
	return out
}

// Cell is what an operation shows in a column.
func (t opTable) Cell(o store.Op, key string) template.HTML {
	switch key {
	case "op":
		return operationLink(o)
	case "tx":
		return transaction(o.TxHash)
	case "block":
		return block(o.Block)
	case "account":
		return address(o.Sender, "account")
	case "call":
		return call(o, t.Here)
	case "status":
		return status(o)
	case "sig":
		return signature(o)
	case "vgas":
		return vgas(o.ValidationGas)
	case "fee":
		if o.GasUsed == 0 {
			return dash
		}
		by := "Account"
		if o.Paymaster != "" {
			by = "Paymaster, " + label(o.Paymaster, "paymaster")
		} else if o.Payer() == store.NotCharged {
			by = "Not charged"
		}
		return coinCell(o.GasCost, num(o.GasCost)+" wei, "+num(o.GasUsed)+" gas\nFee payer: "+by)
	case "payer":
		return payer(o)
	}
	return drawAge(o.Time, o.Block)
}

// more stands under a list that goes on. Without a Total only the button.
type more struct {
	First        int // number of the first row, counted from 1
	Shown, Total int
	Href         string // of the next page, empty on the last
}

func (m more) Draw() template.HTML { return draw("more", m) }

func box(value, what string) template.HTML {
	return draw("box", map[string]string{"Value": value, "What": what})
}

func empty(title string, text ...string) template.HTML {
	return draw("empty", map[string]string{"Title": title, "Text": strings.Join(text, " ")})
}

// latestBlock is the figure of the home page: the latest block and the ones
// before it.
type latestBlock struct {
	Number, Final int64
	Time          time.Time
	Cells         []blockCell // oldest first
}

type blockCell struct {
	Number           int64
	Class, Text, Tip string
}

// latest takes the blocks newest first, one more than it shows.
func latest(blocks []store.RecentBlock, finalized int64) latestBlock {
	if len(blocks) == 0 {
		return latestBlock{}
	}
	l := latestBlock{Number: blocks[0].Number, Final: finalized, Time: blocks[0].Time}
	for i := len(blocks) - 2; i >= 0; i-- {
		b := blocks[i]
		c := blockCell{Number: b.Number, Tip: "Block " + num(b.Number) + "\nNo user operations"}
		if b.Ops > 0 {
			c.Class, c.Text = "ops", num(min(b.Ops, 999))
			c.Tip = "Block " + num(b.Number) + "\n" + plural(b.Ops, "user operation")
		}
		if b.Failed > 0 {
			c.Tip += ", " + num(b.Failed) + " failed or reverted"
		}
		c.Tip += "\n" + plural(int(b.Time.Sub(blocks[i+1].Time).Seconds()), "second") + " after the previous block\n"
		if b.Number > finalized {
			c.Class += " open"
			c.Tip += "Not finalized"
		} else {
			c.Tip += "Finalized"
		}
		l.Cells = append(l.Cells, c)
	}
	return l
}

func (l latestBlock) Draw() template.HTML { return draw("latest", l) }
