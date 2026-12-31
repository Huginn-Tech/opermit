package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"html"
	"html/template"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The pages of one operation, one bundle transaction and one block.

// opPage is what the page of an operation shows. Its text comes from methods,
// which the template calls where the text stands.
type opPage struct {
	store.Op
	store.Related
	Attempts  []store.Op        // every record with this hash, oldest first; nil for a single one
	Fields    map[string]string // of the user operation, as the RPC names them
	Moved     transfers
	finalized int64
}

// op serves /tx/{hash}/{index}, one inclusion of an operation, and /op/{hash},
// which shows the first one that counts.
func (s *server) op(w http.ResponseWriter, r *http.Request) {
	hash, at := strings.ToLower(r.PathValue("hash")), r.PathValue("index")
	if !isHash.MatchString(hash) {
		s.missing(w, r, "User operation", hash, "A hash is 0x and 64 characters.")
		return
	}
	if at == "" {
		accepted, err := s.pending(r.Context(), hash)
		if err != nil {
			s.fail(w, err)
			return
		}
		if accepted != nil {
			s.waiting(w, r, http.StatusOK, waitPage{hash, accepted})
			return
		}
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var ops []store.Op
	if at == "" {
		ops, err = s.db.OpsByHash(r.Context(), hash)
	} else {
		index, bad := strconv.ParseUint(at, 10, 31)
		if bad != nil {
			s.missing(w, r, "User operation", hash, "This is not an index.")
			return
		}
		ops, err = s.db.OpAt(r.Context(), hash, int32(index))
	}
	switch {
	case err != nil:
		s.fail(w, err)
		return
	case len(ops) == 0 && at != "":
		s.missing(w, r, "User operation", hash, "This transaction has no user operation at index "+at+".")
		return
	case len(ops) == 0:
		switch bundled, err := s.bundle(r.Context(), status, hash); {
		case err != nil:
			s.fail(w, err)
		case bundled.Total > 0:
			elsewhere(w, r, "/tx/"+hash)
		default:
			s.waiting(w, r, http.StatusNotFound, waitPage{hash, nil})
		}
		return
	}
	p := opPage{Op: ops[0], finalized: status.Finalized}
	if at != "" && p.Hash != "" {
		if ops, err = s.db.OpsByHash(r.Context(), p.Hash); err != nil {
			s.fail(w, err)
			return
		}
	}
	if len(ops) > 1 && ops[0].EntryPoint == p.EntryPoint {
		p.Attempts = ops
		slices.SortStableFunc(p.Attempts, func(a, b store.Op) int {
			return cmp.Or(cmp.Compare(a.Block, b.Block), cmp.Compare(a.TxIndex, b.TxIndex))
		})
	}
	p.Related, err = kept(r.Context(), s.cache.visitors(), status, "related "+p.TxHash+num(p.Index), func(ctx context.Context) (store.Related, error) { return s.db.Related(ctx, p.Op) })
	if err != nil {
		s.fail(w, err)
		return
	}
	if p.Moved, err = s.transfers(r.Context(), p.Op); err != nil {
		s.fail(w, err)
		return
	}
	json.Unmarshal(p.UserOp, &p.Fields)
	s.render(w, r, http.StatusOK, "op", page{
		Title: "Operation " + short(p.Hash) + " · Opermit", Heading: "User operation", Menu: "User operations", Description: p.Description(), Preview: p.Preview(), Data: p, Status: status,
	})
}

// Description says what happened in the preview of a link. A chat keeps what it
// has read, so there is none before the block is final and the call is known.
func (p opPage) Description() string {
	if p.Block > p.finalized || p.Call == nil {
		return ""
	}
	said := []string{word(p.Outcome) + "."}
	if why := p.Why(); why != nil {
		said[0] = word(p.Outcome) + ": " + strings.TrimSuffix(why.Label, ".") + "."
	}
	facts := []string{plain(call(p.Op, ""))}
	if p.Factory != "" && p.Included() {
		facts = append(facts, "account created")
	}
	facts = append(facts, signed(p.Op))
	if p.ValidationGas > 0 {
		facts = append(facts, num(p.ValidationGas)+" validation gas")
	}
	switch p.Payer() {
	case store.PaidByPaymaster:
		facts = append(facts, "fee paid by "+label(p.Paymaster, "paymaster"))
	case store.PaidByAccount:
		facts = append(facts, "fee paid by the account")
	}
	said = append(said, strings.Join(facts, ", ")+".")
	for _, s := range p.Followed() {
		said = append(said, plain(s))
	}
	return strings.Join(said, " ")
}

// Preview is the title of that preview: the function called, where Description
// names it too. Sending an amount is none, and its words would read as a payment
// to the hash behind them.
func (p opPage) Preview() string {
	if p.Block > p.finalized || p.Call == nil || aa.Function(p.Call.Selector) == "" {
		return ""
	}
	return aa.Function(p.Call.Selector) + " " + short(p.Hash) + " · Opermit"
}

// signed is the signature in words.
func signed(o store.Op) string {
	size := "signature of " + plural(o.SignatureBytes, "byte")
	switch {
	case o.Scheme == "":
		return size
	case bothSigned(o):
		return o.Scheme + " and ECDSA " + size
	}
	return o.Scheme + " " + size
}

var tag = regexp.MustCompile("<[^>]*>")

// plain is the text of a piece of a page.
func plain(piece template.HTML) string {
	return html.UnescapeString(tag.ReplaceAllString(string(piece), ""))
}

// Place names an operation whose hash the chain never revealed.
func (p opPage) Place() string { return "Operation " + num(p.Index+1) + " of its bundle" }

func (p opPage) Attempt(i int) string { return num(i+1) + " of " + num(len(p.Attempts)) }

func (p opPage) NeighbourTable() template.HTML {
	return opTable{Ops: p.Neighbours, Columns: addressRoles["account"].Columns, Current: path(p.Op)}.Draw()
}

// Simulated tells whether the page links to the simulation: an operation that
// failed on the EntryPoint of the bundler can be tried again with other values.
func (p opPage) Simulated() bool {
	return p.Hash != "" && p.EntryPoint == bundle.EntryPoint && (p.Outcome == aa.Failed || p.Outcome == aa.Reverted)
}

// Charged reports whether the operation paid for gas of its own.
func (p opPage) Charged() bool { return p.Included() && p.GasUsed > 0 }

// Meaning says what the reason means and what it was about.
func (p opPage) Meaning() []template.HTML {
	reason := p.Why()
	if reason == nil {
		if p.Outcome == aa.NotExecuted {
			return []template.HTML{"No result was recorded."}
		}
		return nil
	}
	var said []template.HTML
	if reason.Meaning != "" {
		said = append(said, template.HTML(escaped(reason.Meaning)))
	}
	if unpaid.MatchString(reason.Raw) {
		payer := "The account"
		if reason.Code == "AA31" {
			payer = "The paymaster's deposit"
		}
		said = []template.HTML{template.HTML(payer + " did not cover the operation's highest fee of " + coinText(p.highestFee()) + ".")}
	}
	if p.Outcome == aa.Failed {
		if limit := p.usedUp(); limit > 0 {
			said = []template.HTML{template.HTML("The call used up its gas limit of " + num(limit) + ".")}
		}
		if p.Calls() > 1 {
			said = append(said, "None of the calls had any effect.")
		}
		if p.GasCost != "0" && p.Paymaster != "" {
			said = append(said, "The paymaster paid the fee.")
		} else if p.GasCost != "0" {
			said = append(said, "The account paid the fee.")
		}
		return said
	}
	nonce := template.HTML(num(p.Sequence()))
	switch {
	case reason.Code != "AA25" && reason.Raw != "EntryPoint: invalid nonce":
	case p.NonceUsed != nil && p.NonceUsed.Block <= p.Block && p.NonceUsed.Hash == p.Hash:
		said = append(said, "This operation was included in block "+block(p.NonceUsed.Block)+".")
	case p.NonceUsed != nil && p.NonceUsed.Block <= p.Block:
		said = append(said, "Nonce "+nonce+" was used by "+operationLink(*p.NonceUsed)+" in block "+block(p.NonceUsed.Block)+".")
	case p.LastNonce != "":
		said = append(said, template.HTML("Last included nonce before this block: "+num(p.LastNonce)+"."))
	}
	if reason.Code == "AA10" && p.Created != nil {
		said = append(said, "The account was created in block "+block(p.Created.Block)+".")
	}
	return said
}

// unpaid are the reasons of an operation whose highest fee was not there.
var unpaid = regexp.MustCompile("^AA[23]1 |: prefund failed$|: failed to pay missing funds$")

// highestFee is what the EntryPoint holds for an operation before it runs, in
// wei. Version 0.6 has one limit for all that a paymaster does.
func (p opPage) highestFee() string {
	sum := new(big.Int)
	for _, name := range []string{"callGasLimit", "verificationGasLimit", "preVerificationGas", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit"} {
		sum.Add(sum, p.number(name))
	}
	if p.Version == "0.6" && p.Paymaster != "" {
		sum.Add(sum, new(big.Int).Lsh(p.number("verificationGasLimit"), 1))
	}
	return sum.Mul(sum, p.number("maxFeePerGas")).String()
}

// Followed says what the revert of the bundle meant for the operation.
func (p opPage) Followed() []template.HTML {
	if p.Outcome != aa.Reverted {
		return nil
	}
	var said []template.HTML
	if p.FailedOp >= 0 && p.FailedOp != p.Index {
		cause := p.Op
		cause.Index = p.FailedOp
		said = append(said, template.HTML(`<a class="lk" href="`+path(cause)+`">Operation `+num(p.FailedOp+1)+`</a> of this bundle caused the revert.`))
	}
	said = append(said, "State changes were rolled back. The bundler paid the transaction fee.")
	if used := p.NonceUsed; used != nil && used.Block > p.Block {
		if used.Hash == p.Hash {
			said = append(said, "This operation was included later, in block "+block(used.Block)+".")
		} else {
			said = append(said, "Nonce "+template.HTML(num(p.Sequence()))+" was used later by "+operationLink(*used)+" in block "+block(used.Block)+".")
		}
	}
	return said
}

// ValidationShare is the part of the gas used that validation took.
func (p opPage) ValidationShare() string { return pct(float64(p.ValidationGas), float64(p.GasUsed)) }

// asked is one call the account was asked to make. Text stands for one that
// has nothing to show.
type asked struct {
	Nth    int // of a batch, from 1
	Failed bool
	Text   string
	Own    bool // a function of the account itself
	To     string
	Self   bool   // To is the account
	Value  string // wei
	Data   []byte
}

// The top of the page shows the first calls of a batch, its call data more.
const (
	callsShown  = 5
	callsListed = 50
)

// maxUint256 is what an approval without a limit asks for.
const maxUint256 = "115792089237316195423570985008687907853269984665640564039457584007913129639935"

func (p opPage) callData() []byte { return eth.Bytes(p.Fields["callData"]) }

func (p opPage) requests(limit int) []asked {
	data := p.callData()
	c := aa.DecodeCall(data)
	switch c.Kind {
	case "none":
		return []asked{{Text: "No call"}}
	case "own":
		return []asked{{Own: true, Data: data}}
	}
	var all []asked
	for i, inner := range aa.InnerCalls(data, limit) {
		a := asked{To: inner.To, Self: inner.To == p.Sender, Value: inner.Value, Data: inner.Data}
		if c.Kind == "batch" {
			a.Nth, a.Failed = i+1, p.Call != nil && p.Call.Failed == i+1
		}
		all = append(all, a)
	}
	if all == nil { // the calls of a batch that could not be told apart
		return []asked{{Text: plural(c.Count, "call"), Value: c.Value}}
	}
	return all
}

func (p opPage) Requests() []asked { return p.requests(callsShown) }
func (p opPage) Listed() []asked   { return p.requests(callsListed) }

// Calls is how many calls a batch has, or 0 when the operation is not one.
func (p opPage) Calls() int { return aa.DecodeCall(p.callData()).Count }

// CallsLeft is how many of them the top of the page leaves out.
func (p opPage) CallsLeft() int { return p.Calls() - callsShown }

// Folded reports whether the calls of a batch stand in one line at first: where
// somebody has waited for the operation, nothing below may move when it comes.
func (p opPage) Folded() bool { return p.Calls() > 1 && time.Since(p.Time) < time.Minute }

// AccountFunction is the function of the account that was called.
func (p opPage) AccountFunction() string { return asked{Data: p.callData()}.Function() }

func (c asked) selector() string {
	if c.Message() != "" {
		return ""
	}
	return aa.InnerCall{Data: c.Data}.Selector()
}

// Name is the function without its arguments, empty when it is not known.
func (c asked) Name() string { return aa.Function(c.selector()) }

// Function is the function with the types of its arguments, or its selector.
func (c asked) Function() string { return cmp.Or(aa.Functions[c.selector()], c.selector()) }

func (c asked) Args() []aa.Argument {
	if c.Message() != "" {
		return nil
	}
	return aa.Arguments(c.Data)
}

// identity returns the data it is called with: a call that only says something.
const identity = "0x0000000000000000000000000000000000000004"

// Message is the text sent to identity, empty when it is not one short line.
func (c asked) Message() string {
	text := string(c.Data)
	if c.To != identity || len(text) > 100 || strings.ContainsFunc(text, func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }) {
		return ""
	}
	return text
}

