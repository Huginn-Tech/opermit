package bundle

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

const (
	mldsa44 = "0xdc1ccdcebaff06356563a85489f329dda01be18c"
	yes     = "0x0000000000000000000000000000000000000000000000000000000000000001"
	past    = "0x64" // before the time limits of the recorded operations
)

// simulateNode has the recorded operation of an ML-DSA-44 account with a
// paymaster, on a node where it is valid and succeeds.
func simulateNode(t *testing.T) (*Bundler, *walletNode, aa.Op) {
	t.Helper()
	b, n, _ := newBundler(t)
	op, _, trace := recorded(t, "valid-paymaster")
	n.tip = 90_000_000
	n.trace = edit(t, trace, func(top *eth.Call) { // recorded without the message and the answer
		c := verifier(t, top)
		c.Input, c.Output = fmt.Sprintf("0x5ade6633%064x%064x%064x%064x%s", 0, 96, 160, 32, b.hash(op)[2:]), yes
	})
	n.bundle = edit(t, n.trace, func(top *eth.Call) {
		top.Error, top.Output, top.GasUsed = "", "0x", 1_500_000
		top.Calls = append(top.Calls, eth.Call{To: b.wallet.Address, Value: "0x71afd498d0000"}) // 0.002 QMS
	})
	n.executed = `"result":[{"calls":[{"maxUsedGas":"0x93f4"}]}]`
	return b, n, op
}

func edit(t *testing.T, trace json.RawMessage, change func(*eth.Call)) json.RawMessage {
	t.Helper()
	var top eth.Call
	if err := json.Unmarshal(trace, &top); err != nil {
		t.Fatal(err)
	}
	change(&top)
	return traceJSON(top)
}

// traceJSON writes a trace as the node does, with its numbers in hex.
func traceJSON(c eth.Call) json.RawMessage {
	calls := []json.RawMessage{}
	for _, x := range c.Calls {
		calls = append(calls, traceJSON(x))
	}
	raw, _ := json.Marshal(map[string]any{
		"from": c.From, "to": c.To, "input": c.Input, "output": c.Output, "value": c.Value,
		"error": c.Error, "gasUsed": hexGas(uint64(c.GasUsed)), "calls": calls,
	})
	return raw
}

func verifier(t *testing.T, top *eth.Call) *eth.Call {
	t.Helper()
	for i, c := range top.Calls[0].Calls {
		if c.To == mldsa44 {
			return &top.Calls[0].Calls[i]
		}
	}
	t.Fatal("no verifier in the trace")
	return nil
}

// refuseWith ends a trace after its validation.
func refuseWith(top *eth.Call, reason string) {
	top.Output, top.Calls = failedOp(reason), top.Calls[:2]
}

