package web

import (
	"fmt"
	"html/template"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// opView is an operation with the words the pages show for it.
type opView struct {
	store.Op
	Verdict string
	Tone    string // ok, bad or warn
	Summary string
	Cause   string // why it failed, in the chain's words
	Hint    string // what a standard AA code means
}

func views(ops []store.Op) []opView {
	out := make([]opView, len(ops))
	for i, o := range ops {
		out[i] = view(o)
	}
	return out
}

func view(o store.Op) opView {
	v := opView{Op: o, Cause: o.Reason}
	switch o.Outcome {
	case aa.Success:
		v.Verdict, v.Tone = "Executed", "ok"
		v.Summary = "The EntryPoint validated the operation and its call succeeded."
	case aa.Failed:
		v.Verdict, v.Tone = "Failed", "bad"
		v.Summary = "The operation was included and charged, but its call reverted."
	case aa.NotExecuted:
		v.Verdict, v.Tone = "Not executed", "warn"
		v.Summary = "The bundle transaction succeeded, but the EntryPoint made no call for this operation and emitted no event."
	case aa.Reverted:
		v.Verdict, v.Tone = "Bundle reverted", "bad"
		v.Summary = "The whole bundle transaction reverted. State changes were rolled back and the bundler paid the gas."
		switch {
		case o.FailedOp == o.Index:
			v.Summary += " The EntryPoint named this operation as the cause."
		case o.FailedOp >= 0:
			v.Cause = ""
			v.Summary += fmt.Sprintf(" The EntryPoint named operation %d of the bundle as the cause.", o.FailedOp+1)
		default:
			v.Cause = o.BundleReason
		}
	}
	if len(v.Cause) >= 4 {
		v.Hint = hints[v.Cause[:4]]
	}
	return v
}

// hints explain the EntryPoint's standard error codes.
var hints = map[string]string{
	"AA10": "The operation carries deployment code, but the account already exists.",
	"AA13": "Deploying the account failed or ran out of gas.",
	"AA20": "The account is not deployed and the operation carries no deployment code.",
	"AA21": "The account could not pay the required prefund.",
	"AA22": "The operation is outside its validity window.",
	"AA23": "The account's validation reverted or ran out of gas.",
	"AA24": "The account rejected the signature.",
	"AA25": "The nonce is not the next one the EntryPoint expects for this account.",
	"AA26": "Validation used more gas than verificationGasLimit allows.",
	"AA30": "The paymaster is not deployed.",
	"AA31": "The paymaster's deposit is too low.",
	"AA32": "The paymaster's approval is outside its validity window.",
	"AA33": "The paymaster's validation reverted or ran out of gas.",
	"AA34": "The paymaster rejected the signature.",
	"AA50": "The paymaster's post-operation step reverted.",
	"AA51": "The prefund did not cover the actual gas cost.",
	"AA95": "The bundle was sent with too little gas.",
}

// ID is the operation hash, or its place in the bundle when the chain
// never revealed a hash.
func (v opView) ID() string {
	if v.Hash != "" {
		return v.Hash
	}
	return v.TxHash
}

// Link points at this exact inclusion of the operation.
func (v opView) Link() string {
	if v.Hash != "" && v.Outcome != aa.Reverted {
		return "/op/" + v.Hash
	}
	return "/tx/" + v.TxHash + "/" + strconv.Itoa(v.Index)
}

func (v opView) Position() int { return v.Index + 1 }

// BundleFee is what the bundler paid for the transaction, in wei.
func (v opView) BundleFee() string {
	price, _ := new(big.Int).SetString(v.GasPrice, 10)
	if price == nil {
		return "0"
	}
	return price.Mul(price, big.NewInt(v.BundleGas)).String()
}

// ValidationShare is validation gas as a percentage of the gas charged.
func (v opView) ValidationShare() float64 {
	if v.GasUsed == 0 {
		return 0
	}
	return min(100, float64(v.ValidationGas)/float64(v.GasUsed)*100)
}

var funcs = template.FuncMap{
	"short": short,
	"num":   num,
	"qms":   qms,
	"utc":   func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04:05 UTC") },
	"ago":   ago,
	"pct":   func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
	"finalized": func(block int64, s store.Status) bool {
		return block <= s.Finalized
	},
}

func short(s string) string {
	if len(s) <= 14 {
		return s
	}
	return s[:8] + "…" + s[len(s)-6:]
}

// num formats an integer with thousands separators.
func num(n any) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// qms formats a wei amount in QMS, keeping four significant digits of the
// fraction so that small testnet fees stay readable.
func qms(wei string) string {
	n, ok := new(big.Int).SetString(wei, 10)
	if !ok || n.Sign() == 0 {
		return "0"
	}
	whole, frac, _ := strings.Cut(new(big.Rat).SetFrac(n, big.NewInt(1e18)).FloatString(18), ".")
	digits := len(frac) - len(strings.TrimLeft(frac, "0")) + 4
	if whole != "0" {
		digits = 4
	}
	frac = strings.TrimRight(frac[:min(digits, len(frac))], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute")
	case d < 24*time.Hour:
		return plural(int(d.Hours()), "hour")
	}
	return plural(int(d.Hours()/24), "day")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit + " ago"
	}
	return strconv.Itoa(n) + " " + unit + "s ago"
}
