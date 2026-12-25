package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// leftOut is the gas the code of the EntryPoint v0.7 does not count for one
// operation beyond the calldata, measured in Foundry by the size of what it
// copies. Init code, paymaster data and signature do not change it. Time limits
// of the account and the paymaster add timeLimits.
var leftOut = []struct {
	whole             bool // the account takes the operation as a whole
	callData, context int
	gas               uint64
}{
	{false, 4, 0, 18_836}, {false, 1500, 0, 19_258}, {false, 3000, 0, 19_701}, {false, 7000, 0, 20_916}, {false, 14_000, 0, 23_193},
	{false, 4, 32, 18_885}, {false, 4, 128, 19_098}, {false, 4, 512, 19_952}, {false, 4, 1500, 22_403}, {false, 4, 3000, 25_983},
	{true, 4, 0, 21_691}, {true, 1504, 0, 25_280}, {true, 3004, 0, 28_982}, {true, 7004, 0, 38_994}, {true, 14_004, 0, 57_124},
}

const (
	timeLimits = 2 * 342
	sharedOnce = 11_021 // the part that a bundle has only once
)

// Whatever the bytes of an operation are, it pays its bundle in full with the
// estimated preVerificationGas and with the least that is accepted.
func TestOperationPaysItsBundle(t *testing.T) {
	b, n, _ := newBundler(t)
	r := rand.New(rand.NewPCG(4337, 7))
	noise := func(size int, zeros float64) []byte {
		out := make([]byte, size)
		for i := range out {
			if r.Float64() >= zeros {
				out[i] = byte(1 + r.IntN(255))
			}
		}
		return out
	}
	price := eth.Fees{Max: 15, Tip: 1}
	const base = 7
	type sent struct {
		op            aa.Op
		used, leftOut uint64 // gas the EntryPoint counts, and gas it does not
	}
	// run gives the bundle's cost and its pay as the EntryPoint would.
	run := func(ops ...sent) {
		t.Helper()
		var list []aa.Op
		cost, paid := uint64(sharedOnce), uint64(0)
		for _, o := range ops {
			list = append(list, o.op)
			cost += o.used + o.leftOut - sharedOnce
			paid += o.used + o.op.PreVerificationGas.Uint64()
		}
		input := b.input(list...)
		intrinsic := aa.IntrinsicGas(eth.Bytes(input))
		cost = max(cost+intrinsic, 21_000+(intrinsic-21_000)/4*10)
		n.bundle = json.RawMessage(fmt.Sprintf(`{"output":"0x","gasUsed":"0x%x","calls":[{"to":%q,"value":"0x%x"}]}`, cost, b.wallet.Address, paid*(base+1)))
		_, reason, err := b.dryRun(context.Background(), input, MaxTransactionGas, b.sender(), price, base, "latest")
		if err != nil || reason != "" || paid < cost {
			t.Errorf("%d operations: paid %d of %d gas, %q, %v", len(ops), paid, cost, reason, err)
		}
	}
	for _, m := range leftOut {
		var shared []sent
		for i := range 60 {
			zeros := []float64{0, 1. / 256, 0.3, 0.9}[i%4]
			op := testOp(t, alice, int64(i), 15)
			op.MaxPriorityFeePerGas = big.NewInt(1)
			op.CallData = noise(m.callData, zeros)
			if m.whole {
				copy(op.CallData, eth.Bytes("0x8dd7712f"))
			}
			if i%3 == 0 { // creates its account, with a key in the call
				op.InitCode = append(eth.Bytes(bob), noise(6_500, zeros)...)
			}
			if m.context > 0 || i%2 == 0 {
				withPaymaster(&op, carol)
				op.PaymasterAndData = append(op.PaymasterAndData, noise(r.IntN(200), zeros)...)
			}
			op.Signature = noise(2_420+r.IntN(3_000), zeros)
			validation := 60_000 + r.Uint64N(3_000_000)
			o := sent{used: validation, leftOut: m.gas + timeLimits}

			gas := aa.Gas{Verification: 4_000_000}
			stub := op
			stub.Signature = make([]byte, len(op.Signature))
			if p := op.PaymasterAndData; len(p) > 0 {
				stub.PaymasterAndData = append(bytes.Clone(p[:52]), make([]byte, len(p)-52)...)
			}
			stub.MaxFeePerGas, stub.MaxPriorityFeePerGas = new(big.Int), new(big.Int)
			gas.PreVerification = preVerificationFor(stub, gas, &aa.Usage{Account: validation, Context: m.context})
			o.op = op.WithGas(gas)
			if err := checkPreVerification(o.op, validation, m.context); err != nil {
				t.Errorf("the estimate is refused: %v", err)
			}
			run(o)

			// The number is part of the calldata it pays for.
			gas.PreVerification = 0
			for checkPreVerification(op.WithGas(gas), validation, m.context) != nil {
				gas.PreVerification = max(gas.PreVerification+1, op.WithGas(gas).MinPreVerificationGas(validation, m.context))
			}
			o.op = op.WithGas(gas)
			run(o)
			shared = append(shared, o)
		}
		run(shared[:2]...)
		run(shared[:MaxBundle]...)
	}
}
