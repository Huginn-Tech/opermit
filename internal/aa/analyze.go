package aa

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Outcomes of a user operation.
const (
	Success     = "success"      // executed
	Failed      = "failed"       // included and charged, its call reverted
	NotExecuted = "not_executed" // bundle succeeded with no event for it
	Reverted    = "reverted"     // the whole bundle reverted
)

var (
	validateUserOp = map[string]bool{
		Selector("validateUserOp(" + op07 + ",bytes32,uint256)"): true,
		Selector("validateUserOp(" + op06 + ",bytes32,uint256)"): true,
	}
	validatePaymaster = map[string]bool{
		Selector("validatePaymasterUserOp(" + op07 + ",bytes32,uint256)"): true,
		Selector("validatePaymasterUserOp(" + op06 + ",bytes32,uint256)"): true,
	}

	errFailedOp           = Selector("FailedOp(uint256,string)")
	errFailedOpWithRevert = Selector("FailedOpWithRevert(uint256,string,bytes)")
	errString             = Selector("Error(string)")
	errPanic              = Selector("Panic(uint256)")

	evUserOperation   = topic("UserOperationEvent(bytes32,address,address,uint256,bool,uint256,uint256)")
	evRevertReason    = topic("UserOperationRevertReason(bytes32,address,uint256,bytes)")
	evPostOpRevert    = topic("PostOpRevertReason(bytes32,address,uint256,bytes)")
	evBeforeExecution = topic("BeforeExecution()")

	precompiles = map[string]string{
		precompile(0x01):  "ecrecover",
		precompile(0x02):  "sha256",
		precompile(0x04):  "identity",
		precompile(0x05):  "modexp",
		precompile(0x100): "p256verify",
	}
)

func precompile(n int) string { return fmt.Sprintf("0x%040x", n) }

// CallStat sums the calls one validation made to one target. Gas includes
// the target's own sub-calls. An entry without a target sums the calls that
// callStats had no room for.
type CallStat struct {
	To       string `json:"to"`
	Name     string `json:"name,omitempty"`
	Selector string `json:"selector,omitempty"`
	Count    int    `json:"count"`
	Gas      uint64 `json:"gas"`
}

type OpResult struct {
	Op
	Hash                   string // empty when the chain never revealed it
	Standard               bool   // Hash follows the standard formula
	Outcome                string
	Reason                 string
	GasCost                *big.Int // charged to the account or paymaster
	GasUsed                *big.Int
	ValidationGas          uint64
	PaymasterValidationGas uint64
	ValidationCalls        []CallStat
	FailedCall             int    // of a batch, from 1, or 0
	Verifier               string // known contract that checked the signature
	Scheme                 string // that it accepted, or empty
	LogStart, LogEnd       int    // this operation's logs in the receipt

	// Unproven is set in a bundle that did not revert when the trace does not
	// show that the account, and the paymaster if there is one, accepted the
	// operation. Any contract can emit the events of an EntryPoint, but a proper
	// account or paymaster refuses every caller other than its own. For a bundle
	// that reverted, the store decides by what it holds.
	Unproven bool

	// NoFactory is set likewise when the operation names a factory, but the trace
	// does not show that a call of it made the account.
	NoFactory bool
}

// Result is what one handleOps transaction did.
type Result struct {
	Bundle
	Success  bool
	FailedOp int // index named by the EntryPoint's revert, or -1
	Reason   string
	Ops      []OpResult
}

// ErrNoEntryPoint is a call that succeeded without a single EntryPoint
// event, as one sent to an address with no contract does.
var ErrNoEntryPoint = errors.New("no EntryPoint at this address")

// Analyze combines a handleOps call with its receipt and call trace.
// trace may be nil; validation cost and some reasons are then missing.
func Analyze(entryPoint string, chain *big.Int, input string, rc *eth.Receipt, trace *eth.Call) (*Result, error) {
	r, err := analyze(entryPoint, input, rc, trace)
	if err != nil {
		return nil, err
	}
	for i := range r.Ops {
		o := &r.Ops[i]
		o.Standard = o.Hash != "" && o.Hash == o.Op.Hash(r.Version, entryPoint, chain)
	}
	return r, nil
}