func simulate(t *testing.T, b *Bundler, op aa.Op, block string, without ...string) *Simulation {
	t.Helper()
	fields := op.Fields("0.7")
	for _, f := range without {
		delete(fields, f)
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	s, err := b.SimulateOp(context.Background(), raw, block)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSimulateOp(t *testing.T) {
	const signature = "AA24 signature error"
	cases := []struct {
		name    string
		block   string // past, unless it is named
		change  func(op *aa.Op, n *walletNode)
		without []string
		want    Simulation // but for what every answer has
		stopped string
		changed string
	}{
		{name: "accepted", want: Simulation{Outcome: Accepted, Execution: &Execution{Success: true}}},
		{
			name: "wrong signature",
			change: func(_ *aa.Op, n *walletNode) {
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, signature)
					top.Calls[0].Output, verifier(t, top).Output = yes, "0x"+strings.Repeat("0", 64)
				})
			},
			want:    Simulation{Outcome: Rejected, Step: StepValidation, Code: -32507, Reason: signature, Field: "signature", Execution: &Execution{Success: true}},
			stopped: mldsa44 + " 0x5ade6633 answered false",
		},
		{
			name: "wrong signature refused early",
			change: func(op *aa.Op, n *walletNode) {
				op.PreVerificationGas = new(big.Int).SetUint64(op.MinPreVerificationGas(op.VerificationGasLimit.Uint64(), 0))
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, signature)
					top.Calls[0].Output, top.Calls[0].GasUsed, top.Calls[0].Calls = yes, 20_000, nil
				})
			},
			want: Simulation{Outcome: Rejected, Step: StepValidation, Code: -32507, Reason: signature, Field: "signature", Execution: &Execution{Success: true}},
		},
		{
			name:   "too large",
			change: func(op *aa.Op, _ *walletNode) { op.CallData = make([]byte, MaxOpSize) },
			want:   Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "the operation is larger than 28672 bytes"},
		},
		{
			name: "no account",
			change: func(op *aa.Op, n *walletNode) {
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, "AA20 account not deployed")
					top.Calls = nil
				})
			},
			want: Simulation{Outcome: Rejected, Step: StepValidation, Code: -32500, Reason: "AA20 account not deployed", Field: "factory"},
		},
		{
			name: "account there already",
			change: func(op *aa.Op, n *walletNode) {
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, "AA10 sender already constructed")
					top.Calls = nil
				})
			},
			want: Simulation{Outcome: Rejected, Step: StepValidation, Code: -32500, Reason: "AA10 sender already constructed", Field: "factory"},
		},
		{
			name: "expired approval",
			change: func(_ *aa.Op, n *walletNode) {
				n.trace = edit(t, n.trace, func(top *eth.Call) { refuseWith(top, "AA32 paymaster expired or not due") })
			},
			want: Simulation{Outcome: Rejected, Step: StepValidation, Code: -32503, Reason: "AA32 paymaster expired or not due", Field: "paymasterData"},
		},
		{
			name: "verifier out of gas",
			change: func(op *aa.Op, n *walletNode) {
				op.VerificationGasLimit = big.NewInt(600_000)
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, signature)
					top.Calls[0].Output, verifier(t, top).Output, verifier(t, top).Error = yes, "", "out of gas"
				})
			},
			want:    Simulation{Outcome: Rejected, Step: StepValidation, Code: -32507, Reason: signature, Field: "verificationGasLimit", Execution: &Execution{Success: true}},
			stopped: mldsa44 + " 0x5ade6633 out of gas",
			changed: "verificationGasLimit=1475691",
		},
		{
			name: "account reverts",
			change: func(_ *aa.Op, n *walletNode) {
				n.trace = edit(t, n.trace, func(top *eth.Call) {
					refuseWith(top, "AA23 reverted: no key")
					top.Calls[0].Error, top.Calls[0].Output = "execution reverted", "0x08c379a0"
					top.Calls[0].Calls[0].Error, top.Calls[0].Calls[0].Output = "execution reverted", "0x08c379a0"
				})
			},
			want:    Simulation{Outcome: Rejected, Step: StepValidation, Code: -32500, Reason: "AA23 reverted: no key"},
			stopped: "0x492263885c6134b307bb8469948e6cdcc5ac3e19 0xf596d10a reverted",
		},
		{
			name: "used nonce",
			change: func(_ *aa.Op, n *walletNode) {
				n.nonce = 7
				n.trace = edit(t, n.trace, func(top *eth.Call) { refuseWith(top, "AA25 invalid account nonce") })
			},
			want:    Simulation{Outcome: Rejected, Step: StepValidation, Code: -32500, Reason: "AA25 invalid account nonce", Field: "nonce"},
			changed: "nonce=7",
		},
		{
			name:    "low fees",
			block:   "latest",
			change:  func(op *aa.Op, _ *walletNode) { op.MaxPriorityFeePerGas = big.NewInt(1) },
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "maxFeePerGas must be at least 90000009 wei and maxPriorityFeePerGas at least 90000000 wei", Field: "maxPriorityFeePerGas", Execution: &Execution{Success: true}},
			changed: "maxPriorityFeePerGas=90000000",
		},
		{
			name: "low fees on an earlier block",
			change: func(op *aa.Op, _ *walletNode) {
				op.MaxFeePerGas, op.MaxPriorityFeePerGas = big.NewInt(8), big.NewInt(1)
			},
			want: Simulation{Outcome: Accepted, Execution: &Execution{Success: true}},
		},
		{
			name: "less than the base fee of an earlier block",
			change: func(op *aa.Op, _ *walletNode) {
				op.MaxFeePerGas, op.MaxPriorityFeePerGas = big.NewInt(6), big.NewInt(1)
			},
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "maxFeePerGas must be at least 7 wei and maxPriorityFeePerGas at least 0 wei", Field: "maxFeePerGas", Execution: &Execution{Success: true}},
			changed: "maxFeePerGas=7",
		},
		{
			name:    "low preVerificationGas on an earlier block",
			change:  func(op *aa.Op, _ *walletNode) { op.PreVerificationGas = big.NewInt(50_000) },
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "preVerificationGas must be at least 91720", Field: "preVerificationGas", Execution: &Execution{Success: true}},
			changed: "preVerificationGas=96452",
		},
		{
			name:    "no gas limits",
			without: []string{"callGasLimit", "verificationGasLimit", "preVerificationGas"},
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "missing field callGasLimit", Field: "callGasLimit", Execution: &Execution{Success: true}},
			changed: "verificationGasLimit=1458235 callGasLimit=14035 preVerificationGas=96452",
		},
		{
			name:    "no gas limits, nor the paymaster's",
			without: []string{"callGasLimit", "verificationGasLimit", "preVerificationGas", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit"},
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "missing field callGasLimit", Field: "callGasLimit", Execution: &Execution{Success: true}},
			changed: "verificationGasLimit=1458235 paymasterVerificationGasLimit=24742 callGasLimit=14035 paymasterPostOpGasLimit=50000 preVerificationGas=96452",
		},
		{
			name:    "no fees",
			without: []string{"maxFeePerGas", "maxPriorityFeePerGas"},
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "missing field maxFeePerGas", Field: "maxFeePerGas", Execution: &Execution{Success: true}},
			changed: "maxFeePerGas=90000009 maxPriorityFeePerGas=90000000",
		},
		{
			name:    "no signature",
			without: []string{"signature", "verificationGasLimit"},
			want:    Simulation{Outcome: Rejected, Step: StepFields, Code: -32602, Reason: "missing field verificationGasLimit", Field: "verificationGasLimit", Execution: &Execution{Success: true}},
		},
		{
			name: "broken rule",
			change: func(op *aa.Op, n *walletNode) {
				n.rules = strings.ReplaceAll(ruleTrace(`{"type":"CALL","to":"`+carol+`","usedOpcodes":{"0x42":1}}`), alice, op.Sender)
			},
			want:    Simulation{Outcome: Rejected, Step: StepRules, Code: -32502, Reason: "account uses banned opcode: TIMESTAMP at " + carol + " (ERC-7562 OP-011)", Rule: "OP-011", Execution: &Execution{Success: true}},
			stopped: carol,
		},
		{
			name: "call reverts",
			change: func(_ *aa.Op, n *walletNode) {
				n.bundle = edit(t, n.bundle, func(top *eth.Call) {
					c := &top.Calls[2].Calls[0]
					c.Error, c.Output = "execution reverted", "0x4e487b71"+strings.Repeat("0", 62)+"11"
				})
				n.executed = `"result":[{"calls":[{"maxUsedGas":"0x93f4","error":{"message":"execution reverted"}}]}]`
			},
			want:    Simulation{Outcome: Reverts, Step: StepExecution, Reason: "panic 0x11", Execution: &Execution{Reason: "panic 0x11"}},
			stopped: "0x492263885c6134b307bb8469948e6cdcc5ac3e19 0xb61d27f6 reverted",
		},
		{
			name: "call out of gas",
			change: func(op *aa.Op, n *walletNode) {
				*op = op.WithGas(aa.Gas{Verification: op.VerificationGasLimit.Uint64(), PreVerification: 250_000, PaymasterVerification: 100_000, PostOp: 50_000, Call: 5_000})
				n.bundle = edit(t, n.bundle, func(top *eth.Call) { top.Calls[2].Calls[0].Error = "out of gas" })
			},
			want:    Simulation{Outcome: Reverts, Step: StepExecution, Reason: "out of gas", Field: "callGasLimit", Execution: &Execution{Reason: "out of gas"}},
			stopped: "0x492263885c6134b307bb8469948e6cdcc5ac3e19 0xb61d27f6 out of gas",
			changed: "callGasLimit=14035",
		},
		{
			name: "call reverts after another ran out of gas",
			change: func(_ *aa.Op, n *walletNode) {
				n.bundle = edit(t, n.bundle, func(top *eth.Call) {
					c := &top.Calls[2].Calls[0]
					c.Error, c.Output, c.Calls = "execution reverted", "0x", []eth.Call{{To: carol, Input: "0xa9059cbb", Error: "out of gas"}}
				})
			},
			want:    Simulation{Outcome: Reverts, Step: StepExecution, Reason: "out of gas", Execution: &Execution{Reason: "out of gas"}},
			stopped: carol + " 0xa9059cbb out of gas",
		},
		{
			name: "unprofitable bundle",
			change: func(_ *aa.Op, n *walletNode) {
				n.bundle = edit(t, n.bundle, func(top *eth.Call) { top.Calls = top.Calls[:3] })
			},
			want: Simulation{Outcome: Rejected, Step: StepExecution, Reason: "the operation pays less than its bundle costs", Execution: &Execution{Success: true}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, n, op := simulateNode(t)
			if c.change != nil {
				c.change(&op, n)
			}
			s := simulate(t, b, op, cmp.Or(c.block, past), c.without...)
			if s.Outcome != c.want.Outcome || s.Step != c.want.Step || s.Code != c.want.Code || s.Reason != c.want.Reason || s.Rule != c.want.Rule || s.Field != c.want.Field {
				t.Errorf("got %+v", *s)
			}
			if got, want := s.Execution, c.want.Execution; (got == nil) != (want == nil) || got != nil && *got != *want {
				t.Errorf("execution %+v", got)
			}
			var stopped string
			if at := s.Stopped; at != nil {
				stopped = strings.TrimSpace(at.To + " " + at.Selector + " " + at.Error)
				if at.Answer != nil && !*at.Answer {
					stopped += " answered false"
				}
			}
			if stopped != c.stopped {
				t.Errorf("stopped at %q, want %q", stopped, c.stopped)
			}
			var changed []string
			for _, x := range s.Changes {
				changed = append(changed, x.Field+"="+hexInt(x.Value).String())
			}
			if got := strings.Join(changed, " "); got != c.changed {
				t.Errorf("changes %q, want %q", got, c.changed)
			}
			if s.Block != 100 || s.Payer != op.Paymaster() || (s.UserOpHash == "") != (c.without != nil) || len(n.db.txs) != 0 {
				t.Errorf("got %+v", *s)
			}
		})
	}
}

