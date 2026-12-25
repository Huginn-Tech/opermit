package aa

import (
	"errors"
	"math/big"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// minLifetime is how long, in seconds, an operation must stay valid to be
// accepted. Blocks come about every 10 seconds.
const minLifetime = 60

// Validation is what a simulation shows of an operation that passed.
type Validation struct {
	Gas        uint64   // used by account creation, account and paymaster validation
	Prefund    *big.Int // held from the account or paymaster before execution
	ValidAfter uint64   // unix time
	ValidUntil uint64   // unix time; 0 means no limit
	Context    int      // size of what the paymaster returned for postOp
}

// ReadValidation interprets the trace of handleOps([op], 0x0) on the v0.7
// EntryPoint at unix time now. That call always reverts. With one of two
// reasons the operation passed validation; any other is why it failed, and
// is returned as a Rejection.
func ReadValidation(op Op, trace *eth.Call, now uint64) (*Validation, error) {
	calls := readSteps(trace)
	account, paymaster, inner := &dec{b: eth.Bytes(calls.account.Output)}, &dec{b: eth.Bytes(calls.paymaster.Output)}, &dec{}
	if in := calls.inner.Input; in != "" {
		inner.b = eth.Bytes(in[10:])
	}
	accountTime, paymasterTime := account.window(0), paymaster.window(32)
	if err := verdict(op, trace, accountTime, paymasterTime); err != nil {
		return nil, err
	}

	context := paymaster.bytes(paymaster.num(0))
	if calls.paymaster.Output != "" && paymaster.bad {
		// The EntryPoint could read this output, so the tracer has cut it.
		return nil, &Rejection{
			Code:    rejectedByPaymaster,
			Message: "the paymaster returns a context of more than 4,000 bytes",
			Data:    map[string]string{"paymaster": op.Paymaster()},
		}
	}

	// innerHandleOp(bytes callData, UserOpInfo opInfo, bytes context), with
	// the fixed-size opInfo in words 1 to 14.
	gas := new(big.Int).Sub(inner.big(32*14), inner.big(32*7)) // preOpGas - preVerificationGas
	v := &Validation{
		Prefund:    inner.big(32 * 12),
		ValidAfter: max(accountTime.after, paymasterTime.after),
		ValidUntil: accountTime.until,
	}
	sponsored := inner.big(32*8).Sign() != 0
	if sponsored {
		v.Context = len(context)
		if u := paymasterTime.until; u != 0 && (v.ValidUntil == 0 || u < v.ValidUntil) {
			v.ValidUntil = u
		}
	}
	if account.bad || inner.bad || sponsored && paymaster.bad || !gas.IsUint64() {
		return nil, errors.New("unexpected handleOps trace")
	}
	v.Gas = gas.Uint64()

	if accountTime.ends(now) {
		return nil, reject(op, "AA22 expires too soon", accountTime, paymasterTime)
	}
	if paymasterTime.ends(now) {
		return nil, reject(op, "AA32 paymaster expires too soon", accountTime, paymasterTime)
	}
	return v, nil
}

// steps are the calls the EntryPoint makes for one operation. One it did not
// make is empty.
type steps struct {
	create, account, paymaster, inner eth.Call // inner is innerHandleOp
}

var createSender = Selector("createSender(bytes)")

// readSteps reads only calls the EntryPoint itself makes: a factory could
// make one further down that looks like a validation.
func readSteps(trace *eth.Call) steps {
	var s steps
	for _, c := range trace.Calls {
		switch sel := callSelector(&c); {
		case sel == createSender:
			s.create = c
		case validateUserOp[sel]:
			s.account = c
		case validatePaymaster[sel]:
			s.paymaster = c
		case sel != "" && c.To == c.From:
			s.inner = c
		}
	}
	return s
}

// verdict returns why the simulated call shows the operation to be invalid,
// or nil when it passed validation.
func verdict(op Op, trace *eth.Call, account, paymaster window) error {
	_, reason := DecodeRevert(eth.Bytes(trace.Output))
	if reason == "" {
		reason = trace.Error
	}
	switch reason {
	case "AA90 invalid beneficiary", "AA95 out of gas":
		// Validated and executed, or validated without gas left to execute.
		return nil
	case "":
		return errors.New("handleOps accepted a zero beneficiary")
	case "execution reverted":
		// The EntryPoint gives no reason when an address without code answers
		// nothing. Such a call uses no gas.
		noCode := func(c eth.Call) bool { return c.To != "" && c.GasUsed == 0 && len(eth.Bytes(c.Output)) == 0 }
		switch calls := readSteps(trace); {
		case noCode(calls.account) && len(op.InitCode) == 0:
			reason = "AA20 account not deployed: add factory and factoryData"
		case noCode(calls.paymaster):
			reason = "AA30 paymaster not deployed"
		}
	}
	return reject(op, reason, account, paymaster)
}

// reject picks the error code for an EntryPoint revert reason.
func reject(op Op, reason string, account, paymaster window) *Rejection {
	r := &Rejection{Code: rejected, Message: reason, Data: map[string]string{}}
	aa := reason[:min(4, len(reason))]
	limits := account
	if strings.HasPrefix(aa, "AA3") {
		r.Code = rejectedByPaymaster
		r.Data["paymaster"] = op.Paymaster()
		limits = paymaster
	}
	switch aa {
	case "AA22", "AA32":
		r.Code = outOfTimeRange
		r.Data["validAfter"] = eth.Uint(limits.after).String()
		r.Data["validUntil"] = eth.Uint(limits.until).String()
	case "AA24":
		r.Code = invalidSignature
		if account.signer.BitLen() > 1 {
			r.Code, r.Message = unsupportedAggregator, "signature aggregators are not supported"
		}
	case "AA31":
		r.Code = PaymasterDepositLow
	case "AA34":
		r.Code = invalidSignature
	}
	return r
}

// window is the validationData an account or a paymaster returns.
type window struct {
	signer       *big.Int // 0 for a good signature, 1 for a bad one, else an aggregator
	after, until uint64   // unix time; an until of 0 means no limit
}

func (d *dec) window(i int) window {
	w := d.word(i)
	n := func(b []byte) *big.Int { return new(big.Int).SetBytes(b) }
	return window{signer: n(w[12:]), after: n(w[:6]).Uint64(), until: n(w[6:12]).Uint64()}
}

func (w window) ends(now uint64) bool { return w.until != 0 && w.until < now+minLifetime }