func analyze(entryPoint, input string, rc *eth.Receipt, trace *eth.Call) (*Result, error) {
	b, err := DecodeHandleOps(input)
	if err != nil {
		return nil, err
	}
	r := &Result{Bundle: *b, Success: rc.Status == 1, FailedOp: -1, Ops: make([]OpResult, len(b.Ops))}
	for i, op := range b.Ops {
		r.Ops[i].Op = op
	}

	var validations, paymasterChecks, executions []*eth.Call
	if trace != nil {
		walk(trace, func(c *eth.Call) bool {
			switch sel := callSelector(c); {
			case c.From != entryPoint:
				return true
			case validateUserOp[sel]:
				validations = append(validations, c)
			case validatePaymaster[sel]:
				paymasterChecks = append(paymasterChecks, c)
			case c.To == entryPoint:
				executions = append(executions, c)
			default:
				return true
			}
			return false
		})
	}
	stranger := false // a paymaster reverted for an operation its account did not accept
	for i := range r.Ops {
		o := &r.Ops[i]
		validation, valid := take(&validations, o.Sender, 0)
		if c := validation; c != nil {
			o.ValidationGas = uint64(c.GasUsed)
			o.ValidationCalls = callStats(c)
			o.Hash = hashIn(c)
			o.Verifier, o.Scheme = identify(c, o.Hash, o.Signature)
		}
		check, sponsored := take(&paymasterChecks, o.Paymaster(), 32)
		if check != nil {
			o.PaymasterValidationGas = uint64(check.GasUsed)
			stranger = stranger || check.Error != "" && !valid
		}
		if r.Success {
			o.Unproven = !(valid && (sponsored || o.Paymaster() == ""))
			o.NoFactory = o.Factory() != "" && (trace == nil || !made(trace, o.Factory(), o.Sender, false))
		}
	}

	if !r.Success {
		bare := true // no contract's words
		if trace != nil {
			r.FailedOp, r.Reason = DecodeRevert(eth.Bytes(trace.Output))
			if r.FailedOp >= len(r.Ops) || handedOn(entryPoint, trace) {
				r.FailedOp = -1
			}
			// An EntryPoint can ask the paymaster before it judges the account's answer.
			// Without this, anybody's paymaster could speak on the page of an account.
			if stranger {
				const paymasterReverted = "AA33 reverted"
				if strings.HasPrefix(r.Reason, paymasterReverted) {
					r.Reason = paymasterReverted
				} else {
					r.Reason = ""
				}
			}
			if bare = r.Reason == ""; bare {
				r.Reason = text([]byte(trace.Error))
			}
		}
		for i := range r.Ops {
			r.Ops[i].Outcome = Reverted
			// Words without an index are of one operation, and nothing says of which.
			if i == r.FailedOp || r.FailedOp < 0 && (bare || len(r.Ops) == 1) {
				r.Ops[i].Reason = r.Reason
			}
		}
		return r, nil
	}

	reasons := map[string]string{}
	var executed []*OpResult
	start, events := 0, 0
	for i, l := range rc.Logs {
		if l.Address != entryPoint || len(l.Topics) == 0 {
			continue
		}
		events++
		switch l.Topics[0] {
		case evBeforeExecution:
			start = i + 1
		case evRevertReason, evPostOpRevert:
			if len(l.Topics) > 1 {
				d := &dec{b: eth.Bytes(l.Data)}
				_, reasons[l.Topics[1]] = DecodeRevert(d.bytes(d.num(32)))
			}
		case evUserOperation:
			if len(l.Topics) < 4 {
				continue
			}
			d := &dec{b: eth.Bytes(l.Data)}
			nonce, ok, cost, used := d.big(0), d.big(32).Sign() != 0, d.big(64), d.big(96)
			o := pending(r.Ops, "0x"+l.Topics[2][26:], nonce)
			if d.bad || o == nil || !used.IsInt64() {
				continue
			}
			o.Hash, o.GasCost, o.GasUsed = l.Topics[1], cost, used
			o.LogStart, o.LogEnd = start, i+1
			start = i + 1
			o.Outcome = Success
			if !ok {
				o.Outcome, o.Reason = Failed, reasons[o.Hash]
			}
			executed = append(executed, o)
		}
	}
	if events == 0 {
		return nil, ErrNoEntryPoint
	}
	for i, o := range executed {
		if o.Outcome != Failed || len(executions) != len(executed) {
			continue
		}
		o.FailedCall = failedCall(executions[i], o.Op)
		// A failed call that left no reason log, such as one that ran out of gas.
		if o.Reason == "" {
			o.Reason = firstError(&eth.Call{Calls: []eth.Call{*executions[i]}})
		}
	}
	for i := range r.Ops {
		if r.Ops[i].Outcome == "" {
			r.Ops[i].Outcome = NotExecuted
		}
	}
	return r, nil
}