// Sends reports whether the call moves an amount.
func (c asked) Sends() bool { return c.Value != "" && c.Value != "0" }

// Amount is the value with all its digits.
func (c asked) Amount() template.HTML {
	short, all := sent(c.Value)
	return template.HTML(`<span data-tip="` + num(c.Value) + ` wei">` + cmp.Or(all, short) + ` QMS</span>`)
}

// Argument writes one value of an argument.
func (c asked) Argument(kind, value string) template.HTML {
	switch {
	case strings.HasPrefix(kind, "address"):
		return address(value, "contract", "full")
	case value == maxUint256:
		return `Maximum <span class="dim">2^256 - 1</span>`
	case strings.HasPrefix(kind, "uint"):
		return template.HTML(num(value))
	}
	return template.HTML(`<span class="mono">` + value + `</span>`) // hex
}

// Asks says how much a call asks for, and for whom or what. It is empty but for
// functions whose arguments mean the same everywhere, and for tokens whose
// decimals are known.
func (p opPage) Asks(c asked) template.HTML {
	args := c.Args()
	if args == nil {
		return ""
	}
	amount := func(i int) template.HTML { return tokens(args[i].Values[0], p.unit(c, args, i)) }
	party := func() template.HTML {
		if args[0].Values[0] == p.Sender {
			return "itself"
		}
		return address(args[0].Values[0], "contract", "plain")
	}
	switch c.Function() {
	case "transfer(address,uint256)", "withdrawTo(address,uint256)":
		return asks(amount(1), "to", party())
	case "approve(address,uint256)":
		return asks(amount(1), "for", party())
	case "withdraw(uint256)":
		return amount(0)
	case swapForTokens, swapForQMS:
		return asks(amount(0), "for at least", amount(1))
	case qmsForTokens: // the amount of QMS is the value of the call
		if least := amount(0); least != "" {
			return `<span class="dim">for at least</span> ` + least
		}
	}
	return ""
}