func TestSimulateOpAccepted(t *testing.T) {
	b, n, op := simulateNode(t)
	s := simulate(t, b, op, past)
	if s.UserOpHash != b.hash(op) || s.Verifier != mldsa44 || s.Scheme != aa.MLDSA44 || s.Prefund != "3600000000000000" ||
		s.Fee != "2000000000000000" || s.ValidUntil != 1797512925 || len(s.ValidationCalls) == 0 {
		t.Errorf("got %+v", *s)
	}
	if want := (aa.PhaseGas{Account: 1288083, Paymaster: 7493, Call: 10032, PreVerification: s.Gas.PreVerification}); s.Gas != want || s.Gas.PreVerification == 0 {
		t.Errorf("gas %+v", s.Gas)
	}
	// Another address would use other gas: the bundle pays to the wallet.
	wallet := b.wallet.Address
	if len(n.checks) != 2 || len(n.dryRuns) != 1 || n.simulated["from"] != wallet || n.dryRuns[0]["from"] != wallet || !slices.Equal(n.lent, []string{wallet, wallet, wallet}) {
		t.Errorf("%d checks and %d bundles, a balance lent to %v", len(n.checks), len(n.dryRuns), n.lent)
	}
	n.lent = nil
	if simulate(t, b, op, "latest"); len(n.lent) > 0 {
		t.Errorf("a balance lent to %v on the latest block", n.lent)
	}
}