// handedOn reports whether the revert of a bundle is that of a contract its
// EntryPoint called. Some EntryPoints pass one on as it is, and an index in it is
// then the contract's own, not that of the operation that failed.
func handedOn(entryPoint string, trace *eth.Call) (yes bool) {
	walk(trace, func(c *eth.Call) bool {
		// The tracer can cut the inner answer to 68 bytes.
		yes = yes || c.From == entryPoint && c.To != entryPoint && c.Error != "" &&
			len(c.Output) >= 2+2*68 && strings.HasPrefix(trace.Output, c.Output)
		return !yes
	})
	return yes
}

// DecodeRevert turns revert data into the operation index it names (or -1)
// and a readable reason.
func DecodeRevert(data []byte) (int, string) {
	if len(data) < 4 {
		return -1, ""
	}
	d := &dec{b: data[4:]}
	switch eth.Hex(data[:4]) {
	case errFailedOp:
		i, s := d.num(0), d.bytes(d.num(32))
		if !d.bad {
			return i, text(s)
		}
	case errFailedOpWithRevert:
		i, s, inner := d.num(0), d.bytes(d.num(32)), d.bytes(d.num(64))
		if !d.bad {
			reason := text(s)
			if _, why := DecodeRevert(inner); why != "" {
				reason += ": " + why
			}
			return i, text([]byte(reason))
		}
	case errString:
		if s := d.bytes(d.num(0)); !d.bad {
			return -1, text(s)
		}
	case errPanic:
		return -1, fmt.Sprintf("panic 0x%x", d.big(0))
	}
	return -1, "custom error " + eth.Hex(data[:4])
}

// maxReason is where a reason is cut, in bytes. A contract can revert with
// megabytes, and with another text each time, which every page that lists
// operations or reasons would repeat.
const maxReason = 200

// text returns a reason as it is shown: cut, on one line, and without the
// characters that are invisible or change the direction of the text.
func text(b []byte) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r), unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(b[:min(len(b), maxReason)]), "?"))
}

func walk(c *eth.Call, visit func(*eth.Call) bool) {
	for i := range c.Calls {
		if visit(&c.Calls[i]) {
			walk(&c.Calls[i], visit)
		}
	}
}

func callSelector(c *eth.Call) string {
	if len(c.Input) < 10 {
		return ""
	}
	return c.Input[:10]
}

// shownSelector is the selector of a call, or "" for a contract without them.
func shownSelector(c *eth.Call) string {
	if DataOnly(c.To) {
		return ""
	}
	return callSelector(c)
}

// hashIn returns the hash that a call of validateUserOp or validateSignature
// carries as its second argument, or "".
func hashIn(c *eth.Call) string {
	if len(c.Input) < 138 {
		return ""
	}
	return "0x" + c.Input[74:138]
}

// take removes and returns the first call to addr that accepted, or else the
// first one. at is where the validation data is in the answer.
func take(calls *[]*eth.Call, addr string, at int) (c *eth.Call, ok bool) {
	if addr == "" {
		return nil, false
	}
	to := func(c *eth.Call) bool { return c.To == addr }
	i := slices.IndexFunc(*calls, func(c *eth.Call) bool { return to(c) && accepts(c, at) })
	if ok = i >= 0; !ok {
		i = slices.IndexFunc(*calls, to)
	}
	if i < 0 {
		return nil, false
	}
	c = (*calls)[i]
	*calls = slices.Delete(*calls, i, i+1)
	return c, ok
}