const (
	swapForTokens = "swapExactTokensForTokens(uint256,uint256,address[],address,uint256)"
	swapForQMS    = "swapExactTokensForETH(uint256,uint256,address[],address,uint256)"
	qmsForTokens  = "swapExactETHForTokens(uint256,address[],address,uint256)"
)

// unit is the token that an argument counts, as far as it is known.
func (p opPage) unit(c asked, args []aa.Argument, i int) aa.Token {
	qms := aa.Token{Symbol: "QMS", Decimals: 18}
	switch args[i].Name {
	case "value", "amount":
		return aa.Tokens[c.To]
	case "withdrawAmount":
		if c.To == p.EntryPoint { // of another contract it can be a token
			return qms
		}
	case "amountETHMin":
		return qms
	case "amountTokenDesired", "amountTokenMin", "amountADesired", "amountAMin":
		return aa.Tokens[args[0].Values[0]]
	case "amountBDesired", "amountBMin":
		return aa.Tokens[args[1].Values[0]]
	case "amountIn", "amountOutMin":
		j := slices.IndexFunc(args, func(a aa.Argument) bool { return a.Name == "path" })
		path := args[j].Values
		switch {
		case len(path) == 0:
		case args[i].Name == "amountIn":
			return aa.Tokens[path[0]]
		case len(path) == 1 || args[j].More > 0: // no end to be seen
		case c.Function() == swapForQMS:
			return qms
		default:
			return aa.Tokens[path[len(path)-1]]
		}
	}
	return aa.Token{}
}

