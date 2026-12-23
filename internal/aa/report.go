package aa

import (
	"strings"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// Report is what a simulation shows of an operation, whether it passed or not.
type Report struct {
	Scheme          string     `json:"scheme,omitempty"`
	Verifier        string     `json:"verifier,omitempty"`
	Gas             PhaseGas   `json:"gas"`
	ValidationCalls []CallStat `json:"validationCalls,omitempty"`
	Stopped         *Stop      `json:"stopped,omitempty"`
}

// PhaseGas is the gas each phase used, without those that did not run.
type PhaseGas struct {
	Creation        uint64 `json:"accountCreation,omitempty"`
	Account         uint64 `json:"accountValidation,omitempty"`
	Paymaster       uint64 `json:"paymasterValidation,omitempty"`
	Call            uint64 `json:"call,omitempty"`
	PostOp          uint64 `json:"postOp,omitempty"`
	PreVerification uint64 `json:"preVerification,omitempty"` // the least the operation has to pay for
}

// Stop is the call at which an operation failed.
type Stop struct {
	To       string `json:"to"`
	Selector string `json:"selector,omitempty"`
	Error    string `json:"error,omitempty"`  // OutOfGas or "reverted"
	Answer   *bool  `json:"answer,omitempty"` // false of a verifier that found no matching signature
}

// OutOfGas is the node's word for it, and the Error of a Stop.
const OutOfGas = "out of gas"

// ReadReport reads the validation from the trace of a handleOps call with one
// operation.
func ReadReport(op Op, trace *eth.Call) Report {
	calls := readSteps(trace)
	r := Report{
		Gas: PhaseGas{
			Creation:  uint64(calls.create.GasUsed),
			Account:   uint64(calls.account.GasUsed),
			Paymaster: uint64(calls.paymaster.GasUsed),
		},
		ValidationCalls: callStats(&calls.account),
	}
	r.Verifier, r.Scheme = identify(&calls.account, hashIn(&calls.account), op.Signature)
	switch _, reason := DecodeRevert(eth.Bytes(trace.Output)); isCode.FindString(reason) {
	case "AA13":
		r.Stopped = stopped(&calls.create)
	case "AA23", "AA24", "AA26":
		r.Stopped = stopped(&calls.account)
	case "AA33", "AA34", "AA36":
		r.Stopped = stopped(&calls.paymaster)
	}
	return r
}

// ReadExecution adds what the operation did after its validation, from the
// trace of a bundle that succeeded. It returns why the call was rolled back,
// or "".
func (r *Report) ReadExecution(op Op, trace *eth.Call) string {
	inner := readSteps(trace).inner
	failed := &inner
	for i := range inner.Calls {
		switch c := &inner.Calls[i]; {
		case i == 0 && len(op.CallData) > 0:
			r.Gas.Call = uint64(c.GasUsed)
			if inner.Error == "" {
				failed = c
			}
		case callSelector(c) == postOp:
			r.Gas.PostOp = uint64(c.GasUsed)
		}
	}
	if failed.Error == "" {
		return ""
	}
	r.Stopped = stopped(failed)
	return RejectExecution(eth.Bytes(failed.Output), text([]byte(failed.Error))).Message
}

// stopped finds the call that made this one fail or refuse a signature: the
// outermost that ran out of gas, the one whose revert was handed up, or the
// verifier that said no.
func stopped(c *eth.Call) *Stop {
	var out, no *eth.Call
	walk(c, func(x *eth.Call) bool {
		if out == nil && strings.HasPrefix(x.Error, OutOfGas) {
			out = x
		}
		if _, known := Verifiers[x.To]; known && no == nil && x.Error == "" && !accepted(x, hashIn(c)) {
			no = x
		}
		return true
	})
	stop := func(x *eth.Call, why string) *Stop { return &Stop{To: x.To, Selector: callSelector(x), Error: why} }
	switch {
	case out != nil:
		return stop(out, OutOfGas)
	case strings.HasPrefix(c.Error, OutOfGas):
		return stop(c, OutOfGas)
	case c.Error != "":
		for i := 0; i < len(c.Calls); i++ {
			if x := &c.Calls[i]; x.Error != "" && len(x.Output) > 2 && x.Output == c.Output {
				c, i = x, -1
			}
		}
		return stop(c, "reverted")
	case no != nil:
		s := stop(no, "")
		s.Answer = new(bool)
		return s
	}
	return nil
}
