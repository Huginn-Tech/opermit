package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// outcomes lists every outcome with the word and colour the pages use.
var outcomes = []struct{ Key, Label, Tone string }{
	{aa.Success, "Success", "ok"},
	{aa.Failed, "Failed", "bad"},
	{aa.Reverted, "Bundle reverted", "bad"},
	{aa.NotExecuted, "Not executed", "warn"},
}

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
	for _, x := range outcomes {
		if x.Key == o.Outcome {
			v.Verdict, v.Tone = x.Label, x.Tone
		}
	}
	switch o.Outcome {
	case aa.Success:
		v.Summary = "Validated and executed."
	case aa.Failed:
		v.Summary = "Execution reverted. The sender paid the fee."
		if o.Paymaster != "" {
			v.Summary = "Execution reverted. The paymaster paid the fee."
		}
	case aa.NotExecuted:
		v.Summary = "The bundle succeeded, but the EntryPoint emitted no event for this operation."
	case aa.Reverted:
		v.Summary = "Bundle reverted. State changes were rolled back. The bundler paid the transaction fee."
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
	"AA23": "The account's validation reverted.",
	"AA24": "The account rejected the signature.",
	"AA25": "The nonce is not the next one the EntryPoint expects for this account.",
	"AA26": "Validation used more gas than verificationGasLimit allows.",
	"AA30": "The paymaster is not deployed.",
	"AA31": "The paymaster's deposit is too low.",
	"AA32": "The paymaster's approval is outside its validity window.",
	"AA33": "The paymaster's validation reverted.",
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

// Price is what the operation paid per gas, in wei.
func (v opView) Price() string {
	cost, _ := new(big.Int).SetString(v.GasCost, 10)
	if cost == nil || v.GasUsed == 0 {
		return "0"
	}
	return cost.Div(cost, big.NewInt(v.GasUsed)).String()
}

// ValidationShare is validation gas as a percentage of the gas charged.
func (v opView) ValidationShare() float64 {
	if v.GasUsed == 0 {
		return 0
	}
	return min(100, float64(v.ValidationGas+v.PaymasterValidationGas)/float64(v.GasUsed)*100)
}

// field reads a quantity from the operation's own fields.
func (v opView) field(name string) int64 {
	var fields map[string]any
	if json.Unmarshal(v.UserOp, &fields) != nil {
		return 0
	}
	s, _ := fields[name].(string)
	n, _ := strconv.ParseInt(strings.TrimPrefix(s, "0x"), 16, 64)
	return n
}

// step is one stage of an operation's path through the EntryPoint.
type step struct {
	Name, Tone, Text, Note string // Tone is empty, bad, skip or wait
}

func (v opView) Steps(finalized int64) []step {
	val := step{"Validation", "", "Passed", ""}
	if v.ValidationGas > 0 {
		val.Note = num(v.ValidationGas) + " gas"
	}
	exec := step{"Execution", "", "Succeeded", ""}
	tx := step{"Transaction", "", "Block " + num(v.Block), fmt.Sprintf("Position %d of %d", v.Position(), v.BundleOps)}
	fin := step{"Finality", "", "Finalized", ""}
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
		tx.Text, tx.Note = "Reverted", "Block "+num(v.Block)
		exec.Tone, exec.Text = "skip", "Not reached"
		switch {
		case v.FailedOp >= 0 && v.FailedOp != v.Index:
			if v.ValidationGas == 0 {
				val.Tone, val.Text = "skip", "Not reached"
			}
		case strings.HasPrefix(v.Cause, "AA5"):
			// The paymaster's step after execution reverted.
			exec.Tone, exec.Text, tx.Tone = "", "Ran", "bad"
		case strings.HasPrefix(v.Cause, "AA9"), v.Cause == "", v.Cause == "out of gas":
			tx.Tone = "bad"
		default:
			val.Tone, val.Text = "bad", "Rejected"
		}
	}
	return []step{val, exec, tx, fin}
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
	pre := min(rest, v.field("preVerificationGas"))
	all := []part{
		{"Account validation", "a", v.ValidationGas, 0},
		{"Paymaster validation", "b", v.PaymasterValidationGas, 0},
		{"Pre-verification gas", "c", pre, 0},
		{"Execution and other", "d", rest - pre, 0},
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

// limit is a gas limit the operation set, and what was used of it when the
// trace tells.
type limit struct {
	Name        string
	Used, Limit int64
}

func (l limit) Share() float64 { return float64(l.Used) / float64(l.Limit) * 100 }

func (v opView) Limits() []limit {
	var out []limit
	for _, l := range []limit{
		{"Verification gas", v.ValidationGas, v.field("verificationGasLimit")},
		{"Paymaster verification gas", v.PaymasterValidationGas, v.field("paymasterVerificationGasLimit")},
		{"Call gas", 0, v.field("callGasLimit")},
	} {
		if l.Limit > 0 {
			out = append(out, l)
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

// explorer is the block explorer that address links point to.
var explorer string

var funcs = template.FuncMap{
	"short": func(s string) string { return cut(s, 8, 6) },
	"mid":   func(s string) string { return cut(s, 12, 10) },
	"num":   num,
	"fee":   fee,
	"utc":   func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04:05 UTC") },
	"day":   func(t time.Time) string { return t.UTC().Format("2 Jan") },
	"ago":   ago,
	"pct":   func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
	"round": func(f float64) int64 { return int64(f + 0.5) },
	"scan": func(address string) string {
		if explorer == "" {
			return ""
		}
		return explorer + "/address/" + address
	},
}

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

// fee formats a wei amount with four significant digits, in gwei when it
// is too small to read in QMS.
func fee(wei string) string {
	n, ok := new(big.Float).SetString(wei)
	if !ok || n.Sign() == 0 {
		return "0"
	}
	unit, scale := " QMS", 1e18
	if n.Cmp(big.NewFloat(1e14)) < 0 {
		unit, scale = " gwei", 1e9
	}
	f, _ := new(big.Float).Quo(n, big.NewFloat(scale)).Float64()
	// Four significant digits, without an exponent.
	decimals := max(3-int(math.Floor(math.Log10(f))), 0)
	s := strconv.FormatFloat(f, 'f', decimals, 64)
	if decimals > 0 {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if whole, frac, ok := strings.Cut(s, "."); ok {
		return num(whole) + "." + frac + unit
	}
	return num(s) + unit
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "<1 min"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " min"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " hr"
	case d < 48*time.Hour:
		return "1 day"
	}
	return strconv.Itoa(int(d.Hours()/24)) + " days"
}