// Reads is an argument in other words: an amount with its symbol, or a time.
func (p opPage) Reads(c asked, args []aa.Argument, i int) template.HTML {
	if len(args[i].Values) != 1 || args[i].Values[0] == maxUint256 {
		return ""
	}
	if args[i].Name == "deadline" {
		// Some callers leave it open with a number that is no time.
		if s, err := strconv.ParseInt(args[i].Values[0], 10, 64); err == nil && s < 1e11 {
			return template.HTML(utc(time.Unix(s, 0)))
		}
		return ""
	}
	return tokens(args[i].Values[0], p.unit(c, args, i))
}

// asks joins an amount and what it is for, as far as both are known.
func asks(amount template.HTML, word string, what template.HTML) template.HTML {
	if amount == "" || what == "" {
		return amount
	}
	return amount + template.HTML(` <span class="dim">`+word+`</span> `) + what
}

// tokens writes an amount with its symbol, or nothing for an unknown token.
func tokens(value string, t aa.Token) template.HTML {
	switch {
	case t.Symbol == "":
		return ""
	case value == maxUint256:
		return template.HTML(`<span data-tip="2^256 - 1">Maximum</span> ` + t.Symbol)
	}
	amount := transfer{store.Transfer{Value: value}, bundle.TokenInfo{Decimals: &t.Decimals}}.Amount()
	return amount + template.HTML(" "+t.Symbol)
}

// Precompiles are the precompiled contracts that validation called.
func (p opPage) Precompiles() []aa.CallStat {
	var all []aa.CallStat
	for _, c := range p.ValidationCalls {
		if c.Name != "" && c.To != "" {
			all = append(all, c)
		}
	}
	return all
}

// bothSigned reports whether a precompile checked an ECDSA signature beside the
// one of the verifier.
func bothSigned(o store.Op) bool {
	return o.Verifier != "" && slices.ContainsFunc(o.ValidationCalls, func(c aa.CallStat) bool { return (c.Name == "ecrecover" || c.Name == "p256verify") && c.To != "" })
}

const accountCode = `<span class="dim" data-tip="No separate verifier contract was called">Account code</span>`

