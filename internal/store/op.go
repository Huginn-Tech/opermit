package store

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// What the fields of an operation say, by the same rules for every page.

// Included reports whether the operation has a result of its own on the chain.
func (o Op) Included() bool { return o.Outcome == aa.Success || o.Outcome == aa.Failed }

// Fee payers.
const (
	PaidByAccount   = "account"
	PaidByPaymaster = "paymaster"
	NotCharged      = "none" // rolled back with its bundle, or for no fee
	PayerUnknown    = "unknown"
)

func (o Op) Payer() string {
	switch {
	case o.Outcome == aa.Reverted:
		return NotCharged
	case !o.Included() || o.GasUsed == 0:
		return PayerUnknown
	case o.Paymaster != "":
		return PaidByPaymaster
	case o.GasCost == "0":
		return NotCharged
	}
	return PaidByAccount
}

// Why explains a failure, or is nil. When a bundle of several operations
// reverted, the stage is known only for the one the EntryPoint named.
func (o Op) Why() *aa.Reason {
	r := aa.ReasonOf(o.Outcome, o.Reason)
	if o.Outcome == aa.Reverted && o.BundleOps > 1 && o.FailedOp != o.Index {
		r.Stage = aa.StageUnknown
		if r.Raw == "" && o.FailedOp >= 0 {
			r.Label = "Another operation failed"
		}
	}
	return r
}

// State is how one part of an operation's path ended.
type State struct {
	Name, Word string
	Tone       string // ok, bad (what failed), back (rolled back with it), wait or none
}

// States returns validation, execution, bundle and finality. finalized is the
// latest finalized block, or 0 when it is not known.
func (o Op) States(finalized int64) []State {
	validation := State{"Validation", "Unknown", "none"}
	execution := State{"Execution", "Unknown", "none"}
	bundle := State{"Bundle", "Included", "ok"}
	finality := State{"Finality", "Not finalized", "wait"}
	stage := ""
	switch o.Outcome {
	case aa.Success:
		execution = State{"Execution", "Succeeded", "ok"}
	case aa.Failed:
		execution = State{"Execution", "Failed", "bad"}
	case aa.Reverted:
		stage = o.Why().Stage
		bundle = State{"Bundle", "Reverted", "back"}
	}
	switch stage {
	case aa.StageValidation:
		validation, execution.Word = State{"Validation", "Failed", "bad"}, "Not reached"
	case aa.StageNotRun:
		execution.Word, bundle.Tone = "Not reached", "bad"
	case aa.StageAfterCall:
		execution = State{"Execution", "Rolled back", "bad"}
	case aa.StageUnknown:
		bundle.Tone = "bad"
	}
	if o.Included() || stage == aa.StageNotRun || stage == aa.StageAfterCall {
		validation = State{"Validation", "Passed", "ok"}
	}
	switch {
	case finalized == 0:
		finality = State{"Finality", "Unknown", "none"}
	case o.Block <= finalized:
		finality = State{"Finality", "Finalized", "ok"}
	}
	return []State{validation, execution, bundle, finality}
}

// OwnCode reports whether the account's own code checked the signature: an
// included operation whose validation called precompiles, the EntryPoint and
// the account, and nothing else, or for a scheme that is known without a call.
func (o Op) OwnCode() bool {
	if !o.Included() || o.Verifier != "" || len(o.ValidationCalls) == 0 && o.Scheme == "" {
		return false
	}
	for _, c := range o.ValidationCalls {
		if c.Name == "" && c.To != o.EntryPoint && c.To != o.Sender && c.To != delegate {
			return false
		}
	}
	return true
}

// delegate is the code that some accounts of plain keys run (EIP-7702).
const delegate = "0x68641de71cfea5a5d0d29712449ee254bb1400c2"

// Sequence is the nonce without its key, the upper 192 bits.
func (o Op) Sequence() string { return sequence(o.Nonce) }

// NonceKey is the key of the nonce in hex, or "" for the usual key 0.
func (o Op) NonceKey() string {
	n, _ := new(big.Int).SetString(o.Nonce, 10)
	if n == nil || n.BitLen() <= 64 {
		return ""
	}
	return "0x" + n.Rsh(n, 64).Text(16)
}

func sequence(nonce string) string {
	n, _ := new(big.Int).SetString(nonce, 10)
	if n == nil {
		return ""
	}
	return strconv.FormatUint(new(big.Int).And(n, new(big.Int).SetUint64(math.MaxUint64)).Uint64(), 10)
}

// Signature returns the bytes of the signature, for an operation that was
// loaded with its fields.
func (o Op) Signature() []byte {
	var fields struct{ Signature string }
	json.Unmarshal(o.UserOp, &fields)
	return eth.Bytes(fields.Signature)
}

// BundleFee is what the bundle's transaction cost its sender, in wei.
func (o Op) BundleFee() string {
	price, _ := new(big.Int).SetString(o.GasPrice, 10)
	if price == nil {
		return "0"
	}
	return price.Mul(price, big.NewInt(o.BundleGas)).String()
}
