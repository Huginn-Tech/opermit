package aa

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"unicode"

	"github.com/Huginn-Tech/cupel/internal/eth"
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
		selector("validateUserOp(" + op07 + ",bytes32,uint256)"): true,
		selector("validateUserOp(" + op06 + ",bytes32,uint256)"): true,
	}
	validatePaymaster = map[string]bool{
		selector("validatePaymasterUserOp(" + op07 + ",bytes32,uint256)"): true,
		selector("validatePaymasterUserOp(" + op06 + ",bytes32,uint256)"): true,
	}

	errFailedOp           = selector("FailedOp(uint256,string)")
	errFailedOpWithRevert = selector("FailedOpWithRevert(uint256,string,bytes)")
	errString             = selector("Error(string)")
	errPanic              = selector("Panic(uint256)")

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
	LogStart, LogEnd       int // this operation's logs in the receipt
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
			case validateUserOp[sel]:
				validations = append(validations, c)
			case validatePaymaster[sel]:
				paymasterChecks = append(paymasterChecks, c)
			case c.To == entryPoint && c.From == entryPoint:
				executions = append(executions, c)
			default:
				return true
			}
			return false
		})
	}
	for i := range r.Ops {
		o := &r.Ops[i]
		if c := take(&validations, o.Sender); c != nil {
			o.ValidationGas = uint64(c.GasUsed)
			o.ValidationCalls = callStats(c)
			if in := eth.Bytes(c.Input); len(in) >= 68 {
				o.Hash = eth.Hex(in[36:68])
			}
		}
		if c := take(&paymasterChecks, o.Paymaster()); c != nil {
			o.PaymasterValidationGas = uint64(c.GasUsed)
		}
	}

	if !r.Success {
		if trace != nil {
			r.FailedOp, r.Reason = DecodeRevert(eth.Bytes(trace.Output))
			if r.FailedOp >= len(r.Ops) {
				r.FailedOp = -1
			}
			if r.Reason == "" {
				r.Reason = text([]byte(trace.Error))
			}
		}
		for i := range r.Ops {
			r.Ops[i].Outcome = Reverted
			if i == r.FailedOp {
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
		// A failed call that left no reason log, such as one that ran out of gas.
		if o.Outcome == Failed && o.Reason == "" && len(executions) == len(executed) {
			o.Reason = firstError(executions[i])
		}
	}
	for i := range r.Ops {
		if r.Ops[i].Outcome == "" {
			r.Ops[i].Outcome = NotExecuted
		}
	}
	return r, nil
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
// megabytes, which every page that lists the operation would repeat.
const maxReason = 1000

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

// take removes and returns the first call to addr.
func take(calls *[]*eth.Call, addr string) *eth.Call {
	for i, c := range *calls {
		if addr != "" && c.To == addr {
			*calls = append((*calls)[:i:i], (*calls)[i+1:]...)
			return c
		}
	}
	return nil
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
			s.Selector = callSelector(x)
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

// firstError describes the outermost failing call under c.
func firstError(c *eth.Call) string {
	var reason string
	walk(c, func(x *eth.Call) bool {
		if reason != "" || x.Error == "" {
			return reason == ""
		}
		reason = text([]byte(x.Error))
		if _, why := DecodeRevert(eth.Bytes(x.Output)); why != "" {
			reason = why
		}
		return false
	})
	return reason
}
