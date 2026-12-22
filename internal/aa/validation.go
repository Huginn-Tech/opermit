package aa

import (
	"errors"
	"math/big"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// minLifetime is how long, in seconds, an operation must stay valid to be
// accepted. Blocks come every 10 seconds.
const minLifetime = 60

// Validation is what a simulation shows of an operation that passed.
type Validation struct {
	Gas        uint64   // used by account creation, account and paymaster validation
	Prefund    *big.Int // held from the account or paymaster before execution
	ValidAfter uint64   // unix time
	ValidUntil uint64   // unix time; 0 means no limit
	Context    bool     // the paymaster returned a context, so postOp runs
}

// ReadValidation interprets the trace of handleOps([op], 0x0) on the v0.7
// EntryPoint at unix time now. That call always reverts. With one of two
// reasons the operation passed validation; any other is why it failed, and
// is returned as a Rejection.
func ReadValidation(op Op, trace *eth.Call, now uint64) (*Validation, error) {
	// Only calls the EntryPoint itself makes are read: a factory could make
	// one further down that looks like a validation.
	account, paymaster, inner := &dec{}, &dec{}, &dec{}
	for i := range trace.Calls {
		c := &trace.Calls[i]
		switch sel := callSelector(c); {
		case validateUserOp[sel]:
			account.b = eth.Bytes(c.Output)
		case validatePaymaster[sel]:
			paymaster.b = eth.Bytes(c.Output)
		case sel != "" && c.To == c.From:
			inner.b = eth.Bytes(c.Input[10:]) // innerHandleOp
		}
	}
	accountTime, paymasterTime := account.window(0), paymaster.window(32)

	_, reason := DecodeRevert(eth.Bytes(trace.Output))
	if reason == "" {
		reason = trace.Error
	}
	switch reason {
	case "AA90 invalid beneficiary", "AA95 out of gas":
		// Validated and executed, or validated without gas left to execute.
	case "":
		return nil, errors.New("handleOps accepted a zero beneficiary")
	default:
		return nil, reject(op, reason, accountTime, paymasterTime)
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
		v.Context = len(paymaster.bytes(paymaster.num(0))) > 0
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
		r.Data["validAfter"] = "0x" + strconv.FormatUint(limits.after, 16)
		r.Data["validUntil"] = "0x" + strconv.FormatUint(limits.until, 16)
	case "AA24":
		r.Code = invalidSignature
		if account.signer.BitLen() > 1 {
			r.Code, r.Message = unsupportedAggregator, "signature aggregators are not supported"
		}
	case "AA31":
		r.Code = paymasterDepositLow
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
