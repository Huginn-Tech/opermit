package aa

import (
	"bytes"
	"errors"
	"math/big"
	"slices"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

var postOp = Selector("postOp(uint8,bytes,uint256,uint256)")

// Gas holds the gas fields of a v0.7 operation. The last two are for the
// paymaster, zero without one.
type Gas struct {
	PreVerification       uint64
	Verification          uint64
	Call                  uint64
	PaymasterVerification uint64
	PostOp                uint64
}

// WithGas returns the operation with these gas fields.
func (o Op) WithGas(g Gas) Op {
	n := func(x uint64) *big.Int { return new(big.Int).SetUint64(x) }
	o.PreVerificationGas = n(g.PreVerification)
	o.VerificationGasLimit = n(g.Verification)
	o.CallGasLimit = n(g.Call)
	if p := o.PaymasterAndData; len(p) >= 52 {
		o.PaymasterAndData = slices.Concat(p[:20], pair(n(g.PaymasterVerification), n(g.PostOp)), p[52:])
	}
	return o
}

// Usage is the gas a simulation shows an operation using.
type Usage struct {
	Create     eth.Call // the EntryPoint's call that creates the account, if any
	Account    uint64   // validateUserOp
	Validation eth.Call // that call
	EntryPoint uint64   // the EntryPoint's own work, for all of the call
	Paymaster  uint64   // validatePaymasterUserOp
	Call       uint64
	PostOp     uint64
	Context    int // size of what the paymaster returned for postOp

	Passed   bool // validation passed; if not, it stopped at a signature
	OutOfGas bool // a call within the validation ran out of gas

	// Execute is set when Call is not known, because the operation was not
	// executed or its call failed. It is the calldata for the account.
	Execute []byte
}

// ReadUsage reads the gas of each step from the trace of handleOps([op], 0x0).
// A signature that does not match is expected of an operation to estimate;
// any other failure is returned as a Rejection. When only the call failed, the
// Usage is returned with it.
func ReadUsage(op Op, trace *eth.Call) (*Usage, error) {
	calls := readSteps(trace)
	account, paymaster := &dec{b: eth.Bytes(calls.account.Output)}, &dec{b: eth.Bytes(calls.paymaster.Output)}
	err := verdict(op, trace, account.window(0), paymaster.window(32))
	var r *Rejection
	if err != nil && !(errors.As(err, &r) && r.Code == invalidSignature) {
		return nil, err
	}

	input := eth.Bytes(EncodeHandleOps([]Op{op}, "0x"+strings.Repeat("0", 40)))
	own := int64(trace.GasUsed) - int64(IntrinsicGas(input))
	for _, c := range trace.Calls {
		own -= int64(c.GasUsed)
	}
	hash := eth.Bytes(hashIn(&calls.account))
	if own < 0 || len(hash) == 0 {
		return nil, errors.New("unexpected handleOps trace")
	}
	u := &Usage{
		Create:     calls.create,
		Account:    uint64(calls.account.GasUsed),
		Validation: calls.account,
		EntryPoint: uint64(own),
		Paymaster:  uint64(calls.paymaster.GasUsed),
		Context:    len(paymaster.bytes(paymaster.num(0))),
		Passed:     err == nil,
	}
	for _, c := range []eth.Call{calls.create, calls.account, calls.paymaster} {
		walk(&c, func(x *eth.Call) bool {
			u.OutOfGas = u.OutOfGas || strings.HasPrefix(x.Error, OutOfGas)
			return true
		})
	}

	// innerHandleOp calls the account first, then the paymaster.
	inner := calls.inner.Calls
	switch {
	case len(op.CallData) == 0:
	case len(inner) == 0:
		u.Execute = op.execution(hash)
	case inner[0].Error != "":
		u.Execute = op.execution(hash)
		r = RejectExecution(eth.Bytes(inner[0].Output), inner[0].Error)
		if trace.Size > 1<<20 { // more than the tracer keeps, so this output may be cut to 68 bytes
			r.Data = nil
		}
		return u, r
	default:
		u.Call = uint64(inner[0].GasUsed)
		inner = inner[1:]
	}
	for i := range inner {
		if callSelector(&inner[i]) == postOp {
			u.PostOp = uint64(inner[i].GasUsed)
		}
	}
	return u, nil
}

// WithVerifiers returns the gas of validateUserOp had every verifier it called
// found a matching signature, and whether it called one whose gas is known. A
// verifier can tell that a placeholder is no signature long before it has done
// its work.
func (u *Usage) WithVerifiers(verifiers map[string]Verifier) (gas uint64, called bool) {
	gas = u.Account
	walk(&u.Validation, func(c *eth.Call) bool {
		v := verifiers[c.To]
		if v.Gas == 0 {
			return true
		}
		called = true
		gas += max(v.Gas, uint64(c.GasUsed)) - uint64(c.GasUsed)
		return false
	})
	return gas, called
}

// execution is the calldata the EntryPoint gives the account to execute.
func (o Op) execution(hash []byte) []byte {
	if !bytes.HasPrefix(o.CallData, executeUserOp) {
		return o.CallData
	}
	return slices.Concat(executeUserOp, word(big.NewInt(64)), hash, o.encode())
}

// maxRevertData is in bytes, above what a contract says with a custom error. The
// tracer cuts an output here, so one of this length may be only the start.
const maxRevertData = 4096

// RejectExecution is the answer for an operation whose execution fails.
// reason is used when the revert data has none. The data goes with it under the
// name viem decodes a contract's own errors from.
func RejectExecution(revert []byte, reason string) *Rejection {
	r := &Rejection{Code: ExecutionReverted, Message: reason}
	if _, why := DecodeRevert(revert); why != "" {
		r.Message = why
	}
	if n := len(revert); n > 0 && n < maxRevertData {
		r.Data = map[string]string{"revertData": eth.Hex(revert)}
	}
	return r
}

// RevertData returns what the call of an operation or its paymaster's postOp
// reverted with, as the EntryPoint logged it, or nil. It logs nothing for a
// revert without data, such as one that ran out of gas.
func RevertData(entryPoint, hash string, logs []eth.Log) []byte {
	for _, l := range logs {
		if l.Address == entryPoint && len(l.Topics) > 1 && (l.Topics[0] == evRevertReason || l.Topics[0] == evPostOpRevert) && l.Topics[1] == hash {
			d := &dec{b: eth.Bytes(l.Data)}
			return d.bytes(d.num(32))
		}
	}
	return nil
}

// IntrinsicGas is what a transaction pays before it runs.
func IntrinsicGas(input []byte) uint64 { return 21000 + 4*calldataTokens(input) }
