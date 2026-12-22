package bundle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
)

const (
	// Limits of the first simulation, wide enough to measure with.
	maxCallGas   = 10_000_000
	maxPostOpGas = 1_000_000

	// An account with no deposit pays the EntryPoint during validation: 9,000
	// for the transfer, 22,000 to record it. With zero fees it does not.
	prefundGas = 30_000

	// The paymaster's limit also covers the EntryPoint encoding the operation
	// for it and charging its deposit.
	paymasterOverhead = 15_000

	// postOp charges for gas, so with zero fees it can do less than it will.
	minPostOpGas = 50_000

	// A call with value needs 2,300 gas more than it uses.
	callOverhead = 3_000

	// Fees and limits the client has yet to fill in cost calldata gas.
	preVerificationMargin = 1_000
)

var errOutOfGas error = &aa.Rejection{
	Code:    aa.InvalidFields,
	Message: "validation runs out of gas within the estimated limits",
}

// EstimateGas returns the gas fields for an operation on the state after a
// block, such as "latest". An operation that fails is reported as an
// *aa.Rejection; other errors are the node's.
//
// An operation that passes validation as it was sent is measured as it is.
// Any other is measured with a signature that does not match, which accounts
// can reject long before they have done the work a real one takes. known makes
// up for that: the most gas validateUserOp has used in comparable operations
// on chain, or zero.
func EstimateGas(ctx context.Context, node *eth.Client, op aa.Op, known uint64, block string) (*aa.Gas, error) {
	sponsored := op.Paymaster() != ""
	used, err := measureSent(ctx, node, op, block)
	if err != nil {
		return nil, err
	}
	if used != nil {
		gas, err := limitsFor(used, sponsored)
		if err != nil {
			return nil, err
		}
		gas.PreVerification = preVerificationFor(op, gas, used)
		return &gas, nil
	}

	// With zero fees neither the account nor the paymaster needs a balance.
	op.MaxFeePerGas, op.MaxPriorityFeePerGas = new(big.Int), new(big.Int)
	used, err = measureGas(ctx, node, op, aa.Gas{
		Verification:          maxValidationGas,
		Call:                  maxCallGas,
		PaymasterVerification: maxValidationGas,
		PostOp:                maxPostOpGas,
	}, block)
	if err != nil {
		return nil, err
	}
	if len(used.Execute) > 0 {
		if used.Call, err = simulateCallGas(ctx, node, op.Sender, used, block); err != nil {
			return nil, err
		}
	}
	used.Account = max(used.Account, known)
	if !sponsored {
		used.EntryPoint += prefundGas
	}
	gas, err := limitsFor(used, sponsored)
	if err != nil {
		return nil, err
	}

	// AA24 confirms limits that were measured, as the EntryPoint checks them
	// first. It says nothing of one that comes from known.
	for try := 1; ; try++ {
		confirmed, err := measureGas(ctx, node, op, gas, block)
		if err == nil && (!confirmed.OutOfGas || used.OutOfGas) {
			break
		}
		if err == nil {
			err = errOutOfGas
		}
		if try == 2 || !raiseLimit(&gas, err) {
			return nil, err
		}
	}
	gas.PreVerification = preVerificationFor(op, gas, used)
	return &gas, nil
}

// measureSent runs an operation exactly as it was sent. If it passes
// validation, its signature is real and the trace shows the true cost.
// Otherwise the result is nil.
func measureSent(ctx context.Context, node *eth.Client, op aa.Op, block string) (*aa.Usage, error) {
	validation, execution := op.PaymasterGas()
	validation.Add(validation, op.VerificationGasLimit)
	execution.Add(execution, op.CallGasLimit)
	if op.VerificationGasLimit.Sign() == 0 || op.PreVerificationGas.Sign() == 0 || op.MaxFeePerGas.Sign() == 0 ||
		op.MaxPriorityFeePerGas.Cmp(op.MaxFeePerGas) > 0 || validation.Cmp(big.NewInt(maxValidationGas)) > 0 {
		return nil, nil
	}
	// With less gas than it asks for the operation is validated only.
	if most := big.NewInt(maxCallGas + maxPostOpGas); execution.Cmp(most) > 0 {
		execution = most
	}
	trace, err := traceHandleOps(ctx, node, op, validation.Uint64()+execution.Uint64(), block)
	if err != nil {
		return nil, err
	}
	used, err := aa.ReadUsage(op, trace)
	var r *aa.Rejection
	if err != nil && !errors.As(err, &r) {
		return nil, err
	}
	if used == nil || !used.Passed {
		return nil, nil
	}
	// A call that failed may only have had too low a limit.
	if len(used.Execute) > 0 {
		if used.Call, err = simulateCallGas(ctx, node, op.Sender, used, block); err != nil {
			return nil, err
		}
	}
	return used, nil
}

