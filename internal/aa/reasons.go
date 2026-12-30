package aa

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Stages at which a bundle can revert for one operation.
const (
	StageValidation = "validation" // the operation did not pass validation
	StageNotRun     = "not run"    // validated, then the bundle ran out of gas
	StageAfterCall  = "after call" // the call ran and was rolled back
	StageUnknown    = "unknown"
)

// Reason is why an operation failed.
type Reason struct {
	Raw     string // the contract's own message, unchanged
	Code    string // the EntryPoint's code, such as AA25
	Label   string // two or three words for a list
	Meaning string // one sentence, or empty
	Stage   string // of a reverted operation
}

var (
	isCode = regexp.MustCompile(`^AA\d\d`)
	// inner is the account's or paymaster's own message behind AA23 or AA33.
	inner  = regexp.MustCompile(`^AA[23]3 reverted: (?:.*: )?(.+)$`)
	prefix = regexp.MustCompile(`^\w+: (.+)$`) // the name of a contract
)

// reverts explains the EntryPoints' codes, and the messages of contracts that
// have none.
var reverts = map[string]struct{ label, meaning string }{
	"AA10": {"Sender exists", "The operation asks to create an account that already exists."},
	"AA13": {"Account creation failed", "Account creation failed or ran out of gas."},
	"AA14": {"Wrong account address", "The factory returned a different address than the sender."},
	"AA15": {"Account not created", "No contract at the sender address after account creation."},
	"AA20": {"No account contract", "No contract at the sender address."},
	"AA21": {"No prefund", "The account did not cover the operation's highest fee."},
	"AA22": {"Expired or not yet valid", "The signature has expired or is not valid yet."},
	"AA23": {"Validation reverted", "The account's validation reverted or ran out of gas."},
	"AA24": {"Invalid signature", "The account did not accept the signature."},
	"AA25": {"Invalid nonce", "The nonce was already used or is out of order."},
	"AA26": {"Over the validation limit", "Validation used more gas than its limit."},
	"AA30": {"No paymaster contract", "No contract at the paymaster address."},
	"AA31": {"Paymaster deposit too low", "The paymaster's deposit is too low."},
	"AA32": {"Paymaster data not valid now", "The paymaster's data has expired or is not valid yet."},
	"AA33": {"Paymaster validation reverted", "The paymaster's validation reverted or ran out of gas."},
	"AA34": {"Invalid paymaster signature", "The paymaster did not accept the signature in its data."},
	"AA36": {"Over the paymaster limit", "Paymaster validation used more gas than its limit."},
	"AA40": {"Over the validation limit", "Validation used more gas than its limit."},
	"AA50": {"Paymaster postOp reverted", "The paymaster's postOp reverted."},
	"AA51": {"Fee above the prefund", "The fee was higher than the prefund."},
	"AA95": {"Bundle out of gas", "The bundle transaction had too little gas."},

	"AA23 reverted: account: prefund failed":          {"Prefund failed", "The account did not cover the operation's highest fee."},
	"EntryPoint: invalid nonce":                       {"Invalid nonce", "The nonce was already used or is out of order."},
	"EntryPoint: account signature validation failed": {"Invalid signature", "The account did not accept the signature."},
	"EntryPoint: account validation failed":           {"Validation failed", "The account did not pass validation."},
	"QuantumSafeAccount: only EntryPoint":             {"Wrong EntryPoint", "The account does not accept calls from this EntryPoint."},
	"QuantumSafeAccount: failed to pay missing funds": {"Prefund unpaid", "The account did not pay the missing part of the prefund."},
}

// failures explains the reasons of a call that reverted.
var failures = map[string]struct{ label, meaning string }{
	"out of gas":              {"Out of gas", "The call ran out of gas."},
	"execution reverted":      {"Call reverted", "The call reverted."},
	noBalance:                 {"Balance too low", "The balance was lower than the amount to send."},
	"custom error 0xdeadaa51": {"Fee above the prefund", "The fee was higher than the prefund, so the call was rolled back."},
	"custom error " + Selector("PostOpReverted(bytes)"): {"Paymaster postOp reverted", "The paymaster's postOp reverted."},

	"Withdraw amount too large":                         {"Withdraw amount too large", "The amount was higher than the deposit."},
	"TransferHelper::transferFrom: transferFrom failed": {"Transfer refused", "The token refused the transfer, as it does when the balance or the approval is too low."},
}

// ReasonOf explains why an operation with this outcome failed, or returns nil
// when it did not. A message nobody has read keeps its own words: its stage is
// unknown, and nothing is said about it.
func ReasonOf(outcome, raw string) *Reason {
	r := &Reason{Raw: raw, Label: "No reason given"}
	if m := prefix.FindStringSubmatch(raw); m != nil {
		r.Label = capital(m[1])
	} else if raw != "" {
		r.Label = capital(raw)
	}
	switch outcome {
	case Failed:
		// A code in the message of a call is that contract's own.
		r.Meaning = "The call reverted."
		if f, ok := failures[raw]; ok {
			r.Label, r.Meaning = f.label, f.meaning
		}
	case Reverted:
		r.Code, r.Stage = isCode.FindString(raw), stage(raw)
		if k, ok := reverts[r.Code]; ok {
			r.Label, r.Meaning = r.Code+" "+k.label, k.meaning
			if m := inner.FindStringSubmatch(raw); m != nil {
				r.Label, r.Meaning = r.Code+" "+capital(m[1]), strings.Replace(k.meaning, " or ran out of gas", "", 1)
				if own, ok := reverts[raw]; ok {
					r.Meaning = own.meaning
				}
			}
		} else if k, ok := reverts[raw]; ok {
			r.Label, r.Meaning = k.label, k.meaning
		}
	default:
		return nil
	}
	return r
}

// stage tells from the reason of a reverted bundle how far the operation came.
func stage(raw string) string {
	code := isCode.FindString(raw)
	switch {
	case code == "":
		if _, ok := reverts[raw]; ok { // all of them come from validation
			return StageValidation
		}
	case code[2] >= '1' && code[2] <= '4', code == "AA93", code == "AA94", code == "AA96":
		return StageValidation
	case code == "AA95":
		return StageNotRun
	case code[2] == '5', code == "AA90", code == "AA91":
		return StageAfterCall
	}
	return StageUnknown
}

func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
