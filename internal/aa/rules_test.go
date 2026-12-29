package aa

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	entryPoint = "0x0000000071727de22e5e9d8baf0edac6f37da032"
	creator    = "0xefc2c1444ebcc4db75e7613d20c6a62ff67a167c"
	account    = "0x00000000000000000000000000000000000000a1"
	maker      = "0x00000000000000000000000000000000000000f1"
	sponsor    = "0x00000000000000000000000000000000000000b1"
	token      = "0x00000000000000000000000000000000000000c1"
	nobody     = "0x00000000000000000000000000000000000000d1"
	mldsa44    = "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	moved      = "0x1a4906c229762b55c89c9bb945e3e123860d4d30" // the same code
	handed     = "0x40df7e23f0ff67f6819169c1e77e61bd4541e117" // MLDSAVerifier
)

// The recordings are debug_traceTransaction replies of mined bundles, cut to
// what CheckRules reads of the validation.
func TestCheckRulesRecorded(t *testing.T) {
	files, _ := filepath.Glob("testdata/rules/*.json.gz")
	if len(files) == 0 {
		t.Fatal("no recordings")
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json.gz")
		t.Run(name, func(t *testing.T) {
			op, trace := recording(t, name)
			err := CheckRules(op, trace, nil, DefaultStake, Verifiers)
			if name != "created-with-module" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			// The new account registers with a module, in its slots there.
			wantRule(t, err, "STO-022", ruleViolation)
			staked := map[string]Stake{op.Factory(): DefaultStake}
			if err := CheckRules(op, trace, staked, DefaultStake, Verifiers); err != nil {
				t.Error(err)
			}
		})
	}

	// Without its entry the verifier's GAS is a violation.
	op, trace := recording(t, "ml-dsa-44")
	wantRule(t, CheckRules(op, trace, nil, DefaultStake, nil), "OP-012", ruleViolation)

	// The account has moved to the second contract with that code.
	var move func(*RuleTrace)
	move = func(f *RuleTrace) {
		for _, a := range []*string{&f.From, &f.To} {
			*a = strings.ReplaceAll(*a, mldsa44, moved)
		}
		for i := range f.Calls {
			move(&f.Calls[i])
		}
	}
	move(trace)
	if err := CheckRules(op, trace, nil, DefaultStake, Verifiers); err != nil {
		t.Error(err)
	}
}

