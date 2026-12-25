// Package bundle accepts user operations and sends them to the EntryPoint.
package bundle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// EntryPoint is the canonical v0.7 EntryPoint, the only one supported.
const EntryPoint = account.EntryPoint

const (
	zeroAddress = "0x0000000000000000000000000000000000000000"

	// MaxValidationGas bounds what one request can make the node run. An
	// ML-DSA-44 signature takes 1.2M, publishing its key in the same operation
	// 5M more, and the heaviest verifier on the chain 5.9M.
	MaxValidationGas = 12_000_000

	// maxTraced bounds the inputs and outputs of all calls in a validation, in
	// bytes. The node holds them whole to check the rules.
	maxTraced = 4 << 20
)

// sender is the address a bundle is simulated from. It is the wallet's: a
// contract can read it, and the bundle pays to it, which costs more for an
// address the transaction does not have yet. On an earlier block, where the
// wallet may have been empty, it is lent a balance.
type sender struct {
	address string
	lent    bool
}

// Simulate validates an operation on the state after a block, in a transaction
// from the given address and at the given price. An account or a paymaster can read
// both, so they are the wallet's, or one could pass here and fail in every dry
// run. An operation that fails is reported as an *aa.Rejection; other errors
// are the node's.
func Simulate(ctx context.Context, node *eth.Client, op aa.Op, block string, from sender, price eth.Fees, now time.Time) (*eth.Call, *aa.Validation, error) {
	trace, err := traceValidation(ctx, node, op, block, from, price)
	if err != nil {
		return trace, nil, err
	}
	v, err := aa.ReadValidation(op, trace, uint64(now.Unix()))
	return trace, v, err
}

func traceValidation(ctx context.Context, node *eth.Client, op aa.Op, block string, from sender, price eth.Fees) (*eth.Call, error) {
	limit, _ := limits(op)
	if limit.Cmp(big.NewInt(MaxValidationGas)) > 0 {
		return nil, tooMuchValidation
	}
	// Enough for validation, not for a large execution.
	trace, err := traceHandleOps(ctx, node, op, limit.Uint64(), state{block: block}, from, price)
	if err == nil && trace.Size > maxTraced {
		err = tooMuchData
	}
	return trace, err
}

// checkRules checks the same validation against ERC-7562. The node sets no
// limits to this trace, so traceValidation must have passed on the same block.
// It returns the contracts whose storage the validation uses.
func (b *Bundler) checkRules(ctx context.Context, op aa.Op, block string, from sender, price eth.Fees) (map[string]bool, error) {
	limit, _ := limits(op)
	trace := &aa.RuleTrace{}
	err := b.node.Call(ctx, trace, "debug_traceCall", handleOpsCall(op, limit.Uint64(), from, price), block, traceOptions(aa.RuleTracer, from.borrower(), nil))
	var e *eth.Error
	if errors.As(err, &e) && strings.Contains(e.Message, "limit of recorded preimage bytes") || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, tooMuchData // for the node, or for eth.Client
	}
	if err != nil {
		return trace.Storage(), err
	}
	// Few operations need a stake, so stakes are read only when one is missed.
	err = aa.CheckRules(op, trace, nil, b.minStake, b.verifiers)
	var broken *aa.Rejection
	if !errors.As(err, &broken) {
		return trace.Storage(), err
	}
	stakes, err := aa.ReadStakes(ctx, b.node, EntryPoint, block, op.Sender, op.Factory(), op.Paymaster())
	if err != nil {
		return trace.Storage(), err
	}
	return trace.Storage(), aa.CheckRules(op, trace, stakes, b.minStake, b.verifiers)
}

// checkTracer makes sure that the node has the tracer checkRules needs, with a
// call that hashes and reads a slot.
func (b *Bundler) checkTracer(ctx context.Context) error {
	call := map[string]string{"to": EntryPoint, "input": aa.StakeQuery(b.wallet.Address)}
	trace := &aa.RuleTrace{}
	err := b.node.Call(ctx, trace, "debug_traceCall", call, "latest", aa.RuleTracer)
	if err == nil && (len(trace.Keccak) == 0 || len(trace.Slots.Reads) == 0 || len(trace.Opcodes) == 0) {
		err = errors.New("its trace of the EntryPoint is incomplete")
	}
	if err != nil {
		return fmt.Errorf("the node must have erc7562Tracer to check operations: %w", err)
	}
	return nil
}

var tooMuchValidation = &aa.Rejection{
	Code:    aa.InvalidFields,
	Message: fmt.Sprintf("verification gas limits add up to more than %d", MaxValidationGas),
}

var tooMuchData = &aa.Rejection{Code: aa.RoleConflict, Message: "validation uses more data than can be checked"}

var tooManyCalls = &aa.Rejection{Code: aa.InvalidFields, Message: "the operation makes more calls than can be simulated"}

// traceHandleOps traces handleOps([op], 0x0) on a state, with gas for the
// operation to use the given amount. In a free transaction an operation may
// offer less than the base fee, and its sender is given 1 QMS to pay with.
func traceHandleOps(ctx context.Context, node *eth.Client, op aa.Op, use uint64, on state, from sender, price eth.Fees) (*eth.Call, error) {
	lent := from.borrower()
	if price.Max == 0 && op.MaxFeePerGas.Sign() > 0 {
		lent = op.Sender
	}

	trace := &eth.Call{}
	err := node.Call(ctx, trace, "debug_traceCall", handleOpsCall(op, use, from, price), on.block, traceOptions(eth.Tracer, lent, on.changed))
	if err == nil && trace.Truncated {
		err = tooManyCalls
	}
	return trace, err
}

// borrower is the address to lend a balance to, or "".
func (s sender) borrower() string {
	if s.lent {
		return s.address
	}
	return ""
}

// traceOptions has a trace made with the overrides, and with a balance of 1 QMS
// for an address that has none among them, unless that is empty.
func traceOptions(tracer map[string]string, lent string, changed overrides) map[string]any {
	options := map[string]any{}
	for k, v := range tracer {
		options[k] = v
	}
	all := overrides{}
	if lent != "" {
		all[lent] = map[string]any{"balance": "0xde0b6b3a7640000"}
	}
	for address, fields := range changed {
		if all[address] == nil {
			all[address] = map[string]any{}
		}
		maps.Copy(all[address], fields)
	}
	if len(all) > 0 {
		options["stateOverrides"] = all
	}
	return options
}

// handleOpsCall is the call handleOps([op], 0x0) with gas for the operation to
// use the given amount.
func handleOpsCall(op aa.Op, use uint64, from sender, price eth.Fees) map[string]string {
	input := aa.EncodeHandleOps([]aa.Op{op}, zeroAddress)

	// A call passes on at most 63/64 of the gas left, a calldata byte costs at
	// most 40 (EIP-7623), and the rest is the transaction's 21,000 and the
	// EntryPoint's own work.
	gas := use + use/32 + 40*uint64(len(input)/2) + 81_000
	return map[string]string{
		"from":                 from.address,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  hexGas(gas),
		"maxFeePerGas":         hexGas(price.Max),
		"maxPriorityFeePerGas": hexGas(price.Tip),
	}
}
