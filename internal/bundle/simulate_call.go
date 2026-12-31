package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Outcomes of a Simulation.
const (
	Accepted = "accepted"
	Rejected = "rejected"
	Reverts  = "reverts" // it would be included and charged, and its call rolled back
)

// Simulation is the answer of opermit_simulateUserOperation: what the bundler
// would do with an operation. Amounts are decimal strings, in wei.
type Simulation struct {
	Outcome string `json:"outcome"`
	Step    string `json:"step,omitempty"` // where it ended: fields, validation, rules or execution
	Code    int    `json:"code,omitempty"` // of the error that eth_sendUserOperation answers with
	Reason  string `json:"reason,omitempty"`
	Rule    string `json:"rule,omitempty"`  // of ERC-7562, that is broken
	Field   string `json:"field,omitempty"` // of the operation, that the reason is about

	// Changes to the fields that take the reason away.
	Changes []Change `json:"changes"`

	Block      uint64 `json:"block"`
	BlockTime  uint64 `json:"blockTime"`
	UserOpHash string `json:"userOpHash,omitempty"` // unless a field is missing
	aa.Report

	// Execution is what the call does. For an operation refused before it, that
	// is what it would do once the reason is gone.
	Execution *Execution `json:"execution,omitempty"`

	Payer      string `json:"payer"`         // the paymaster, or else the sender
	Prefund    string `json:"prefund"`       // held until the operation has run
	Fee        string `json:"fee,omitempty"` // at the price of the block
	ValidAfter uint64 `json:"validAfter,omitempty"`
	ValidUntil uint64 `json:"validUntil,omitempty"`
}

// Change is a proposed value for a field, as the RPC writes it.
type Change struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

type Execution struct {
	Success bool   `json:"success"`
	Reason  string `json:"reason,omitempty"`
}

func (b *Bundler) simulateCall(ctx context.Context, raw json.RawMessage) (*Simulation, error) {
	var params []json.RawMessage
	if json.Unmarshal(raw, &params) != nil || len(params) != 2 && len(params) != 3 {
		return nil, refuse("expected a user operation, an EntryPoint and optionally a block")
	}
	var entryPoint string
	if json.Unmarshal(params[1], &entryPoint) != nil || !strings.EqualFold(entryPoint, EntryPoint) {
		return nil, refuse("the only supported EntryPoint is %s", EntryPoint)
	}
	block := "latest"
	if len(params) == 3 && string(params[2]) != `"latest"` {
		var number eth.Uint
		if json.Unmarshal(params[2], &number) != nil {
			return nil, refuse("the block must be a hex number or \"latest\"")
		}
		block = hexGas(uint64(number))
	}
	return b.SimulateOp(ctx, params[0], block)
}