// Checked says who checked the signature, or is empty. The scheme is known of a
// signature that was accepted.
func (p opPage) Checked() template.HTML {
	if p.Scheme != "" {
		// With both named the line has no room for the verifier, which the
		// tooltip has.
		if bothSigned(p.Op) {
			return `<span class="scheme">` + signedWith(p.Scheme, p.Op) + `</span>`
		}
		by := template.HTML("account code")
		if p.Verifier != "" {
			by = address(p.Verifier, "contract", "copy")
		}
		return `<span class="scheme">` + link("/operations?scheme="+url.QueryEscape(p.Scheme), p.Scheme, "") + `, </span>` + by
	}
	switch {
	case p.Verifier != "" && aa.Name(p.Verifier, "contract") == "" && p.Drawn():
		return `<span class="dim">Verifier</span> ` + address(p.Verifier, "contract", "copy")
	case p.Verifier != "":
		return address(p.Verifier, "contract", "copy")
	case p.OwnCode():
		return accountCode
	case !p.Included() && len(p.ValidationCalls) > 0 && p.VerifierElsewhere && p.Drawn():
		return `<span class="dim" data-tip="The verifier was not called">Verifier not reached</span>`
	case !p.Included() && len(p.ValidationCalls) > 0 && p.VerifierElsewhere:
		return `<span class="dim" data-tip="The verifier was not called">Not reached</span>`
	}
	return ""
}

// Minute is the time without its seconds, for a narrow place.
func (p opPage) Minute() string { return p.Time.UTC().Format("2 Jan 2006, 15:04 UTC") }

// drawnBytes is where a signature is too large to be drawn.
const drawnBytes = 9000

// Drawn reports whether the signature has a place of its own: a short one is a
// line among the facts.
func (p opPage) Drawn() bool {
	return p.SignatureBytes > longSignature && p.SignatureBytes < drawnBytes
}

// SignatureData is what the canvas draws.
func (p opPage) SignatureData() string {
	return base64.StdEncoding.EncodeToString(p.Op.Signature())
}

// Price is what a unit of gas cost, in wei.
func (p opPage) Price() string {
	cost, ok := new(big.Int).SetString(p.GasCost, 10)
	if !ok || p.GasUsed == 0 {
		return ""
	}
	return cost.Quo(cost, big.NewInt(p.GasUsed)).String()
}

// gasRow is one phase of the operation, or one call of its validation.
type gasRow struct {
	Name  string
	Used  int64
	Of    int64 // all gas the bars are a share of
	Limit int64 // of the same gas, or 0
	Tone  string
	Class string
	// Median of the operations with this signature size and verifier, or 0.
	Median int64
	Tip    string
	Call   *aa.CallStat
	page   *opPage
}

// Bar draws the share, which a screen reader is told in figures.
func (g gasRow) Bar() template.HTML {
	tone := g.Tone
	if g.Call != nil {
		tone += " thin"
	}
	return drawBar(g.Used, g.Of, tone) + `<span class="vh">` + template.HTML(template.HTMLEscapeString(g.Share())) + `</span>`
}

func (g gasRow) Share() string {
	if g.Used > 0 && float64(g.Used)/float64(g.Of) < 0.0005 {
		return "<0.1%"
	}
	return pct(float64(g.Used), float64(g.Of))
}

func (g gasRow) OfLimit() string { return pct(float64(g.Used), float64(g.Limit)) }

func (g gasRow) Dial() template.HTML { return drawDial(g.Used, g.Limit, g.Tone) }

// Who is the contract a call of the validation went to.
func (g gasRow) Who() template.HTML {
	switch c := g.Call; {
	case c.To == "":
		return "Other calls"
	case c.Name != "":
		return template.HTML(`<span class="mono" translate="no">` + escaped(c.Name) + `</span>`)
	case c.To == g.page.EntryPoint && c.Selector == "":
		return "EntryPoint"
	case c.To == g.page.Sender:
		return "This account"
	case aa.IsVerifier(c.To) && aa.Name(c.To, "contract") == "":
		return address(c.To, "contract") + ` <span class="dim">Verifier</span>`
	default:
		return address(c.To, "contract")
	}
}

// What is what the call was for.
func (g gasRow) What() template.HTML {
	switch c := g.Call; {
	case c.To == "":
		return ""
	case c.Name != "":
		return "precompile"
	case c.Selector == "" && c.To == g.page.EntryPoint:
		return "prefund"
	case aa.DataOnly(c.To):
		return `<span data-tip="Hash function of ML-DSA-44&#10;Called with data only, without a function selector">hash</span>`
	case c.Selector == "":
		return ""
	default:
		return template.HTML(`<span class="mono" translate="no">` + escaped(cmp.Or(aa.Function(c.Selector), c.Selector)) + `</span>`)
	}
}

// number reads a field that holds one; one that the operation does not have is 0.
func (p opPage) number(field string) *big.Int {
	n, ok := new(big.Int).SetString(strings.TrimPrefix(p.Fields[field], "0x"), 16)
	if !ok {
		return new(big.Int)
	}
	return n
}

// limit reads a gas limit. One too large for a number limits nothing.
func (p opPage) limit(field string) int64 {
	n := p.number(field)
	if !n.IsInt64() {
		return 0
	}
	return n.Int64()
}

// rest is the gas of the call and the EntryPoint's own work: what the measured
// phases leave.
func (p opPage) rest() int64 {
	return p.GasUsed - p.ValidationGas - p.PaymasterValidationGas - p.limit("preVerificationGas")
}

