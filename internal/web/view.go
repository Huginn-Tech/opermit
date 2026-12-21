package web

import (
	"bytes"
	"encoding/json"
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
		v.Verdict, v.Tone = "Success", "ok"
		v.Summary = "Validated and executed."
	case aa.Failed:
		v.Verdict, v.Tone = "Failed", "bad"
		v.Summary = "Included and charged. The call reverted."
	case aa.NotExecuted:
		v.Verdict, v.Tone = "Not executed", "warn"
		v.Summary = "The bundle succeeded, but the EntryPoint emitted no event for this operation."
	case aa.Reverted:
		v.Verdict, v.Tone = "Reverted", "bad"
		v.Summary = "Bundle reverted. State changes were rolled back."
		switch {
		case o.FailedOp == o.Index:
		case o.FailedOp >= 0:
			v.Cause = ""
			v.Summary += fmt.Sprintf(" Operation %d of the bundle caused the revert.", o.FailedOp+1)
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

// ID is the operation hash, or the bundle's hash when the chain never
// revealed one.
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

// step is one stage of an operation's path through the EntryPoint.
type step struct {
	Name, Tone, Text, Note string // Tone is ok, bad, skip or wait
}

func (v opView) Steps(finalized int64) []step {
	val := step{"Validation", "ok", "Passed", ""}
	if v.ValidationGas > 0 {
		val.Note = num(v.ValidationGas) + " gas"
	}
	exec := step{"Execution", "ok", "Success", ""}
	incl := step{"Inclusion", "ok", "Block " + num(v.Block), fmt.Sprintf("Operation %d of %d", v.Position(), v.BundleOps)}
	fin := step{"Finality", "ok", "Finalized", ""}
	if v.Block > finalized {
		fin.Tone, fin.Text = "wait", "Pending"
	}
	switch v.Outcome {
	case aa.Failed:
		exec.Tone, exec.Text = "bad", "Reverted"
	case aa.NotExecuted:
		exec.Tone, exec.Text = "skip", "No event"
		if v.ValidationGas == 0 {
			val.Tone, val.Text = "skip", "Not called"
		}
	case aa.Reverted:
		incl.Tone, incl.Text, incl.Note = "bad", "Rolled back", "Block "+num(v.Block)
		exec.Tone, exec.Text = "skip", "Not reached"
		switch {
		case v.FailedOp >= 0 && v.FailedOp != v.Index:
			if v.ValidationGas == 0 {
				val.Tone, val.Text = "skip", "Not reached"
			}
		case strings.HasPrefix(v.Cause, "AA9"):
		default:
			val.Tone, val.Text = "bad", "Failed"
		}
	}
	return []step{val, exec, incl, fin}
}

// part is one share of the gas an operation was charged for.
type part struct {
	Name, Class string
	Gas         int64
	Share       float64
}

func (v opView) Parts() []part {
	if v.GasUsed == 0 {
		return nil
	}
	rest := max(0, v.GasUsed-v.ValidationGas-v.PaymasterValidationGas)
	all := []part{
		{"Account validation", "a", v.ValidationGas, 0},
		{"Paymaster validation", "b", v.PaymasterValidationGas, 0},
		{"Execution and overhead", "c", rest, 0},
	}
	total := float64(v.ValidationGas + v.PaymasterValidationGas + rest)
	var out []part
	for _, p := range all {
		if p.Gas > 0 {
			p.Share = float64(p.Gas) / total * 100
			out = append(out, p)
		}
	}
	return out
}

// limit is a gas limit the operation set for itself.
type limit struct{ Name, Gas string }

func (v opView) Limits() []limit {
	var fields map[string]any
	if json.Unmarshal(v.UserOp, &fields) != nil {
		return nil
	}
	var out []limit
	for _, l := range [][2]string{
		{"verificationGasLimit", "Verification gas limit"},
		{"paymasterVerificationGasLimit", "Paymaster verification gas limit"},
		{"callGasLimit", "Call gas limit"},
		{"preVerificationGas", "Pre-verification gas"},
	} {
		s, _ := fields[l[0]].(string)
		if n, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16); ok {
			out = append(out, limit{l[1], num(n)})
		}
	}
	return out
}

// Fields is the operation as a bundler would return it.
func (v opView) Fields() string {
	var buf bytes.Buffer
	if json.Indent(&buf, v.UserOp, "", "  ") != nil {
		return string(v.UserOp)
	}
	return buf.String()
}

var funcs = template.FuncMap{
	"short": short,
	"mid":   func(s string) string { return cut(s, 12, 10) },
	"num":   num,
	"qms":   qms,
	"utc":   func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04:05 UTC") },
	"day":   func(t time.Time) string { return t.UTC().Format("2 Jan") },
	"ago":   ago,
	"pct":   func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
}

func short(s string) string { return cut(s, 8, 6) }

func cut(s string, head, tail int) string {
	if len(s) <= head+tail+2 {
		return s
	}
	return s[:head] + "…" + s[len(s)-tail:]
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
		return strconv.Itoa(int(d.Minutes())) + " min ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " hr ago"
	case d < 48*time.Hour:
		return "1 day ago"
	}
	return strconv.Itoa(int(d.Hours()/24)) + " days ago"
}