// Whatever Add refuses, a simulation refuses in the same words. What it takes
// differs only in what the pool holds, and of that nothing is said.
func TestSimulateLikeAdd(t *testing.T) {
	for name, change := range map[string]func(op *aa.Op, n *walletNode, db *memoryPool){
		"accepted":               func(*aa.Op, *walletNode, *memoryPool) {},
		"low tip":                func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.MaxPriorityFeePerGas = big.NewInt(1) },
		"low preVerificationGas": func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.PreVerificationGas = big.NewInt(50_000) },
		"high limits":            func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.VerificationGasLimit = big.NewInt(1e8) },
		"too large":              func(op *aa.Op, _ *walletNode, _ *memoryPool) { op.CallData = make([]byte, MaxOpSize) },
		"banned":                 func(op *aa.Op, _ *walletNode, db *memoryPool) { db.blamed = []string{op.Sender} },
		"bad signature":          func(_ *aa.Op, n *walletNode, _ *memoryPool) { _, _, n.trace = recorded(t, "bad-signature") },
		"low preVerificationGas at the least price": func(op *aa.Op, _ *walletNode, _ *memoryPool) {
			op.PreVerificationGas = big.NewInt(50_000)
			op.MaxFeePerGas, op.MaxPriorityFeePerGas = big.NewInt(int64(firstFees.Max)), big.NewInt(int64(firstFees.Tip))
		},
		"rule": func(_ *aa.Op, n *walletNode, _ *memoryPool) {
			n.rules = ruleTrace(`{"type":"CALL","to":"` + carol + `","usedOpcodes":{"0x42":1}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, n, db := newBundler(t)
			n.executed = `"result":[{"calls":[{"maxUsedGas":"0x38a000"},{"maxUsedGas":"0x93f4"}]}]`
			op := testOp(t, alice, 0, 2e8)
			change(&op, n, db)
			s := simulate(t, b, op, "latest")
			if len(db.ops) != 0 {
				t.Error("the simulation left something in the pool")
			}
			_, err := b.Add(context.Background(), op)
			var r *aa.Rejection
			if errors.As(err, &r) != (s.Outcome == Rejected) || r != nil && (r.Code != s.Code || !strings.HasPrefix(r.Message, s.Reason)) {
				t.Errorf("simulated %s %d %q, added with %v", s.Outcome, s.Code, s.Reason, err)
			}
		})
	}

	b, _, db := newBundler(t)
	op := testOp(t, alice, 0, 2e8)
	db.ops = []store.PoolOp{{Hash: "0x01", Sender: alice, Nonce: "0", State: store.Sent}, {Hash: "0x02", Sender: bob, Paymaster: alice, State: store.Pending}}
	if s := simulate(t, b, op, "latest"); s.Outcome != Accepted {
		t.Errorf("%q tells of a pending operation", s.Reason)
	}
}

func TestSimulateCallErrors(t *testing.T) {
	b, n, op := simulateNode(t)
	fields := op.Fields("0.7")
	call := func(params ...any) error {
		raw, _ := json.Marshal(params)
		_, err := b.call(context.Background(), "opermit_simulateUserOperation", raw)
		return err
	}
	if err := call(fields, EntryPoint, past); err != nil {
		t.Fatal(err)
	}
	fields["nonce"] = "12"
	for want, err := range map[string]error{
		"invalid field nonce: expected a number in hex, as a string":      call(fields, EntryPoint),
		"expected a user operation, an EntryPoint and optionally a block": call(fields),
		"the only supported EntryPoint is " + EntryPoint:                  call(fields, bob),
		`the block must be a hex number or "latest"`:                      call(fields, EntryPoint, "pending"),
	} {
		var r *aa.Rejection
		if !errors.As(err, &r) || r.Message != want || r.Code != aa.InvalidFields {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	db := b.db.(*memoryPool)
	db.lost = maxLost
	var r *aa.Rejection
	if err := call(op.Fields("0.7"), EntryPoint, past); !errors.As(err, &r) || r.Code != internalError {
		t.Errorf("a paused bundler answers %v", err)
	}
	if len(n.got) != 0 {
		t.Error("something was sent")
	}
}