// usedUp is the gas limit of a call that ran out of gas at it, or 0.
func (p opPage) usedUp() int64 {
	limit := p.limit("callGasLimit")
	if p.Outcome != aa.Failed || p.Reason != aa.OutOfGas || p.ValidationGas == 0 || p.rest() < limit {
		return 0
	}
	return limit
}

// GasRows are the phases, which add up to the gas used, and under validation
// the calls it made. A limit stands only where it covers the same gas: before
// version 0.7 one limit was for several phases, and a new account's creation
// counts against the limit of its validation. The bars show the share of the gas
// used, or of the validation when the operation was not charged.
func (p opPage) GasRows() []gasRow {
	var rows []gasRow
	of := p.GasUsed
	if !p.Charged() {
		of = p.ValidationGas + p.PaymasterValidationGas
	}
	add := func(g gasRow) {
		g.Of = of
		if g.Used > g.Limit {
			g.Limit = 0
		}
		g.page = &p
		rows = append(rows, g)
	}
	if p.ValidationGas > 0 {
		validation := gasRow{Name: "Account validation", Used: p.ValidationGas, Tone: gasTone(p.ValidationGas)}
		if p.Version == "0.7" && p.Factory == "" {
			validation.Limit = p.limit("verificationGasLimit")
		}
		if len(p.ValidationCalls) > 0 {
			validation.Class = "open"
		}
		if p.SizeOps > 2 {
			validation.Class, validation.Median = strings.TrimSpace(validation.Class+" med"), p.SizeMedian
		}
		add(validation)
		for _, call := range callRows(p.ValidationCalls, validation.Tone) {
			add(call)
		}
	}
	if p.PaymasterValidationGas > 0 {
		add(gasRow{Name: "Paymaster validation", Used: p.PaymasterValidationGas, Limit: p.limit("paymasterVerificationGasLimit")})
	}
	if !p.Charged() {
		return rows
	}
	if rest := p.rest(); p.ValidationGas > 0 && rest >= 0 {
		name := "Call and overhead"
		if p.Factory != "" {
			name = "Creation, call and overhead"
		}
		// After it ran out of gas a call has none left.
		tip := ""
		if p.EntryPoint == bundle.EntryPoint && p.usedUp() == 0 {
			tip = "Includes 10% of the unused call gas, charged by the EntryPoint"
		}
		add(gasRow{Name: name, Used: rest, Tip: tip})
		add(gasRow{Name: "Pre-verification", Used: p.limit("preVerificationGas")})
	}
	add(gasRow{Name: "Gas used", Used: p.GasUsed, Class: "sum"})
	return rows
}

// callRows are the calls of a validation, the most expensive first.
func callRows(calls []aa.CallStat, tone string) []gasRow {
	calls = slices.Clone(calls)
	slices.SortStableFunc(calls, func(a, b aa.CallStat) int { return cmp.Compare(b.Gas, a.Gas) })
	var rows []gasRow
	for i := range calls {
		rows = append(rows, gasRow{Used: int64(calls[i].Gas), Tone: tone, Class: "inner", Call: &calls[i]})
	}
	if len(rows) > 0 {
		rows[len(rows)-1].Class = "inner end"
	}
	return rows
}

// Limited reports whether the table needs columns for limits.
func (p opPage) Limited() bool {
	return slices.ContainsFunc(p.GasRows(), func(g gasRow) bool { return g.Limit > 0 })
}

type field struct{ Name, Value string }

// Limits are the gas and fee fields.
func (p opPage) Limits() []field {
	var all []field
	for _, f := range [][2]string{
		{"Call gas limit", "callGasLimit"}, {"Verification gas limit", "verificationGasLimit"}, {"Pre-verification gas", "preVerificationGas"},
		{"Paymaster verification gas limit", "paymasterVerificationGasLimit"}, {"PostOp gas limit", "paymasterPostOpGasLimit"},
		{"Max fee per gas", "maxFeePerGas"}, {"Max priority fee per gas", "maxPriorityFeePerGas"},
	} {
		n, ok := new(big.Int).SetString(strings.TrimPrefix(p.Fields[f[1]], "0x"), 16)
		switch {
		case !ok:
		case strings.HasPrefix(f[0], "Max"):
			all = append(all, field{f[0], gwei(n.String())})
		default:
			all = append(all, field{f[0], num(n)})
		}
	}
	return all
}

// Bytes is the length of a field of the user operation.
func (p opPage) Bytes(name string) int { return max(0, len(p.Fields[name])-2) / 2 }

// Large reports whether the fields are too long to stand in the page, which
// would repeat them four times.
func (p opPage) Large() bool { return len(p.UserOp) > 128<<10 }

// API is where all of it is, also when the page has no room for it.
func (p opPage) API() string {
	if p.Hash == "" {
		return "/api/v1/bundles/" + p.TxHash
	}
	return "/api/v1/operations/" + p.Hash
}

type rawField struct{ Value, What, API string }

func (p opPage) Raw(name, what string) rawField {
	if p.Large() {
		return rawField{API: p.API()}
	}
	return rawField{Value: p.Fields[name], What: what}
}