func recording(t *testing.T, name string) (Op, *RuleTrace) {
	t.Helper()
	f, err := os.Open("testdata/rules/" + name + ".json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	trace := &RuleTrace{}
	if err := json.NewDecoder(z).Decode(trace); err != nil {
		t.Fatal(err)
	}
	b, err := DecodeHandleOps(trace.Input)
	if err != nil {
		t.Fatal(err)
	}
	return b.Ops[0], trace
}

func wantRule(t *testing.T, err error, rule string, code int) {
	t.Helper()
	var r *Rejection
	if !errors.As(err, &r) {
		t.Fatalf("got %v, want %s", err, rule)
	}
	if r.Data["rule"] != rule || r.Code != code || !strings.Contains(r.Message, rule) || !strings.Contains(r.Message, r.Data["contract"]) {
		t.Errorf("got %d %s %v, want %d %s", r.Code, r.Message, r.Data, code, rule)
	}
}

// validation is a small handleOps trace. Tests add to its frames.
type validation struct {
	op                                Op
	root                              *RuleTrace
	factory, create, account, sponsor *RuleTrace // create is the account's constructor
}

func newValidation(created bool) *validation {
	v := &validation{op: Op{Sender: account, PaymasterAndData: append(eth.Bytes(sponsor), make([]byte, 32)...)}}
	v.root = &RuleTrace{Type: "CALL", From: nobody, To: entryPoint, Calls: make([]RuleTrace, 0, 4)}
	call := func(to, sel string) *RuleTrace {
		v.root.Calls = append(v.root.Calls, RuleTrace{Type: "CALL", From: entryPoint, To: to, Input: sel})
		return &v.root.Calls[len(v.root.Calls)-1]
	}
	if created {
		v.op.InitCode = eth.Bytes(maker)
		c := call(creator, createSender)
		v.factory = add(c, "CALL", maker, "0x")
		uses(v.factory, opCreate2)
		v.create = add(v.factory, "CREATE2", account, "0x")
	}
	v.account = call(account, Selector("validateUserOp("+op07+",bytes32,uint256)"))
	v.sponsor = call(sponsor, Selector("validatePaymasterUserOp("+op07+",bytes32,uint256)"))
	v.sponsor.Output = eth.Hex(append(word(big.NewInt(64)), make([]byte, 64)...))
	execution := call(entryPoint, "0x0042dc53")
	uses(execution, 0x42)
	uses(add(execution, "CALL", account, "0x"), 0x42)
	return v
}

// add makes a frame call another. The frame has room for more calls, so that
// pointers to them stay good.
func add(f *RuleTrace, kind, to, input string) *RuleTrace {
	if f.Calls == nil {
		f.Calls = make([]RuleTrace, 0, 8)
	}
	f.Calls = append(f.Calls, RuleTrace{Type: kind, From: f.To, To: to, Input: input})
	return &f.Calls[len(f.Calls)-1]
}

func uses(f *RuleTrace, ops ...opcode) {
	if f.Opcodes == nil {
		f.Opcodes = map[opcode]uint64{}
	}
	for _, o := range ops {
		f.Opcodes[o]++
	}
}

func finds(f *RuleTrace, address string, size uint64) {
	raw := fmt.Sprintf(`{"contractSize": {%q: {"contractSize": %d, "opcode": 241}}}`, address, size)
	if err := json.Unmarshal([]byte(raw), f); err != nil {
		panic(err)
	}
}

func slots(f *RuleTrace, kind string, slots ...string) {
	set := map[string]int{}
	for _, s := range slots {
		set[s] = 1
	}
	raw, _ := json.Marshal(map[string]any{"accessedSlots": map[string]any{kind: set}})
	if err := json.Unmarshal(raw, f); err != nil {
		panic(err)
	}
}

// mapping returns the slot of a key in a mapping, plus n, and records what
// was hashed.
func (v *validation) mapping(key, slot string, n int64) string {
	num := func(s string) []byte { n, _ := new(big.Int).SetString(s, 0); return word(n) }
	preimage := append(num(key), num(slot)...)
	v.root.Keccak = append(v.root.Keccak, eth.Hex(preimage))
	h := new(big.Int).SetBytes(eth.Keccak(preimage))
	return eth.Hex(word(h.Add(h, big.NewInt(n))))
}

func TestCheckRules(t *testing.T) {
	const slot3 = "0x0000000000000000000000000000000000000000000000000000000000000003"
	deposit := depositTo + padded(account)
	low := Stake{big.NewInt(1), 86400}

	// The factory publishes a key contract, notes it, and creates the account.
	oneStep := func(v *validation) {
		uses(v.factory, opCreate2)
		add(v.factory, "CREATE2", token, "0x")
		finds(v.factory, account, 0)
		finds(v.factory, token, 20545)
		slots(v.factory, "reads", v.mapping(token, "0x0", 0))
		slots(v.factory, "writes", v.mapping(token, "0x0", 0))
		slots(v.create, "writes", slot3)
		slots(v.account, "reads", slot3)
		finds(v.account, token, 20545)
		uses(add(v.account, "STATICCALL", mldsa44, "0x"), opGas)
	}

	cases := []struct {
		name    string
		created bool // the operation creates its account
		make    func(v *validation)
		staked  string // the entity with a stake
		rule    string // "" when the operation is within the rules
	}{
		{"plain", false, func(v *validation) {}, "", ""},
		{"plain with factory", true, func(v *validation) {}, "", ""},

		{"key and account in one operation", true, oneStep, maker, ""},
		{"key and account in one operation, no stake", true, oneStep, "", "OP-031"},

		{"clock", false, func(v *validation) { uses(v.account, 0x42) }, "", "OP-011"},
		{"clock, staked", false, func(v *validation) { uses(v.sponsor, 0x42) }, sponsor, "OP-011"},
		{"clock in a library", false, func(v *validation) { uses(add(v.account, "DELEGATECALL", token, "0x"), 0x42) }, "", "OP-011"},
		{"invalid", false, func(v *validation) { uses(v.account, 0xfe) }, "", "OP-011"},
		{"self-destruct", false, func(v *validation) { uses(v.account, 0xff) }, "", "OP-011"},
		{"gas", false, func(v *validation) { uses(v.account, opGas) }, "", "OP-012"},
		{"gas in the known verifier", false, func(v *validation) { uses(add(v.account, "STATICCALL", mldsa44, "0x"), opGas) }, "", ""},
		{"unassigned", false, func(v *validation) { uses(v.account, 0x0c) }, "", "OP-013"},
		{"out of gas", false, func(v *validation) { add(v.account, "CALL", token, "0x").OutOfGas = true }, "", "OP-020"},
		{"precompile out of gas", false, func(v *validation) {
			finds(v.account, precompile(1), 0)
			add(v.account, "CALL", precompile(1), "0x").OutOfGas = true
		}, "", ""},

		{"second create2", true, func(v *validation) { uses(v.factory, opCreate2) }, "", "OP-031"},
		{"second create2, staked", true, func(v *validation) { uses(v.factory, opCreate2) }, maker, ""},
		{"create2 of another contract", true, func(v *validation) { v.create.To = token }, "", "OP-031"},
		{"create2 without factory", false, func(v *validation) { uses(v.account, opCreate2) }, account, "OP-031"},
		{"create2 by the paymaster", true, func(v *validation) { uses(v.sponsor, opCreate2) }, sponsor, "OP-031"},
		{"create2 by the account", true, func(v *validation) { uses(v.account, opCreate2) }, "", "EREP-060"},
		{"create2 by the account, staked", true, func(v *validation) { uses(v.account, opCreate2) }, maker, ""},
		{"create by the new account", true, func(v *validation) { uses(v.create, opCreate) }, "", ""},
		{"create by an old account", false, func(v *validation) { uses(v.account, opCreate) }, "", "OP-011"},
		{"create by the factory", true, func(v *validation) { uses(v.factory, opCreate) }, "", "EREP-060"},
		{"create by the factory, staked", true, func(v *validation) { uses(v.factory, opCreate) }, maker, ""},

		{"no code", false, func(v *validation) { finds(v.account, nobody, 0) }, "", "OP-041"},
		{"no code, in the verifier that reads keys", false, func(v *validation) { finds(add(v.account, "STATICCALL", mldsa44, "0x"), nobody, 0) }, "", "OP-041"},
		{"no code, in the verifier handed the key", false, func(v *validation) { finds(add(v.account, "STATICCALL", handed, "0x"), nobody, 0) }, "", ""},
		{"no code, in a contract it calls", false, func(v *validation) {
			finds(add(add(v.account, "STATICCALL", handed, "0x"), "STATICCALL", token, "0x"), nobody, 0)
		}, "", "OP-041"},
		{"account before it has code", true, func(v *validation) { finds(v.factory, account, 0) }, "", ""},
		{"unknown precompile", false, func(v *validation) { finds(v.account, precompile(0x12), 0) }, "", "OP-041"},
		{"precompiles", false, func(v *validation) {
			for _, n := range []int{1, 2, 0x11, 0x100} {
				finds(v.account, precompile(n), 0)
			}
		}, "", ""},

		{"entry point's code", false, func(v *validation) { v.account.CodeRead = []string{entryPoint} }, "", "OP-054"},
		{"prefund", false, func(v *validation) {
			finds(v.account, entryPoint, 16035)
			add(v.account, "CALL", entryPoint, "0x").Value = "0x5"
		}, "", ""},
		{"empty call from a constructor", true, func(v *validation) { add(v.create, "CALL", entryPoint, "0x").Value = "0x0" }, "", ""},
		{"prefund by the paymaster", false, func(v *validation) { add(v.sponsor, "CALL", entryPoint, "0x").Value = "0x5" }, "", "OP-054"},
		{"deposit", false, func(v *validation) { add(v.account, "CALL", entryPoint, deposit).Value = "0x5" }, "", ""},
		{"deposit by the factory", true, func(v *validation) { add(v.factory, "CALL", entryPoint, deposit).Value = "0x5" }, "", ""},
		{"deposit for another", false, func(v *validation) { add(v.account, "CALL", entryPoint, depositTo+padded(nobody)) }, "", "OP-054"},
		{"nonce", false, func(v *validation) { add(v.account, "CALL", entryPoint, incrementNonce) }, "", ""},
		{"nonce by the paymaster", false, func(v *validation) { add(v.sponsor, "CALL", entryPoint, incrementNonce) }, "", "OP-054"},
		{"balance of the entry point", false, func(v *validation) { add(v.account, "STATICCALL", entryPoint, "0x70a08231") }, "", "OP-054"},
		{"entry point as a library", false, func(v *validation) { add(v.account, "DELEGATECALL", entryPoint, "0x") }, "", "OP-054"},
		{"value", false, func(v *validation) { add(v.account, "CALL", token, "0x").Value = "0x1" }, "", "OP-061"},

		{"balance", false, func(v *validation) { uses(v.account, opBalance) }, "", "OP-080"},
		{"own balance", false, func(v *validation) { uses(v.sponsor, opSelfBalance) }, account, "OP-080"},
		{"balance, staked", false, func(v *validation) { uses(v.sponsor, opBalance) }, sponsor, ""},

		{"account's storage", false, func(v *validation) {
			slots(v.account, "writes", slot3)
			slots(add(v.account, "DELEGATECALL", token, "0x"), "transientWrites", slot3)
			slots(add(v.sponsor, "CALL", account, "0x"), "reads", slot3)
		}, "", ""},
		{"account's slot", false, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping(account, "0x1", 128), "0x"+padded(account))
		}, "", ""},
		{"account's slot, too far", false, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping(account, "0x1", 129))
		}, "", "STO-033"},
		{"account's slot, nested", false, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping("0x7", v.mapping(account, "0x1", 2), 1))
		}, "", ""},
		{"account's slot, nested too deep", false, func(v *validation) {
			at := v.mapping(account, "0x1", 0)
			for range 4 {
				at = v.mapping("0x7", at, 0)
			}
			slots(add(v.account, "CALL", token, "0x"), "writes", at)
		}, "", "STO-033"},
		{"another's slot, nested", false, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping("0x7", v.mapping(nobody, "0x1", 2), 1))
		}, "", "STO-033"},
		{"account's slot in the paymaster", false, func(v *validation) {
			slots(v.sponsor, "reads", v.mapping(account, "0x1", 0))
		}, "", "STO-031"},
		{"new account's slot", true, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping(account, "0x1", 0))
		}, "", "STO-022"},
		{"new account's slot, staked", true, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "writes", v.mapping(account, "0x1", 0))
		}, maker, ""},
		{"new account's slot, by the paymaster", true, func(v *validation) {
			slots(add(v.sponsor, "CALL", token, "0x"), "reads", v.mapping(account, "0x1", 0))
		}, maker, "STO-022"},
		{"new account's slot, by a staked paymaster", true, func(v *validation) {
			slots(add(v.sponsor, "CALL", token, "0x"), "reads", v.mapping(account, "0x1", 0))
		}, sponsor, ""},

		{"entity's storage", false, func(v *validation) { slots(v.sponsor, "writes", slot3) }, "", "STO-031"},
		{"entity's transient storage", false, func(v *validation) { slots(v.sponsor, "transientReads", slot3) }, "", "STO-031"},
		{"entity's storage, staked", false, func(v *validation) { slots(v.sponsor, "writes", slot3) }, sponsor, ""},
		{"entity's slot", false, func(v *validation) {
			slots(add(v.sponsor, "CALL", token, "0x"), "writes", v.mapping(sponsor, "0x1", 0))
		}, "", "STO-032"},
		{"entity's slot, staked", false, func(v *validation) {
			slots(add(v.sponsor, "CALL", token, "0x"), "writes", v.mapping(sponsor, "0x1", 0))
		}, sponsor, ""},
		{"read elsewhere", false, func(v *validation) { slots(add(v.account, "CALL", token, "0x"), "reads", slot3) }, "", "STO-033"},
		{"read elsewhere, staked", false, func(v *validation) { slots(add(v.account, "CALL", token, "0x"), "reads", slot3) }, account, ""},
		{"write elsewhere, staked", false, func(v *validation) {
			slots(add(v.sponsor, "CALL", token, "0x"), "transientWrites", slot3)
		}, sponsor, "STO-033"},
		{"storage of another entity", false, func(v *validation) { slots(add(v.account, "CALL", sponsor, "0x"), "reads", slot3) }, account, "STO-033"},
		{"opcode after storage", false, func(v *validation) {
			slots(add(v.account, "CALL", token, "0x"), "reads", slot3)
			uses(v.sponsor, 0x42)
		}, "", "OP-011"},

		{"context", false, func(v *validation) { v.sponsor.Output = contextOf(2048) }, "", ""},
		{"large context", false, func(v *validation) { v.sponsor.Output = contextOf(2049) }, sponsor, "LIM-020"},
		{"delegated paymaster", false, func(v *validation) { finds(v.root, sponsor, 23) }, "", "AUTH-020"},
		{"delegated factory", true, func(v *validation) { finds(&v.root.Calls[0], maker, 23) }, "", "AUTH-020"},
		{"delegated account", false, func(v *validation) { finds(v.root, account, 23); finds(v.sponsor, account, 23) }, "", ""},
		{"another delegated account", false, func(v *validation) { finds(v.account, nobody, 23) }, "", "AUTH-030"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newValidation(c.created)
			c.make(v)
			err := CheckRules(v.op, v.root, map[string]Stake{c.staked: DefaultStake}, DefaultStake, Verifiers)
			if c.rule == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantRule(t, err, c.rule, ruleViolation)
		})
	}

	// A stake that is there but too small has a code of its own.
	v := newValidation(false)
	uses(v.sponsor, opBalance)
	err := CheckRules(v.op, v.root, map[string]Stake{sponsor: low}, DefaultStake, Verifiers)
	wantRule(t, err, "OP-080", stakeTooLow)
	const text = "paymaster uses banned opcode: BALANCE at " + sponsor + ": the paymaster needs a larger or longer stake in the EntryPoint (ERC-7562 OP-080)"
	if r := err.(*Rejection); r.Message != text || r.Data["paymaster"] != sponsor || r.Data["minimumUnstakeDelay"] != "0x15180" {
		t.Errorf("got %s %v", r.Message, r.Data)
	}
	if err := CheckRules(v.op, v.root, map[string]Stake{sponsor: low}, low, Verifiers); err != nil {
		t.Error(err)
	}
}

func contextOf(size int) string {
	b := append(word(big.NewInt(64)), make([]byte, 32)...)
	return eth.Hex(append(append(b, word(big.NewInt(int64(size)))...), make([]byte, size+31)...))
}

// The largest trace a validation can cause: every bit of its gas spent on
// hashes and slots, or on calls.
func TestCheckRulesHostile(t *testing.T) {
	v := newValidation(false)
	at := account
	for i := range 100_000 {
		// Each mapping is inside the one before.
		at = v.mapping(fmt.Sprint(i), at, 0)
	}
	contract := add(v.account, "CALL", token, "0x")
	set := make([]string, 50_000)
	for i := range set {
		set[i] = v.mapping(account, fmt.Sprint(i), 0)
	}
	slots(contract, "transientReads", append(set, at)...)
	start := time.Now()
	wantRule(t, CheckRules(v.op, v.root, nil, DefaultStake, Verifiers), "STO-033", ruleViolation)
	if d := time.Since(start); d > 20*time.Second { // it takes seconds under the race detector
		t.Errorf("took %v", d)
	}

	v = newValidation(false)
	deep := v.account
	for range 1000 {
		deep = add(deep, "CALL", token, "0x")
	}
	deep.OutOfGas = true
	wantRule(t, CheckRules(v.op, v.root, nil, DefaultStake, Verifiers), "OP-020", ruleViolation)
}

func TestReadStakes(t *testing.T) {
	answers := map[string][]int64{maker: {9, 1, 5, 86400, 0}, sponsor: {9, 0, 5, 86400, 1797500000}}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqs []struct{ Params []any }
		if err := json.NewDecoder(r.Body).Decode(&reqs); err != nil {
			t.Error(err)
		}
		var replies []map[string]any
		for i, q := range reqs {
			call := q.Params[0].(map[string]any)
			input := call["input"].(string)
			if call["to"] != entryPoint || q.Params[1] != "0x10" || !strings.HasPrefix(input, "0x5287ce12") {
				t.Errorf("asked %v", q.Params)
			}
			var out []byte
			for _, n := range answers["0x"+input[34:]] {
				out = append(out, word(big.NewInt(n))...)
			}
			replies = append(replies, map[string]any{"id": i, "result": eth.Hex(out)})
		}
		json.NewEncoder(w).Encode(replies)
	}))
	defer node.Close()
	stakes, err := ReadStakes(context.Background(), eth.New(node.URL), entryPoint, "0x10", maker, "", sponsor)
	if err != nil {
		t.Fatal(err)
	}
	s := stakes[maker]
	if len(stakes) != 1 || s.Wei.Int64() != 5 || !s.Covers(Stake{big.NewInt(5), 86400}) || s.Covers(Stake{big.NewInt(6), 1}) || s.Covers(Stake{big.NewInt(5), 86401}) {
		t.Errorf("got %v", stakes)
	}
	if _, err := ReadStakes(context.Background(), eth.New(node.URL), entryPoint, "0x10", nobody); err == nil {
		t.Error("an empty answer was read as a stake")
	}
}
