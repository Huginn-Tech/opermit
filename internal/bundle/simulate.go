// Package bundle accepts user operations and sends them to the EntryPoint.
package bundle

import (
	"context"
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
)

// EntryPoint is the canonical v0.7 EntryPoint, the only one supported.
const EntryPoint = "0x0000000071727de22e5e9d8baf0edac6f37da032"

const (
	zeroAddress = "0x0000000000000000000000000000000000000000"

	// maxValidationGas bounds what one request can make the node run.
	// Accounts with post-quantum signatures use up to 5.9M.
	maxValidationGas = 7_500_000
)

// Simulate validates an operation on the latest state. An operation that
// fails is reported as an *aa.Rejection; other errors are the node's.
func Simulate(ctx context.Context, node *eth.Client, op aa.Op) (*aa.Validation, error) {
	limit, _ := op.PaymasterGas()
	limit.Add(limit, op.VerificationGasLimit)
	if limit.Cmp(big.NewInt(maxValidationGas)) > 0 {
		return nil, tooMuchValidation
	}
	// Enough for validation, not for a large execution.
	trace, err := traceHandleOps(ctx, node, op, limit.Uint64(), "latest")
	if err != nil {
		return nil, err
	}
	return aa.ReadValidation(op, trace, uint64(time.Now().Unix()))
}

var tooMuchValidation = &aa.Rejection{
	Code:    aa.InvalidFields,
	Message: fmt.Sprintf("verification gas limits add up to more than %d", maxValidationGas),
}

var tooManyCalls = &aa.Rejection{Code: aa.InvalidFields, Message: "the operation makes more calls than can be simulated"}

// traceHandleOps traces handleOps([op], 0x0) on the state after a block, with
// gas for the operation to use the given amount.
func traceHandleOps(ctx context.Context, node *eth.Client, op aa.Op, use uint64, block string) (*eth.Call, error) {
	input := aa.EncodeHandleOps([]aa.Op{op}, zeroAddress)

	// A call passes on at most 63/64 of the gas left, a calldata byte costs at
	// most 40 (EIP-7623), and the rest is the transaction's 21,000 and the
	// EntryPoint's own work.
	gas := use + use/32 + 40*uint64(len(input)/2) + 81_000

	trace := &eth.Call{}
	err := node.Call(ctx, trace, "debug_traceCall", map[string]string{
		"from":                 zeroAddress,
		"to":                   EntryPoint,
		"input":                input,
		"gas":                  "0x" + strconv.FormatUint(gas, 16),
		"maxFeePerGas":         "0x" + op.MaxFeePerGas.Text(16),
		"maxPriorityFeePerGas": "0x" + op.MaxPriorityFeePerGas.Text(16),
	}, block, eth.Tracer)
	if err == nil && trace.Truncated {
		err = tooManyCalls
	}
	return trace, err
}