// Curls are the requests that answer with this operation.
func (p opPage) Curls(base string) []string {
	method := "eth_getUserOperationByHash"
	if p.Included() {
		method = "eth_getUserOperationReceipt"
	}
	return []string{
		"curl " + base + p.API(),
		"curl " + base + "/rpc -H 'content-type: application/json' \\\n  -d '" +
			`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":["` + p.Hash + `"]}'`,
	}
}

// JSON is the operation as the API returns it.
func (p opPage) JSON() string {
	o := operations([]store.Op{p.Op}, p.finalized, true)[0]
	o.TokenTransfers, o.TokenTransferCount = p.Moved.List, p.Moved.Total
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	e.Encode(o)
	return strings.TrimSpace(b.String())
}

var (
	callLines = regexp.MustCompile(`\{\s+("to(?:ken)?"[^{}]*?)\s+\}`)
	longBytes = regexp.MustCompile(`(0x[0-9a-f]{24})[0-9a-f]{33,}([0-9a-f]{8})(&#34;,?)`)
)

// Pretty is the same to read: a line for each validation call and each transfer,
// and long bytes cut, with their length beside them.
func (p opPage) Pretty() template.HTML {
	text := callLines.ReplaceAllStringFunc(p.JSON(), func(call string) string { return strings.Join(strings.Fields(call), " ") })
	return cutBytes(text)
}

// cutBytes shows the ends of long hex in a text and how many bytes it has.
func cutBytes(text string) template.HTML {
	return template.HTML(longBytes.ReplaceAllStringFunc(escaped(text), func(s string) string {
		m := longBytes.FindStringSubmatch(s)
		return m[1] + "…" + m[2] + m[3] + " <i>" + num((len(s)-len(m[3])-2)/2) + " bytes</i>"
	}))
}

// waitPage is what is known of an operation before a block holds it. The page
// of the operation takes its place at the same address.
type waitPage struct {
	Hash     string
	Accepted *store.PoolOp // nil when the bundler does not know it
}

func (s *server) waiting(w http.ResponseWriter, r *http.Request, code int, p waitPage) {
	s.render(w, r, code, "pending", page{
		Title: "Operation " + short(p.Hash) + " · Opermit", Heading: "User operation", Menu: "User operations", Data: p,
	})
}

// Refusal is why the bundler gave the operation up, or nil. The words are ours:
// the message of a contract is shown once a block holds the operation.
func (p waitPage) Refusal() *aa.Reason {
	if p.Accepted.State != store.Dropped && p.Accepted.State != store.Failed {
		return nil
	}
	switch reason := p.Accepted.Reason; {
	case strings.HasPrefix(reason, "not included within "):
		r := &aa.Reason{Label: "N" + reason[1:], Meaning: "The operation can be sent again."}
		if until := p.Accepted.ValidUntil; until != 0 && time.Until(time.Unix(int64(until), 0)) < time.Minute {
			r.Meaning = "It needs a new signature to be sent again."
		}
		return r
	case strings.HasPrefix(reason, "replaced by "):
		return &aa.Reason{Label: "Replaced by a later operation", Meaning: "The account sent another operation with the same nonce and a higher fee."}
	case reason == "expires too soon":
		return &aa.Reason{Label: "Not included within its validity period"}
	}
	if known := aa.ReasonOf(aa.Reverted, p.Accepted.Reason); known.Meaning != "" {
		return &aa.Reason{Label: strings.TrimSuffix(known.Meaning, ".")}
	}
	if p.Accepted.State == store.Failed {
		return &aa.Reason{Label: "Bundle reverted"}
	}
	return &aa.Reason{Label: "Rejected by the bundler"}
}

// group is the operations of a bundle or of a block, with their sums.
type group struct {
	Ops              []store.Op // the ones that are drawn
	Total            int
	Accounts         int
	Bundles          int
	Failed, Reverted int
	Gas              int64  // of validation
	Charged          int    // operations that paid a fee
	Fees             string // wei
}

// maxDrawn bounds a page: a block has room for more than a thousand operations,
// each with a long reason.
const maxDrawn = 100

func groupOf(ops []store.Op) group {
	g := group{Ops: slices.Clone(ops[:min(len(ops), maxDrawn)]), Total: len(ops)}
	accounts, bundles, fees := map[string]bool{}, map[string]bool{}, new(big.Int)
	for _, o := range ops {
		accounts[o.Sender], bundles[o.TxHash] = true, true
		g.Gas += min(o.ValidationGas, bundle.MaxTransactionGas) // an EntryPoint can report more than was used
		switch o.Outcome {
		case aa.Failed:
			g.Failed++
		case aa.Reverted:
			g.Reverted++
		}
		if cost, ok := new(big.Int).SetString(o.GasCost, 10); ok && o.Included() && o.GasUsed > 0 {
			g.Charged++
			fees.Add(fees, cost)
		}
	}
	g.Accounts, g.Bundles, g.Fees = len(accounts), len(bundles), fees.String()
	return g
}