// SimulateOp runs an operation on the state after a block as the bundler would
// take it and send it. Only one that cannot be read is an error. What the pool
// holds is not looked at: the answer would tell of the operations of others.
func (b *Bundler) SimulateOp(ctx context.Context, raw json.RawMessage, block string) (*Simulation, error) {
	op, refusal := aa.ParseOp(raw)
	if refusal != nil {
		var err error
		if op, err = aa.ParseOpToSimulate(raw); err != nil {
			return nil, err
		}
	}
	quote, err := b.node.QuoteAt(ctx, block)
	if errors.Is(err, eth.ErrNoBlock) {
		return nil, refuse("no block %s", block)
	}
	if err != nil {
		return nil, err
	}
	from, now := b.sender(), time.Now()
	past := block != "latest"
	if past {
		from.lent, now = true, time.Unix(int64(quote.Time), 0)
		// The suggested tip is today's. Of an earlier block only the base fee
		// counts, but a missing fee is proposed as it is now.
		if refusal == nil {
			quote.Fees = eth.Fees{Max: quote.Base}
		}
	}
	s := &Simulation{Outcome: Accepted, Block: quote.Block, BlockTime: quote.Time, Changes: []Change{}, Payer: op.Sender, Prefund: prefund(op).String()}
	if p := op.Paymaster(); p != "" {
		s.Payer = p
	}

	c, err := checked{step: StepFields}, refusal
	if refusal == nil {
		entry, bad := b.entry(op)
		if bad != nil {
			return nil, bad
		}
		s.UserOpHash = entry.Hash
		// Bans and what is sponsored today say nothing about an earlier block.
		var limited *aa.Rejection
		if _, _, err = b.fits(ctx, entry, nil); err == nil || past && errors.As(err, &limited) && limited.Code == aa.Throttled {
			c, err = b.check(ctx, op, quote, from, now)
		}
	}
	var refused *aa.Rejection
	if err != nil && (!errors.As(err, &refused) || refused.Code == internalError) {
		return nil, err
	}

	used, _ := limits(op)
	if c.trace != nil {
		s.Report = aa.ReadReport(op, c.trace)
		used.SetUint64(s.Gas.Creation + s.Gas.Account + s.Gas.Paymaster)
	}
	context := 0
	if v := c.validation; v != nil {
		context = v.Context
		s.ValidAfter, s.ValidUntil = v.ValidAfter, v.ValidUntil
		if err := b.runBundle(ctx, s, op, quote, from); err != nil {
			return nil, err
		}
	}
	if used.IsUint64() {
		s.Gas.PreVerification = op.MinPreVerificationGas(used.Uint64(), context)
	}
	if refused != nil {
		s.Outcome, s.Step, s.Code, s.Reason = Rejected, c.step, refused.Code, refused.Message
		s.Rule, s.Field = refused.Data["rule"], refused.Data["field"]
		if s.Rule != "" {
			s.Stopped = &aa.Stop{To: refused.Data["contract"]}
		}
	}
	if s.Outcome == Accepted || s.Step == StepRules {
		return s, nil
	}
	return s, b.propose(ctx, s, op, quote, c.validation != nil)
}

// runBundle runs an operation that is valid in its bundle.
func (b *Bundler) runBundle(ctx context.Context, s *Simulation, op aa.Op, quote *eth.Quote, from sender) error {
	input := b.input(op)
	gas, err := transactionGas(input, op)
	if err != nil {
		return err
	}
	bundle, reason, err := b.dryRun(ctx, input, gas, from, b.price(quote, op.Paymaster()), quote.Base, hexGas(quote.Block))
	var gaveUp *eth.Error
	switch {
	case errors.As(err, &gaveUp):
		reason = notRun
	case err != nil:
		return err
	case bundle.Error == "":
		failed := s.ReadExecution(op, bundle)
		s.Execution, s.Fee = &Execution{failed == "", failed}, b.payment(bundle).String()
		if failed != "" {
			s.Outcome, s.Step, s.Reason = Reverts, StepExecution, failed
		}
	}
	if reason != "" { // taken, and dropped before it is sent
		s.Outcome, s.Step, s.Reason = Rejected, StepExecution, reason
	}
	return nil
}

// propose finds the values that take the reason away. Gas limits are those of
// an estimate, which also shows what the call of a refused operation does.
func (b *Bundler) propose(ctx context.Context, s *Simulation, op aa.Op, quote *eth.Quote, valid bool) error {
	block := hexGas(quote.Block)
	if strings.HasPrefix(s.Reason, "AA25") {
		next, err := b.nextNonce(ctx, op, block)
		s.Field, s.Changes = "nonce", []Change{{"nonce", next}}
		return err
	}
	measured := op
	if !valid { // with no fee it needs no funds
		measured.MaxFeePerGas, measured.MaxPriorityFeePerGas = new(big.Int), new(big.Int)
	}
	gas, err := b.measure(ctx, measured, state{block: block})
	var failed *aa.Rejection
	switch {
	case err == nil && s.Execution == nil:
		s.Execution = &Execution{Success: true}
	case errors.As(err, &failed):
		if failed.Code == aa.ExecutionReverted && s.Execution == nil {
			s.Execution = &Execution{Reason: failed.Message}
		}
	case err != nil: // the answer is right without it
		slog.Warn("simulated operation not measured", "err", err)
	}
	s.Changes = changes(s, op, b.price(quote, op.Paymaster()), gas)
	switch {
	case s.Field != "":
	case len(s.Changes) > 0:
		s.Field = s.Changes[0].Field
	case strings.HasPrefix(s.Reason, "AA10"), strings.HasPrefix(s.Reason, "AA20"):
		s.Field = "factory"
	case strings.HasPrefix(s.Reason, "AA24"):
		s.Field = "signature"
	case strings.HasPrefix(s.Reason, "AA32"), strings.HasPrefix(s.Reason, "AA34"): // the approval
		s.Field = "paymasterData"
	}
	return nil
}