// accepts reports whether a validation call returned and did not call the
// signature bad. An address without code returns nothing. A STATICCALL runs the
// contract on its own storage as a CALL does, and one of the EntryPoints asks
// paymasters that way. Code run by a DELEGATECALL or a CALLCODE reads the
// caller's storage, so its answer is the caller's own.
func accepts(c *eth.Call, at int) bool {
	d := &dec{b: eth.Bytes(c.Output)}
	signer := d.window(at).signer
	own := c.Type == "CALL" || c.Type == "STATICCALL"
	return own && c.Error == "" && !d.bad && signer.Cmp(big.NewInt(1)) != 0
}

// made reports whether a call of the factory created the account, somewhere
// below c. within is set below such a call.
func made(c *eth.Call, factory, account string, within bool) bool {
	for i := range c.Calls {
		x := &c.Calls[i]
		if x.Error != "" {
			continue
		}
		if within && x.To == account && strings.HasPrefix(x.Type, "CREATE") ||
			made(x, factory, account, within || x.Type == "CALL" && x.To == factory) {
			return true
		}
	}
	return false
}

// pending finds the first operation without an outcome that matches an event.
func pending(ops []OpResult, sender string, nonce *big.Int) *OpResult {
	for i := range ops {
		if ops[i].Outcome == "" && ops[i].Sender == sender && ops[i].Nonce.Cmp(nonce) == 0 {
			return &ops[i]
		}
	}
	return nil
}

// maxCallStats is how many different calls of one validation are listed. A
// contract can make thousands, which every reader of the operation would load.
const maxCallStats = 32

func callStats(c *eth.Call) []CallStat {
	var stats []CallStat
	seen := map[string]int{}
	walk(c, func(x *eth.Call) bool {
		s := CallStat{To: x.To, Name: precompiles[x.To]}
		if s.Name == "" {
			s.Selector = shownSelector(x)
		}
		i, ok := seen[s.To+s.Selector]
		if !ok && len(stats) >= maxCallStats {
			s = CallStat{Name: "Other calls"}
			i, ok = seen[""]
		}
		if !ok {
			i = len(stats)
			seen[s.To+s.Selector] = i
			stats = append(stats, s)
		}
		stats[i].Count++
		stats[i].Gas += uint64(x.GasUsed)
		return true
	})
	return stats
}

// failedCall is the call of a batch at which the account stopped, counted from 1:
// the last one it made, if that failed. It is 0 for anything else.
func failedCall(c *eth.Call, op Op) int {
	n, last := 0, &eth.Call{}
	walk(c, func(x *eth.Call) bool {
		if x.From != op.Sender || x.Type != "CALL" {
			return true
		}
		n, last = n+1, x
		return false
	})
	if n == 0 || last.Error == "" {
		return 0
	}
	if calls := InnerCalls(op.CallData, n); DecodeCall(op.CallData).Kind != "batch" || len(calls) != n || calls[n-1].To != last.To {
		return 0
	}
	return n
}

const noBalance = "insufficient balance for transfer" // the node's words

// firstError describes the outermost failing call under c. A revert without
// data may hand up that the last call beneath it ran out of gas or sent more
// than there was.
func firstError(c *eth.Call) string {
	var reason string
	walk(c, func(x *eth.Call) bool {
		if reason != "" || x.Error == "" {
			return reason == ""
		}
		reason = text([]byte(x.Error))
		if _, why := DecodeRevert(eth.Bytes(x.Output)); why != "" {
			reason = why
			return false
		}
		for x.Error == "execution reverted" && len(x.Output) <= 2 && len(x.Calls) > 0 {
			x = &x.Calls[len(x.Calls)-1]
		}
		switch {
		case strings.HasPrefix(x.Error, OutOfGas):
			reason = OutOfGas
		case x.Error == noBalance:
			reason = noBalance
		}
		return false
	})
	return reason
}