func (g group) Table(columns string) template.HTML {
	return opTable{Ops: g.Ops, Columns: columns}.Draw()
}

// txPage is what the page of a bundle shows. The bundle's own values stand in
// each of its operations.
type txPage struct {
	store.Op
	group
}

// Why explains the revert of the bundle.
func (p txPage) Why() *aa.Reason {
	if p.BundleOK {
		return nil
	}
	return aa.ReasonOf(aa.Reverted, p.BundleReason)
}

// bundle is empty when no transaction with operations has the hash. The page of
// an unknown operation asks for it with every block, so that is kept too.
func (s *server) bundle(ctx context.Context, status store.Status, hash string) (txPage, error) {
	return kept(ctx, s.cache.visitors(), status, "tx "+hash, func(ctx context.Context) (txPage, error) {
		ops, err := s.db.OpsByTx(ctx, hash)
		if len(ops) == 0 {
			return txPage{}, err
		}
		return txPage{ops[0], groupOf(ops)}, err
	})
}

// isOperation reports whether /op has a page for the hash: that of an operation
// in the index or of one the bundler has accepted.
func (s *server) isOperation(ctx context.Context, hash string) (bool, error) {
	ops, err := s.db.OpsByHash(ctx, hash)
	if err != nil || len(ops) > 0 {
		return err == nil, err
	}
	accepted, err := s.pending(ctx, hash)
	return accepted != nil, err
}

func (s *server) tx(w http.ResponseWriter, r *http.Request) {
	hash := strings.ToLower(r.PathValue("hash"))
	if !isHash.MatchString(hash) {
		s.missing(w, r, "Bundle transaction", hash, "A hash is 0x and 64 characters.")
		return
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.bundle(r.Context(), status, hash)
	if err != nil {
		s.fail(w, err)
		return
	}
	if p.Total == 0 {
		switch found, err := s.isOperation(r.Context(), hash); {
		case err != nil:
			s.fail(w, err)
		case found:
			elsewhere(w, r, "/op/"+hash)
		default:
			s.missing(w, r, "Bundle transaction", hash, "No user operations with this hash.")
		}
		return
	}
	s.render(w, r, http.StatusOK, "tx", page{
		Title: "Bundle " + short(hash) + " · Opermit", Heading: "Bundle transaction", Menu: "User operations",
		Description: "Bundle transaction on QMS Testnet, " + plural(p.Total, "user operation") + ".",
		Data:        p, Status: status,
	})
}

// blockPage is what the page of a block shows.
type blockPage struct {
	group
	Number       int64
	Hash         string    // empty when it is not known
	Time, Before time.Time // of the block and of the one before it; zero when not known
	Near         group     // the operations nearest to it
}

// Wait is the seconds since the block before, or -1.
func (p blockPage) Wait() int {
	if p.Time.IsZero() || p.Before.IsZero() {
		return -1
	}
	return int(p.Time.Sub(p.Before).Seconds())
}

func (p blockPage) Next() int64 { return p.Number + 1 }
func (p blockPage) Prev() int64 { return p.Number - 1 }

// maxBlockOps is more operations than a block has room for.
const maxBlockOps = 5000

func (s *server) block(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	if err != nil || number < 0 || number > 1e15 {
		s.missing(w, r, "Block", r.PathValue("number"), "This is not a block number.")
		return
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if number > status.Head { // a page or an operation can name a block before the status here does
		if status, err = lookup(r.Context(), &s.cache, "newest", time.Second, s.db.Status); err != nil {
			s.fail(w, err)
			return
		}
	}
	if number > status.Head {
		s.missing(w, r, "Block", r.PathValue("number"), "The latest block is "+num(status.Head)+".")
		return
	}
	p, err := kept(r.Context(), s.cache.visitors(), status, "block "+num(number), func(ctx context.Context) (blockPage, error) { return s.loadBlock(ctx, number) })
	if err != nil {
		s.fail(w, err)
		return
	}
	about := ""
	if p.Total > 0 {
		about = "Block " + num(number) + " on QMS Testnet, " + plural(p.Total, "user operation") + "."
	}
	s.render(w, r, http.StatusOK, "block", page{
		Title: "Block " + num(number) + " · Opermit", Heading: "Block " + num(number), Menu: "User operations", Description: about, Data: p, Status: status,
	})
}

func (s *server) loadBlock(ctx context.Context, number int64) (blockPage, error) {
	p := blockPage{Number: number}
	ops, err := s.db.List(ctx, store.Filter{Block: strconv.FormatInt(number, 10)}, maxBlockOps)
	if err != nil {
		return p, err
	}
	p.group = groupOf(ops)
	info, err := s.db.Block(ctx, number)
	if err != nil {
		return p, err
	}
	p.Hash, p.Time, p.Before = info.Hash, info.Time, info.Before
	p.Near.Ops, err = s.db.Near(ctx, number)
	return p, err
}
