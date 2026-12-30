package aa

import (
	"math/big"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

func TestNames(t *testing.T) {
	lower := regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	for _, a := range Named() {
		if !lower.MatchString(a) || Name(a, "") == "" {
			t.Errorf("entry %q", a)
		}
	}
	for a, v := range Verifiers {
		if !lower.MatchString(a) || Name(a, "contract") != v.Name || !IsVerifier(a) {
			t.Errorf("verifier %q", a)
		}
	}
	if Name(Opermit, "bundler") != "Opermit" || Name(Opermit2, "bundler") != "Opermit 2" || Name(Opermit2, "account") != "" || Name(Opermit, "contract") != "" {
		t.Error("the name of the bundler belongs to that role alone")
	}
	if Name("0xfb18d10d985d634d2a539144eab7348ed030843e", "paymaster") != "SponsorPaymaster" {
		t.Error("the paymaster in contracts/src has no name")
	}
	const router, paymaster = "0x59ca63b6c1e0b42377edb27d93aa9c1a211f1cb1", "0x6a0dad332e9d847d6742550b3fb11903770eea5e"
	if Verifiers[moved] != Verifiers[mldsa44] || !ReadsKey(moved) || !ReadsKey(mldsa44) || ReadsKey(router) || ReadsKey("0x40df7e23f0ff67f6819169c1e77e61bd4541e117") {
		t.Error("an account can move between the two verifiers with one code, and to no other")
	}
	if Tail(moved) != "4d30" || Tail(router) != "" || Tail(paymaster) != "ea5e" || Tail(Opermit) != "" {
		t.Error("only a shared name has a tail")
	}
}

// Selectors that were compared with calls on the chain.
func TestFunctions(t *testing.T) {
	for s, name := range map[string]string{
		"0xa9059cbb": "transfer", "0xb61d27f6": "execute", "0xe9ae5c53": "execute", "0x47e1da2a": "executeBatch",
		"0x34fcd5be": "executeBatch", "0xb67c23c3": "replaceKeys",
		"0x755563ad": "setValidator", "0x971604c6": "validateSignature", "0x5ade6633": "verify", "0xfbfae033": "launchToken", "0x2bf6eda8": "verify",
		"0x15aaf972": "proposeKeyRotation", "0x032303c9": "finalizeKeyRotation", "0x44100591": "cancelKeyRotation",
		"0x0bd28e3b": "incrementNonce", "0x205c2878": "withdrawTo", "0x39d215c9": "proposeValidatorSwitch", "0xc40be261": "addSessionKey",
		"0xf165b2fe": "setDailyLimit", "0xd103e95a": "mintLusd", "0xdb6b5246": "depositNative", "0x84f4fc6a": "revokeSessionKey",
		"0x12345678": "", "": "",
	} {
		if got := Function(s); got != name {
			t.Errorf("%s: %q, want %q", s, got, name)
		}
	}
}

// Every function of the contracts in this repository that changes something has a
// name.
func TestOwnFunctions(t *testing.T) {
	declared := regexp.MustCompile(`(?s)function (\w+)\(([^)]*)\)([^{;]*)\{`)
	n := 0
	for _, file := range []string{"MLDSA44Account", "MLDSA44AccountFactory", "SponsorPaymaster"} {
		source, err := os.ReadFile("../../contracts/src/" + file + ".sol")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range declared.FindAllStringSubmatch(string(source), -1) {
			if strings.Contains(f[3], "private") || strings.Contains(f[3], "view") || strings.Contains(f[3], "pure") {
				continue
			}
			var types []string
			for _, argument := range strings.Split(f[2], ",") {
				if words := strings.Fields(argument); len(words) > 0 {
					types = append(types, words[0])
				}
			}
			signature := strings.NewReplacer("PackedUserOperation", op07, "Signer", "(address,address,bytes32,address)", "Call[]", "(address,uint256,bytes)[]").
				Replace(f[1] + "(" + strings.Join(types, ",") + ")")
			if Functions[Selector(signature)] != signature && f[1] != "validatePaymasterUserOp" {
				t.Errorf("%s has no name", signature)
			}
			n++
		}
	}
	if n < 12 {
		t.Errorf("%d functions read", n)
	}
}

func TestReasons(t *testing.T) {
	for _, c := range []struct{ outcome, raw, code, label, meaning, stage string }{
		{Reverted, "AA25 invalid account nonce", "AA25", "AA25 Invalid nonce", "The nonce was already used or is out of order.", StageValidation},
		{Reverted, "AA23 reverted: account: prefund failed", "AA23", "AA23 Prefund failed", "The account did not cover the operation's highest fee.", StageValidation},
		{Reverted, "AA23 reverted", "AA23", "AA23 Validation reverted", "The account's validation reverted or ran out of gas.", StageValidation},
		{Reverted, "QuantumSafeAccount: only EntryPoint", "", "Wrong EntryPoint", "The account does not accept calls from this EntryPoint.", StageValidation},
		{Reverted, "AA50 postOp reverted", "AA50", "AA50 Paymaster postOp reverted", "The paymaster's postOp reverted.", StageAfterCall},
		{Reverted, "AA95 out of gas", "AA95", "AA95 Bundle out of gas", "The bundle transaction had too little gas.", StageNotRun},
		{Reverted, "AA41 too little verificationGas", "AA41", "AA41 too little verificationGas", "", StageValidation},
		{Reverted, "AA90 invalid beneficiary", "AA90", "AA90 invalid beneficiary", "", StageAfterCall},
		{Reverted, "AA94 gas values overflow", "AA94", "AA94 gas values overflow", "", StageValidation},
		{Reverted, "AA98", "AA98", "AA98", "", StageUnknown},
		{Reverted, "Vault: closed", "", "Closed", "", StageUnknown},
		{Reverted, "out of gas", "", "Out of gas", "", StageUnknown},
		{Reverted, "", "", "No reason given", "", StageUnknown},
		{Failed, "out of gas", "", "Out of gas", "The call ran out of gas.", ""},
		{Failed, "execution reverted", "", "Call reverted", "The call reverted.", ""},
		{Failed, "insufficient balance for transfer", "", "Balance too low", "The balance was lower than the amount to send.", ""},
		{Failed, "custom error 0xad7954bc", "", "Paymaster postOp reverted", "The paymaster's postOp reverted.", ""},
		{Failed, "TransferHelper::transferFrom: transferFrom failed", "", "Transfer refused",
			"The token refused the transfer, as it does when the balance or the approval is too low.", ""},
		{Failed, "Faucet: nothing to claim", "", "Nothing to claim", "The call reverted.", ""},
		{Failed, "AA21 of another contract", "", "AA21 of another contract", "The call reverted.", ""},
		{Failed, "Faucet: ", "", "Faucet: ", "The call reverted.", ""},
		{Failed, "über", "", "Über", "The call reverted.", ""},
	} {
		want := Reason{c.raw, c.code, c.label, c.meaning, c.stage}
		if got := ReasonOf(c.outcome, c.raw); *got != want {
			t.Errorf("%s %q: got %+v", c.outcome, c.raw, *got)
		}
	}
	for raw := range reverts {
		if s := ReasonOf(Reverted, raw).Stage; s == StageUnknown {
			t.Errorf("%s has no stage", raw)
		}
	}
	if ReasonOf(Success, "") != nil || ReasonOf(NotExecuted, "") != nil {
		t.Error("a reason without a failure")
	}
}

func TestScheme(t *testing.T) {
	const wots, mldsa, other = "0x454ad7dc725c645a6f1b78059b5335b6fe5c42ba", "0xdc1ccdcebaff06356563a85489f329dda01be18c", "0xef75c3e037d29a384b656fcd5558ee61379f2971"
	const sphincs = "0x5afec0756e47697c6eae592debf44c4e67b0fd0a"
	hash, another := topic("a"), topic("b")
	check := func(to, hash, output string) eth.Call {
		return eth.Call{To: to, Input: validateSignature + strings.Repeat("0", 64) + hash[2:], Output: output}
	}
	verified := func(hash, output string) eth.Call {
		return eth.Call{To: mldsa, Input: eth.Hex(calldata(Verify, 0, 96, 160, 32, hash)), Output: output}
	}
	// cut where the tracer cuts it
	hashed := func(hash, output string) eth.Call {
		return eth.Call{To: sphincs, Input: VerifyHash + strings.Repeat("7", 128) + hash[2:], Output: output}
	}
	reverted := verified(hash, oneWord)
	reverted.Error = "execution reverted"
	second := verified(hash, oneWord)
	second.To = moved
	for name, c := range map[string]struct {
		calls            []eth.Call
		verifier, scheme string
	}{
		"WOTS":                   {[]eth.Call{check(wots, hash, zeroWord)}, wots, WOTS},
		"WOTS refused":           {[]eth.Call{check(wots, hash, oneWord)}, wots, ""},
		"WOTS of another hash":   {[]eth.Call{check(wots, another, zeroWord)}, wots, ""},
		"ML-DSA":                 {[]eth.Call{verified(hash, oneWord)}, mldsa, MLDSA44},
		"ML-DSA, moved":          {[]eth.Call{second}, moved, MLDSA44},
		"ML-DSA rejected":        {[]eth.Call{verified(hash, zeroWord)}, mldsa, ""},
		"ML-DSA of another hash": {[]eth.Call{verified(another, oneWord)}, mldsa, ""},
		"ML-DSA reverted":        {[]eth.Call{reverted}, mldsa, ""},
		"SPHINCS+":               {[]eth.Call{hashed(hash, oneWord)}, sphincs, SPHINCS},
		"SPHINCS+ refused":       {[]eth.Call{hashed(hash, zeroWord)}, sphincs, ""},
		"SPHINCS+, another hash": {[]eth.Call{hashed(another, oneWord)}, sphincs, ""},
		"other function":         {[]eth.Call{{To: mldsa, Input: "0x01020304", Output: oneWord}}, mldsa, ""},
		"ECDSA":                  {[]eth.Call{check(other, hash, zeroWord)}, other, ""},
		"account code":           {[]eth.Call{{To: precompile(0x01)}}, "", ""},
	} {
		// The verifier may be called from further down.
		verifier, scheme := identify(&eth.Call{Calls: []eth.Call{{Calls: c.calls}}}, hash, nil)
		if verifier != c.verifier || scheme != c.scheme {
			t.Errorf("%s: %s %q", name, verifier, scheme)
		}
	}
	// The tracer keeps an input as far as accepted reads it.
	for _, selector := range []string{Verify, VerifyWithKey, VerifyHash} {
		if !strings.Contains(eth.Tracer["tracer"], "'"+selector+"': ") {
			t.Errorf("the tracer does not know %s", selector)
		}
	}
	for answer, yes := range map[string]bool{oneWord: true, zeroWord: false} {
		if s := stopped(&eth.Call{Calls: []eth.Call{verified(another, answer)}}); (s == nil) != yes {
			t.Errorf("stopped by the answer %s: %+v", answer, s)
		}
	}
}

// Block 154974: an ECDSA and an ML-DSA-44 signature. The input of the verifier
// is recorded up to the end of the message.
func TestHybrid(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*eth.Call)
		scheme string
	}{
		"as recorded":    {func(*eth.Call) {}, MLDSA44},
		"rejected":       {func(c *eth.Call) { c.Output = zeroWord }, ""},
		"another scheme": {func(c *eth.Call) { c.Input = VerifyWithKey + oneWord[2:] + c.Input[74:] }, ""},
		"another hash":   {func(c *eth.Call) { c.Input = c.Input[:len(c.Input)-2] + "00" }, ""},
	} {
		fx := load(t, "154974")
		walk(&fx.Trace, func(x *eth.Call) bool {
			if callSelector(x) == VerifyWithKey {
				c.change(x)
			}
			return true
		})
		r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
		if err != nil || r.Ops[0].Scheme != c.scheme || r.Ops[0].Verifier != "0x40df7e23f0ff67f6819169c1e77e61bd4541e117" {
			t.Errorf("%s: scheme %q, %v", name, r.Ops[0].Scheme, err)
		}
	}
}