func measureGas(ctx context.Context, node *eth.Client, op aa.Op, gas aa.Gas, block string) (*aa.Usage, error) {
	op = op.WithGas(gas)
	use := min(gas.Verification+gas.PaymasterVerification, maxValidationGas) + gas.Call + gas.PostOp
	trace, err := traceHandleOps(ctx, node, op, use, block)
	if err != nil {
		return nil, err
	}
	return aa.ReadUsage(op, trace)
}

// simulateCallGas returns the gas the account uses to execute an operation
// that the trace did not get to. The account is created first if need be.
func simulateCallGas(ctx context.Context, node *eth.Client, sender string, used *aa.Usage, block string) (uint64, error) {
	intrinsic := aa.IntrinsicGas(used.Execute)
	type call map[string]string
	var calls []call
	if c := used.Create; c.To != "" {
		calls = append(calls, call{"from": c.From, "to": c.To, "input": c.Input, "gas": hexGas(maxCallGas)})
	}
	calls = append(calls, call{
		"from":  EntryPoint,
		"to":    sender,
		"input": eth.Hex(used.Execute),
		"gas":   hexGas(maxCallGas + intrinsic),
	})

	var blocks []struct {
		Calls []struct {
			MaxUsedGas eth.Uint   `json:"maxUsedGas"` // before refunds
			Error      *eth.Error `json:"error"`
		} `json:"calls"`
	}
	err := node.Call(ctx, &blocks, "eth_simulateV1", map[string]any{
		"blockStateCalls": []any{map[string]any{"calls": calls}},
	}, block)
	if err != nil {
		return 0, err
	}
	if len(blocks) != 1 || len(blocks[0].Calls) != len(calls) {
		return 0, errors.New("unexpected eth_simulateV1 reply")
	}
	if e := blocks[0].Calls[0].Error; e != nil && len(calls) == 2 {
		return 0, fmt.Errorf("eth_simulateV1 did not create the account: %s", e.Message)
	}
	last := blocks[0].Calls[len(calls)-1]
	if e := last.Error; e != nil {
		return 0, aa.RejectExecution(eth.Bytes(strings.Trim(string(e.Data), `"`)), e.Message)
	}
	if uint64(last.MaxUsedGas) < intrinsic {
		return 0, errors.New("eth_simulateV1 reported no gas")
	}
	// This is too high when a lot of calldata does little: the node then
	// reports the EIP-7623 floor.
	return uint64(last.MaxUsedGas) - intrinsic, nil
}

// limitsFor turns the gas used into limits.
func limitsFor(used *aa.Usage, sponsored bool) (aa.Gas, error) {
	g := aa.Gas{Call: withMargin(used.Call) + callOverhead}
	if sponsored {
		g.PaymasterVerification = withMargin(used.Paymaster + paymasterOverhead)
		g.PostOp = max(withMargin(used.PostOp), minPostOpGas)
	}
	verification := uint64(used.Create.GasUsed) + used.Account + used.EntryPoint
	if verification+g.PaymasterVerification > maxValidationGas {
		return aa.Gas{}, tooMuchValidation
	}
	g.Verification = min(withMargin(verification), maxValidationGas-g.PaymasterVerification)
	return g, nil
}

// preVerificationFor returns the preVerificationGas to go with the limits.
func preVerificationFor(op aa.Op, gas aa.Gas, used *aa.Usage) uint64 {
	op = op.WithGas(gas)
	// A stub signature may be all zeros, which cost less than a real one.
	op.Signature = bytes.Repeat([]byte{0xff}, len(op.Signature))
	validation := uint64(used.Create.GasUsed) + used.Account + used.Paymaster
	return op.MinPreVerificationGas(validation) + preVerificationMargin
}

// withMargin adds a tenth: each nested call can pass on only 63/64 of the gas
// left, and a real signature can cost more than the one measured.
func withMargin(gas uint64) uint64 { return gas + gas/10 }

// raiseLimit adds half to the limit a simulation failed on. It reports false
// for a failure that more gas does not help.
func raiseLimit(g *aa.Gas, err error) bool {
	verification := errors.Is(err, errOutOfGas)
	paymaster := verification
	var r *aa.Rejection
	if errors.As(err, &r) {
		if r.Code == aa.ExecutionReverted {
			g.Call += g.Call / 2
			return true
		}
		switch r.Message[:min(4, len(r.Message))] {
		case "AA13", "AA23", "AA26":
			verification = true
		case "AA33", "AA36":
			paymaster = true
		}
	}
	if verification {
		g.Verification = min(g.Verification*3/2, maxValidationGas-g.PaymasterVerification)
	}
	if paymaster {
		g.PaymasterVerification = min(g.PaymasterVerification*3/2, maxValidationGas-g.Verification)
	}
	return verification || paymaster
}

func hexGas(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }
