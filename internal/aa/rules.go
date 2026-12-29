package aa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	ruleViolation = -32502
	stakeTooLow   = -32505

	maxContext     = 2048 // bytes a paymaster may hand to its postOp
	delegationSize = 23   // code size of an account with an EIP-7702 delegation
)

// Stake is what an address has locked in the EntryPoint.
type Stake struct {
	Wei   *big.Int
	Delay uint64 // seconds between unlocking and withdrawing
}

// DefaultStake is the least that counts as staked: 0.1 QMS for a day.
var DefaultStake = Stake{big.NewInt(100_000_000_000_000_000), 86400}

// Covers reports whether the stake is large and slow enough.
func (s Stake) Covers(least Stake) bool {
	return s.Wei != nil && s.Wei.Cmp(least.Wei) >= 0 && s.Delay >= least.Delay
}

var getDepositInfo = Selector("getDepositInfo(address)")

// StakeQuery is the input of the call that asks the EntryPoint for a stake.
func StakeQuery(address string) string { return getDepositInfo + padded(address) }

// ReadStakes asks the EntryPoint for the stakes of addresses after a block. A
// stake that is being withdrawn counts as none. Empty addresses are left out.
func ReadStakes(ctx context.Context, node *eth.Client, entryPoint, block string, addresses ...string) (map[string]Stake, error) {
	addresses = slices.DeleteFunc(slices.Clone(addresses), func(a string) bool { return a == "" })
	var reqs []eth.Request
	for _, a := range addresses {
		call := map[string]string{"to": entryPoint, "input": StakeQuery(a)}
		reqs = append(reqs, eth.Request{Method: "eth_call", Params: []any{call, block}})
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	replies, err := node.Batch(ctx, reqs)
	if err != nil {
		return nil, err
	}
	stakes := map[string]Stake{}
	for i, a := range addresses {
		var output string
		if err := json.Unmarshal(replies[i], &output); err != nil {
			return nil, err
		}
		// (uint256 deposit, bool staked, uint112 stake, uint32 unstakeDelaySec, uint48 withdrawTime)
		d := &dec{b: eth.Bytes(output)}
		s := Stake{d.big(64), uint64(d.num(96))}
		if d.num(32) == 1 {
			stakes[a] = s
		}
		if d.bad {
			return nil, errors.New("unexpected deposit info")
		}
	}
	return stakes, nil
}

// padded is an address as a word, without the 0x.
func padded(address string) string {
	return strings.Repeat("0", 24) + strings.TrimPrefix(address, "0x")
}

// RuleTracer is the configuration of the trace CheckRules reads. The node
// keeps every input whole for it and sets no time limit, so ask for it only
// after the same call has passed Tracer.
var RuleTracer = map[string]string{"tracer": "erc7562Tracer"}

// RuleTrace is one frame of a trace made with RuleTracer.
type RuleTrace struct {
	Type     string   `json:"type"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Input    string   `json:"input"`
	Output   string   `json:"output"`
	Value    string   `json:"value"`
	GasUsed  eth.Uint `json:"gasUsed"`
	OutOfGas bool     `json:"outOfGas"`

	// Opcodes leaves out plain arithmetic, and a GAS that a call follows.
	Opcodes map[opcode]uint64 `json:"usedOpcodes"`
	// CodeRead lists the targets of EXTCODE*, but not of an EXTCODESIZE that
	// ISZERO follows.
	CodeRead []string `json:"extCodeAccessInfo"`
	// Code has every address the frame called or read the code of.
	Code map[string]struct {
		Size uint64 `json:"contractSize"`
	} `json:"contractSize"`
	Slots struct {
		Reads           map[string]json.RawMessage `json:"reads"`
		TransientReads  map[string]json.RawMessage `json:"transientReads"`
		Writes          map[string]json.RawMessage `json:"writes"`
		TransientWrites map[string]json.RawMessage `json:"transientWrites"`
	} `json:"accessedSlots"`
	Calls []RuleTrace `json:"calls"`

	// Keccak has everything the transaction hashed, on the top frame.
	Keccak []string `json:"keccak"`
}

// Storage returns the contracts whose storage the validation reads or writes.
func (t *RuleTrace) Storage() map[string]bool {
	used := map[string]bool{}
	var walk func(f *RuleTrace, self string)
	walk = func(f *RuleTrace, self string) {
		if s := f.Slots; len(s.Reads)+len(s.TransientReads)+len(s.Writes)+len(s.TransientWrites) > 0 {
			used[self] = true
		}
		for i := range f.Calls {
			c := &f.Calls[i]
			if c.Type == "DELEGATECALL" || c.Type == "CALLCODE" {
				walk(c, self)
			} else {
				walk(c, c.To)
			}
		}
	}
	for i := range t.Calls {
		c := &t.Calls[i]
		if c.To == c.From {
			break // innerHandleOp, where execution begins
		}
		walk(c, c.To)
	}
	return used
}

type opcode byte

func (o *opcode) UnmarshalText(b []byte) error {
	n, err := strconv.ParseUint(string(b), 0, 8)
	*o = opcode(n)
	return err
}

const (
	opBalance     opcode = 0x31
	opSelfBalance opcode = 0x47
	opGas         opcode = 0x5a
	opCreate      opcode = 0xf0
	opCreate2     opcode = 0xf5
)

// banned are the opcodes a validation may not use, some of them with
// exceptions.
var banned = map[opcode]string{
	opBalance: "BALANCE", 0x32: "ORIGIN", 0x3a: "GASPRICE", 0x40: "BLOCKHASH", 0x41: "COINBASE",
	0x42: "TIMESTAMP", 0x43: "NUMBER", 0x44: "DIFFICULTY", 0x45: "GASLIMIT", opSelfBalance: "SELFBALANCE",
	0x48: "BASEFEE", 0x49: "BLOBHASH", 0x4a: "BLOBBASEFEE", opGas: "GAS", opCreate: "CREATE",
	opCreate2: "CREATE2", 0xfe: "INVALID", 0xff: "SELFDESTRUCT",
}

// assigned reports whether the opcode exists in Osaka.
func (o opcode) assigned() bool {
	return o <= 0x0b || o >= 0x10 && o <= 0x1e || o == 0x20 || o >= 0x30 && o <= 0x4a ||
		o >= 0x50 && o <= 0xa4 || o >= 0xf0 && o <= 0xf5 || o == 0xfa || o >= 0xfd
}

var (
	depositTo      = Selector("depositTo(address)")
	incrementNonce = Selector("incrementNonce(uint192)")
)

// CheckRules returns a Rejection for the first rule of ERC-7562 that the
// validation of an operation breaks. Within the rules it cannot tell that it
// is simulated, and nothing but its own account and staked contracts can make
// it fail later, when the bundler would pay for it.
//
// The trace is of handleOps with this operation alone. Stakes are those of
// the sender, the factory and the paymaster, with least as what is enough.
// Verifiers with a code hash are contracts whose code has been read and is on
// this chain: they may store GAS, as MLDSA44Verifier does without using it.
func CheckRules(op Op, trace *RuleTrace, stakes map[string]Stake, least Stake, verifiers map[string]Verifier) error {
	r := &rules{op: op, trace: trace, stakes: stakes, least: least, verifiers: verifiers}
	validated := false
	for i := range trace.Calls {
		c := &trace.Calls[i]
		if c.To == c.From {
			break // innerHandleOp, where execution begins
		}
		var err error
		switch sel := c.Input[:min(10, len(c.Input))]; {
		case sel == createSender:
			// The EntryPoint's helper calls the factory.
			for j := range c.Calls {
				if err = r.enter("factory", op.Factory(), c, &c.Calls[j]); err != nil {
					break
				}
			}
		case validateUserOp[sel]:
			validated = true
			err = r.enter("account", op.Sender, trace, c)
		case validatePaymaster[sel]:
			err = r.enter("paymaster", op.Paymaster(), trace, c)
			d := &dec{b: eth.Bytes(c.Output)}
			if n := d.num(d.num(0)); err == nil && n > maxContext {
				err = r.refuse("LIM-020", c.To, fmt.Sprintf("returns a context of more than %d bytes", maxContext))
			}
		}
		if err != nil {
			return err
		}
	}
	if !validated {
		return errors.New("unexpected handleOps trace")
	}
	return r.storage
}

// rules is the state of one check.
type rules struct {
	op        Op
	trace     *RuleTrace
	stakes    map[string]Stake
	least     Stake
	verifiers map[string]Verifier

	role, entity string     // whose part of the validation is being checked
	created      uint64     // CREATE2s in the factory's part so far
	hashes       []preimage // sorted, read when first needed
	storage      error      // the first storage rule broken, reported if no other rule is
}

// refuse names the broken rule, whose part of the validation broke it, and the
// contract where that happened.
func (r *rules) refuse(rule, contract, what string) error {
	return r.violation(rule, contract, what, "")
}

func (r *rules) violation(rule, contract, what, needs string) *Rejection {
	role := r.role
	if role == "account" {
		role = "sender"
	}
	return &Rejection{
		Code:    ruleViolation,
		Message: fmt.Sprintf("%s %s at %s%s (ERC-7562 %s)", r.role, what, contract, needs, rule),
		Data:    map[string]string{"rule": rule, "contract": contract, role: r.entity},
	}
}

// needStake refuses what is only for staked entities, unless this one is.
func (r *rules) needStake(entity, rule, contract, what string) error {
	s := r.stakes[entity]
	if s.Covers(r.least) {
		return nil
	}
	role, needs := "account", " needs a stake in the EntryPoint"
	switch entity {
	case r.op.Factory():
		role = "factory"
	case r.op.Paymaster():
		role = "paymaster"
	}
	low := s.Wei != nil && s.Wei.Sign() > 0
	if low {
		needs = " needs a larger or longer stake in the EntryPoint"
	}
	v := r.violation(rule, contract, what, ": the "+role+needs)
	if low {
		v.Code = stakeTooLow
		v.Data["minimumStake"] = "0x" + r.least.Wei.Text(16)
		v.Data["minimumUnstakeDelay"] = eth.Uint(r.least.Delay).String()
	}
	return v
}

// enter checks the part of the validation that one entity answers for.
func (r *rules) enter(role, entity string, caller, f *RuleTrace) error {
	r.role, r.entity = role, entity
	if role != "account" && caller.Code[entity].Size == delegationSize {
		return r.refuse("AUTH-020", entity, "is an account with a delegation")
	}
	return r.check(f, f.To)
}

// check walks a frame. Self is the contract whose storage its code uses.
func (r *rules) check(f *RuleTrace, self string) error {
	entryPoint := f.To == r.trace.To
	if (f.Type == "CALL" || f.Type == "CALLCODE") && strings.Trim(f.Value, "0x") != "" && !entryPoint {
		return r.refuse("OP-061", f.From, "sends value to "+f.To)
	}
	if isPrecompile(f.To) {
		return nil
	}
	if f.OutOfGas {
		return r.refuse("OP-020", f.To, "runs out of gas")
	}
	if entryPoint {
		return r.callEntryPoint(f)
	}

	for _, o := range slices.Sorted(maps.Keys(f.Opcodes)) {
		if err := r.checkOpcode(o, f, self); err != nil {
			return err
		}
	}
	if slices.Contains(f.CodeRead, r.trace.To) {
		return r.refuse("OP-054", f.To, "reads the code of the EntryPoint")
	}
	for _, a := range slices.Sorted(maps.Keys(f.Code)) {
		if a == r.op.Sender || isPrecompile(a) {
			continue
		}
		switch f.Code[a].Size {
		case 0:
			if r.verifiers[f.To].CodeHash == givenKey {
				continue
			}
			return r.refuse("OP-041", f.To, "uses "+a+", which has no code,")
		case delegationSize:
			return r.refuse("AUTH-030", f.To, "uses "+a+", an account with a delegation,")
		}
	}
	if r.storage == nil {
		r.storage = r.checkStorage(f, self)
	}

	for i := range f.Calls {
		c := &f.Calls[i]
		if c.Type == "CREATE2" && r.role == "factory" && c.To != r.op.Sender {
			if err := r.needStake(r.entity, "OP-031", f.To, "uses banned opcode: CREATE2"); err != nil {
				return err
			}
		}
		owner := c.To
		if c.Type == "DELEGATECALL" || c.Type == "CALLCODE" {
			owner = self
		}
		if err := r.check(c, owner); err != nil {
			return err
		}
	}
	return nil
}

// isPrecompile reports whether an address is a precompile of ERC-7562: 0x1 to
// 0x11 and P256VERIFY. They read nothing but their input.
func isPrecompile(address string) bool {
	if !strings.HasPrefix(address, "0x000000000000000000000000000000000000") {
		return false
	}
	n, err := strconv.ParseUint(address[38:], 16, 16)
	return err == nil && (n >= 1 && n <= 0x11 || n == 0x100)
}

// callEntryPoint allows the calls that pay the prefund or use up a nonce.
func (r *rules) callEntryPoint(f *RuleTrace) error {
	sender := f.From == r.op.Sender
	if f.Type == "CALL" {
		switch in := f.Input; {
		case sender && len(in) <= 2:
			return nil
		case sender && strings.HasPrefix(in, incrementNonce):
			return nil
		case (sender || f.From == r.op.Factory()) && strings.HasPrefix(in, depositTo+padded(r.op.Sender)):
			return nil
		}
	}
	return r.refuse("OP-054", f.From, "calls the EntryPoint, other than to pay for the account,")
}

func (r *rules) checkOpcode(o opcode, f *RuleTrace, self string) error {
	name, factory := banned[o], r.op.Factory()
	uses := "uses banned opcode: " + name
	switch {
	case !o.assigned():
		return r.refuse("OP-013", f.To, fmt.Sprintf("uses unassigned opcode 0x%02x", byte(o)))
	case name == "":
		return nil
	case o == opGas:
		if r.verifiers[f.To].CodeHash != "" {
			return nil
		}
		return r.refuse("OP-012", f.To, uses)
	case o == opBalance || o == opSelfBalance:
		return r.needStake(r.entity, "OP-080", f.To, uses)
	case o == opCreate && self == r.op.Sender && factory != "":
		return nil // OP-032
	case o == opCreate2 && r.role == "factory":
		// The first is for the account. Only a staked factory has more.
		if r.created += f.Opcodes[o]; r.created == 1 {
			return nil
		}
		return r.needStake(factory, "OP-031", f.To, uses)
	case o == opCreate && r.role == "factory" || o == opCreate2 && self == r.op.Sender && factory != "":
		return r.needStake(factory, "EREP-060", f.To, uses)
	case o == opCreate2:
		return r.refuse("OP-031", f.To, uses)
	}
	return r.refuse("OP-011", f.To, uses)
}

func (r *rules) checkStorage(f *RuleTrace, self string) error {
	if self == r.op.Sender {
		return nil // STO-010
	}
	for _, access := range []struct {
		verb  string
		slots map[string]json.RawMessage
	}{
		{"reads", f.Slots.Reads}, {"reads", f.Slots.TransientReads},
		{"writes", f.Slots.Writes}, {"writes", f.Slots.TransientWrites},
	} {
		for _, slot := range slices.Sorted(maps.Keys(access.slots)) {
			if err := r.checkSlot(self, slot, access.verb); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *rules) checkSlot(self, slot, verb string) error {
	what := verb + " slot " + slot
	factory, paymaster := r.op.Factory(), r.op.Paymaster()
	switch {
	case self == r.entity:
		return r.needStake(r.entity, "STO-031", self, what)
	case self == factory || self == paymaster:
		return r.refuse("STO-033", self, what)
	case r.associated(slot, r.op.Sender):
		if factory == "" {
			return nil // STO-021
		}
		// While the account is created its factory answers for it, but not for
		// the paymaster.
		if r.role == "paymaster" {
			if err := r.needStake(paymaster, "STO-022", self, what); err != nil || verb == "reads" {
				return err
			}
		}
		return r.needStake(factory, "STO-022", self, what)
	case r.associated(slot, r.entity):
		return r.needStake(r.entity, "STO-032", self, what)
	case verb == "reads":
		return r.needStake(r.entity, "STO-033", self, what)
	}
	return r.refuse("STO-033", self, what)
}

// preimage is a hash of two words: a mapping's key and its slot.
type preimage struct{ hash, key, slot *big.Int }

// associated reports whether a slot belongs to an address: it is the address,
// or at most 128 after eth.Keccak(address, x). A mapping inside such a mapping
// counts as well: one-time keys are kept as used[account][epoch][leaf].
func (r *rules) associated(slot, address string) bool {
	if r.hashes == nil {
		r.hashes = preimages(r.trace.Keccak)
	}
	n := func(s string) *big.Int { return new(big.Int).SetBytes(eth.Bytes(s)) }
	at, owner := n(slot), n(address)
	// Few levels, as each could hold the address of another account.
	for range 4 {
		if at.Cmp(owner) == 0 {
			return true
		}
		i, found := slices.BinarySearchFunc(r.hashes, at, func(p preimage, at *big.Int) int { return p.hash.Cmp(at) })
		if !found {
			i-- // the closest hash below
		}
		if i < 0 || new(big.Int).Sub(at, r.hashes[i].hash).Cmp(big.NewInt(128)) > 0 {
			return false
		}
		if r.hashes[i].key.Cmp(owner) == 0 {
			return true
		}
		at = r.hashes[i].slot
	}
	return false
}

func preimages(hashed []string) []preimage {
	list := []preimage{}
	for _, h := range hashed {
		if len(h) != 2+128 {
			continue
		}
		b := eth.Bytes(h)
		n := func(b []byte) *big.Int { return new(big.Int).SetBytes(b) }
		if len(b) == 64 {
			list = append(list, preimage{n(eth.Keccak(b)), n(b[:32]), n(b[32:])})
		}
	}
	slices.SortFunc(list, func(a, b preimage) int { return a.hash.Cmp(b.hash) })
	return list
}