// Block 89522: an LMS signature, checked by the account's own code.
func TestLMS(t *testing.T) {
	fx := load(t, "89522")
	var validation *eth.Call
	walk(&fx.Trace, func(c *eth.Call) bool {
		if validateUserOp[callSelector(c)] {
			validation = c
		}
		return true
	})
	scheme := func(output string) string {
		validation.Output = output
		r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
		if err != nil {
			t.Fatal(err)
		}
		return r.Ops[0].Scheme
	}
	until := eth.Hex(word(new(big.Int).Lsh(big.NewInt(1), 170))) // accepted, with a time limit
	for output, want := range map[string]string{zeroWord: LMS, until: LMS, oneWord: "", "": ""} {
		if got := scheme(output); got != want {
			t.Errorf("output %q: %q", output, got)
		}
	}
	kept := validation.Calls
	validation.Calls = nil
	for _, c := range kept {
		if c.To == precompile(0x02) && len(validation.Calls) < 66 {
			validation.Calls = append(validation.Calls, c)
		}
	}
	if got := scheme(zeroWord); got != "" {
		t.Errorf("66 hashes: %q", got)
	}
}

// Block 98419: a WOTS signature, checked by the code of a QShield account.
func TestQShield(t *testing.T) {
	fx := load(t, "98419")
	r, err := Analyze(fx.EntryPoint, chain, fx.Input, &fx.Receipt, &fx.Trace)
	if err != nil || r.Ops[0].Scheme != WOTS || r.Ops[0].Verifier != "" {
		t.Fatalf("%+v, %v", r, err)
	}
	for name, change := range map[string]func(c *eth.Call, signature []byte) []byte{
		"refused":            func(c *eth.Call, s []byte) []byte { c.Output = oneWord; return s },
		"reverted":           func(c *eth.Call, s []byte) []byte { c.Error = "execution reverted"; return s },
		"another EntryPoint": func(c *eth.Call, s []byte) []byte { c.From = account; return s },
		"another length":     func(c *eth.Call, s []byte) []byte { return s[1:] },
		"leaf 64":            func(c *eth.Call, s []byte) []byte { s[3] = 64; return s },
	} {
		validation := fx.Trace.Calls[0]
		signature := change(&validation, slices.Clone(r.Ops[0].Signature))
		if verifier, scheme := identify(&validation, r.Ops[0].Hash, signature); verifier != "" || scheme != "" {
			t.Errorf("%s: %s %q", name, verifier, scheme)
		}
	}
}