// changes compares the fields that the reason is about, or that are missing,
// with the least price and with the limits of an estimate, which is nil if
// there is none. Another field may look too low only because the operation was
// refused early: with less gas used, more preVerificationGas is asked for.
func changes(s *Simulation, op aa.Op, price eth.Fees, gas *aa.Gas) []Change {
	list := []Change{}
	propose := func(field string, value uint64) { list = append(list, Change{field, hexGas(value)}) }
	incomplete := s.UserOpHash == ""
	lowFees, fees := strings.HasPrefix(s.Reason, "maxFeePerGas must be"), feesOf(op)
	if (lowFees || incomplete && fees.Max == 0) && fees.Max < price.Max {
		propose("maxFeePerGas", price.Max)
	}
	if (lowFees || incomplete && fees.Tip == 0) && (fees.Tip < price.Tip || fees.Tip > max(fees.Max, price.Max)) {
		propose("maxPriorityFeePerGas", price.Tip)
	}

	// Without the signature nothing tells what checking it takes.
	signed := len(op.Signature) > 0
	if gas != nil {
		tooHigh := s.Reason == tooMuchValidation.Message || s.Reason == tooMuchGas.Message
		ranOut := s.Stopped != nil && s.Stopped.Error == aa.OutOfGas || strings.HasPrefix(s.Reason, "AA26") || strings.HasPrefix(s.Reason, "AA36")
		inPaymaster := strings.HasPrefix(s.Reason, "AA3")
		paymaster, postOp := op.PaymasterGas()
		for _, l := range []struct {
			field string
			has   *big.Int
			needs uint64
			low   bool
		}{
			{"verificationGasLimit", op.VerificationGasLimit, gas.Verification, ranOut && !inPaymaster && s.Outcome == Rejected},
			{"paymasterVerificationGasLimit", paymaster, gas.PaymasterVerification, ranOut && inPaymaster},
			{"callGasLimit", op.CallGasLimit, gas.Call, s.Outcome == Reverts},
			{"paymasterPostOpGasLimit", postOp, gas.PostOp, false},
		} {
			more := l.has.Cmp(new(big.Int).SetUint64(l.needs))
			missing := incomplete && l.has.Sign() == 0 && l.needs > 0
			if (missing || l.low && more < 0 || tooHigh && more > 0) && (signed || l.field != "verificationGasLimit") {
				propose(l.field, l.needs)
			}
		}
	}
	if strings.HasPrefix(s.Reason, "preVerificationGas must be") || incomplete && signed && op.PreVerificationGas.Sign() == 0 {
		least := s.Gas.PreVerification + preVerificationMargin
		switch {
		case gas != nil && incomplete:
			least = gas.PreVerification
		case gas != nil:
			least = max(least, gas.PreVerification)
		}
		propose("preVerificationGas", least)
	}
	return list
}

// prefund is what the EntryPoint holds from the payer until the operation has
// run.
func prefund(op aa.Op) *big.Int {
	gas, execution := limits(op)
	gas.Add(gas, execution).Add(gas, op.PreVerificationGas)
	return gas.Mul(gas, op.MaxFeePerGas)
}
