package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math/big"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// simulatePage is an operation as text, and what the bundler would do with it.
type simulatePage struct {
	Templates []sample
	Text      string
	At        int64  // the block that is offered beside the latest
	AtTime    int64  // its time, or 0
	Latest    bool   // which is the one asked for
	Problem   string // why there is no answer
	Line      int    // of the text, that the problem or the refusal is about; 0 for none
	Answer    *simulated
}

// sample is an operation to start from.
type sample struct {
	Key, Name, Text string
	Block           int64
	Signed          string // the operation as it was signed
}

// simulated is an answer beside the operation it is for, in the form that the
// page of an operation has it.
type simulated struct {
	bundle.Simulation
	Op opPage
}

// maxForm is a text of maxCall in the encoding of a form, which writes three
// bytes for a quote or a brace.
const maxForm = 3*maxCall + 1<<10

// simulate serves /simulate: a template (?t=), an operation of the index on the
// block before its own (?h=), or the operation of the form. The text is never
// part of an address, and an answer to it is not kept.
func (s *server) simulate(w http.ResponseWriter, r *http.Request) {
	if s.bundler == nil {
		s.notFound(w, r)
		return
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	samples, err := lookup(r.Context(), &s.cache, "samples", time.Minute, s.samples)
	if err != nil {
		s.fail(w, err)
		return
	}
	p := simulatePage{Templates: samples, Latest: true}
	if r.Method == http.MethodPost {
		s.simulateForm(w, r, &p)
	} else {
		s.simulateIndexed(r, &p)
	}
	s.render(w, r, http.StatusOK, "simulate", page{
		Title: "Simulate · Opermit", Heading: "Developers", Menu: "Developers", Tab: "Simulate", Bare: true, Data: p, Status: status,
		Description: "Simulate an ERC-4337 user operation on QMS Testnet: outcome, reason, gas by phase and highest fee.",
	})
}

func (s *server) simulateForm(w http.ResponseWriter, r *http.Request, p *simulatePage) {
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if r.ParseForm() != nil {
		p.Problem = "More than 64 KB"
		return
	}
	p.Text = strings.ReplaceAll(r.PostForm.Get("op"), "\r\n", "\n")
	if len(p.Text) <= maxCall {
		p.Text = change(p.Text, strings.Fields(r.PostForm.Get("use")))
	}
	p.At, _ = strconv.ParseInt(r.PostForm.Get("at"), 10, 64)
	p.AtTime, _ = strconv.ParseInt(r.PostForm.Get("time"), 10, 64)
	block, err := strconv.ParseInt(r.PostForm.Get("block"), 10, 64)
	if p.Latest = err != nil || block <= 0; !p.Latest && p.At != block {
		p.At, p.AtTime = block, 0
	}
	s.answerText(p, func(op json.RawMessage) (*bundle.Simulation, error) {
		return s.simulation(r.Context(), &caller{addr: clientOf(r)}, op, block)
	})
}

func (s *server) simulateIndexed(r *http.Request, p *simulatePage) {
	unknown := false
	if hash := strings.ToLower(r.URL.Query().Get("h")); isHash.MatchString(hash) {
		o, err := s.simulatable(r.Context(), hash)
		if err == nil && o != nil {
			p.Text, p.At, p.Latest = string(inOrder(o.UserOp)), o.Block-1, false
			s.answerText(p, func(op json.RawMessage) (*bundle.Simulation, error) {
				return lookup(r.Context(), s.cache.visitors(), "simulated "+hash, time.Minute, func(ctx context.Context) (*bundle.Simulation, error) {
					return s.simulation(ctx, &caller{addr: clientOf(r)}, op, p.At)
				})
			})
			return
		}
		unknown = true
	}
	if len(p.Templates) == 0 {
		return
	}
	i := max(0, slices.IndexFunc(p.Templates, func(t sample) bool { return t.Key == r.URL.Query().Get("t") }))
	t := p.Templates[i]
	p.Text, p.At, p.Latest = t.Text, t.Block, false
	s.answerText(p, func(op json.RawMessage) (*bundle.Simulation, error) {
		// The state of a past block stays, so one answer serves everybody. The
		// site is the client, one for each template.
		return lookup(r.Context(), &s.cache, "sample "+t.Key, time.Hour, func(ctx context.Context) (*bundle.Simulation, error) {
			return s.simulation(ctx, &caller{addr: netip.PrefixFrom(netip.IPv4Unspecified(), i)}, op, t.Block)
		})
	})
	if unknown {
		p.Problem = "No v0.7 operation with this hash"
	}
}

// State names the block that is offered beside the latest.
func (p simulatePage) State() string {
	if p.AtTime <= 0 {
		return "Block " + num(p.At)
	}
	return "Block " + num(p.At) + ", " + day(time.Unix(p.AtTime, 0))
}

// Signed reports whether the changes give back the operation of a template,
// whose signatures are still there.
func (p simulatePage) Signed() bool {
	text := change(p.Text, strings.Fields(p.Answer.Use()))
	return slices.ContainsFunc(p.Templates, func(t sample) bool { return t.Signed == text })
}

// Current reports whether the text is that of a template.
func (p simulatePage) Current(t sample) bool { return p.Text == t.Text }

// simulation has the bundler simulate an operation on the state after a block,
// or on the latest one when it is 0.
func (s *server) simulation(ctx context.Context, c *caller, op json.RawMessage, block int64) (*bundle.Simulation, error) {
	at := "latest"
	if block > 0 {
		at = quantity(block)
	}
	params, err := json.Marshal([]any{op, entryPoint, at})
	if err != nil {
		return nil, err
	}
	raw, err := s.bundler.forward(ctx, c, rpcRequest{Method: "opermit_simulateUserOperation", Params: params})
	if err != nil {
		return nil, err
	}
	answer := &bundle.Simulation{}
	return answer, json.Unmarshal(raw, answer)
}

// answerText reads the operation from the text and asks for its answer.
func (s *server) answerText(p *simulatePage, ask func(json.RawMessage) (*bundle.Simulation, error)) {
	op, fields, err := readOperation(p.Text)
	var answer *bundle.Simulation
	if err == nil {
		answer, err = ask(op)
	}
	var refused *aa.Rejection
	var wrong textError
	switch {
	case errors.As(err, &wrong):
		p.Problem, p.Line = wrong.message, wrong.line
	case errors.As(err, &refused):
		why := cmp.Or(refused.Message, "no reason given")
		p.Problem, p.Line = strings.ToUpper(why[:1])+why[1:], lineOf(p.Text, refused.Data["field"])
	case err != nil:
		slog.Error("simulate", "err", err)
		p.Problem = "No response. Try again shortly."
	default:
		p.Line = lineOf(p.Text, answer.Field)
		if !p.Latest {
			p.AtTime = int64(answer.BlockTime)
		}
		p.Answer = &simulated{*answer, opPage{Op: store.Op{
			Hash: answer.UserOpHash, Sender: strings.ToLower(fields["sender"]), Paymaster: strings.ToLower(fields["paymaster"]),
			EntryPoint: bundle.EntryPoint, SignatureBytes: len(eth.Bytes(fields["signature"])),
			Scheme: answer.Scheme, Verifier: answer.Verifier, ValidationCalls: answer.ValidationCalls,
		}, Fields: fields}}
	}
	if p.Problem != "" && p.Line > 0 {
		p.Problem += ", line " + num(p.Line)
	}
}

// opFields are the fields of an operation in the format of the RPC, in the
// order of ERC-7769.
var opFields = []string{
	"sender", "nonce", "factory", "factoryData", "callData", "callGasLimit", "verificationGasLimit", "preVerificationGas",
	"maxFeePerGas", "maxPriorityFeePerGas", "paymaster", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit", "paymasterData", "signature",
}

// textError says what is wrong with the text before it goes to the bundler.
type textError struct {
	message string
	line    int
}

func (e textError) Error() string { return e.message }

// readOperation finds the operation in a text, which is the operation itself,
// the parameters of a call or a whole request.
func readOperation(text string) (op json.RawMessage, fields map[string]string, err error) {
	wrong := func(message, field string) error { return textError{message, lineOf(text, field)} }
	switch {
	case strings.TrimSpace(text) == "":
		return nil, nil, wrong("No operation", "")
	case len(text) > maxCall:
		return nil, nil, wrong("More than 64 KB", "")
	}
	var syntax *json.SyntaxError
	if err := json.Unmarshal([]byte(text), &op); errors.As(err, &syntax) {
		return nil, nil, textError{"Not valid JSON", 1 + strings.Count(text[:min(int(syntax.Offset), len(text))], "\n")}
	}
	var request struct{ Params json.RawMessage }
	if json.Unmarshal(op, &request) == nil && request.Params != nil {
		op = request.Params
	}
	var params []json.RawMessage
	if json.Unmarshal(op, &params) == nil && len(params) > 0 {
		op = params[0]
		if len(params) > 1 && !strings.EqualFold(strings.Trim(string(params[1]), `"`), entryPoint) {
			return nil, nil, wrong("EntryPoint v0.7 only", "")
		}
	}
	var values map[string]any
	if json.Unmarshal(op, &values) != nil || values == nil {
		return nil, nil, wrong("No operation in this JSON", "")
	}
	for _, old := range []string{"initCode", "paymasterAndData", "accountGasLimits", "gasFees"} {
		if _, ok := values[old]; ok {
			return nil, nil, wrong(old+" is not a field of the v0.7 RPC format", old)
		}
	}
	fields = map[string]string{}
	for _, name := range opFields {
		value, ok := values[name].(string)
		if !ok && values[name] != nil {
			return nil, nil, wrong(name+" is not a string", name)
		}
		if ok {
			fields[name] = value
		}
	}
	return op, fields, nil
}

func member(field string) *regexp.Regexp {
	return regexp.MustCompile(`"` + regexp.QuoteMeta(field) + `"\s*:\s*`)
}

// lineOf is the line of a field, or 0.
func lineOf(text, field string) int {
	at := member(field).FindStringIndex(text)
	if field == "" || at == nil {
		return 0
	}
	return 1 + strings.Count(text[:at[0]], "\n")
}

var isQuantity = regexp.MustCompile(`^0x[0-9a-f]{1,64}$`)

// change writes values, each after its field, into the text and leaves the rest
// as it was typed. A field that is missing goes before the sender. This runs
// before anything is taken from the client's budget, so it is bounded: no more
// values than there are fields, and one place for each.
func change(text string, values []string) string {
	values = values[:min(len(values), 2*len(opFields))]
	for ; len(values) > 1; values = values[2:] {
		field, value := values[0], values[1]
		if !slices.Contains(opFields, field) || !isQuantity.MatchString(value) {
			continue
		}
		if at := regexp.MustCompile(member(field).String() + `("[^"]*"|null)`).FindStringIndex(text); at != nil {
			text = text[:at[0]] + `"` + field + `": "` + value + `"` + text[at[1]:]
		} else if at := member("sender").FindStringIndex(text); at != nil {
			text = text[:at[0]] + `"` + field + `": "` + value + "\",\n  " + text[at[0]:]
		}
	}
	return text
}

// writeOp writes an operation with a line for each field, or nothing when it
// has none or others than opFields.
func writeOp(fields map[string]string) json.RawMessage {
	var b bytes.Buffer
	n := 0
	for _, name := range opFields {
		if value := fields[name]; value != "" {
			fmt.Fprintf(&b, "%s\n  %q: %q", map[bool]string{true: "{", false: ","}[n == 0], name, value)
			n++
		}
	}
	if n == 0 || n < len(fields) {
		return nil
	}
	b.WriteString("\n}")
	return b.Bytes()
}

// inOrder returns an operation of the database, which has its own order, with
// the fields in that of opFields. One of an older EntryPoint stays as it is.
func inOrder(op json.RawMessage) json.RawMessage {
	var fields map[string]string
	json.Unmarshal(op, &fields)
	if text := writeOp(fields); text != nil {
		return text
	}
	return op
}

// simulatable returns an operation that the bundler could have been sent, or
// nil.
func (s *server) simulatable(ctx context.Context, hash string) (*store.Op, error) {
	ops, err := s.rpcDB.OpsByHash(ctx, hash)
	if i := slices.IndexFunc(ops, func(o store.Op) bool { return o.EntryPoint == bundle.EntryPoint }); i >= 0 {
		return &ops[i], err
	}
	return nil, err
}

// The operations of the templates have ML-DSA-44 signatures. That of the first
// is valid without an end. The account of the second calls the verifier before
// anything else, so a low limit shows there.
const (
	sampled    = "0xe85ad56082b5422209faeb022dfcfa5d3c24050ed92d3f4f602c4c2505445cb8"
	sampledGas = "0xcdc8ba46173dd2fb3d59c504d0697d9d4bef3575e057452994e7b7f6149fda10"
)

// samples are an operation as it was before its block, the same with one bit
// of the signature changed, and another with too little gas to check it.
func (s *server) samples(ctx context.Context) ([]sample, error) {
	o, err := s.simulatable(ctx, sampled)
	if err != nil || o == nil {
		return nil, err
	}
	text := string(inOrder(o.UserOp))
	all := []sample{{"valid", "Valid", text, o.Block - 1, text}}
	if end := strings.LastIndexByte(text, '"') - 400; end > strings.Index(text, `"signature"`)+400 {
		bit, _ := strconv.ParseUint(text[end:end+1], 16, 8)
		all = append(all, sample{"signature", "Wrong signature", text[:end] + strconv.FormatUint(bit^1, 16) + text[end+1:], o.Block - 1, text})
	}
	if o, err = s.simulatable(ctx, sampledGas); o != nil {
		text = string(inOrder(o.UserOp))
		all = append(all, sample{"gas", "Low gas limit", change(text, []string{"verificationGasLimit", "0x927c0"}), o.Block - 1, text})
	}
	return all, err
}

// Badge is the outcome in the colors of an operation in the index.
func (a simulated) Badge() template.HTML {
	outcome, words := aa.Success, "Accepted"
	switch a.Outcome {
	case bundle.Rejected:
		outcome, words = aa.Failed, "Rejected"
	case bundle.Reverts:
		outcome, words = aa.Failed, "Reverts"
	}
	return draw("badge", map[string]any{"Outcome": outcome, "Sign": sign(outcome), "Word": words})
}

// Size is what the operation takes of bundle.MaxOpSize.
func (a simulated) Size() int { return operationBytes(a.Op.Fields) }

func (p simulatePage) MaxSize() int { return bundle.MaxOpSize }

// Time is that of the block.
func (a simulated) Time() string {
	if a.BlockTime == 0 {
		return ""
	}
	return utc(time.Unix(int64(a.BlockTime), 0))
}

// SimulateCurl is this simulation as a command, on the block it was made on: an
// operation of the index has used its nonce since.
func (a simulated) SimulateCurl(base string) string {
	return a.curl(base, "opermit_simulateUserOperation", quantity(int64(a.Block)))
}

func (a simulated) SendCurl(base string) string { return a.curl(base, "eth_sendUserOperation") }

// curl is a call as a command. No text of a visitor ends the shell's quotes.
func (a simulated) curl(base, method string, more ...any) string {
	params := append([]any{a.Op.Fields, entryPoint}, more...)
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	return "curl " + base + "/rpc -H 'content-type: application/json' \\\n  -d '" + string(bytes.ReplaceAll(body, []byte("'"), []byte(`\u0027`))) + "'"
}

func (a simulated) code() string { return aa.ReasonOf(aa.Reverted, a.Reason).Code }

// Meaning says more than the reason does. The EntryPoint has one code for two
// causes of a refused signature, which the calls tell apart.
func (a simulated) Meaning() string {
	switch {
	case a.Op.SignatureBytes == 0 && (a.Reason == "missing field verificationGasLimit" || a.Reason == "missing field preVerificationGas"):
		return "This value depends on the signature. Add one, or a placeholder signature of the same form."
	case a.Outcome == bundle.Reverts:
		const charged = "The operation would be included and charged, but its call would have no effect."
		if why := aa.ReasonOf(aa.Failed, a.Reason).Meaning; a.Reason != aa.OutOfGas && why != "The call reverted." {
			return why + " " + charged
		}
		return charged
	case a.Step == bundle.StepRules:
		return "Validation passes, but it depends on something that can change before the bundle is included."
	case a.Step != bundle.StepValidation:
		return ""
	case a.code() == "AA10":
		return "The operation asks to create an account that already exists. Leave out factory and factoryData."
	case a.Reason == "AA22 expires too soon":
		return "The signature expires in less than a minute."
	case a.Reason == "AA32 paymaster expires too soon":
		return "The paymaster's data expires in less than a minute."
	case a.code() == "AA24" && a.Stopped != nil && a.Stopped.Error == aa.OutOfGas:
		return "The verifier ran out of gas and the account treated that as a wrong signature."
	case a.code() == "AA26" && a.Stopped != nil && aa.IsVerifier(a.Stopped.To):
		return "The verifier used up the validation gas limit."
	case a.code() == "AA24":
		return "The account did not accept the signature over the operation hash above."
	}
	return aa.ReasonOf(aa.Reverted, a.Reason).Meaning
}

// Within is the function that the call at which it stopped was made in, or
// empty when it is that call itself.
func (a simulated) Within() string {
	code := a.code()
	switch {
	case a.Stopped.To == a.Op.Sender || a.Step == bundle.StepRules:
		return ""
	case a.Outcome == bundle.Reverts:
		c := asked{Data: a.Op.callData()}
		return cmp.Or(c.Name(), c.Function())
	case strings.HasPrefix(code, "AA1"):
		return "createSender"
	case strings.HasPrefix(code, "AA3"):
		return "validatePaymasterUserOp"
	}
	return "validateUserOp"
}

// At names the call it stopped at.
func (a simulated) At() template.HTML {
	c := aa.CallStat{To: a.Stopped.To, Selector: a.Stopped.Selector}
	g := gasRow{Call: &c, page: &a.Op}
	if c.To == a.Op.Sender {
		return g.What()
	}
	return g.Who() + " " + g.What()
}

func (a simulated) Said() string {
	if a.Stopped.Answer != nil && !*a.Stopped.Answer {
		return "returned false"
	}
	return a.Stopped.Error
}

// States are the four steps. What an operation did not come to is not said.
func (a simulated) States() template.HTML {
	type state struct {
		Name, Word, Tone string
		Sign             template.HTML
	}
	all := []state{{Name: "Fields and fees", Word: "Accepted"}, {Name: "Validation", Word: "Passed"}, {Name: "ERC-7562 rules", Word: "Passed"}, {Name: "Execution", Word: "Succeeded"}}
	end := slices.Index([]string{bundle.StepFields, bundle.StepValidation, bundle.StepRules, bundle.StepExecution}, a.Step)
	for i := range all {
		s := &all[i]
		switch s.Tone = "ok"; {
		case end >= 0 && i > end:
			s.Tone, s.Word = "none", "Not reached"
		case i == end && a.Outcome == bundle.Reverts:
			s.Tone, s.Word = "bad", "Reverted"
		case i == end:
			s.Tone, s.Word = "bad", "Rejected"
		}
		s.Sign = sign(s.Tone)
	}
	return draw("states", all)
}

// changed is a proposed value beside the one of the operation.
type changed struct{ Field, Was, Value string }

func (a simulated) Proposed() []changed {
	var all []changed
	for _, c := range a.Changes {
		x := changed{Field: c.Field, Value: decimal(c.Value)}
		if a.Op.Fields[c.Field] != "" {
			x.Was = decimal(a.Op.Fields[c.Field])
		}
		all = append(all, x)
	}
	return all
}

// Use is what the button sends that takes over the changes.
func (a simulated) Use() string {
	var all []string
	for _, c := range a.Changes {
		all = append(all, c.Field, c.Value)
	}
	return strings.Join(all, " ")
}

// Approved reports whether the paymaster wants an approval of its signer over
// the fields, which a change ends.
func (a simulated) Approved() bool {
	return aa.Name(a.Op.Paymaster, "paymaster") == "SponsorPaymaster"
}

func decimal(hex string) string {
	n, ok := new(big.Int).SetString(strings.TrimPrefix(hex, "0x"), 16)
	if !ok {
		return hex
	}
	return num(n)
}

func (a simulated) Until() string {
	if a.ValidUntil == 0 {
		return "No limit"
	}
	return utc(time.Unix(int64(a.ValidUntil), 0))
}

// simulatedGas is a phase, or a call of the validation. Low marks a limit that
// is the reason, Bad what a call answered that decided.
type simulatedGas struct {
	gasRow
	Low bool
	Bad string
}

// GasRows are the phases that ran, each with its limit.
func (a simulated) GasRows() []simulatedGas {
	g := a.Gas
	if g.Account == 0 {
		return nil
	}
	pre, field, tip := g.PreVerification, "preVerificationGas", "Smallest accepted value at the minimum fees"
	if a.Outcome != bundle.Rejected { // charged as it is given, whatever would do
		pre, field, tip = uint64(a.Op.limit(field)), "", "Charged in full\n"+tip+": "+num(pre)
	}
	var rows []simulatedGas
	total := int64(g.Creation + g.Account + g.Paymaster + g.Call + g.PostOp + pre)
	add := func(name string, used uint64, field string) *simulatedGas {
		low := slices.ContainsFunc(a.Changes, func(c bundle.Change) bool { return c.Field == field }) || field == "callGasLimit" && a.Field == field
		rows = append(rows, simulatedGas{gasRow: gasRow{Name: name, Used: int64(used), Of: total, page: &a.Op, Limit: a.Op.limit(field)}, Low: low})
		return &rows[len(rows)-1]
	}
	limit := "verificationGasLimit"
	if g.Creation > 0 { // the limit is for both
		add("Account creation", g.Creation, "")
		limit = ""
	}
	validation := add("Account validation", g.Account, limit)
	validation.Tone = gasTone(int64(g.Account))
	if len(a.ValidationCalls) > 0 {
		validation.Class = "open"
	}
	for _, call := range callRows(a.ValidationCalls, validation.Tone) {
		call.Of, call.page = total, &a.Op
		row := simulatedGas{gasRow: call}
		if s := a.Stopped; s != nil && a.Step == bundle.StepValidation && s.To == call.Call.To && s.Selector == call.Call.Selector {
			row.Bad = a.Said()
		}
		rows = append(rows, row)
	}
	if g.Paymaster > 0 {
		add("Paymaster validation", g.Paymaster, "paymasterVerificationGasLimit")
	}
	if g.Call > 0 {
		add("Call", g.Call, "callGasLimit")
	}
	if g.PostOp > 0 {
		add("PostOp", g.PostOp, "paymasterPostOpGasLimit")
	}
	add("Pre-verification", pre, field).Tip = tip
	return rows
}

func (g simulatedGas) Dial() template.HTML {
	if g.Low {
		return drawDial(g.Used, g.Limit, "red")
	}
	return g.gasRow.Dial()
}
